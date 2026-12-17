package engine

import (
	"fmt"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/wappsdev/cpa-balancer/internal/config"
	"github.com/wappsdev/cpa-balancer/internal/policy"
	"github.com/wappsdev/cpa-balancer/internal/quota"
)

// label is the account's configured label, else its auth file.
func label(a config.Account) string {
	if a.Label != "" {
		return a.Label
	}
	return a.AuthFile
}

// PinHeld is the refusal code of a request whose pinned account is at a limit while
// affinity.hold_pins is on.
const PinHeld = "pinned_account_held"

// holdPinned is the refusal for a request whose pinned account cannot take it, when the reason is a
// limit (a weekly or 5-hour cap, a CPA cooldown): the work waits for that account instead of using
// another one. Missing or stale quota data, or an account CPA does not list, never holds, so a
// failing usage probe cannot stop the work. held is false when the request should fall back as
// before. Callers hold e.mu.
func (e *Engine) holdPinned(account string, b quota.Bucket, now time.Time) (pluginapi.SchedulerPickResponse, bool) {
	for _, a := range e.cfg.Accounts {
		if a.AuthFile != account {
			continue
		}
		s, listed := e.snaps[account]
		ok, why := policy.Eligibility(a, s, listed, b, now, e.cfg.Thresholds, false)
		if ok || why == policy.NoData || why == policy.NotListed {
			return pluginapi.SchedulerPickResponse{}, false
		}
		until := ""
		if at, known := policy.Reopens(a, s, listed, b, now, e.cfg.Thresholds); known && at.After(now) {
			until = " until " + at.Local().Format("Mon 2 Jan 15:04 MST")
		}
		return pluginapi.SchedulerPickResponse{Handled: true, Reject: true, RejectCode: PinHeld,
			RejectReason: fmt.Sprintf("This project is pinned to %s, which is at a limit (%s); the balancer holds its work%s instead of using another account (affinity.hold_pins)",
				label(a), why, until)}, true
	}
	return pluginapi.SchedulerPickResponse{}, false
}
