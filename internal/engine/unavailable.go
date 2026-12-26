package engine

import (
	"fmt"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/wappsdev/cpa-balancer/internal/alert"
)

// maxDetail cuts CPA's own words in the reason: an upstream error message can be long.
const maxDetail = 80

// describeUnavailable says in words why CPA holds a credential back, from CPA's own auth-file
// fields: disabled, status_message and next_retry_after. loginFailed is true when the reason is a
// refused login, which only the owner can fix. An available credential has no reason.
func describeUnavailable(f pluginapi.HostAuthFileEntry, now time.Time) (why string, loginFailed bool) {
	if f.Disabled {
		return "disabled in CPA", false
	}
	if !f.Unavailable {
		return "", false
	}
	msg := strings.TrimSpace(f.StatusMessage)
	low := strings.ToLower(msg)
	switch {
	case strings.Contains(low, "invalid grant") || strings.Contains(low, "invalid_grant") ||
		strings.Contains(low, "refresh token invalid") || strings.Contains(low, "refresh token expired"):
		return "needs a new login (refresh token refused)", true
	case low == "unauthorized" || strings.HasPrefix(low, "unauthorized ("):
		return "needs a new login (rejected as unauthorized)", true
	case low == "token expired":
		return "token expired and CPA could not refresh it", false
	}
	detail := ""
	if msg != "" {
		if r := []rune(msg); len(r) > maxDetail {
			msg = string(r[:maxDetail]) + "…"
		}
		detail = " (" + msg + ")"
	}
	if f.NextRetryAfter.After(now) {
		return "cooldown until " + clockText(f.NextRetryAfter, now) + detail, false
	}
	return "unavailable in CPA" + detail, false
}

// clockText is the time of day, with the date when it is not today.
func clockText(at, now time.Time) string {
	at, now = at.Local(), now.Local()
	if at.YearDay() == now.YearDay() && at.Year() == now.Year() {
		return at.Format("15:04")
	}
	return at.Format("Jan 2 15:04")
}

// SetNotifier sets where alerts go; nil turns them off. Call it before the first Tick.
func (e *Engine) SetNotifier(n alert.Notifier) {
	e.locked(func() { e.notifier = n })
}

// alertLogins tells the owner once when an account's login fails, and forgets it when the login
// works again so a later failure alerts again. A send that fails is tried again at the next poll.
// The "told" mark is kept in the state file, so a restart does not repeat the alert.
func (e *Engine) alertLogins() {
	type pending struct{ file, text string }
	var todo []pending
	var notifier alert.Notifier
	e.locked(func() {
		notifier = e.notifier
		for _, a := range e.cfg.Accounts {
			cred, listed := e.credentials[a.AuthFile]
			if !listed {
				continue
			}
			acc := e.st.Account(a.AuthFile)
			switch {
			case !cred.loginFailed && acc.LoginAlerted:
				acc.LoginAlerted = false
				e.dirty = true
			case cred.loginFailed && !acc.LoginAlerted && notifier != nil:
				todo = append(todo, pending{a.AuthFile, fmt.Sprintf("%s: %s. CPA keeps it out of rotation until you log in again.", e.cfg.Names()[a.AuthFile], cred.why)})
			}
		}
	})
	for _, p := range todo {
		if err := notifier.Notify("An account needs a new login", p.text); err != nil {
			e.log("warn", "cpa-balancer: login alert not sent: "+err.Error())
			continue
		}
		e.locked(func() {
			e.st.Account(p.file).LoginAlerted = true
			e.dirty = true
		})
	}
}
