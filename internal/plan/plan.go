// Package plan decides which account each project works on, so that every account's week is spent
// before it is lost. Pure: it takes readings and paces, and answers a place per project.
//
// The room that is lost first is spent first. An account with a 5-hour limit can only be spent
// slowly, so when its time gets short it runs beside the others, with as much work as its limit
// lets through. A fresh week is started only when nothing that is lost sooner can take the work.
package plan

import (
	"slices"
	"sort"
	"time"
)

const (
	// Early is the spare time an account keeps: one that needs all but Early of the time it has
	// left is started now, and running sessions move to it at once.
	Early = 24 * time.Hour
	// Leave is the spare time from which a 5-hour account that was started is left again. Work goes
	// faster than the limit's average until the limit is reached, so the spare time grows for a
	// while, by less than one window (5 hours); without this margin the projects would go back and
	// forth. A larger one would keep work from an account that is now lost first.
	Leave = 30 * time.Hour
	// Active is the pace, in Pro points an hour, from which a project counts as load. A project
	// under it has no prompt cache worth keeping an account for.
	Active = 0.5
	// SameDue is how close two accounts are lost to count as one.
	SameDue = time.Minute

	// A 5-hour account keeps its projects while their pace is between these parts of what it needs
	// and what it lets through, so that a small change of pace moves nothing.
	enough  = 0.7
	tooMuch = 1.1
	// One project alone may be faster than the limit: at the limit it works elsewhere for the rest
	// of the window, which costs less than losing the account's week. It is taken up to the first of
	// these many times the limit and kept up to the second, so that its pace may vary.
	aloneTake = 1.6
	aloneKeep = 2.0
)

// Account is what the plan knows of an account.
type Account struct {
	Key  string
	Due  time.Time // when its unused room is lost: its weekly reset, or sooner the end of a reset right
	Room float64   // the room under its cap, in percent of its week
	Size float64   // its weekly limit in Pro plans
	// PerHour is the most of its week, in percent, that its 5-hour limit lets through in an hour;
	// 0 for a plan without that limit.
	PerHour float64
	Open    bool // it can take a request now; one that cannot keeps its projects and takes none
}

// Project is a project with work.
type Project struct {
	Key    string
	Home   string  // the account it is on; "" for none
	Pace   float64 // Pro points an hour
	Pinned bool    // the owner placed it: it stays, and counts as load

	shed bool // taken off an account it overloaded
}

// Place is where a project goes. Now: its running sessions move at once, at the cost of their
// prompt cache; else each moves when it is idle.
type Place struct {
	Account string
	Now     bool
}

type planner struct {
	now     time.Time
	minRoom float64
	load    map[string]float64 // Pro points an hour of the projects placed so far
	out     map[string]Place
}

// spare is the time an account has left over when it is spent at pace Pro points an hour.
func (p *planner) spare(a Account, pace float64) time.Duration {
	left := a.Due.Sub(p.now)
	if pace <= 0 {
		return left
	}
	return left - time.Duration(a.Room*a.Size/pace*float64(time.Hour))
}

func (p *planner) put(x Project, a Account, now bool) {
	p.out[x.Key] = Place{Account: a.Key, Now: now}
	p.load[a.Key] += x.Pace
}

// Assign places every project that is not pinned. An account takes new projects while it has at least
// minRoom percent of its week. A project no account can take keeps its home.
func Assign(accounts []Account, projects []Project, minRoom float64, now time.Time) map[string]Place {
	p := &planner{now: now, minRoom: minRoom, load: map[string]float64{}, out: map[string]Place{}}
	accounts = slices.Clone(accounts)
	sort.SliceStable(accounts, func(i, j int) bool { return accounts[i].Due.Before(accounts[j].Due) })

	var active, idle []Project
	for _, x := range projects {
		switch {
		case x.Pinned:
			p.load[x.Home] += x.Pace
		case x.Pace >= Active:
			active = append(active, x)
		default:
			idle = append(idle, x)
		}
	}
	sort.SliceStable(active, func(i, j int) bool { return active[i].Pace > active[j].Pace })

	steadyFirst := time.Time{} // when the first account without a 5-hour limit is lost
	for _, a := range accounts {
		if a.PerHour == 0 && a.Room >= minRoom { // a cooldown passes: it does not change the order
			steadyFirst = a.Due
			break
		}
	}
	for _, a := range accounts {
		if a.PerHour == 0 || a.Room <= 0 {
			continue
		}
		started := slices.ContainsFunc(active, func(x Project) bool { return x.Home == a.Key })
		spare := p.spare(a, a.PerHour*a.Size)
		if spare < Early || (started && spare < Leave) || (!steadyFirst.IsZero() && a.Due.Before(steadyFirst)) {
			active = p.fill(a, accounts, active)
		}
	}
	p.rest(accounts, active, idle)
	return p.out
}

// takes reports whether an account can be given a new project.
func (p *planner) takes(a Account) bool { return a.Open && a.Room >= p.minRoom }

