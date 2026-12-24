package engine

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/wappsdev/cpa-balancer/internal/history"
	"github.com/wappsdev/cpa-balancer/internal/state"
)

// planWorld has three Ultra accounts without a reserve: W and G have no 5-hour limit, X has one that
// holds 28 points of its week. Three projects have sessions 1, 2 and 3.
func planWorld(t *testing.T) *world {
	w := newWorld(t, W, G, X)
	for i := range w.cfg.Accounts {
		w.cfg.Accounts[i].Reserve = ""
	}
	w.cfg.Fill.Enabled = true
	w.folder("-work-big", 1)
	w.folder("-work-mid", 2)
	w.folder("-work-small", 3)
	w.start()
	for _, a := range []string{W, G, X} {
		acc := w.e.st.Account(a)
		acc.Plan.Name = "max_20x"
		acc.NoFiveHour = a != X
	}
	w.e.shares = map[string]float64{X: 28}
	return w
}

// plan carries out a plan with these paces, in Pro points an hour.
func (w *world) plan(big, mid, small float64) {
	w.e.mu.Lock()
	defer w.e.mu.Unlock()
	now := w.clock.now()
	w.e.carryOut(w.e.assign(map[string]float64{"-work-big": big, "-work-mid": mid, "-work-small": small}, now), now)
}

func (w *world) homes(t *testing.T, big, mid, small string) {
	t.Helper()
	if b, m, s := w.home("-work-big"), w.home("-work-mid"), w.home("-work-small"); b != big || m != mid || s != small {
		t.Fatalf("homes: %s %s %s, want %s %s %s", b, m, s, big, mid, small)
	}
}

func (w *world) pickAll() (got [3]string) {
	for i := range got {
		got[i] = w.pick(i + 1)
	}
	return got
}

func (w *world) stored(account string) *state.Account {
	w.e.mu.RLock()
	defer w.e.mu.RUnlock()
	return w.e.st.Account(account)
}

func TestThePlanRunsAFiveHourAccountBesideTheOneLostFirst(t *testing.T) {
	w := planWorld(t)
	w.use(W, 30, 15, 0)
	w.use(G, 45, 140, 0)
	w.use(X, 12, 23, 10)
	if got := w.pickAll(); got != [3]string{W, W, W} {
		t.Fatalf("before a plan, a session that starts goes where the week is lost first: %v", got)
	}
	// X needs 38 points an hour of its week and lets 56 through; W needs 47, so the big project stays
	w.plan(50, 35, 10)
	w.homes(t, W, X, X)
	w.clock.t = w.clock.t.Add(time.Minute)
	if got := w.pickAll(); got != [3]string{W, X, X} {
		t.Fatalf("the running sessions move at once, X cannot catch up later: %v", got)
	}
	// planned again on the same work, nothing moves
	w.plan(50, 35, 10)
	w.homes(t, W, X, X)
}

func TestARunningSessionKeepsItsCacheWhileThereIsTime(t *testing.T) {
	w := planWorld(t)
	w.use(W, 10, 150, 0)
	w.use(X, 98.5, 30, 0) // too little room to take a project
	w.use(G, 99, 100, 0)  // full
	if got := w.pick(1); got != W {
		t.Fatal(got)
	}
	w.clock.t = w.clock.t.Add(time.Minute)
	w.use(G, 5, 100, 0) // G is lost first and has room again
	w.plan(50, 0, 0)
	if w.home("-work-big") != G {
		t.Fatalf("the project moves to G, got %q", w.home("-work-big"))
	}
	if got := w.pick(1); got != W || w.reason(sidN(1)) != ReasonRunning {
		t.Fatalf("G has 100 hours for 19 hours of work: the session stays, got %q", got)
	}
	w.clock.t = w.clock.t.Add(2 * time.Hour)
	w.use(W, 12, 148, 0)
	w.use(G, 5, 98, 0)
	if got := w.pick(1); got != G {
		t.Fatalf("once idle it follows its project, got %q", got)
	}
}

