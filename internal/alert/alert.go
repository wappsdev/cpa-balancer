// Package alert tells the owner about something that needs a person, over a Discord webhook. The
// URL comes from the environment and is never logged: the URL is the credential.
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

// DiscordEnv holds a Discord webhook URL.
const DiscordEnv = "CPA_BALANCER_DISCORD_WEBHOOK_URL"

// Notifier delivers one alert. A nil error means it reached the owner's channel.
type Notifier interface {
	Notify(title, message string) error
}

var client = &http.Client{Timeout: 10 * time.Second}

// Discord posts to a Discord webhook.
type Discord struct{ url string }

func NewDiscord(webhookURL string) *Discord { return &Discord{url: webhookURL} }

// Notify posts the alert and reports any answer outside 2xx. The error never holds the URL.
func (d *Discord) Notify(title, message string) error {
	body, _ := json.Marshal(map[string]any{
		"content":          "**" + title + "**\n" + message,
		"allowed_mentions": map[string]any{"parse": []string{}},
	})
	req, err := http.NewRequest(http.MethodPost, d.url, bytes.NewReader(body))
	if err != nil {
		return errors.New("discord: bad request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err // url.Error carries the URL
		}
		return fmt.Errorf("discord: send failed: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("discord: answered %d", resp.StatusCode)
	}
	return nil
}

// FromEnv builds the notifier from the environment. It returns nil, after one log line, when no
// usable webhook is set: alerts are then off. A URL that does not parse is named by its variable
// and never printed.
func FromEnv(getenv func(string) string, log func(level, message string)) Notifier {
	if raw := getenv(DiscordEnv); raw != "" {
		if u, err := url.Parse(raw); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
			return NewDiscord(raw)
		}
		log("warn", "cpa-balancer: "+DiscordEnv+" is not an http(s) URL; alerts are off")
		return nil
	}
	log("info", "cpa-balancer: alerts are off; set "+DiscordEnv+" to be told when an account needs a new login")
	return nil
}
