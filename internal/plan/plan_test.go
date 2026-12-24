package plan

import (
	"math/rand"
	"testing"
	"time"
)

const minRoom = 10

var now = time.Date(2026, 12, 24, 13, 0, 0, 0, time.UTC)

// ultra is an account of an Ultra plan (10 Pro plans): used percent of its week, hours until its
// room is lost, and, for one with a 5-hour limit, the percent of its week an hour lets through.
func ultra(key string, used, dueH, perHour float64) Account {
	return Account{Key: key, Due: now.Add(time.Duration(dueH * float64(time.Hour))), Room: 99 - used, Size: 10, PerHour: perHour, Open: true}
}

func shut(a Account) Account { a.Open = false; return a }

// The work of a busy day, in Pro points an hour: 84 in all.
func day(home map[string]string) []Project {
	out := []Project{{Key: "big", Pace: 30}, {Key: "second", Pace: 19}, {Key: "third", Pace: 18.5}, {Key: "fourth", Pace: 10}, {Key: "small", Pace: 3.3}, {Key: "tiny", Pace: 1.7}}
	for i := range out {
		out[i].Home = home[out[i].Key]
	}
	return out
}

// split puts the two largest projects on heavy and the others on others.
func split(heavy, others string) map[string]string {
	return map[string]string{"big": heavy, "second": heavy, "third": others, "fourth": others, "small": others, "tiny": others}
}

func check(t *testing.T, got map[string]Place, want map[string]string) {
	t.Helper()
	for p, a := range want {
		if got[p].Account != a {
			t.Errorf("%s: want %s, got %s (all: %v)", p, a, got[p].Account, got)
		}
	}
}

func TestAnAccountWithAFiveHourLimitRunsBesideTheOneLostFirst(t *testing.T) {
	// w is lost in 14.7 h, a in 22.7 h but its 5-hour limit lets it fill only slowly: both work now
	got := Assign([]Account{ultra("w", 30, 14.7, 0), ultra("a", 12, 22.7, 5.6), ultra("g", 45, 21.6, 0)}, day(split("w", "a")), minRoom, now)
	check(t, got, split("w", "a"))
}

func TestWhenTheFirstIsFullItsWorkGoesToTheNextOneLost(t *testing.T) {
	got := Assign([]Account{ultra("w", 99, 5, 0), ultra("a", 50, 13, 5.6), ultra("g", 45, 12, 0)}, day(split("w", "a")), minRoom, now)
	check(t, got, split("g", "a"))
}

func TestAFreshWeekWaitsWhileRoomThatIsLostSoonerIsLeft(t *testing.T) {
	got := Assign([]Account{ultra("w", 0, 167.8, 0), ultra("a", 60, 7.8, 5.6), ultra("g", 70, 6.8, 0)}, day(split("w", "a")), minRoom, now)
	for p, at := range got {
		if at.Account == "w" {
			t.Errorf("%s is on the fresh week: %v", p, got)
		}
	}
	if got["big"].Account != "g" || !got["big"].Now {
		t.Errorf("the largest project moves to g at once: %v", got)
	}
}

func TestAFreshWeekIsUsedWhenNothingElseIsLeft(t *testing.T) {
	// a is at its 5-hour limit: it keeps its projects (their requests take a detour), and takes none
	got := Assign([]Account{ultra("w", 3, 165, 0), shut(ultra("a", 70, 5.5, 5.6)), ultra("g", 99, 123, 0)}, day(split("g", "a")), minRoom, now)
	check(t, got, split("w", "a"))
}

func TestAnAccountAtItsFiveHourLimitGetsItsWorkBackAfterIt(t *testing.T) {
	// everything went to w; a has a new window and needs 3 points an hour of its week
	got := Assign([]Account{ultra("w", 45, 12.9, 0), ultra("a", 35, 20.9, 5.6), ultra("g", 45, 19.9, 0)}, day(split("w", "w")), minRoom, now)
	load := 0.0
	for _, p := range day(nil) {
		if got[p.Key].Account == "a" {
			load += p.Pace
			if !got[p.Key].Now {
				t.Errorf("%s has to move at once: a cannot catch up later", p.Key)
			}
		} else if got[p.Key].Account != "w" {
			t.Errorf("%s: the rest stays on w: %v", p.Key, got)
		}
	}
	if load < 0.7*30 || load > 56 {
		t.Errorf("a needs 30 points an hour and can take 56, got %v: %v", load, got)
	}
}