func TestASubagentMovesWithItsRunningSession(t *testing.T) {
	w := planWorld(t)
	w.use(W, 30, 15, 0)
	w.use(G, 45, 140, 0)
	w.use(X, 12, 23, 10)
	w.pickAll()
	w.plan(50, 35, 10)
	if got := w.e.Pick(w.req(Opus, 2, "a1", W, G, X)).AuthID; got != X {
		t.Fatalf("got %q", got)
	}
	if got := w.pick(2); got != X {
		t.Fatalf("got %q", got)
	}
}

func TestAPinnedProjectIsNotPlanned(t *testing.T) {
	w := planWorld(t)
	w.use(W, 30, 15, 0)
	w.use(G, 45, 140, 0)
	w.use(X, 12, 23, 10)
	w.pickAll()
	if err := w.e.SetPin(state.PinFolder, "-work-big", G); err != nil {
		t.Fatal(err)
	}
	w.plan(50, 35, 10)
	if got := w.pickAll(); got != [3]string{G, X, W} && got != [3]string{G, X, X} {
		t.Fatalf("the pin holds, and X gets other work: %v", got)
	}
}

func TestAHomeThatStaysThroughAResetIsNotPlacedAgain(t *testing.T) {
	w := planWorld(t)
	w.use(W, 99, 5, 0)
	w.use(X, 99, 30, 0)
	w.use(G, 40, 100, 0)
	w.pick(1)
	w.homes(t, G, "", "")
	w.clock.t = w.clock.t.Add(101 * time.Hour)
	w.use(G, 1, 167, 0)
	w.use(W, 99, 70, 0)
	w.use(X, 99, 97, 0)
	w.plan(50, 0, 0)
	w.e.mu.RLock()
	past := w.e.pastReset(w.e.st.Affinity.Homes["-work-big"])
	w.e.mu.RUnlock()
	if past {
		t.Fatal("the plan kept the project on G, so the next session must not place it again")
	}
}

func TestADetourSpendsTheWeekLostFirst(t *testing.T) {
	w := planWorld(t)
	w.use(X, 12, 5, 10)
	w.use(W, 10, 140, 0)
	w.use(G, 60, 20, 0)
	if got := w.pick(1); got != X {
		t.Fatal(got)
	}
	w.use(X, 13, 5, 100) // its 5-hour window is full
	if got := w.pick(1); got != G || w.reason(sidN(1)) != ReasonFallback {
		t.Fatalf("W has more room, but G is lost first: %q (%s)", got, w.reason(sidN(1)))
	}
}

func TestAnUnusedResetRightMakesAnAccountLostSooner(t *testing.T) {
	w := planWorld(t)
	w.use(W, 30, 60, 0)
	w.use(G, 45, 140, 0)
	w.use(X, 99, 90, 0)
	until := t0.Add(20 * time.Hour)
	if err := w.e.SetRight(G, &until); err != nil {
		t.Fatal(err)
	}
	if got := w.pick(1); got != G {
		t.Fatalf("what G uses before the right ends comes back: it goes first, got %q", got)
	}
	if p := w.pickOf(sidN(1)); p.Fill == nil || !p.Fill.Right || !p.Fill.ResetsAt.Equal(until) {
		t.Fatalf("the reason names the right's end: %+v", p.Fill)
	}
	for _, a := range w.e.Status().Accounts {
		if (a.ResetRight != nil) != (a.AuthFile == G) {
			t.Fatalf("the status shows the right of G only: %s %v", a.AuthFile, a.ResetRight)
		}
	}
	// it survives a restart, and removing it brings the weekly reset back
	if again := New(w.cfg, newHost(), w.clock.now, nil); again.st.Account(G).ResetRight == nil {
		t.Fatal("the right is saved")
	}
	if err := w.e.SetRight(G, nil); err != nil {
		t.Fatal(err)
	}
	if got := w.pick(2); got != W {
		t.Fatalf("without the right W is lost first, got %q", got)
	}
}

