package alert

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiscordPostsTheMessageAsJSONAndMentionsNobody(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("request: %s %s", r.Method, r.Header.Get("Content-Type"))
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	if err := NewDiscord(srv.URL).Notify("Login needed", "account-a@example.com: log in again"); err != nil {
		t.Fatal(err)
	}
	content, _ := got["content"].(string)
	if !strings.Contains(content, "Login needed") || !strings.Contains(content, "account-a@example.com: log in again") {
		t.Fatalf("content: %q", content)
	}
	if mentions, _ := got["allowed_mentions"].(map[string]any); mentions == nil || len(mentions["parse"].([]any)) != 0 {
		t.Fatalf("allowed_mentions: %v", got["allowed_mentions"])
	}
}

func TestDiscordReportsARefusedPostWithoutTheURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer srv.Close()
	err := NewDiscord(srv.URL+"/secret-token").Notify("t", "m")
	if err == nil || strings.Contains(err.Error(), "secret-token") || !strings.Contains(err.Error(), "401") {
		t.Fatalf("error: %v", err)
	}
}

func TestDiscordReportsAFailedConnectionWithoutTheURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL + "/secret-token"
	srv.Close()
	if err := NewDiscord(url).Notify("t", "m"); err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("error: %v", err)
	}
}

func TestFromEnvIsOffWithoutAURLAndSaysSoOnce(t *testing.T) {
	var logs []string
	n := FromEnv(func(string) string { return "" }, "", func(level, msg string) { logs = append(logs, level+" "+msg) })
	if n != nil {
		t.Fatalf("want no notifier, got %T", n)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], DiscordEnv) {
		t.Fatalf("logs: %v", logs)
	}
}

func TestFromEnvBuildsDiscordFromTheWebhookVariable(t *testing.T) {
	env := map[string]string{DiscordEnv: "https://discord.example/hook"}
	if _, ok := FromEnv(func(k string) string { return env[k] }, "", func(string, string) {}).(*Discord); !ok {
		t.Fatal("want the Discord channel")
	}
}

func TestFromEnvIgnoresAnUnusableURLWithoutLoggingIt(t *testing.T) {
	var logs []string
	env := map[string]string{DiscordEnv: "not a url with a-secret"}
	n := FromEnv(func(k string) string { return env[k] }, "", func(level, msg string) { logs = append(logs, msg) })
	if n != nil {
		t.Fatalf("want no notifier, got %T", n)
	}
	if len(logs) == 0 {
		t.Fatal("an unusable URL must be logged by variable name")
	}
	for _, l := range logs {
		if strings.Contains(l, "a-secret") {
			t.Fatalf("the URL leaked into the log: %q", l)
		}
	}
}

// writeWebhookFile writes the webhook file under a temporary home with the given mode.
func writeWebhookFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	home := t.TempDir()
	path := filepath.Join(home, DiscordFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestFromEnvReadsAPrivateFileWhenTheVariableIsUnset(t *testing.T) {
	home := writeWebhookFile(t, "https://discord.example/api/webhooks/1/abc\n", 0o600)
	if _, ok := FromEnv(func(string) string { return "" }, home, func(string, string) {}).(*Discord); !ok {
		t.Fatal("a 0600 file with a URL should turn alerts on")
	}
}

func TestFromEnvPrefersTheVariableOverTheFile(t *testing.T) {
	home := writeWebhookFile(t, "not a url", 0o600)
	env := map[string]string{DiscordEnv: "https://discord.example/api/webhooks/2/def"}
	if _, ok := FromEnv(func(k string) string { return env[k] }, home, func(string, string) {}).(*Discord); !ok {
		t.Fatal("the variable should win over the file")
	}
}

func TestFromEnvRefusesAFileOthersCanRead(t *testing.T) {
	home := writeWebhookFile(t, "https://discord.example/api/webhooks/3/secretpart\n", 0o644)
	var logs []string
	n := FromEnv(func(string) string { return "" }, home, func(level, msg string) { logs = append(logs, msg) })
	if n != nil {
		t.Fatal("a world-readable file must not be used")
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "0600") || strings.Contains(joined, "secretpart") {
		t.Fatalf("the log should name the mode and never the URL: %q", joined)
	}
}

func TestFromEnvRefusesASymlinkedFile(t *testing.T) {
	home := t.TempDir()
	target := filepath.Join(home, "elsewhere")
	if err := os.WriteFile(target, []byte("https://discord.example/api/webhooks/4/x"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, DiscordFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if n := FromEnv(func(string) string { return "" }, home, func(string, string) {}); n != nil {
		t.Fatal("a symlink must not be followed")
	}
}

func TestFromEnvIsOffWhenTheFileIsMissing(t *testing.T) {
	var logs []string
	if n := FromEnv(func(string) string { return "" }, t.TempDir(), func(level, msg string) { logs = append(logs, msg) }); n != nil {
		t.Fatal("no variable and no file: alerts off")
	}
	if len(logs) != 1 {
		t.Fatalf("want one log line, got %d", len(logs))
	}
}
