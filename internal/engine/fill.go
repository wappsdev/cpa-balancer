package engine

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/wappsdev/cpa-balancer/internal/policy"
	"github.com/wappsdev/cpa-balancer/internal/quota"
	"github.com/wappsdev/cpa-balancer/internal/state"
)

// Fill spends each account's week before it is lost: a session that starts without a pin goes to the
// usable account whose week is lost first (see due). Every few minutes the plan places all projects
// again for the work as it goes (see assign.go). A running session is not moved by it (that would
// cost its prompt cache); it keeps the account it started on until that account is full, or until
// it has been idle for affinity.move_idle_after: its cache has expired by then, so it is placed
// again at its next request, as a session that starts. Only a home the plan marked Now moves it at once.

// week is the length of a weekly window.
const week = 7 * 24 * time.Hour

// sameReset is how close two weekly resets are to count as one: a tie goes to the balancing rule.
const sameReset = time.Minute

// started is the account a main session started on, kept in memory with the picks.
type started struct {
	account string
	at      time.Time // the session's last request
}

// fillFirst is the part of usable that fill prefers: the accounts whose week is lost first (see due),
// among those with a real reading (an estimate made after a reset is not one) and at least
// fill.min_room of room under their cap. Only a usable account has a fresh reading, so an account
// with an unknown one is never in it. An account whose 5-hour limit is too small for the project's
// work is left out while another can take it. Empty when none qualifies: then the balancing rule decides.
// Callers hold e.mu.
func (e *Engine) fillFirst(usable []string, project string, now time.Time) []string {
	var first time.Time
	if fits := slices.DeleteFunc(slices.Clone(usable), func(a string) bool { return !e.carries(a, project) }); len(fits) > 0 {
		usable = fits
	}
	dues := map[string]time.Time{}
	for _, a := range usable {
		r, ok := e.snaps[a].Readings[quota.Main]
		if !ok || r.ResetsAt == nil || r.Source == "estimate" || e.standing(a, quota.Main, now) != policy.Usable {
			continue
		}
		why := e.fillWhy(a, now)
		if why == nil || why.Room < e.cfg.Fill.MinRoom {
			continue
		}
		dues[a] = why.ResetsAt
		if first.IsZero() || why.ResetsAt.Before(first) {
			first = why.ResetsAt
		}
	}
	var out []string
	for _, a := range usable {
		if at, ok := dues[a]; ok && at.Sub(first) < sameReset {
			out = append(out, a)
		}
	}
	return out
}

// fillWhy is what fill saw of an account: when its unused room is lost and that room, in percent
// under its cap; nil without a weekly reading.
func (e *Engine) fillWhy(account string, now time.Time) *state.Fill {
	r := e.snaps[account].Readings[quota.Main]
	for _, a := range e.cfg.Accounts {
		if a.AuthFile == account && r.ResetsAt != nil {
			at, right := e.due(account, *r.ResetsAt, now)
			return &state.Fill{ResetsAt: at, Right: right, Room: max(0, policy.Cap(a, *r.ResetsAt, now, e.cfg.Thresholds)-r.Util)}
		}
	}
	return nil
}

// pastReset reports whether the account's week has reset since the project was placed on it.
func (e *Engine) pastReset(h *state.Home) bool {
	r, ok := e.snaps[h.Account].Readings[quota.Main]
	return ok && r.ResetsAt != nil && r.ResetsAt.Add(-week).After(h.Since)
}

// usableAccounts are the accounts CPA offers (all of them for a nil offer) that can take a
// request of the main bucket now. Callers hold e.mu.
func (e *Engine) usableAccounts(offered map[string]bool, now time.Time) []string {
	var out []string
	for _, a := range e.cfg.Accounts {
		if (offered == nil || offered[a.AuthFile]) && e.standing(a.AuthFile, quota.Main, now) == policy.Usable {
			out = append(out, a.AuthFile)
		}
	}
	return out
}