func TestARightThatCannotBeIsRefused(t *testing.T) {
	w := planWorld(t)
	past, far, fine := t0.Add(-time.Minute), t0.Add(61*24*time.Hour), t0.Add(time.Hour)
	if w.e.SetRight(G, &past) == nil || w.e.SetRight(G, &far) == nil || w.e.SetRight("claude-other.json", &fine) == nil {
		t.Fatal("a right in the past, too far ahead or of another account is refused")
	}
	if w.stored(G).ResetRight != nil {
		t.Fatal("nothing is kept of it")
	}
}

func TestAUsedOrEndedRightIsRemoved(t *testing.T) {
	w := planWorld(t)
	set := func() {
		until := w.clock.t.Add(20 * time.Hour)
		if err := w.e.SetRight(G, &until); err != nil {
			t.Fatal(err)
		}
	}
	w.use(G, 97, 140, 0)
	set()
	w.use(G, 96, 140, 0) // a reading that corrects itself
	if w.stored(G).ResetRight == nil {
		t.Fatal("a point less is no reset")
	}
	w.use(G, 0, 140, 0)
	if w.stored(G).ResetRight != nil {
		t.Fatal("the use fell to 0 with no reset due: the right was used")
	}
	set()
	w.clock.t = w.clock.t.Add(21 * time.Hour)
	w.use(G, 3, 119, 0)
	if w.stored(G).ResetRight != nil {
		t.Fatal("the right has ended")
	}
	// a weekly reset is not the right being used
	w.use(G, 90, 5, 0)
	set()
	w.clock.t = w.clock.t.Add(6 * time.Hour)
	w.use(G, 1, 167, 0)
	if w.stored(G).ResetRight == nil {
		t.Fatal("the week was reset by itself, the right is still there")
	}
}

func TestTheOwnerIsToldOnceWhenARightShouldBeUsedAndOnceMoreBeforeItEnds(t *testing.T) {
	w := planWorld(t)
	n := &fakeNotifier{}
	w.e.notifier = n
	until := t0.Add(20 * time.Hour)
	told := func(want int, why string) {
		t.Helper()
		w.e.alertRights(w.clock.now())
		w.e.alertRights(w.clock.now())
		if len(n.sent) != want {
			t.Fatalf("%s: %d notices, want %d: %q", why, len(n.sent), want, n.sent)
		}
	}
	w.use(G, 60, 140, 0)
	told(0, "no right")
	if err := w.e.SetRight(G, &until); err != nil {
		t.Fatal(err)
	}
	told(0, "60% used and 20 hours left")
	w.use(G, 97, 140, 0)
	n.fail = 1 // the first try is not delivered, the second is
	told(1, "nearly full")
	if !strings.Contains(n.sent[0], "97%") || !strings.Contains(n.sent[0], "20h") {
		t.Fatalf("the notice says how much is used and how long is left: %q", n.sent[0])
	}
	w.clock.t = t0.Add(18*time.Hour + 30*time.Minute)
	told(1, "told already")
	w.clock.t = t0.Add(19*time.Hour + 40*time.Minute)
	told(2, "20 minutes left")
	// with little used there is nothing to win
	w.use(X, 5, 100, 0)
	soon := w.clock.t.Add(20 * time.Minute)
	if err := w.e.SetRight(X, &soon); err != nil {
		t.Fatal(err)
	}
	told(2, "5% used")
}

// worked gives the engine a history: W's week opened 2 hours ago and rose to 20 points while the big
// project used 40 million units on it and the small one 1 million.
func (w *world) worked(t *testing.T) {
	rec := history.NewRecorder(t.TempDir())
	level := func(slot int, week float64) {
		rec.Snapshot(w.clock.t.Add(time.Duration(slot-24)*history.SlotLength), nil, map[string]history.Levels{W: {Main: &week}})
	}
	level(0, 80)
	for i := 1; i <= 20; i++ {
		at := w.clock.t.Add(time.Duration(i-24) * history.SlotLength)
		level(i, float64(i))
		rec.AddTraffic(at, history.Source{Account: W, Model: Opus, Session: sidN(1)}, history.Traffic{Requests: 1, InputTokens: 2_000_000})
		rec.AddTraffic(at, history.Source{Account: W, Model: Opus, Session: sidN(3)}, history.Traffic{Requests: 1, InputTokens: 50_000})
		level(i, float64(i))
	}
	w.e.rec = rec
}

