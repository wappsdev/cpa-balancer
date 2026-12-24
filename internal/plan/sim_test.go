package plan

import (
	"testing"
	"time"
)

// sim runs the plan every 5 minutes over hours of work, as the balancer does: the plan sees each
// project's average of the last 5 hours, not its real pace; a project moves at once when the plan
// says now, else after its next idle hour (every idle hours; 0: never idle); an account at its
// 5-hour cap sends its work to the first other account with room until the window ends.
type sim struct {
	accounts []Account
	window   map[string]float64 // percent of the 5-hour window used
	ends     map[string]time.Time
	share    float64 // points of the week one full window holds
	pace     map[string]float64
	home     map[string]string
	on       map[string]string
	used     map[string][]float64 // points by step, the last 5 hours
	idle     time.Duration
	moves    map[string]int
	lost     float64 // Pro points lost at resets
	uneven   bool    // work comes in bursts: 30 minutes at 1.6 times the pace, 30 at 0.4 times
}

const step = 5 * time.Minute

func newSim(share float64, accounts ...Account) *sim {
	return &sim{accounts: accounts, share: share, window: map[string]float64{}, ends: map[string]time.Time{}, pace: map[string]float64{},
		home: map[string]string{}, on: map[string]string{}, used: map[string][]float64{}, moves: map[string]int{}}
}

func (s *sim) project(key, home string, pace, before float64) {
	s.pace[key], s.home[key], s.on[key] = pace, home, home
	for i := 0; i < 60; i++ {
		s.used[key] = append(s.used[key], before/12)
	}
}

func (s *sim) account(key string) *Account {
	for i := range s.accounts {
		if s.accounts[i].Key == key {
			return &s.accounts[i]
		}
	}
	return nil
}

func (s *sim) capped(a *Account) bool { return a.PerHour > 0 && s.window[a.Key] >= 100 }

func (s *sim) run(hours int) {
	keys := []string{}
	for _, k := range []string{"big", "second", "third", "fourth", "small", "tiny"} {
		if s.pace[k] > 0 {
			keys = append(keys, k)
		}
	}
	at := now
	for ; at.Before(now.Add(time.Duration(hours) * time.Hour)); at = at.Add(step) {
		var projects []Project
		for _, k := range keys {
			sum := 0.0
			for _, u := range s.used[k] {
				sum += u
			}
			projects = append(projects, Project{Key: k, Home: s.home[k], Pace: sum / 5})
		}
		view := append([]Account{}, s.accounts...)
		for i := range view {
			view[i].Open = view[i].Room > 0 && !s.capped(&view[i])
		}
		got := Assign(view, projects, minRoom, at)
		for _, k := range keys {
			p := got[k]
			if p.Account != "" {
				s.home[k] = p.Account
			}
			since := at.Sub(now)
			if s.on[k] != s.home[k] && (p.Now || (s.idle > 0 && since > 0 && since%s.idle == 0)) {
				s.on[k] = s.home[k]
				s.moves[k]++
			}
			a := s.account(s.on[k])
			if a.Room <= 0 { // full: the session goes to its project's home
				if h := s.account(s.home[k]); h.Room > 0 && h.Key != a.Key {
					s.on[k], a = h.Key, h
					s.moves[k]++
				}
			}
			if s.capped(a) { // a detour
				for i := range s.accounts {
					if o := &s.accounts[i]; o.Room > 0 && !s.capped(o) {
						a = o
						break
					}
				}
			}
			points := s.pace[k] / 12
			if s.uneven {
				points *= map[bool]float64{true: 1.6, false: 0.4}[at.Sub(now)/(30*time.Minute)%2 == 0]
			}
			s.used[k] = append(s.used[k][1:], points)
			took := min(a.Room, points/a.Size)
			a.Room -= took
			if a.PerHour > 0 {
				if !at.Before(s.ends[a.Key]) {
					s.window[a.Key], s.ends[a.Key] = 0, at.Add(5*time.Hour)
				}
				s.window[a.Key] += took / s.share * 100
			}
		}
		for i := range s.accounts {
			a := &s.accounts[i]
			if a.PerHour > 0 && !at.Before(s.ends[a.Key]) {
				s.window[a.Key] = 0
			}
			if !at.Before(a.Due) {
				s.lost += a.Room * a.Size
				a.Room, a.Due = 99, a.Due.Add(168*time.Hour)
			}
		}
	}
}

