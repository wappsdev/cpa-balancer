package engine

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/wappsdev/cpa-balancer/internal/alert"
	"github.com/wappsdev/cpa-balancer/internal/plan"
	"github.com/wappsdev/cpa-balancer/internal/policy"
	"github.com/wappsdev/cpa-balancer/internal/probe"
	"github.com/wappsdev/cpa-balancer/internal/quota"
	"github.com/wappsdev/cpa-balancer/internal/state"
)

// The plan: under fill, every few minutes, each project without a folder pin is placed again for the
// work as it goes now (see package plan). Between two plans, fill places a session that starts.

const (
	// assignEvery is how often the projects are planned.
	assignEvery = 5 * time.Minute
	// shareEvery is how often the 5-hour windows are measured again: it reads 14 days of history.
	shareEvery = time.Hour
	// defaultShare is what one full 5-hour window holds of the week, in percent, until the history
	// has measured it (28 on an Ultra account in December 2026): low, so that an account starts early.
	defaultShare = 20.0
	// defaultPrice is the Pro points a million units of use cost while no account's meter is known.
	defaultPrice = 1.4

	// An unused reset right is worth using when the account is nearly full, or before the right ends.
	rightNearFull = 3.0 // points under the cap
	rightSoon     = 2 * time.Hour
	rightLast     = 30 * time.Minute
	rightWorth    = 10.0 // under this much use a reset gives back too little to tell the owner
	// usedRight is the fall of the week's use, with no reset due, that shows the right was used. A
	// reading corrects itself by a point at most.
	usedRight = rightWorth
	// typicalPace is what a project that starts work is taken for, in Pro points an hour: its pace
	// of the last 5 hours says little about what comes.
	typicalPace = 10.0
	// maxRight is the furthest end of a right the page can set.
	maxRight = 60 * 24 * time.Hour
)

// due is when an account's unused room is lost: its weekly reset, or the end of its reset right when
// that comes first (right). Callers hold e.mu.
func (e *Engine) due(account string, weekly, now time.Time) (at time.Time, right bool) {
	if acc := e.st.Accounts[account]; acc != nil && acc.ResetRight != nil && acc.ResetRight.After(now) && acc.ResetRight.Before(weekly) {
		return *acc.ResetRight, true
	}
	return weekly, false
}

// readPaces is each project's pace over the last 5 hours, in Pro points an hour. It reads the disk,
// so callers hold no lock.
func (e *Engine) readPaces(now time.Time) map[string]float64 {
	size := map[string]float64{}
	e.rlocked(func() {
		for _, a := range e.cfg.Accounts {
			size[a.AuthFile] = e.size(a.AuthFile)
		}
	})
	points, unpriced := map[string]float64{}, map[string]float64{}
	var known, units float64
	for _, root := range e.ReadSessions(now).FiveHour.AllRoots {
		folder, _ := e.projects.Folder(root.ID)
		project := e.repos.Of(folder).Project
		for account, part := range root.Share.ByAccount {
			priced := part.Priced && !part.Unknown
			if priced {
				known += part.Points * size[account]
				units += part.Units
			}
			switch {
			case project == "":
			case priced:
				points[project] += part.Points * size[account]
			default:
				unpriced[project] += part.Units
			}
		}
	}
	price := defaultPrice / 1e6
	if units > 0 && known > 0 {
		price = known / units
	}
	for project, n := range unpriced {
		points[project] += n * price
	}
	for project := range points {
		points[project] /= 5
	}
	return points
}

// size is an account's weekly limit in Pro plans; a plan not read yet counts as one. Callers hold e.mu.
func (e *Engine) size(account string) float64 {
	return max(1, probe.WeightOf(e.st.Account(account).Plan.Name))
}

// refreshHomes plans the projects when it is time to. It reads the disk before it takes the lock.
func (e *Engine) refreshHomes(now time.Time) {
	var wait bool
	e.rlocked(func() {
		wait = !e.cfg.Fill.Enabled || e.cfg.Mode != "apply" || e.rec == nil || now.Sub(e.plannedAt) < assignEvery
	})
	if wait {
		return
	}
	paces := e.readPaces(now)
	e.measureShares(now)
	e.knowHomes()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.plannedAt, e.paces = now, paces
	e.carryOut(e.assign(paces, now), now)
}