func TestPacesComeFromTheHistory(t *testing.T) {
	w := planWorld(t)
	w.worked(t)
	paces := w.e.readPaces(t0)
	big, small := paces["-work-big"], paces["-work-small"]
	// 20 points of an Ultra week are 200 Pro points, in 5 hours
	if math.Abs(big+small-40) > 0.5 || math.Abs(big/small-40) > 0.5 {
		t.Fatalf("want 39 and 1 Pro points an hour, got %v", paces)
	}
}

func TestTheProjectsArePlannedEveryFewMinutes(t *testing.T) {
	w := planWorld(t)
	w.worked(t)
	w.use(W, 20, 15, 0)
	w.use(G, 45, 140, 0)
	w.use(X, 12, 23, 10)
	w.pickAll()
	w.homes(t, W, W, W)
	w.e.refreshHomes(w.clock.now())
	w.homes(t, X, W, W) // the big project is the work X needs; the idle ones wait where the week is lost first
	w.use(X, 99, 22, 10)
	w.clock.t = w.clock.t.Add(2 * time.Minute)
	w.e.refreshHomes(w.clock.now())
	w.homes(t, X, W, W) // too soon to plan again
	w.clock.t = w.clock.t.Add(4 * time.Minute)
	w.e.refreshHomes(w.clock.now())
	w.homes(t, W, W, W)
}

func TestNothingIsPlannedInShadowModeOrWithFillOff(t *testing.T) {
	for name, change := range map[string]func(*world){
		"shadow":   func(w *world) { w.e.cfg.Mode = "shadow" },
		"fill off": func(w *world) { w.e.cfg.Fill.Enabled = false },
	} {
		w := planWorld(t)
		w.worked(t)
		w.use(W, 20, 15, 0)
		w.use(X, 12, 23, 10)
		w.pickAll()
		change(w)
		w.e.refreshHomes(w.clock.now())
		if w.home("-work-big") != W {
			t.Errorf("%s: the project moved to %q", name, w.home("-work-big"))
		}
	}
}

func TestTheRebalanceButtonMakesTheSamePlan(t *testing.T) {
	w := planWorld(t)
	w.worked(t)
	w.use(W, 20, 15, 0)
	w.use(G, 45, 140, 0)
	w.use(X, 12, 23, 10)
	w.pickAll()
	res := w.e.Rebalance(false)
	for _, m := range res.Plan {
		if want := map[string]string{"-work-big": X}[m.Project]; want != "" && m.To != want {
			t.Fatalf("%+v", res.Plan)
		}
	}
	w.homes(t, W, W, W) // a preview changes nothing
	w.e.Rebalance(true)
	w.homes(t, X, W, W)
}

func TestAFiveHourLimitIsCountedByTheHour(t *testing.T) {
	w := planWorld(t)
	w.use(W, 30, 15, 0)
	w.use(X, 12, 23, 10)
	w.pickAll()
	w.plan(150, 60, 57) // one window of X holds 28 points of an Ultra week: 56 Pro points an hour
	load := 0.0
	for project, pace := range map[string]float64{"-work-big": 150, "-work-mid": 60, "-work-small": 57} {
		if w.home(project) == X {
			load += pace
		}
	}
	if load != 57 {
		t.Fatalf("X takes the one project nearest its limit, got %v points an hour", load)
	}
	// unmeasured, a window is taken for 20 points: 40 an hour
	w.e.shares = nil
	if got := w.e.perHour(X); got != 4 {
		t.Fatalf("got %v", got)
	}
	if got := w.e.perHour(W); got != 0 {
		t.Fatalf("W has no 5-hour limit, got %v", got)
	}
}

