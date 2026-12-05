package engine

import (
	"testing"
	"time"

	"github.com/wappsdev/cpa-balancer/internal/state"
)

// idleWorld is fillWorld with the idle rule set to after ("60m" is the default).
func idleWorld(t *testing.T, after string) *world {
	w := fillWorld(t)
	w.cfg.Affinity.MoveIdleAfter = after
	return w
}

// turnOver lets d pass and then puts the accounts as they are when X's week has reset and G
// resets first: fill now points at G, where it pointed at X before.
func (w *world) turnOver(d time.Duration) {
	w.clock.t = w.clock.t.Add(d)
	w.use(W, 30, 133, 0)
	w.use(G, 5, 7, 0)
	w.use(X, 1, 168, 0)
}

// running starts session 1 of a project on X, where fill puts it.
func (w *world) running() {
	w.folder("-work-alpha", 1, 2)
	w.start()
	w.usual()
	if w.pick(1) != X {
		w.t.Fatal("setup: the session starts on X")
	}
}

const idleFor = 2*time.Hour + 10*time.Minute

func TestASessionIdleForLessThanTheThresholdStaysOnItsAccount(t *testing.T) {
	w := idleWorld(t, "60m")
	w.running()
	w.turnOver(30 * time.Minute)
	w.pick(2) // a new session moves the project to G
	if got := w.pick(1); got != X || w.reason(sidN(1)) != ReasonRunning || w.pickOf(sidN(1)).IdleSeconds != 0 {
		t.Fatalf("a session idle for 30 minutes stays: %q %+v", got, w.pickOf(sidN(1)))
	}
}

func TestASessionIdleForLongerThanTheThresholdIsPlacedAgainByFill(t *testing.T) {
	w := idleWorld(t, "60m")
	w.running()
	w.turnOver(idleFor)
	if got := w.pick(1); got != G {
		t.Fatalf("an idle session goes where fill puts a new one, got %q", got)
	}
	p := w.pickOf(sidN(1))
	if p.Reason != ReasonFill || p.Fill == nil || p.IdleSeconds != int64(idleFor/time.Second) {
		t.Fatalf("the pick says it was idle and placed by fill: %+v %+v", p, p.Fill)
	}
	if w.home("-work-alpha") != G {
		t.Fatalf("the project's home moved with it, got %q", w.home("-work-alpha"))
	}
	// it is running again: the next request a minute later stays
	w.clock.t = w.clock.t.Add(time.Minute)
	if got := w.pick(1); got != G || w.pickOf(sidN(1)).IdleSeconds != 0 {
		t.Fatalf("the session is placed once: %q %+v", got, w.pickOf(sidN(1)))
	}
}

func TestAnIdleSessionOfAProjectThatMovedOnTakesTheProjectsHome(t *testing.T) {
	w := idleWorld(t, "60m")
	w.running()
	w.turnOver(idleFor)
	w.pick(2) // a new session has already moved the project to G
	if got := w.pick(1); got != G || w.reason(sidN(1)) != ReasonProject || w.pickOf(sidN(1)).IdleSeconds == 0 {
		t.Fatalf("an idle session takes the home like a new one: %q %+v", got, w.pickOf(sidN(1)))
	}
}

func TestAnIdleSessionPlacedOnTheSameAccountIsNotMarkedMoved(t *testing.T) {
	w := idleWorld(t, "60m")
	w.running()
	w.clock.t = w.clock.t.Add(3 * time.Hour)
	w.usual()
	if got := w.pick(1); got != X || w.pickOf(sidN(1)).IdleSeconds != 0 {
		t.Fatalf("nothing moved it: %q %+v", got, w.pickOf(sidN(1)))
	}
}

func TestAZeroThresholdNeverMovesARunningSession(t *testing.T) {
	for _, after := range []string{"0", ""} {
		w := idleWorld(t, after)
		w.running()
		w.turnOver(30 * time.Hour)
		w.pick(2)
		if got := w.pick(1); got != X || w.reason(sidN(1)) != ReasonRunning {
			t.Fatalf("threshold %q: the session keeps its account, got %q (%s)", after, got, w.reason(sidN(1)))
		}
	}
}

func TestASubagentNeverMovesOnItsOwn(t *testing.T) {
	w := idleWorld(t, "60m")
	w.running()
	w.turnOver(idleFor)
	if got := w.e.Pick(w.req(Opus, 1, "ab12", W, G, X)).AuthID; got != X {
		t.Fatalf("a subagent request does not move the session, got %q", got)
	}
}

func TestASubagentFollowsItsMainSessionAfterTheMainMoves(t *testing.T) {
	w := idleWorld(t, "60m")
	w.running()
	w.turnOver(idleFor)
	if w.pick(1) != G {
		t.Fatal("setup: the idle main session moves to G")
	}
	if got := w.e.Pick(w.req(Opus, 1, "ab12", W, G, X)).AuthID; got != G {
		t.Fatalf("a subagent follows its main session to G, got %q", got)
	}
}

func TestAPinnedSessionIsNotMovedByIdleTime(t *testing.T) {
	w := idleWorld(t, "60m")
	w.running()
	if err := w.e.SetPin(state.PinSession, sidN(1), X); err != nil {
		t.Fatal(err)
	}
	w.turnOver(idleFor)
	if got := w.pick(1); got != X || w.reason(sidN(1)) != ReasonSessionPin || w.pickOf(sidN(1)).IdleSeconds != 0 {
		t.Fatalf("a pin holds over idle time: %q %+v", got, w.pickOf(sidN(1)))
	}
}

func TestAnIdleSessionWhoseAccountIsFullIsMovedForThatReason(t *testing.T) {
	w := idleWorld(t, "60m")
	w.running()
	w.clock.t = w.clock.t.Add(3 * time.Hour)
	w.use(W, 30, 141, 0)
	w.use(G, 5, 15, 0)
	w.use(X, 99, 7, 0)
	if got := w.pick(1); got != G || w.pickOf(sidN(1)).IdleSeconds != 0 {
		t.Fatalf("a full account is the reason, not idle time: %q %+v", got, w.pickOf(sidN(1)))
	}
}