func (e *Engine) measureShares(now time.Time) {
	var fresh bool
	e.rlocked(func() { fresh = e.rec == nil || now.Sub(e.sharesAt) < shareEvery })
	if fresh {
		return
	}
	shares := e.rec.WindowShare(now)
	e.locked(func() { e.shares, e.sharesAt = shares, now })
}

// perHour is the most of an account's week, in percent, that its 5-hour limit lets through in an
// hour; 0 without that limit. Callers hold e.mu.
func (e *Engine) perHour(account string) float64 {
	if e.st.Account(account).NoFiveHour {
		return 0
	}
	share := e.shares[account]
	if share <= 0 {
		share = defaultShare
	}
	return share / 5
}

// carries reports whether an account's 5-hour limit lets the work of a project that starts through.
// Callers hold e.mu.
func (e *Engine) carries(account, project string) bool {
	most := e.perHour(account) * e.size(account)
	return most == 0 || max(e.paces[project], typicalPace) <= most
}

// assign is the plan at these paces. Callers hold e.mu.
func (e *Engine) assign(paces map[string]float64, now time.Time) map[string]plan.Place {
	var accounts []plan.Account
	for _, a := range e.cfg.Accounts {
		r, why := e.snaps[a.AuthFile].Readings[quota.Main], e.fillWhy(a.AuthFile, now)
		if why == nil {
			continue // no weekly reading
		}
		standing := e.standing(a.AuthFile, quota.Main, now)
		x := plan.Account{Key: a.AuthFile, Due: why.ResetsAt, Room: why.Room, Size: e.size(a.AuthFile),
			// an estimate made after a reset is not a reading: the account waits for a real one
			Open: standing == policy.Usable && r.Source != "estimate"}
		if standing == policy.Full {
			x.Room = 0
		}
		x.PerHour = e.perHour(a.AuthFile)
		accounts = append(accounts, x)
	}
	var projects []plan.Project
	add := func(project, home string) {
		x := plan.Project{Key: project, Home: home, Pace: paces[project]}
		if pin := pinned(e.cfg.Affinity.FolderPins, e.st.Affinity.FolderPins, project); pin != "" {
			x.Home, x.Pinned = pin, true
		}
		if x.Home != "" { // a project with no home is placed when a session of it starts
			projects = append(projects, x)
		}
	}
	for project, h := range e.st.Affinity.Homes {
		if !e.isWorktree(project) {
			add(project, h.Account)
		}
	}
	for project := range paces {
		if _, homed := e.st.Affinity.Homes[project]; !homed {
			add(project, "")
		}
	}
	return plan.Assign(accounts, projects, e.cfg.Fill.MinRoom, now)
}

// carryOut puts the homes where the plan says, and reports how many moved. A home that stays on an
// account whose week has reset is placed on it anew, else the next session would place it again.
// Callers hold e.mu.
func (e *Engine) carryOut(places map[string]plan.Place, now time.Time) (moved int) {
	for project, at := range places {
		h := e.st.Affinity.Homes[project]
		if h == nil {
			continue
		}
		if h.Account == at.Account && !e.pastReset(h) {
			if h.Now != at.Now {
				h.Now = at.Now
				e.dirty = true
			}
			continue
		}
		if h.Account != at.Account {
			moved++
		}
		last := h.Last
		e.st.PlaceHome(project, at.Account, e.fillWhy(at.Account, now), now)
		placed := e.st.Affinity.Homes[project]
		placed.Last, placed.Now = last, at.Now
		e.dirty = true
	}
	if moved > 0 {
		e.host.Log("info", fmt.Sprintf("cpa-balancer: the plan moved %d of %d projects", moved, len(places)))
	}
	return moved
}

// movesNow is the home a running session on account from has to move to at once, or "". Callers hold
// e.mu.
func (e *Engine) movesNow(project, from string, offered map[string]bool, now time.Time) string {
	h := e.st.Affinity.Homes[project]
	if h == nil || !h.Now || h.Account == from || !offered[h.Account] || e.pastReset(h) || e.standing(h.Account, quota.Main, now) != policy.Usable {
		return ""
	}
	return h.Account
}