func TestAnAccountWithAFiveHourLimitWithTimeLeftIsNotStartedYet(t *testing.T) {
	// a's 85 points need 15 h and there are 88: g, lost in 14 h, comes first
	got := Assign([]Account{ultra("w", 20, 80, 0), ultra("a", 15, 88, 5.6), ultra("g", 60, 14, 0)}, day(split("w", "a")), minRoom, now)
	check(t, got, split("g", "g"))
}

func TestASmallPlanTakesOnlyWorkThatFitsIt(t *testing.T) {
	small := Account{Key: "p", Due: now.Add(30 * time.Hour), Room: 99, Size: 1, PerHour: 5.6, Open: true}
	got := Assign([]Account{ultra("w", 20, 80, 0), small}, day(split("w", "w")), minRoom, now)
	check(t, got, map[string]string{"small": "p", "big": "w", "second": "w", "third": "w", "fourth": "w"})
}

func TestTooMuchWorkOnAFiveHourLimitIsTakenOff(t *testing.T) {
	got := Assign([]Account{ultra("w", 30, 14, 0), ultra("a", 12, 22, 5.6)}, day(split("a", "a")), minRoom, now)
	load := 0.0
	for _, p := range day(nil) {
		if got[p.Key].Account == "a" {
			load += p.Pace
		}
	}
	if load > 56*1.1 || load < 0.7*39 {
		t.Errorf("a can take 56 points an hour, got %v: %v", load, got)
	}
}

func TestAPlanCarriedOutPlansNothingNew(t *testing.T) {
	accounts := []Account{ultra("w", 45, 12.9, 0), ultra("a", 35, 20.9, 5.6), ultra("g", 45, 19.9, 0)}
	projects := day(split("w", "w"))
	first := Assign(accounts, projects, minRoom, now)
	for i := range projects {
		projects[i].Home = first[projects[i].Key].Account
	}
	for p, at := range Assign(accounts, projects, minRoom, now) {
		if at.Account != first[p].Account {
			t.Errorf("%s moves again: %s then %s", p, first[p].Account, at.Account)
		}
	}
}

func TestAPinnedProjectStaysAndCountsAsLoad(t *testing.T) {
	projects := day(split("w", "w"))
	projects[0].Home, projects[0].Pinned = "a", true // 30 points an hour: all a needs
	got := Assign([]Account{ultra("w", 45, 12.9, 0), ultra("a", 35, 20.9, 5.6)}, projects, minRoom, now)
	check(t, got, map[string]string{"second": "w", "third": "w", "fourth": "w"})
	if _, ok := got["big"]; ok {
		t.Errorf("a pinned project is not placed: %v", got)
	}
}

func TestAProjectMovesAtOnceOnlyWhenItsAccountCannotWait(t *testing.T) {
	far := Assign([]Account{ultra("w", 10, 100, 0), ultra("g", 10, 160, 0)}, day(split("g", "g")), minRoom, now)
	if far["big"].Account != "w" || far["big"].Now {
		t.Errorf("w has 100 h for 11 h of work: a running session keeps its cache: %v", far["big"])
	}
	near := Assign([]Account{ultra("w", 10, 20, 0), ultra("g", 10, 160, 0)}, day(split("g", "g")), minRoom, now)
	if near["big"].Account != "w" || !near["big"].Now {
		t.Errorf("w has 20 h for 11 h of work: %v", near["big"])
	}
}

func TestALittleRoomKeepsItsProjectsButTakesNoNewOne(t *testing.T) {
	got := Assign([]Account{ultra("w", 94, 5, 0), ultra("g", 10, 100, 0)}, day(split("w", "g")), minRoom, now)
	check(t, got, split("w", "g"))
}

func TestACooldownIsADetourNotAMove(t *testing.T) {
	got := Assign([]Account{shut(ultra("w", 30, 14, 0)), ultra("g", 10, 100, 0)}, day(split("w", "g")), minRoom, now)
	check(t, got, split("w", "g"))
}

func TestACooldownDoesNotStartAFiveHourAccount(t *testing.T) {
	got := Assign([]Account{shut(ultra("w", 30, 20, 0)), ultra("x", 12, 90, 5.6), ultra("g", 10, 120, 0)}, day(split("w", "w")), minRoom, now)
	check(t, got, split("w", "w"))
}

