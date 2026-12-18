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

// holdWorld is a pinned project whose account is at its 5-hour limit.
func holdWorld(t *testing.T, config string) *world {
	t.Helper()
	w := newWorld(t, W, G)
	w.cfg.Affinity.HoldPins = config
	w.folder("-work-alpha", 1)
	w.start()
	w.twoAccounts()
	if err := w.e.SetPin(state.PinFolder, "-work-alpha", G); err != nil {
		t.Fatal(err)
	}
	w.use(G, 10, 90, 99)
	return w
}

func TestAHoldSetOnThePageHoldsWhereTheConfigDoesNot(t *testing.T) {
	w := holdWorld(t, "")
	if r := w.e.Pick(w.req(Opus, 1, "", W, G, X)); r.Reject {
		t.Fatalf("no hold is set anywhere: %+v", r)
	}
	if err := w.e.SetHold("20m"); err != nil {
		t.Fatal(err)
	}
	if r := w.e.Pick(w.req(Opus, 1, "", W, G, X)); !r.Reject || r.RejectCode != PinHeld {
		t.Fatalf("the page's hold applies at once: %+v", r)
	}
}

func TestAHoldSetOnThePageOverridesTheConfigIncludingOff(t *testing.T) {
	w := holdWorld(t, "20m")
	if r := w.e.Pick(w.req(Opus, 1, "", W, G, X)); !r.Reject {
		t.Fatalf("the config holds: %+v", r)
	}
	if err := w.e.SetHold("0"); err != nil {
		t.Fatal(err)
	}
	if r := w.e.Pick(w.req(Opus, 1, "", W, G, X)); r.Reject || r.AuthID != W {
		t.Fatalf("off on the page beats the config: %+v", r)
	}
	if err := w.e.SetHold(""); err != nil {
		t.Fatal(err)
	}
	if r := w.e.Pick(w.req(Opus, 1, "", W, G, X)); !r.Reject {
		t.Fatalf("an empty value hands the choice back to the config: %+v", r)
	}
}

func TestTheHoldTimeIsTheEffectiveOne(t *testing.T) {
	w := holdWorld(t, "20m")
	if err := w.e.SetHold("5m"); err != nil {
		t.Fatal(err)
	}
	if r := w.e.Pick(w.req(Opus, 1, "", W, G, X)); !r.Reject {
		t.Fatalf("held: %+v", r)
	}
	w.clock.t = w.clock.t.Add(6 * time.Minute)
	w.use(G, 10, 90, 99)
	if r := w.e.Pick(w.req(Opus, 1, "", W, G, X)); r.Reject || r.AuthID != W {
		t.Fatalf("the page's 5 minutes are over, though the config says 20: %+v", r)
	}
}

func TestARefusedHoldChangesNothing(t *testing.T) {
	w := holdWorld(t, "20m")
	if err := w.e.SetHold("soon"); err == nil {
		t.Fatal("a bad duration was accepted")
	}
	if h := w.e.Status().Affinity.Hold; h.Source != SourceConfig || h.Value != "20m" {
		t.Fatalf("%+v", h)
	}
}

func TestTheStatusSaysWhereTheHoldComesFrom(t *testing.T) {
	w := holdWorld(t, "")
	if h := w.e.Status().Affinity.Hold; h != (HoldView{Value: "0", Source: SourceConfig, Config: "0"}) {
		t.Fatalf("nothing set: %+v", h)
	}
	if err := w.e.SetHold("30m"); err != nil {
		t.Fatal(err)
	}
	if h := w.e.Status().Affinity.Hold; h != (HoldView{Value: "30m", Source: SourceUI, Config: "0"}) {
		t.Fatalf("set on the page: %+v", h)
	}
	w2 := holdWorld(t, "10m")
	if h := w2.e.Status().Affinity.Hold; h != (HoldView{Value: "10m", Source: SourceConfig, Config: "10m"}) {
		t.Fatalf("set in the config: %+v", h)
	}
}

func TestAHoldSetOnThePageIsSavedAtOnce(t *testing.T) {
	w := holdWorld(t, "")
	if err := w.e.SetHold("20m"); err != nil {
		t.Fatal(err)
	}
	st, err := state.Load(w.cfg.StatePath)
	if err != nil || st.Affinity.HoldPins != "20m" {
		t.Fatalf("the hold is saved at once: %+v %v", st.Affinity, err)
	}
}
