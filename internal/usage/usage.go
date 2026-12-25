// Package usage is the small view for other programs of the same machine: how full each account is,
// how fast it goes, which projects work on it, and whether all accounts together last. It names an
// account by its label (or the name made from its e-mail), never by its auth file, whose name holds
// an address, and says why an account is held back to nobody. Pure.
package usage

import (
	"cmp"
	"slices"
	"time"

	"github.com/wappsdev/cpa-balancer/internal/engine"
	"github.com/wappsdev/cpa-balancer/internal/history"
	"github.com/wappsdev/cpa-balancer/internal/outlook"
	"github.com/wappsdev/cpa-balancer/internal/quota"
)

const (
	weekMinutes = 7 * 24 * 60
	fiveMinutes = 5 * 60
	// a pace is told from at least this much of the day's history
	minHistory = 2 * time.Hour
	// a reading corrects itself by a point or two; a fall of this much is a reset
	resetFall = 3.0
	// a window in its first twentieth is too young to tell a pace
	tooYoung = 20
)

// View is what GET /usage answers.
type View struct {
	GeneratedAt time.Time `json:"generated_at"`
	Accounts    []Account `json:"accounts"`
	// Ahead looks at all accounts of a provider together, a window kind each; none with fewer than
	// two accounts, or without a pace.
	Ahead []Ahead `json:"ahead"`
}

type Account struct {
	Provider string `json:"provider"`
	Name     string `json:"name"`
	// Held: CPA gives it no work now (switched off, signed out or cooling down).
	Held bool `json:"held"`
	// Windows, the longest first. The plan's limits decide which there are.
	Windows []Window `json:"windows"`
	// ResetRight is the end of an unused right to reset the week by hand.
	ResetRight *time.Time `json:"reset_right,omitempty"`
	// Projects are those that work on it, the ones with use in the last 5 hours first.
	Projects []Project `json:"projects"`
}

// Window is one limit over a stretch of time, told by its length.
type Window struct {
	Minutes int `json:"minutes"`
	// Used and Cap are percent of the limit; work moves to another account at the cap.
	Used float64 `json:"used"`
	Cap  float64 `json:"cap"`
	// Ends is when it starts anew; absent while no window runs.
	Ends *time.Time `json:"ends,omitempty"`
	// PerHour is percent an hour, idle hours included: over the last 24 hours, else over the window
	// so far. Absent when neither can tell.
	PerHour *float64 `json:"per_hour,omitempty"`
}

type Project struct {
	Name string `json:"name"`
	// Active: it had use in the last 5 hours. Else the account is only its home.
	Active bool `json:"active"`
	// Folders are the project's and its worktrees', as Claude Code names a working directory.
	Folders []string `json:"folders"`
}

// Ahead says whether the accounts together last (see package outlook).
type Ahead struct {
	Provider string     `json:"provider"`
	Minutes  int        `json:"minutes"`
	Used     float64    `json:"used"`    // percent of all caps
	Verdict  string     `json:"verdict"` // lasts, tight, out or unknown
	RunsOut  *time.Time `json:"runs_out,omitempty"`
	// Refill is the account whose reset brings room back after RunsOut, and when.
	Refill   string     `json:"refill,omitempty"`
	RefillAt *time.Time `json:"refill_at,omitempty"`
}

// provider is whose accounts the balancer balances.
const provider = "claude"

// Build makes the view from the status, a day of history and the look-ahead (nil: none).
func Build(v engine.View, day history.Series, ahead *outlook.Both, now time.Time) View {
	out := View{GeneratedAt: v.GeneratedAt, Accounts: []Account{}, Ahead: []Ahead{}}
	projects := projectsOf(v)
	for _, a := range v.Accounts {
		account := Account{Provider: provider, Name: a.Name, Held: a.Unavailable || a.Disabled,
			Windows: windowsOf(a, v.FinalCap, day, now), Projects: projects[a.AuthFile]}
		if account.Projects == nil {
			account.Projects = []Project{}
		}
		if a.ResetRight != nil && a.ResetRight.After(now) {
			account.ResetRight = a.ResetRight
		}
		out.Accounts = append(out.Accounts, account)
	}
	if ahead != nil {
		for _, kind := range []struct {
			minutes int
			look    *outlook.Outlook
		}{{weekMinutes, ahead.Week}, {fiveMinutes, ahead.FiveHour}} {
			if kind.look != nil {
				out.Ahead = append(out.Ahead, aheadOf(kind.minutes, *kind.look))
			}
		}
	}
	return out
}

