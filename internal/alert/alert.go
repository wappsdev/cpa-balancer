// Package alert tells the owner about something that needs a person, over a Discord webhook. The
// URL comes from the environment or from a private file, and is never logged: the URL is the
// credential.
package alert

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

// DiscordEnv holds a Discord webhook URL.
const DiscordEnv = "CPA_BALANCER_DISCORD_WEBHOOK_URL"

// DiscordFile is the file the URL is read from when DiscordEnv is unset, relative to the home
// directory. CPA usually runs under a service manager that rewrites its environment (brew
// services regenerates its launchd plist), so a file next to the balancer's state is the durable
// place. The file must be a regular file of this user with no group or other permission bits.
const DiscordFile = ".cli-proxy-api/cpa-balancer/discord-webhook"

// Notifier delivers one alert. A nil error means it reached the owner's channel.
type Notifier interface {
	Notify(title, message string) error
}

var client = &http.Client{Timeout: 10 * time.Second}

// discordHosts are the hosts of a Discord webhook's address.
var discordHosts = []string{"discord.com", "discordapp.com", "ptb.discord.com", "canary.discord.com"}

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

// FromEnv builds the notifier from the environment, then from the private file DiscordFile under
// home. It returns nil, after one log line, when no usable webhook is set: alerts are then off. A
// URL that does not parse is named by its source and never printed.
func FromEnv(getenv func(string) string, home string, log func(level, message string)) Notifier {
	raw, source := getenv(DiscordEnv), DiscordEnv
	if raw == "" && home != "" {
		path := home + "/" + DiscordFile
		v, err := readPrivate(path)
		switch {
		case err == nil:
			raw, source = v, "~/"+DiscordFile
		case !errors.Is(err, fs.ErrNotExist):
			log("warn", "cpa-balancer: ~/"+DiscordFile+" is not used: "+err.Error()+"; alerts are off")
			return nil
		}
	}
	if raw != "" {
		if u, err := url.Parse(raw); err == nil && u.Scheme == "https" && slices.Contains(discordHosts, strings.ToLower(u.Hostname())) {
			return NewDiscord(raw)
		}
		log("warn", "cpa-balancer: "+source+" is not the https URL of a Discord webhook; alerts are off")
		return nil
	}
	log("info", "cpa-balancer: alerts are off; set "+DiscordEnv+" or write the webhook URL to ~/"+DiscordFile+" (mode 0600) to be told when an account needs a new login")
	return nil
}

// readPrivate reads a small regular file that only its owner can read or write, and returns its
// first line. The error names the problem, never the content.
func readPrivate(path string) (string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return "", errors.New("group or others have access (want mode 0600)")
	}
	if !ownedByMe(fi) {
		return "", errors.New("not owned by this user")
	}
	if fi.Size() > 4096 {
		return "", errors.New("larger than 4 KiB")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("cannot be read")
	}
	line, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(line), nil
}
