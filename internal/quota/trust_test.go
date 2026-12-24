package quota

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"
)

var trustNow = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

func weeklyHeaders(util, reset string) http.Header {
	return http.Header{
		"Anthropic-Ratelimit-Unified-7d-Utilization": {util},
		"Anthropic-Ratelimit-Unified-7d-Reset":       {reset},
	}
}

func unixAt(offset time.Duration) string { return strconv.FormatInt(trustNow.Add(offset).Unix(), 10) }

const day = 24 * time.Hour

// A utilization that is not finite never reaches a cap and cannot be written as JSON; a reset far
// from now is no weekly or 5-hour reset. Neither is a reading.
func TestHeadersOutsideASaneRangeAreNotAReading(t *testing.T) {
	for _, c := range []struct{ util, reset string }{
		{"NaN", unixAt(day)}, {"+Inf", unixAt(day)}, {"-Inf", unixAt(day)}, {"1e300", unixAt(day)}, {"-0.5", unixAt(day)},
		{"0.5", unixAt(9 * day)}, {"0.5", unixAt(-9 * day)}, {"0.5", "0"}, {"0.5", "-9223372036854775808"}, {"0.5", "9223372036854775807"},
	} {
		if got := FromHeaders(weeklyHeaders(c.util, c.reset), true, trustNow); len(got) != 0 {
			t.Errorf("utilization %s, reset %s: %+v", c.util, c.reset, got)
		}
	}
	// use past the plan's limit, and a reset just before or a week after now, are readings
	for _, c := range []struct{ util, reset string }{{"0", unixAt(7 * day)}, {"1.2", unixAt(-time.Minute)}, {"0.99", unixAt(8 * day)}} {
		if got := FromHeaders(weeklyHeaders(c.util, c.reset), true, trustNow); len(got) != 1 {
			t.Errorf("utilization %s, reset %s: %+v", c.util, c.reset, got)
		}
	}
}

func TestAProbeOutsideASaneRangeIsNotAReading(t *testing.T) {
	limit := func(percent, reset string) string {
		return fmt.Sprintf(`{"limits":[{"kind":"weekly_all","percent":%s,"resets_at":%q}]}`, percent, reset)
	}
	soon := trustNow.Add(day).Format(time.RFC3339)
	for _, body := range []string{
		limit("1e300", soon), limit("-1", soon), limit("50", "0001-01-01T00:00:00Z"), limit("50", "9999-01-01T00:00:00Z"),
	} {
		got, limits, err := FromProbe([]byte(body), trustNow)
		if err != nil || len(got) != 0 {
			t.Errorf("%s: %+v %v", body, got, err)
		}
		if !limits[Main] {
			t.Errorf("%s: the plan still has the limit", body)
		}
	}
	if got, _, err := FromProbe([]byte(limit("100", soon)), trustNow); err != nil || got[Main].Util != 100 {
		t.Fatalf("%+v %v", got, err)
	}
}

// A reset read long ago, or from an edited state, must not cost a week's step per loop turn: this
// runs under the engine's lock.
func TestAFarPastWeeklyResetRollsForwardAtOnce(t *testing.T) {
	for _, past := range []time.Time{
		time.Unix(-100_000_000_000_000_000, 0).UTC(),
		time.Date(1, 1, 1, 3, 0, 0, 5, time.UTC),
		trustNow.Add(-15 * week),
		trustNow.Add(-week),
		trustNow,
	} {
		done := make(chan Readings, 1)
		go func() { done <- RollForward(Readings{Main: {Util: 40, ResetsAt: &past, Source: "probe"}}, trustNow) }()
		select {
		case got := <-done:
			next := *got[Main].ResetsAt
			if !next.After(trustNow) || next.Sub(trustNow) > week {
				t.Errorf("%v: next reset %v is not within the coming week", past, next)
			}
			if (next.Unix()-past.Unix())%int64(week/time.Second) != 0 || next.Nanosecond() != past.Nanosecond() {
				t.Errorf("%v: %v is off the weekly schedule", past, next)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%v: still rolling after 2 s", past)
		}
	}
}
