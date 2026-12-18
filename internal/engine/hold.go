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

// heldSpell is one stretch of a pinned account at a limit: when the balancer first refused work for
// it, and when the account was due to reopen then. A refusal after that reopen time starts a new spell.
type heldSpell struct {
	since, reopens time.Time
}

// holdPinned is the refusal for a request whose pinned account cannot take it, when the reason is a
// limit (a weekly or 5-hour cap, a CPA cooldown): the work waits for that account instead of using
// another one, for up to affinity.hold_pins after the limit was first seen; after that the request
// falls back as before, so work in flight is not stuck until a distant reset. Missing or stale quota
// data, or an account CPA does not list, never holds, so a failing usage probe cannot stop the work.
// held is false when the request should fall back. Callers hold e.mu for writing.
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
		reopens, known := policy.Reopens(a, s, listed, b, now, e.cfg.Thresholds)
		if !known || !reopens.After(now) {
			reopens = time.Time{}
		}
		spell, seen := e.held[account]
		if !seen || (!spell.reopens.IsZero() && !now.Before(spell.reopens)) {
			spell = heldSpell{since: now}
		}
		spell.reopens = reopens
		if e.held == nil {
			e.held = map[string]heldSpell{}
		}
		e.held[account] = spell
		end := spell.since.Add(e.cfg.Affinity.HoldFor())
		if !now.Before(end) {
			return pluginapi.SchedulerPickResponse{}, false
		}
		until := end
		if !reopens.IsZero() && reopens.Before(end) {
			until = reopens
		}
		return pluginapi.SchedulerPickResponse{Handled: true, Reject: true, RejectCode: PinHeld,
			RejectReason: fmt.Sprintf("This project is pinned to %s, which is at a limit (%s); the balancer holds its work until %s instead of using another account (affinity.hold_pins)",
				label(a), why, until.Local().Format("Mon 2 Jan 15:04 MST"))}, true
	}
	return pluginapi.SchedulerPickResponse{}, false
}
