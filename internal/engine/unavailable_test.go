package engine

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/wappsdev/cpa-balancer/internal/quota"
)

const loginReason = "needs a new login (refresh token refused)"

// fakeNotifier records what the engine would send; fail makes the next sends return an error.
type fakeNotifier struct {
	sent []string
	fail int
}

func (n *fakeNotifier) Notify(title, message string) error {
	if n.fail > 0 {
		n.fail--
		return errors.New("channel down")
	}
	n.sent = append(n.sent, title+" | "+message)
	return nil
}

func TestDescribeUnavailable(t *testing.T) {
	now := time.Date(2026, 10, 3, 10, 0, 0, 0, time.Local)
	sameDay := time.Date(2026, 10, 3, 15, 30, 0, 0, time.Local)
	nextDay := time.Date(2026, 10, 5, 1, 5, 0, 0, time.Local)
	cases := []struct {
		name  string
		file  pluginapi.HostAuthFileEntry
		why   string
		login bool
	}{
		{"available", pluginapi.HostAuthFileEntry{}, "", false},
		{"disabled by hand", pluginapi.HostAuthFileEntry{Disabled: true, Unavailable: true, StatusMessage: "disabled (invalid grant)"}, "disabled in CPA", false},
		{"refresh token refused, retrying", pluginapi.HostAuthFileEntry{Unavailable: true, Status: "error", StatusMessage: "invalid grant (retrying)", NextRetryAfter: sameDay}, loginReason, true},
		{"refresh token refused on a request", pluginapi.HostAuthFileEntry{Unavailable: true, StatusMessage: "invalid_grant"}, loginReason, true},
		{"refresh token at the end of its life, CPA 8.x", pluginapi.HostAuthFileEntry{Unavailable: true, Status: "error", StatusMessage: "unauthorized (refresh token invalid)"}, loginReason, true},
		{"refresh token expired", pluginapi.HostAuthFileEntry{Unavailable: true, StatusMessage: "Refresh token expired"}, loginReason, true},
		{"unauthorized with a word on why", pluginapi.HostAuthFileEntry{Unavailable: true, StatusMessage: "unauthorized (session revoked)"}, "needs a new login (rejected as unauthorized)", true},
		{"unauthorized", pluginapi.HostAuthFileEntry{Unavailable: true, StatusMessage: "unauthorized"}, "needs a new login (rejected as unauthorized)", true},
		{"token expired", pluginapi.HostAuthFileEntry{Unavailable: true, StatusMessage: "token expired"}, "token expired and CPA could not refresh it", false},
		{"quota cooldown same day", pluginapi.HostAuthFileEntry{Unavailable: true, StatusMessage: "quota exhausted", NextRetryAfter: sameDay}, "cooldown until 15:30 (quota exhausted)", false},
		{"quota cooldown another day", pluginapi.HostAuthFileEntry{Unavailable: true, StatusMessage: "quota exhausted", NextRetryAfter: nextDay}, "cooldown until Oct 5 01:05 (quota exhausted)", false},
		{"cooldown without a message", pluginapi.HostAuthFileEntry{Unavailable: true, NextRetryAfter: sameDay}, "cooldown until 15:30", false},
		{"message without a cooldown", pluginapi.HostAuthFileEntry{Unavailable: true, StatusMessage: "payment_required"}, "unavailable in CPA (payment_required)", false},
		{"cooldown already over", pluginapi.HostAuthFileEntry{Unavailable: true, NextRetryAfter: now.Add(-time.Minute)}, "unavailable in CPA", false},
		{"long message is cut", pluginapi.HostAuthFileEntry{Unavailable: true, StatusMessage: strings.Repeat("x", 300)}, "unavailable in CPA (" + strings.Repeat("x", 80) + "…)", false},
	}
	for _, c := range cases {
		why, login := describeUnavailable(c.file, now)
		if why != c.why || login != c.login {
			t.Errorf("%s: got %q login=%v, want %q login=%v", c.name, why, login, c.why, c.login)
		}
	}
}

// refreshRefused makes a credential look as CPA reports it after the refresh token was refused.
func refreshRefused(f *pluginapi.HostAuthFileEntry) {
	f.Unavailable, f.Status, f.StatusMessage = true, "error", "invalid grant (retrying)"
}

func loginRecovered(f *pluginapi.HostAuthFileEntry) {
	f.Unavailable, f.Status, f.StatusMessage = false, "active", ""
}

