package engine

import (
	"math"
	"testing"
	"time"

	"github.com/wappsdev/cpa-balancer/internal/affinity"
	"github.com/wappsdev/cpa-balancer/internal/history"
	"github.com/wappsdev/cpa-balancer/internal/probe"
)

// liveWorld is a made-up repository "shop" with two worktrees, a project "solo", a project that was
// last used six hours ago, and two accounts. W is Ultra, with a meter that climbs to 20 points over
// 4.03M units of use (a window that opened at slot 3). X has no meter in the history.
//
//	(the project that was idle for six hours was served by X in the slot the world starts in)
//	slot 3: W serves shop's main folder (2M input, 3 requests) and worktree a (1M input and 2M cache reads, 1 request)
//	slot 4: X serves shop's main folder (3M input, 2 requests); W serves worktree b (1M input, 1 request)
//	        X serves solo (1M input, 1 request) and a request that came without a session
func liveWorld(t *testing.T) (View, gitTree, time.Time) {
	t.Helper()
	w, rec := balanced(t)
	g := newGitTree(t)
	g.folders(w) // sessions: main 1, a 2 and 4, b 3
	solo, old := affinity.EncodePath(t.TempDir()+"/solo"), affinity.EncodePath(t.TempDir()+"/old")
	w.folder(solo, 5)
	w.folder(old, 6)
	w.e.st.Account(W).Plan = probe.Plan{Name: "max_20x", Weight: 10}
	at := func(n int) time.Time {
		return w.clock.t.Add(6*time.Hour + time.Duration(n)*history.SlotLength + time.Minute)
	}
	levels := func(n int, main float64) {
		rec.Snapshot(at(n), nil, map[string]history.Levels{W: {Main: &main}})
	}
	use := func(when time.Time, account string, session int, tr history.Traffic) {
		src := history.Source{Account: account, Model: Opus}
		if session > 0 {
			src.Session = sidN(session)
		}
		rec.AddTraffic(when, src, tr)
	}
	use(w.clock.t, X, 6, history.Traffic{Requests: 4, InputTokens: 500_000})
	levels(1, 10)
	levels(2, 99)
	use(at(3), W, 1, history.Traffic{Requests: 3, InputTokens: 2_000_000})
	use(at(3), W, 2, history.Traffic{Requests: 1, InputTokens: 1_000_000, CacheReadTokens: 2_000_000})
	levels(3, 4)
	use(at(4), X, 1, history.Traffic{Requests: 2, InputTokens: 3_000_000})
	use(at(4), W, 3, history.Traffic{Requests: 1, InputTokens: 1_000_000})
	use(at(4), X, 5, history.Traffic{Requests: 1, InputTokens: 1_000_000})
	use(at(4), X, 0, history.Traffic{Requests: 1, InputTokens: 100})
	levels(4, 20)
	v := w.e.Status()
	w.e.AddSessions(&v, w.e.ReadSessions(at(4)))
	return v, g, at(4)
}

func liveOf(v View, project string) (LiveProject, bool) {
	for _, p := range v.LiveProjects {
		if p.Project == project {
			return p, true
		}
	}
	return LiveProject{}, false
}

func TestTheStatusListsEachProjectOfTheLastFiveHoursOnce(t *testing.T) {
	v, g, _ := liveWorld(t)
	if len(v.LiveProjects) != 2 || v.LiveProjects[0].Project != g.main {
		t.Fatalf("shop with its worktrees rolled up, then solo; the project with no session, and the one idle for six hours, are left out: %+v", v.LiveProjects)
	}
	shop, _ := liveOf(v, g.main)
	if len(shop.Worktrees) != 2 || shop.Worktrees[0] != "feature-a" || shop.Worktrees[1] != "feature-b" {
		t.Fatalf("the worktrees with traffic, by name: %v", shop.Worktrees)
	}
}

func TestTheCurrentAccountIsWhereTheLatestSlotWentNotWhereMostRequestsWent(t *testing.T) {
	v, g, at4 := liveWorld(t)
	shop, _ := liveOf(v, g.main)
	if shop.Current != X || shop.Accounts[W].Requests != 5 || shop.Accounts[X].Requests != 2 {
		t.Fatalf("W served more of it in the 5 hours, but slot 4 went to X (2 requests) and W (1): %+v", shop)
	}
	if len(shop.Also) != 1 || shop.Also[0] != W {
		t.Fatalf("the other account of that slot: %v", shop.Also)
	}
	if shop.CurrentAt.After(at4) || at4.Sub(shop.CurrentAt) >= history.SlotLength {
		t.Fatalf("the start of the slot of slot 4's traffic: %v, traffic at %v", shop.CurrentAt, at4)
	}
}

func TestAProjectsWeeklyPointsAreItsWeightedTokensTimesTheAccountsMeter(t *testing.T) {
	v, g, _ := liveWorld(t)
	shop, _ := liveOf(v, g.main)
	var meter *AccountMeter
	for _, a := range v.Accounts {
		if a.AuthFile == W {
			meter = a.Meter
		}
	}
	if meter == nil || !meter.Known {
		t.Fatalf("setup: W has a meter: %+v", meter)
	}
	got := shop.Accounts[W]
	// 2M + 1M + 1M input, and 2M cache reads at 1.5%: the meter's own weighting
	if got.WeightedTokens != 4_030_000 {
		t.Fatalf("%+v", got)
	}
	if got.WeeklyPoints == nil || math.Abs(*got.WeeklyPoints-float64(got.WeightedTokens)*meter.PerMillion/1e6) > 1e-6 {
		t.Fatalf("tokens times per_million over a million: %v, %+v", got.WeeklyPoints, meter)
	}
	if math.Abs(*got.WeeklyPoints-20) > 1e-6 {
		t.Fatalf("all the use of the window is shop's: the whole 20 points of the meter: %v", *got.WeeklyPoints)
	}
}

func TestAnAccountWithNoMeterHasNullPointsAndTheTotalSaysItIsPartial(t *testing.T) {
	v, g, _ := liveWorld(t)
	shop, _ := liveOf(v, g.main)
	if x := shop.Accounts[X]; x.WeeklyPoints != nil || x.WeightedTokens != 3_000_000 || x.Requests != 2 {
		t.Fatalf("X has no meter: its tokens are shown, its points are null: %+v", x)
	}
	if shop.WeeklyPoints == nil || math.Abs(*shop.WeeklyPoints-20) > 1e-6 || !shop.Partial {
		t.Fatalf("the total adds the known points and says it is partial: %v %v", shop.WeeklyPoints, shop.Partial)
	}
	solo := v.LiveProjects[1]
	if solo.Current != X || solo.Accounts[X].WeeklyPoints != nil || solo.WeeklyPoints == nil || *solo.WeeklyPoints != 0 || !solo.Partial {
		t.Fatalf("a project on an account with no meter: %+v", solo)
	}
}
