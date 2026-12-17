package engine

import (
	"strings"
	"testing"

	"github.com/wappsdev/cpa-balancer/internal/state"
)

func TestHoldPinsRefusesInsteadOfFallingBackWhileThePinnedAccountIsAtALimit(t *testing.T) {
	w := newWorld(t, W, G)
	w.cfg.Affinity.HoldPins = true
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
	w.cfg.Affinity.HoldPins = true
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
