// Package alert tells the owner about something that needs a person, over a Discord webhook and an
// optional phone push. Each channel's URL comes from the environment and is never logged: the URL
// is the credential.
package alert

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	// DiscordEnv holds a Discord webhook URL.
	DiscordEnv = "CPA_BALANCER_DISCORD_WEBHOOK_URL"
	// PushEnv holds the URL of an ntfy topic (https://ntfy.sh/<topic> or a self-hosted one); the push
	// reaches the phone through the ntfy app.
	PushEnv = "CPA_BALANCER_PUSH_URL"
)

// Notifier delivers one alert. A nil error means it reached a person's channel.
type Notifier interface {
	Notify(title, message string) error
}

var client = &http.Client{Timeout: 10 * time.Second}

// post sends the request and reports any answer outside 2xx. The error never holds the URL.
func post(rawURL, contentType string, headers map[string]string, body []byte) error {
	req, err := http.NewRequest(http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return errors.New("bad request")
	}
	req.Header.Set("Content-Type", contentType)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err // url.Error carries the URL
		}
		return fmt.Errorf("send failed: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("answered %d", resp.StatusCode)
	}
	return nil
}

// Discord posts to a Discord webhook.
type Discord struct{ url string }

func NewDiscord(webhookURL string) *Discord { return &Discord{url: webhookURL} }

func (d *Discord) Notify(title, message string) error {
	body, _ := json.Marshal(map[string]any{
		"content":          "**" + title + "**\n" + message,
		"allowed_mentions": map[string]any{"parse": []string{}},
	})
	if err := post(d.url, "application/json", nil, body); err != nil {
		return fmt.Errorf("discord: %w", err)
	}
	return nil
}

// Push posts to an ntfy topic.
type Push struct{ url string }

func NewPush(topicURL string) *Push { return &Push{url: topicURL} }

func (p *Push) Notify(title, message string) error {
	err := post(p.url, "text/plain; charset=utf-8", map[string]string{"Title": title, "Priority": "high", "Tags": "warning"}, []byte(message))
	if err != nil {
		return fmt.Errorf("push: %w", err)
	}
	return nil
}

// Multi tries every channel. It succeeds when at least one delivered, so one dead channel does not
// make the other repeat the alert at every poll.
type Multi []Notifier

func (m Multi) Notify(title, message string) error {
	var errs []error
	delivered := false
	for _, n := range m {
		if err := n.Notify(title, message); err != nil {
			errs = append(errs, err)
		} else {
			delivered = true
		}
	}
	if delivered {
		return nil
	}
	return errors.Join(errs...)
}

// FromEnv builds the notifier from the environment. It returns nil, after one log line, when no
// channel is set: alerts are then off. A URL that does not parse is skipped, named by its variable
// and never printed.
func FromEnv(getenv func(string) string, log func(level, message string)) Notifier {
	var all Multi
	for _, c := range []struct {
		env  string
		make func(string) Notifier
	}{
		{DiscordEnv, func(u string) Notifier { return NewDiscord(u) }},
		{PushEnv, func(u string) Notifier { return NewPush(u) }},
	} {
		raw := getenv(c.env)
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			log("warn", "cpa-balancer: "+c.env+" is not an http(s) URL; that alert channel is off")
			continue
		}
		all = append(all, c.make(raw))
	}
	switch len(all) {
	case 0:
		log("info", "cpa-balancer: alerts are off; set "+DiscordEnv+" (and optionally "+PushEnv+") to be told when an account needs a new login")
		return nil
	case 1:
		return all[0]
	}
	return all
}