func loginEngine(t *testing.T) (*Engine, *fakeHost, *fakeNotifier, *clock) {
	t.Helper()
	c := &clock{t0}
	h := newHost()
	n := &fakeNotifier{}
	e := New(testConfig(t), h, c.now, nil)
	e.SetNotifier(n)
	e.OnUsage(usage(W, Opus, headers(40, 100, 10, 4, t0))) // data on both, so the reason is not "no recent quota data"
	e.OnUsage(usage(G, Opus, headers(40, 100, 10, 4, t0)))
	return e, h, n, c
}

func TestARefusedRefreshShowsTheLoginReasonAndAlertsOnce(t *testing.T) {
	e, h, n, _ := loginEngine(t)
	refreshRefused(&h.files[0])
	for range 3 {
		e.Tick()
	}
	v := e.Status().Accounts[0]
	if v.Eligibility[quota.Main] != loginReason || v.UnavailableReason != loginReason {
		t.Fatalf("reason: eligibility %q, unavailable_reason %q", v.Eligibility[quota.Main], v.UnavailableReason)
	}
	if len(n.sent) != 1 {
		t.Fatalf("want exactly one alert over three polls, got %d: %v", len(n.sent), n.sent)
	}
	name := e.cfg.Names()[W]
	if !strings.Contains(n.sent[0], name) || !strings.Contains(n.sent[0], "log in again") {
		t.Fatalf("the alert must name the account and the fix: %q (name %q)", n.sent[0], name)
	}
}

func TestACooldownShowsItsReasonAndSendsNoAlert(t *testing.T) {
	e, h, n, c := loginEngine(t)
	h.files[0].Unavailable, h.files[0].Status, h.files[0].StatusMessage = true, "error", "quota exhausted"
	h.files[0].NextRetryAfter = c.now().Add(90 * time.Minute)
	for range 3 {
		e.Tick()
	}
	why := e.Status().Accounts[0].Eligibility[quota.Main]
	if !strings.HasPrefix(why, "cooldown until ") || !strings.Contains(why, "quota exhausted") || strings.Contains(why, "disabled") {
		t.Fatalf("reason: %q", why)
	}
	if len(n.sent) != 0 {
		t.Fatalf("a cooldown must not alert: %v", n.sent)
	}
}

func TestOnlyADisabledFileIsCalledDisabled(t *testing.T) {
	e, h, _, _ := loginEngine(t)
	h.files[0].Disabled = true
	e.Tick()
	if why := e.Status().Accounts[0].Eligibility[quota.Main]; why != "disabled in CPA" {
		t.Fatalf("reason: %q", why)
	}
}

func TestRecoveryClearsTheAlertSoALaterFailureAlertsAgain(t *testing.T) {
	e, h, n, _ := loginEngine(t)
	refreshRefused(&h.files[0])
	e.Tick()
	e.Tick()
	loginRecovered(&h.files[0])
	e.Tick()
	e.Tick()
	if len(n.sent) != 1 || e.Status().Accounts[0].UnavailableReason != "" {
		t.Fatalf("after recovery: %d alerts, reason %q", len(n.sent), e.Status().Accounts[0].UnavailableReason)
	}
	refreshRefused(&h.files[0])
	e.Tick()
	e.Tick()
	if len(n.sent) != 2 {
		t.Fatalf("a new failure after recovery must alert again, got %d: %v", len(n.sent), n.sent)
	}
}

func TestAFailedSendIsRetriedAtTheNextPoll(t *testing.T) {
	e, h, n, _ := loginEngine(t)
	n.fail = 1
	refreshRefused(&h.files[0])
	e.Tick()
	if len(n.sent) != 0 {
		t.Fatalf("the send failed, nothing was delivered: %v", n.sent)
	}
	e.Tick()
	e.Tick()
	if len(n.sent) != 1 {
		t.Fatalf("want one delivered alert, got %d", len(n.sent))
	}
}

func TestARestartDoesNotRepeatTheAlert(t *testing.T) {
	e, h, n, c := loginEngine(t)
	refreshRefused(&h.files[0])
	e.Tick()
	e.Shutdown()
	again := &fakeNotifier{}
	e2 := New(e.cfg, h, c.now, nil)
	e2.SetNotifier(again)
	e2.Tick()
	if len(n.sent) != 1 || len(again.sent) != 0 {
		t.Fatalf("first engine %d alerts, restarted engine %d", len(n.sent), len(again.sent))
	}
}

func TestWithoutANotifierTheReasonStillShows(t *testing.T) {
	c := &clock{t0}
	h := newHost()
	e := New(testConfig(t), h, c.now, nil)
	e.OnUsage(usage(W, Opus, headers(40, 100, 10, 4, t0)))
	refreshRefused(&h.files[0])
	e.Tick()
	if why := e.Status().Accounts[0].Eligibility[quota.Main]; why != loginReason {
		t.Fatalf("reason: %q", why)
	}
}
