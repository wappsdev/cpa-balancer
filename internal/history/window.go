package history

import "time"

// WindowShare is, per account, how much of its week (in percent points) one full 5-hour window
// holds, measured: over the last 14 days, the rise of the weekly reading against the rise of the
// 5-hour one, between slots next to each other. An account is absent until its 5-hour readings have
// risen by a full window in all. It reads the disk.
func (r *Recorder) WindowShare(now time.Time) map[string]float64 {
	type rise struct{ week, five float64 }
	sums := map[string]rise{}
	slots := r.slots(now.Add(-14*24*time.Hour), now.Add(SlotLength))
	for i := 1; i < len(slots); i++ {
		if slots[i].T.Sub(slots[i-1].T) != SlotLength {
			continue // a gap: use in it is not seen, and a window may have closed
		}
		for name, cur := range slots[i].Accounts {
			old := slots[i-1].Accounts[name]
			if old == nil || old.Main == nil || cur.Main == nil || old.Session == nil || cur.Session == nil {
				continue
			}
			week, five := *cur.Main-*old.Main, *cur.Session-*old.Session
			if week < 0 || five < 0 { // a reset, or a new window
				continue
			}
			s := sums[name]
			sums[name] = rise{s.week + week, s.five + five}
		}
	}
	out := map[string]float64{}
	for name, s := range sums {
		if s.five >= 100 && s.week > 0 {
			out[name] = s.week / s.five * 100
		}
	}
	return out
}
