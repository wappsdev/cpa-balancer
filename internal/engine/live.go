package engine

import (
	"cmp"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"time"

	"github.com/wappsdev/cpa-balancer/internal/affinity"
	"github.com/wappsdev/cpa-balancer/internal/history"
)

// LiveAccountUse is what a project used of one account in the last 5 hours.
type LiveAccountUse struct {
	Requests int64 `json:"requests"`
	// WeightedTokens is the use on the meter's basis (see history.BasisText): the unit the meter's
	// per_million is a price of.
	WeightedTokens int64 `json:"weighted_tokens"`
	// WeeklyPoints is the share of the account's weekly quota that use took, in percentage points
	// of that quota: WeightedTokens times the account's meter (accounts[].meter.per_million) over a
	// million. Nil when the account has no meter that can price it.
	WeeklyPoints *float64 `json:"weekly_points"`
}

// LiveProject is a project with use in the last 5 hours: which account its requests go to now, and
// what it took of each account's weekly quota. A project is a repository: its git worktrees are
// rolled up into it.
type LiveProject struct {
	Project string `json:"project"`
	// Worktrees are the names of the project's git worktrees that had use in the 5 hours.
	Worktrees []string `json:"worktrees,omitempty"`
	// Current is the account that served the project's requests in the latest slot that holds any,
	// which began at CurrentAt; with several accounts in that slot, the one with most requests.
	// Also lists the others of that slot, most requests first.
	Current   string    `json:"current"`
	CurrentAt time.Time `json:"current_at"`
	Also      []string  `json:"also,omitempty"`
	// Accounts is the use of every account that served the project in the 5 hours.
	Accounts map[string]LiveAccountUse `json:"accounts"`
	// WeeklyPoints adds up the accounts' points that are known; Partial says some account's are not.
	WeeklyPoints *float64 `json:"weekly_points"`
	Partial      bool     `json:"partial,omitempty"`
}

// liveProjects lists the projects the roots of the last 5 hours belong to, the one that took most
// of the weekly quotas first. Requests that came without a project are not a project, and are left
// out. It looks the folders up by name, so callers hold no lock.
func (e *Engine) liveProjects(roots []history.RootUse) []LiveProject {
	type sum struct {
		requests  map[string]int64
		share     history.Share
		worktrees map[string]bool
		at        time.Time
		latest    map[string]int64
	}
	by := map[string]*sum{}
	for _, root := range roots {
		folder, _ := e.projects.Folder(root.ID)
		place := e.repos.Of(folder)
		if place.Project == "" {
			continue
		}
		s := by[place.Project]
		if s == nil {
			s = &sum{requests: map[string]int64{}, worktrees: map[string]bool{}, latest: map[string]int64{}}
			by[place.Project] = s
		}
		for account, t := range root.Accounts {
			s.requests[account] += t.Requests
		}
		s.share.Add(root.Share)
		if place.Worktree {
			s.worktrees[worktreeName(folder, place)] = true
		}
		if len(root.Latest) > 0 && !root.LatestAt.Before(s.at) {
			if root.LatestAt.After(s.at) {
				s.at, s.latest = root.LatestAt, map[string]int64{}
			}
			for account, n := range root.Latest {
				s.latest[account] += n
			}
		}
	}
	out := make([]LiveProject, 0, len(by))
	for project, s := range by {
		p := LiveProject{Project: project, CurrentAt: s.at, Accounts: map[string]LiveAccountUse{}}
		var total float64
		for account, requests := range s.requests {
			part := s.share.ByAccount[account]
			use := LiveAccountUse{Requests: requests, WeightedTokens: int64(math.Round(part.Units))}
			if part.Priced && !part.Unknown {
				use.WeeklyPoints = &part.Points
				total += part.Points
			} else {
				p.Partial = true
			}
			p.Accounts[account] = use
		}
		p.WeeklyPoints = &total
		for _, name := range slices.Sorted(maps.Keys(s.latest)) {
			p.Also = append(p.Also, name)
		}
		slices.SortStableFunc(p.Also, func(a, b string) int { return cmp.Compare(s.latest[b], s.latest[a]) })
		if len(p.Also) > 0 {
			p.Current, p.Also = p.Also[0], p.Also[1:]
		}
		p.Worktrees = slices.Sorted(maps.Keys(s.worktrees))
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b LiveProject) int {
		return cmp.Or(cmp.Compare(*b.WeeklyPoints, *a.WeeklyPoints), cmp.Compare(tokensOf(b), tokensOf(a)), cmp.Compare(a.Project, b.Project))
	})
	return out
}

func tokensOf(p LiveProject) (n int64) {
	for _, u := range p.Accounts {
		n += u.WeightedTokens
	}
	return n
}

// worktreeName is the name the page shows for a worktree's folder: its directory's name, or, for a
// directory that is gone, the name cut from the key.
func worktreeName(folder string, place affinity.Place) string {
	if place.Path != "" {
		return filepath.Base(place.Path)
	}
	return affinity.WorktreeName(folder)
}
