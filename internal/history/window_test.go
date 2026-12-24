package history

import (
	"math"
	"testing"
	"time"
)

func TestWindowShareIsMeasuredFromTheTwoReadings(t *testing.T) {
	r := NewRecorder(t.TempDir())
	at, week, five := t0, 10.0, 0.0
	step := func(gap time.Duration, dWeek, dFive float64) {
		at, week, five = at.Add(gap), week+dWeek, five+dFive
		open := five
		r.Snapshot(at, nil, map[string]Levels{"a": {Main: f(week), Session: &open, SessionOpen: true}, "steady": {Main: f(week)}, "new": {Main: f(week), Session: f(math.Min(five, 50)), SessionOpen: true}})
	}
	step(0, 0, 0)
	for i := 0; i < 10; i++ { // 2.8 points of the week for 10 of the window
		step(SlotLength, 2.8, 10)
	}
	five = 0
	step(SlotLength, 0.5, 0)  // the window closed: this pair says nothing
	step(3*SlotLength, 9, 40) // a gap: nor does this one
	got := r.WindowShare(at)
	if math.Abs(got["a"]-28) > 0.5 {
		t.Fatalf("one window holds 28 points of the week, got %v", got)
	}
	if _, ok := got["steady"]; ok {
		t.Fatalf("an account with no 5-hour limit has no share: %v", got)
	}
	if _, ok := got["new"]; ok {
		t.Fatalf("half a window is too little to measure: %v", got)
	}
}