func aheadOf(minutes int, o outlook.Outlook) Ahead {
	a := Ahead{Provider: provider, Minutes: minutes, Used: o.Percent, Verdict: o.Verdict, RunsOut: o.RunsOut}
	if o.RunsOut != nil && o.Dry != nil {
		at := o.Dry.At
		a.Refill, a.RefillAt = o.Dry.Refill, &at
	}
	return a
}

func windowsOf(a engine.AccountView, finalCap float64, day history.Series, now time.Time) []Window {
	windows := []Window{}
	if r, ok := a.Readings[quota.Main]; ok {
		w := windowOf(r, weekMinutes, finalCap, now)
		if series := day.Accounts[a.AuthFile]; series != nil && w.Ends != nil {
			if perHour, ok := paceOf(series.Main, time.Duration(day.Step)*time.Second); ok {
				w.PerHour = &perHour
			}
		}
		windows = append(windows, w)
	}
	if r, ok := a.Readings[quota.Session]; ok && a.FiveHour {
		windows = append(windows, windowOf(r, fiveMinutes, a.Caps[quota.Session], now))
	}
	return windows
}

// windowOf is a reading as a window, with the pace of the window so far.
func windowOf(r quota.Reading, minutes int, cap float64, now time.Time) Window {
	if cap <= 0 {
		cap = 100
	}
	w := Window{Minutes: minutes, Cap: cap}
	if !r.Running(now) {
		return w // over, or none runs: nothing of it is used
	}
	w.Used, w.Ends = r.Util, r.ResetsAt
	length := time.Duration(minutes) * time.Minute
	if elapsed := length - r.ResetsAt.Sub(now); elapsed >= length/tooYoung {
		perHour := r.Util / elapsed.Hours()
		w.PerHour = &perHour
	}
	return w
}

// paceOf is percent an hour over the points: what rose, over the time they are known for.
func paceOf(points []*float64, step time.Duration) (float64, bool) {
	known := func(p *float64) bool { return p != nil }
	first := slices.IndexFunc(points, known)
	if first < 0 {
		return 0, false
	}
	last := len(points) - 1
	for points[last] == nil {
		last--
	}
	span := time.Duration(last-first) * step
	if span < minHistory {
		return 0, false
	}
	top, risen := *points[first], 0.0
	for _, p := range points[first : last+1] {
		switch {
		case p == nil:
		case *p > top:
			risen, top = risen+*p-top, *p
		case *p <= top-resetFall:
			top = *p
		}
	}
	return risen / span.Hours(), true
}

// projectsOf lists each account's projects by its auth file. A project works where it is pinned,
// else where its home is, else where it was served last.
func projectsOf(v engine.View) map[string][]Project {
	on, active := map[string]string{}, map[string]bool{}
	for _, p := range v.LiveProjects {
		on[p.Project], active[p.Project] = p.Current, true
	}
	names, folders := map[string]string{}, map[string][]string{}
	if v.Affinity != nil {
		for _, h := range v.Affinity.Homes {
			on[h.Project] = h.Account
		}
		for _, p := range v.Affinity.FolderPins {
			on[p.Key] = p.Account
		}
		names = v.Affinity.Names
		for folder, project := range v.Affinity.ProjectOf {
			if folder != project {
				folders[project] = append(folders[project], folder)
			}
		}
	}
	out := map[string][]Project{}
	for key, account := range on {
		slices.Sort(folders[key])
		out[account] = append(out[account], Project{Name: cmp.Or(names[key], key), Active: active[key],
			Folders: append([]string{key}, folders[key]...)})
	}
	for _, projects := range out {
		slices.SortFunc(projects, func(a, b Project) int {
			if a.Active != b.Active {
				if a.Active {
					return -1
				}
				return 1
			}
			return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Folders[0], b.Folders[0]))
		})
	}
	return out
}