// SetRight sets the end of an account's unused reset right from the page; nil removes it. It is
// saved at once.
func (e *Engine) SetRight(account string, until *time.Time) error {
	if !e.cfg.Managed(account) {
		return fmt.Errorf("the account is not one of the configured accounts")
	}
	now := e.now()
	if until != nil && (!until.After(now) || until.After(now.Add(maxRight))) {
		return fmt.Errorf("the end of a reset right has to be in the next %d days", int(maxRight.Hours()/24))
	}
	e.locked(func() {
		acc := e.st.Account(account)
		acc.ResetRight, acc.RightAlert = until, 0
		e.dirty = true
		e.plannedAt = time.Time{} // the order of the accounts changed: plan at the next tick
	})
	e.save()
	return nil
}

// noteRight drops an account's reset right once it has ended, or once it was used: the week's use
// fell with no reset due. Callers hold e.mu.
func (e *Engine) noteRight(name string, acc *state.Account, old, cur quota.Reading, now time.Time) {
	if acc.ResetRight == nil {
		return
	}
	if old.ResetsAt != nil && !old.ResetsAt.After(now) && acc.RightAlert != 0 {
		acc.RightAlert = 0 // a new week: the owner is told again when it fills up
		e.dirty = true
	}
	ended := !acc.ResetRight.After(now)
	used := old.ResetsAt != nil && old.ResetsAt.After(now) && cur.Source != "estimate" && old.Util-cur.Util >= usedRight
	if !ended && !used {
		return
	}
	acc.ResetRight, acc.RightAlert = nil, 0
	e.dirty = true
	what := "was used"
	if !used {
		what = "ended"
	}
	e.host.Log("info", fmt.Sprintf("cpa-balancer: the reset right of %q %s", name, what))
}

// alertRights tells the owner when it is time to use a reset right: when the account is nearly full
// or the right ends soon, and once more shortly before it ends. A notice that was not delivered is
// tried again at the next tick.
func (e *Engine) alertRights(now time.Time) {
	type pending struct {
		file, title, text string
		stage             int
		until             time.Time
	}
	var todo []pending
	var notifier alert.Notifier
	e.rlocked(func() {
		notifier = e.notifier
		for _, a := range e.cfg.Accounts {
			acc, r := e.st.Accounts[a.AuthFile], e.snaps[a.AuthFile].Readings[quota.Main]
			if notifier == nil || acc == nil || acc.ResetRight == nil || r.ResetsAt == nil || r.Util < rightWorth {
				continue
			}
			left, stage := acc.ResetRight.Sub(now), 0
			switch {
			case left <= 0:
			case left <= rightLast:
				stage = 2
			case left <= rightSoon || r.Util >= policy.Cap(a, *r.ResetsAt, now, e.cfg.Thresholds)-rightNearFull:
				stage = 1
			}
			if stage > acc.RightAlert {
				name := e.cfg.Names()[a.AuthFile]
				todo = append(todo, pending{a.AuthFile, "Use the reset right of " + name + " now", fmt.Sprintf("%s has used %.0f%% of its week. Its reset right ends %s (in %s); using it sets the use back to 0.",
					name, math.Floor(r.Util), acc.ResetRight.Local().Format("Mon 2 Jan 15:04"), leftText(left)), stage, *acc.ResetRight})
			}
		}
	})
	for _, p := range todo {
		if err := notifier.Notify(p.title, p.text); err != nil {
			e.host.Log("warn", "cpa-balancer: reset right alert not sent: "+err.Error())
			continue
		}
		e.locked(func() {
			if acc := e.st.Account(p.file); acc.ResetRight != nil && acc.ResetRight.Equal(p.until) { // not changed meanwhile
				acc.RightAlert = p.stage
				e.dirty = true
			}
		})
	}
}

// leftText is a time left in days, hours and minutes, such as "1d 3h" or "25m".
func leftText(d time.Duration) string {
	m := int(d.Round(time.Minute).Minutes())
	var out []string
	for _, u := range []struct {
		n    int
		name string
	}{{m / 1440, "d"}, {m / 60 % 24, "h"}, {m % 60, "m"}} {
		if u.n > 0 && len(out) < 2 {
			out = append(out, fmt.Sprintf("%d%s", u.n, u.name))
		}
	}
	if len(out) == 0 {
		return "under a minute"
	}
	return strings.Join(out, " ")
}