// fill gives an account with a 5-hour limit the work it needs, its own projects first, and returns
// the projects left.
func (p *planner) fill(a Account, accounts []Account, active []Project) (left []Project) {
	most := a.PerHour * a.Size
	need := most
	if h := a.Due.Sub(p.now).Hours(); h > 0 {
		need = min(most, a.Room*a.Size/h)
	}
	var own, others []Project
	total := p.load[a.Key]
	for _, x := range active {
		if x.Home == a.Key {
			own = append(own, x)
			total += x.Pace
		} else {
			others = append(others, x)
		}
	}
	// more than the limit lets through: the smallest go, until the rest fits or one is left
	if total > most*tooMuch {
		for len(own) > 0 && total > most && !(len(own) == 1 && total <= most*aloneKeep) {
			last := own[len(own)-1]
			total -= last.Pace
			last.shed = true
			own, others = own[:len(own)-1], append(others, last)
		}
	}
	for _, x := range own {
		p.put(x, a, true)
	}
	if !p.takes(a) || p.load[a.Key] >= need*enough {
		return byPace(others)
	}
	for _, x := range byPace(others) {
		if p.load[a.Key] < need && p.load[a.Key]+x.Pace <= most && p.canSpare(x, a, accounts, active) {
			p.put(x, a, true)
		} else {
			left = append(left, x)
		}
	}
	// nothing fits: the slowest project that is too fast, rather than nothing
	if p.load[a.Key] == 0 {
		for i := len(left) - 1; i >= 0; i-- {
			if x := left[i]; x.Pace > most && x.Pace <= most*aloneTake && p.canSpare(x, a, accounts, active) {
				p.put(x, a, true)
				return append(left[:i:i], left[i+1:]...)
			}
		}
	}
	return left
}

// canSpare reports whether the account a project is on can do without it for account to: it is lost
// no sooner, or the other projects on it are fast enough for the time it has left.
func (p *planner) canSpare(x Project, to Account, accounts []Account, active []Project) bool {
	for _, h := range accounts {
		if h.Key != x.Home || h.PerHour > 0 || h.Room <= 0 || h.Due.After(to.Due) {
			continue
		}
		others := 0.0
		for _, y := range active {
			if y.Home == h.Key && y.Key != x.Key && p.out[y.Key].Account == "" {
				others += y.Pace
			}
		}
		return p.spare(h, x.Pace+others) < 0 || (others > 0 && p.spare(h, others) >= 0)
	}
	return true
}

func byPace(xs []Project) []Project {
	sort.SliceStable(xs, func(i, j int) bool { return xs[i].Pace > xs[j].Pace })
	return xs
}

// rest places the projects no 5-hour account took: on the account lost first among those without a
// 5-hour limit, or, with none of those, on the first one lost whose limit has room for their pace.
func (p *planner) rest(accounts []Account, active, idle []Project) {
	at := map[string]Account{}
	for _, a := range accounts {
		at[a.Key] = a
	}
	pace := 0.0
	for _, x := range active {
		pace += x.Pace
	}
	first, steady := Account{}, false
	for _, a := range accounts {
		if a.PerHour == 0 && p.takes(a) {
			first, steady = a, true
			break
		}
	}
	now := steady && p.spare(first, pace) < Early
	for i, x := range append(slices.Clone(active), idle...) {
		home, homed := at[x.Home]
		// A home lost no later keeps the project, with little room left too. One that cannot take a
		// request for a moment keeps it as well: the request takes a detour.
		if homed && home.Room > 0 && home.PerHour == 0 && (!steady || home.Due.Sub(first.Due) < SameDue) {
			p.put(x, home, false)
			continue
		}
		if !steady {
			if a, ok := p.fits(accounts, x); ok {
				p.put(x, a, x.shed)
			} else if homed {
				p.put(x, home, false)
			}
			continue
		}
		p.put(x, first, (now || x.shed) && i < len(active))
	}
}

// fits is the first account lost whose 5-hour limit has room for the project's pace, its home with
// some slack, else the least loaded one for its limit.
func (p *planner) fits(accounts []Account, x Project) (best Account, ok bool) {
	full := func(a Account) float64 { return (p.load[a.Key] + x.Pace) / (a.PerHour * a.Size) }
	home := slices.IndexFunc(accounts, func(a Account) bool { return a.Key == x.Home && a.PerHour > 0 && a.Open && a.Room > 0 })
	for _, a := range accounts {
		if a.PerHour == 0 {
			continue // without room, or it would have been first
		}
		if home >= 0 && accounts[home].Due.Sub(a.Due) < SameDue && full(accounts[home]) <= tooMuch {
			return accounts[home], true // lost at the same time: the project stays
		}
		if p.takes(a) && full(a) <= 1 || a.Key == x.Home && a.Open && a.Room > 0 && full(a) <= tooMuch {
			return a, true
		}
		if p.takes(a) && (!ok || full(a) < full(best)) {
			best, ok = a, true
		}
	}
	return best, ok
}
