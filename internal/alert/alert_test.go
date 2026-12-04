package alert

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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

func TestPushSendsTheTitleAsAHeaderAndTheMessageAsTheBody(t *testing.T) {
	var title, priority, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		title, priority = r.Header.Get("Title"), r.Header.Get("Priority")
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
	}))
	defer srv.Close()
	if err := NewPush(srv.URL).Notify("Login needed", "log in again"); err != nil {
		t.Fatal(err)
	}
	if title != "Login needed" || priority != "high" || body != "log in again" {
		t.Fatalf("title %q priority %q body %q", title, priority, body)
	}
}

type stub struct {
	err   error
	calls int
}

func (s *stub) Notify(string, string) error { s.calls++; return s.err }

func TestMultiSucceedsWhenAnyChannelDelivers(t *testing.T) {
	down, up := &stub{err: errors.New("down")}, &stub{}
	if err := (Multi{down, up}).Notify("t", "m"); err != nil || down.calls != 1 || up.calls != 1 {
		t.Fatalf("err %v, calls %d %d", err, down.calls, up.calls)
	}
	if err := (Multi{down, down}).Notify("t", "m"); err == nil {
		t.Fatal("every channel failed: want an error")
	}
}

func TestFromEnvIsOffWithoutAnyURLAndSaysSoOnce(t *testing.T) {
	var logs []string
	n := FromEnv(func(string) string { return "" }, func(level, msg string) { logs = append(logs, level+" "+msg) })
	if n != nil {
		t.Fatalf("want no notifier, got %T", n)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], DiscordEnv) {
		t.Fatalf("logs: %v", logs)
	}
}

func TestFromEnvBuildsTheChannelsThatAreSet(t *testing.T) {
	env := map[string]string{DiscordEnv: "https://discord.example/hook", PushEnv: "https://push.example/topic"}
	n := FromEnv(func(k string) string { return env[k] }, func(string, string) {})
	if m, ok := n.(Multi); !ok || len(m) != 2 {
		t.Fatalf("got %#v", n)
	}
	delete(env, PushEnv)
	if _, ok := FromEnv(func(k string) string { return env[k] }, func(string, string) {}).(*Discord); !ok {
		t.Fatal("want the Discord channel alone")
	}
}

func TestFromEnvIgnoresAnUnusableURLWithoutLoggingIt(t *testing.T) {
	var logs []string
	env := map[string]string{DiscordEnv: "not a url with a-secret"}
	n := FromEnv(func(k string) string { return env[k] }, func(level, msg string) { logs = append(logs, msg) })
	if n != nil {
		t.Fatalf("want no notifier, got %T", n)
	}
	for _, l := range logs {
		if strings.Contains(l, "a-secret") {
			t.Fatalf("the URL leaked into the log: %q", l)
		}
	}
	if len(logs) == 0 {
		t.Fatal("an unusable URL must be logged by variable name")
	}
}