func TestARunningSessionDoesNotMoveToAnAccountThatCannotTakeIt(t *testing.T) {
	w := planWorld(t)
	w.use(W, 30, 15, 0)
	w.use(G, 45, 140, 0)
	w.use(X, 12, 23, 10)
	w.pickAll()
	w.plan(50, 35, 10)
	w.use(X, 13, 23, 100) // its 5-hour window has just filled up
	if got := w.pick(2); got != W || w.reason(sidN(2)) != ReasonRunning {
		t.Fatalf("the session stays where its cache is, got %q (%s)", got, w.reason(sidN(2)))
	}
}

func TestAnEstimateAfterAResetTakesNoProject(t *testing.T) {
	w := planWorld(t)
	w.use(W, 60, 100, 0)
	w.use(G, 40, 120, 0)
	w.pick(1)
	w.homes(t, W, "", "")
	w.clock.t = w.clock.t.Add(101 * time.Hour) // W's week has reset, and no reading has come since
	w.use(G, 40, 19, 0)
	w.plan(50, 0, 0)
	w.homes(t, G, "", "")
	w.clock.t = w.clock.t.Add(20 * time.Hour) // now G's too: W is still only an estimate
	w.use(X, 10, 100, 0)
	w.plan(50, 0, 0)
	w.homes(t, X, "", "")
}

func TestAProjectDoesNotStartOnAPlanTooSmallForIt(t *testing.T) {
	w := planWorld(t)
	w.stored(X).Plan.Name = "pro"
	w.use(X, 10, 20, 0) // lost first
	w.use(W, 30, 60, 0)
	if got := w.pick(1); got != W {
		t.Fatalf("a Pro plan's 5-hour limit does not carry a project's work, got %q", got)
	}
	w.use(W, 30, 60, 0)
	w.use(G, 40, 90, 0)
	w.use(W, 99, 60, 0)
	if got := w.pick(2); got != G {
		t.Fatalf("got %q", got)
	}
	w.use(G, 99, 90, 0)
	if got := w.pick(3); got != X {
		t.Fatalf("it is still better than nothing, got %q", got)
	}
}

func TestTheOwnerIsToldAgainInANewWeek(t *testing.T) {
	w := planWorld(t)
	n := &fakeNotifier{}
	w.e.notifier = n
	until := t0.Add(300 * time.Hour)
	w.use(G, 98, 10, 0)
	if err := w.e.SetRight(G, &until); err != nil {
		t.Fatal(err)
	}
	w.e.alertRights(w.clock.now())
	w.clock.t = w.clock.t.Add(11 * time.Hour)
	w.use(G, 5, 167, 0)
	w.use(G, 98, 167, 0)
	w.e.alertRights(w.clock.now())
	if len(n.sent) != 2 {
		t.Fatalf("one notice for each week it filled up in: %q", n.sent)
	}
}

// Tick does the periodic work: it plans, measures and tells the owner, while paused only the last.
func TestATickPlansMeasuresAndTells(t *testing.T) {
	w := planWorld(t)
	w.worked(t)
	n := &fakeNotifier{}
	w.e.notifier = n
	w.use(W, 20, 15, 0)
	w.use(G, 98, 140, 0)
	w.use(X, 12, 23, 10)
	until := w.clock.t.Add(20 * time.Hour)
	if err := w.e.SetRight(G, &until); err != nil {
		t.Fatal(err)
	}
	w.pickAll()
	w.e.Tick()
	if w.home("-work-big") != X {
		t.Fatalf("a tick plans, got %q", w.home("-work-big"))
	}
	if w.e.sharesAt.IsZero() {
		t.Fatal("a tick measures the 5-hour windows")
	}
	if len(n.sent) != 1 {
		t.Fatalf("a tick tells the owner: %q", n.sent)
	}
	w.e.st.Account(G).RightAlert = 0
	w.e.cfg.Paused = true
	w.e.Tick()
	if len(n.sent) != 2 {
		t.Fatalf("also while paused: %q", n.sent)
	}
}
