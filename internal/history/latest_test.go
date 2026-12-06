package history

import (
	"testing"
	"time"
)

// roots is the 5-hour window's root sessions by id.
func roots(r *Recorder, now time.Time) map[string]RootUse {
	out := map[string]RootUse{}
	for _, root := range r.Sessions(now).FiveHour.AllRoots {
		out[root.ID] = root
	}
	return out
}

func TestARootKnowsWhereItsRequestsWentInItsLatestSlot(t *testing.T) {
	r := NewRecorder(t.TempDir())
	r.AddTraffic(t0, src("a", "opus", "s1", ""), tok(5, 100, 0))
	r.AddTraffic(t0.Add(SlotLength), src("b", "opus", "s1", ""), tok(1, 10, 0)) // a later slot, another account
	r.AddTraffic(t0.Add(SlotLength+time.Minute), src("a", "opus", "s1", ""), tok(3, 10, 0))
	r.AddTraffic(t0.Add(SlotLength+time.Minute), src("b", "opus", "s1/x", "s1"), tok(4, 10, 0)) // a subagent counts with its root

	got := roots(r, t0.Add(2*SlotLength))["s1"]
	if !got.LatestAt.Equal(slotStart(t0.Add(SlotLength))) {
		t.Fatalf("the latest slot is the second one: %v", got.LatestAt)
	}
	if len(got.Latest) != 2 || got.Latest["a"] != 3 || got.Latest["b"] != 5 {
		t.Fatalf("requests of the latest slot only, by account, the subagent's included: %v", got.Latest)
	}
	if got.Accounts["a"].Requests != 8 || got.Accounts["b"].Requests != 5 {
		t.Fatalf("the window's traffic by account: %v", got.Accounts)
	}
}

func TestASlotWithoutRequestsIsNotTheLatestOne(t *testing.T) {
	r := NewRecorder(t.TempDir())
	r.AddTraffic(t0, src("a", "opus", "s1", ""), tok(2, 100, 0))
	r.AddTraffic(t0.Add(SlotLength), src("b", "opus", "s1", ""), Traffic{InputTokens: 1}) // tokens, no request counted
	got := roots(r, t0.Add(2*SlotLength))["s1"]
	if len(got.Latest) != 1 || got.Latest["a"] != 2 {
		t.Fatalf("%v", got.Latest)
	}
}
