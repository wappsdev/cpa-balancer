package alert

import "testing"

// The webhook's address decides where the account's name is sent, and in clear text over http.
func TestOnlyADiscordAddressOverHTTPSIsAWebhook(t *testing.T) {
	build := func(address string) (Notifier, []string) {
		var logs []string
		n := FromEnv(func(k string) string { return map[string]string{DiscordEnv: address}[k] }, "", func(_, msg string) { logs = append(logs, msg) })
		return n, logs
	}
	for _, address := range []string{
		"https://discord.com/api/webhooks/1/made-up", "https://discordapp.com/api/webhooks/1/made-up",
		"https://ptb.discord.com/api/webhooks/1/made-up", "https://canary.discord.com/api/webhooks/1/made-up",
		"https://DISCORD.com:443/api/webhooks/1/made-up",
	} {
		if n, logs := build(address); n == nil {
			t.Errorf("%s: refused: %v", address, logs)
		}
	}
	for _, address := range []string{
		"http://discord.com/api/webhooks/1/made-up", "https://example.com/api/webhooks/1/made-up",
		"https://discord.com.example.com/hook", "https://evildiscord.com/hook", "https://discord.com@example.com/hook",
		"file:///etc/hosts", "not a url",
	} {
		n, logs := build(address)
		if n != nil || len(logs) != 1 {
			t.Errorf("%s: accepted or silent: %v %v", address, n, logs)
		}
	}
}
