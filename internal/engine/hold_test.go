package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/wappsdev/cpa-balancer/internal/state"
)

func TestHoldPinsRefusesInsteadOfFallingBackWhileThePinnedAccountIsAtALimit(t *testing.T) {
	w := newWorld(t, W, G)
	w.cfg.Affinity.HoldPins = "20m"
	w.folder("-work-alpha", 1)
	w.start()
	w.twoAccounts()
	if err := w.e.SetPin(state.PinFolder, "-work-alpha", G); err != nil {
		t.Fatal(err)
	}
	if w.pick(1) != G {
		t.Fatal("the pin is used while its account has room")
	}
	w.use(G, 10, 90, 99) // the 5-hour window is full
	resp := w.e.Pick(w.req(Opus, 1, "", W, G, X))
	if !resp.Reject || resp.RejectCode != PinHeld || resp.AuthID != "" {
		t.Fatalf("a full pinned account holds the work: %+v", resp)
	}
	if !strings.Contains(resp.RejectReason, "pinned") || !strings.Contains(resp.RejectReason, "until") {
		t.Fatalf("the refusal says why and until when: %q", resp.RejectReason)
	}
	// a subagent of the same session is held too
	if r := w.e.Pick(w.req(Opus, 1, "ab12", W, G, X)); !r.Reject {
		t.Fatalf("a subagent is held as well: %+v", r)
	}
	w.use(G, 10, 90, 0) // the window reset
	if got := w.pick(1); got != G {
		t.Fatalf("the work goes on on its account after the reset: %q", got)
	}
}

func TestWithoutHoldPinsAFullPinnedAccountStillFallsBack(t *testing.T) {
	w := newWorld(t, W, G)
	w.folder("-work-alpha", 1)
	w.start()
	w.twoAccounts()
	if err := w.e.SetPin(state.PinFolder, "-work-alpha", G); err != nil {
		t.Fatal(err)
	}
	w.use(G, 10, 90, 99)
	if resp := w.e.Pick(w.req(Opus, 1, "", W, G, X)); resp.Reject || resp.AuthID != W {
		t.Fatalf("hold_pins off keeps the fallback: %+v", resp)
	}
}

func TestHoldPinsNeverHoldsOnMissingQuotaData(t *testing.T) {
	w := newWorld(t, W, G)
	w.cfg.Affinity.HoldPins = "20m"
	w.folder("-work-alpha", 1)
	w.start()
	w.use(W, 10, 140, 0) // only W has readings; G has none
	if err := w.e.SetPin(state.PinFolder, "-work-alpha", G); err != nil {
		t.Fatal(err)
	}
	if resp := w.e.Pick(w.req(Opus, 1, "", W, G, X)); resp.Reject {
		t.Fatalf("no data on the pinned account must not stop the work: %+v", resp)
	}
}

func TestHoldPinsLetsTheWorkFallBackOnceTheHoldTimeHasPassed(t *testing.T) {
	w := newWorld(t, W, G)
	w.cfg.Affinity.HoldPins = "20m"
	w.folder("-work-alpha", 1)
	w.start()
	w.twoAccounts()
	if err := w.e.SetPin(state.PinFolder, "-work-alpha", G); err != nil {
		t.Fatal(err)
	}
	w.use(G, 10, 90, 99) // the 5-hour window is full; it resets in 3 hours
	if r := w.e.Pick(w.req(Opus, 1, "", W, G, X)); !r.Reject {
		t.Fatalf("the work waits first: %+v", r)
	}
	w.clock.t = w.clock.t.Add(19 * time.Minute)
	w.use(G, 10, 90, 99)
	if r := w.e.Pick(w.req(Opus, 1, "", W, G, X)); !r.Reject {
		t.Fatalf("still held within 20 minutes: %+v", r)
	}
	w.clock.t = w.clock.t.Add(2 * time.Minute)
	w.use(G, 10, 90, 99)
	if r := w.e.Pick(w.req(Opus, 1, "", W, G, X)); r.Reject || r.AuthID != W {
		t.Fatalf("after 20 minutes the work goes to another account: %+v", r)
	}
	// the window resets and fills again: a new spell holds again
	w.clock.t = w.clock.t.Add(3 * time.Hour)
	w.use(G, 10, 90, 0)
	if got := w.pick(1); got != G {
		t.Fatalf("back on its account after the reset: %q", got)
	}
	w.use(G, 10, 90, 99)
	if r := w.e.Pick(w.req(Opus, 1, "", W, G, X)); !r.Reject {
		t.Fatalf("a new limit holds again from the start: %+v", r)
	}
}

func TestHoldPinsStartsANewSpellWhenTheAccountReopenedWithoutAPinnedRequest(t *testing.T) {
	w := newWorld(t, W, G)
	w.cfg.Affinity.HoldPins = "20m"
	w.folder("-work-alpha", 1)
	w.start()
	w.twoAccounts()
	if err := w.e.SetPin(state.PinFolder, "-work-alpha", G); err != nil {
		t.Fatal(err)
	}
	w.use(G, 10, 90, 99)
	if r := w.e.Pick(w.req(Opus, 1, "", W, G, X)); !r.Reject {
		t.Fatalf("held: %+v", r)
	}
	// 4 hours later the old window reset long ago and the new one is full again
	w.clock.t = w.clock.t.Add(4 * time.Hour)
	w.use(G, 10, 90, 99)
	if r := w.e.Pick(w.req(Opus, 1, "", W, G, X)); !r.Reject {
		t.Fatalf("an old spell must not count against a new limit: %+v", r)
	}
}