// sessionHome is the account of a session of a project without a pin, under fill. A running session
// keeps the account it started on until that account is full, until the plan needs its project's home
// used now, or until its main session has sent no request for affinity.move_idle_after: then it is placed as a session that starts (see newSession).
// A subagent only follows its main session, and its request counts as the session's activity. idle
// is how long the session was idle when that placed it on another account, else 0. "" when there is
// no account. Callers hold e.mu.
func (e *Engine) sessionHome(root, project string, main bool, offered map[string]bool, now time.Time) (account string, why *state.Fill, idle time.Duration) {
	var from string
	if s, ok := e.starts[root]; ok && e.standing(s.account, quota.Main, now) != policy.Full {
		if to := e.movesNow(project, s.account, offered, now); to != "" {
			e.startOn(root, to, now)
			e.st.TouchHome(project, now)
			return to, nil, 0
		}
		since := now.Sub(s.at)
		if limit := e.cfg.Affinity.MoveIdle(); !main || limit <= 0 || since <= limit {
			e.startOn(root, s.account, now)
			e.st.TouchHome(project, now)
			return s.account, nil, 0
		}
		from, idle = s.account, since
	}
	account, why = e.newSession(root, project, offered, now)
	if account == from {
		idle = 0 // it was placed where it was: nothing moved
	}
	return account, why, idle
}

// newSession is the account of a session that starts, or is placed again. A session that starts uses
// the project's home while that account is usable and has not reset since the project was placed;
// otherwise fill places the project again, and why says what it saw. "" when there is no account.
// Callers hold e.mu.
func (e *Engine) newSession(root, project string, offered map[string]bool, now time.Time) (account string, why *state.Fill) {
	h := e.st.Affinity.Homes[project]
	if h != nil && e.standing(h.Account, quota.Main, now) == policy.Usable && !e.pastReset(h) {
		e.st.TouchHome(project, now)
		e.startOn(root, h.Account, now)
		return h.Account, nil
	}
	usable := e.usableAccounts(offered, now)
	first := e.fillFirst(usable, project, now)
	byFill := len(first) > 0
	if !byFill {
		first = usable // no account has fill's room: the balancing rule places the project
	}
	best := e.balanced(project, first, now)
	if best == "" {
		if h != nil {
			return h.Account, nil // nothing can take it: the request takes a detour, the home stays
		}
		return "", nil
	}
	if byFill {
		why = e.fillWhy(best, now)
	}
	e.st.PlaceHome(project, best, why, now)
	e.dirty = true
	if h != nil && h.Account != best {
		e.log("info", fmt.Sprintf("cpa-balancer: fill moved a project from %q to %q", h.Account, best))
	}
	e.startOn(root, best, now)
	return best, why
}

// Inherit takes over from the engine it replaces. From memory: where each recent session went and
// started and which pinned account is held since when, so a config change does not move a running
// session. From its state: the accounts, the homes and the worktree links as they are now, since
// this engine read the file while the other one still answered, and that one may have placed a
// project, read a quota or sent an alert since. The replaced engine writes nothing from then on. An
// engine of another state file is another set of homes, so nothing is taken from it.
func (e *Engine) Inherit(prev *Engine) {
	if prev.cfg.StatePath != e.cfg.StatePath {
		return
	}
	prev.locked(func() { // until the handover is done, so nothing changes behind the copy
		st, err := prev.st.Clone()
		links, _ := prev.repos.Take()
		picks, starts, pinStarts, held := maps.Clone(prev.picks), maps.Clone(prev.starts), maps.Clone(prev.pinStarts), maps.Clone(prev.held)
		e.locked(func() {
			e.picks, e.starts, e.pinStarts, e.held = picks, starts, pinStarts, held
			if err != nil {
				e.log("warn", "cpa-balancer: the running state was not taken over: "+err.Error())
				return
			}
			// the decision stays the one made under this configuration; recompute brings it up to date
			st.Active, st.Changes, st.Affinity.Links = e.st.Active, e.st.Changes, links
			e.repos.Restore(links)
			e.st, e.dirty = st, true
			e.recompute(e.now())
		})
		prev.retired = err == nil
	})
}

// startOn notes the account a main session runs on under fill.
func (e *Engine) startOn(root, account string, now time.Time) {
	e.startIn(&e.starts, root, account, now)
}

// startIn notes the account a session runs on in one of the session maps; at the limit the session
// idle longest goes.
func (e *Engine) startIn(m *map[string]started, key, account string, now time.Time) {
	if *m == nil {
		*m = map[string]started{}
	}
	if _, ok := (*m)[key]; !ok && len(*m) >= MaxRememberedSessions {
		oldest, first := "", true
		for k, s := range *m {
			if first || s.at.Before((*m)[oldest].at) {
				oldest, first = k, false
			}
		}
		delete(*m, oldest)
	}
	(*m)[key] = started{account: account, at: now}
}