func TestALargeProjectDoesNotGoBackAndForth(t *testing.T) {
	for _, pace := range []float64{40, 55, 60, 70, 90} {
		s := newSim(28, ultra("w", 20, 30, 0), ultra("x", 12, 40.5, 5.6))
		s.project("big", "w", pace, 40)
		s.project("small", "w", 5, 5)
		s.run(16)
		if s.moves["big"] > 4 {
			t.Errorf("at %v points an hour the largest project moved %d times in 16 hours", pace, s.moves["big"])
		}
	}
}

func TestOneProjectFasterThanTheLimitStillSpendsTheAccount(t *testing.T) {
	for _, pace := range []float64{50, 60, 70, 90} {
		s := newSim(28, ultra("w", 10, 150, 0), ultra("x", 10, 20, 5.6))
		s.idle = 2 * time.Hour
		s.project("big", "w", pace, pace)
		s.run(20)
		if room := s.account("x").Room; room > 25 {
			t.Errorf("at %v points an hour x loses %.0f points of its week", pace, room)
		}
	}
}

// An account that can wait does not hold its project back from one that cannot.
func TestTheAccountLostFirstIsNotKeptWaiting(t *testing.T) {
	for _, c := range []struct{ wUsed, wDue, xDue, pace, most float64 }{
		{69, 47, 20, 30, 330}, {50, 47, 20, 40, 130}, {0, 47, 40, 30, 510}, {80, 40, 18, 40, 210},
	} {
		s := newSim(28, ultra("w", c.wUsed, c.wDue, 0), ultra("x", 12, c.xDue, 5.6), ultra("g", 0, 160, 0))
		s.project("big", "w", c.pace, c.pace)
		s.run(48)
		if s.lost > c.most {
			t.Errorf("w at %v%% for %v h, x for %v h, %v points an hour: %.0f Pro points lost, want at most %v", c.wUsed, c.wDue, c.xDue, c.pace, s.lost, c.most)
		}
	}
}

// A reset right entered now makes its account the one lost first: the work on a 5-hour account that
// can wait goes there.
func TestANewResetRightTakesTheWorkFromAnAccountThatCanWait(t *testing.T) {
	s := newSim(28, ultra("w", 99, 100, 0), ultra("x", 1, 60, 5.6), ultra("g", 0, 20, 0))
	s.project("big", "x", 40, 40)
	s.project("small", "x", 12, 12)
	s.run(20)
	if g := s.account("g").Room; g > 25 {
		t.Errorf("g is lost now with %.0f points of its week left", g)
	}
}

func TestAProjectNearTheEdgeOfASmallPlanDoesNotGoBackAndForth(t *testing.T) {
	for _, pace := range []float64{10, 11, 11.5, 12} {
		s := newSim(28, ultra("w", 20, 150, 0), Account{Key: "p", Due: now.Add(18 * time.Hour), Room: 99, Size: 1, PerHour: 5.6})
		s.project("big", "w", pace, pace)
		s.uneven = true
		s.run(12)
		if s.moves["big"] > 2 {
			t.Errorf("at %v points an hour the project moved %d times in 12 hours", pace, s.moves["big"])
		}
	}
}

func TestADaysWorkSpendsWhatIsLostFirst(t *testing.T) {
	s := newSim(28, ultra("w", 30, 14.7, 0), ultra("a", 12, 22.7, 5.6), ultra("g", 45, 21.6, 0))
	s.idle = 3 * time.Hour
	for _, p := range day(nil) {
		s.project(p.Key, "w", p.Pace, p.Pace)
	}
	s.run(23)
	// 2100 points are lost within 23 hours, and 82.5 an hour of work can spend 1870 of them
	if s.lost > 330 {
		t.Errorf("%.0f Pro points were lost, about 230 could not be helped", s.lost)
	}
	total := 0
	for _, n := range s.moves {
		total += n
	}
	if total > 14 {
		t.Errorf("6 projects moved %d times in 23 hours: %v", total, s.moves)
	}
}