func TestTheLastRoomOfAnAccountIsSpent(t *testing.T) {
	// w has 8 points left and 8 hours; its one project stays, though x could use it
	one := []Project{{Key: "big", Home: "w", Pace: 30}}
	if got := Assign([]Account{ultra("w", 91, 8, 0), ultra("x", 12, 20, 5.6), ultra("g", 10, 100, 0)}, one, minRoom, now); got["big"].Account != "w" {
		t.Errorf("with another account open: %v", got)
	}
	if got := Assign([]Account{ultra("w", 91, 20, 0), ultra("x", 12, 100, 5.6)}, day(split("w", "w")), minRoom, now); got["big"].Account != "w" || got["tiny"].Account != "w" {
		t.Errorf("with no other account but one with a 5-hour limit: %v", got)
	}
}

func TestAProjectTakenOffAnOverloadedAccountMovesAtOnce(t *testing.T) {
	small := Account{Key: "p", Due: now.Add(20 * time.Hour), Room: 90, Size: 1, PerHour: 5.6, Open: true}
	got := Assign([]Account{ultra("w", 20, 100, 0), small}, day(split("p", "p")), minRoom, now)
	if got["big"].Account != "w" || !got["big"].Now {
		t.Errorf("the small plan cannot carry it: %v", got["big"])
	}
}

func TestResetsWithinAMinuteTieAndTheHomeStays(t *testing.T) {
	a, b := ultra("a", 10, 50, 0), ultra("b", 10, 50, 0)
	b.Due = b.Due.Add(20 * time.Second)
	check(t, Assign([]Account{a, b}, day(split("a", "b")), minRoom, now), split("a", "b"))
}

func TestWithOnlyFiveHourLimitsTheWorkIsSpreadByWhatTheyLetThrough(t *testing.T) {
	accounts := []Account{ultra("a", 10, 100, 5.6), ultra("b", 10, 150, 5.6)}
	projects := day(split("a", "a"))
	for round := 0; round < 3; round++ {
		load := map[string]float64{}
		got := Assign(accounts, projects, minRoom, now)
		for i, p := range projects {
			load[got[p.Key].Account] += p.Pace
			if round > 0 && got[p.Key].Account != p.Home {
				t.Errorf("round %d: %s moves again: %v", round, p.Key, got)
			}
			projects[i].Home = got[p.Key].Account
		}
		if load["a"] > 56*1.1 || load["a"] < 40 || load["b"] == 0 {
			t.Errorf("a is lost first and takes what its limit lets through, b the rest: %v", load)
		}
	}
}

func TestNoAccountLeavesEveryProjectWhereItIs(t *testing.T) {
	got := Assign([]Account{shut(ultra("w", 99, 5, 0)), ultra("g", 99, 5, 0)}, day(split("w", "g")), minRoom, now)
	check(t, got, split("w", "g"))
}

// Whatever the readings, a project is never put on an account that cannot take it while another can.
func TestNoProjectIsPutOnAnAccountThatCannotTakeIt(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 20000; i++ {
		var accounts []Account
		by := map[string]Account{}
		for _, key := range []string{"w", "a", "g", "p"} {
			a := Account{Key: key, Due: now.Add(time.Duration(r.Float64() * float64(168*time.Hour))), Room: []float64{0, 5, r.Float64() * 99, 99}[r.Intn(4)], Size: []float64{1, 10}[r.Intn(2)], PerHour: []float64{0, 4, 5.6}[r.Intn(3)], Open: r.Intn(4) > 0}
			accounts = append(accounts, a)
			by[key] = a
		}
		projects := day(nil)
		for j := range projects {
			projects[j].Home = []string{"w", "a", "g", "p", ""}[r.Intn(5)]
			projects[j].Pace *= r.Float64() * 2
		}
		got := Assign(accounts, projects, minRoom, now)
		for _, p := range projects {
			to, moved := by[got[p.Key].Account], got[p.Key].Account != p.Home
			if moved && (!to.Open || to.Room < minRoom) {
				t.Fatalf("%d: %s moved from %q to %+v", i, p.Key, p.Home, to)
			}
			if home := by[p.Home]; !moved && home.Room <= 0 {
				for _, a := range accounts {
					if a.Open && a.Room >= minRoom && a.PerHour == 0 {
						t.Fatalf("%d: %s stays on a full account while %s has room", i, p.Key, a.Key)
					}
				}
			}
		}
	}
}
