package usage

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wappsdev/cpa-balancer/internal/engine"
	"github.com/wappsdev/cpa-balancer/internal/history"
	"github.com/wappsdev/cpa-balancer/internal/outlook"
	"github.com/wappsdev/cpa-balancer/internal/quota"
)

var now = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

const (
	fileA = "claude-alpha@example.com.json"
	fileB = "claude-beta@example.com.json"
)

func in(hours float64) *time.Time {
	at := now.Add(time.Duration(hours * float64(time.Hour)))
	return &at
}

func points(values ...float64) []*float64 {
	out := make([]*float64, len(values))
	for i := range values {
		if values[i] >= 0 {
			out[i] = &values[i]
		}
	}
	return out
}

func status() engine.View {
	return engine.View{
		GeneratedAt: now, FinalCap: 98,
		Accounts: []engine.AccountView{
			{AuthFile: fileA, Name: "alpha", FiveHour: true, ResetRight: in(24),
				Caps: map[quota.Bucket]float64{quota.Main: 60, quota.Session: 90},
				Readings: quota.Readings{
					quota.Main:    {Util: 50, ResetsAt: in(68)},
					quota.Session: {Util: 40, ResetsAt: in(3)},
				}},
			{AuthFile: fileB, Name: "beta", Unavailable: true, UnavailableReason: "beta@example.com signed out",
				ResetRight: in(-1),
				Readings: quota.Readings{
					quota.Main:    {Util: 80, ResetsAt: in(-1)},
					quota.Session: {Util: 10, ResetsAt: in(1)},
				}},
		},
		LiveProjects: []engine.LiveProject{
			{Project: "-srv-shop", Current: fileA},
			{Project: "-srv-site", Current: fileA},
			{Project: "-srv-blog", Current: fileA},
		},
		Affinity: &engine.AffinityView{
			Homes: []engine.HomeView{
				{Project: "-srv-site", Account: fileB},
				{Project: "-srv-blog", Account: fileA},
				{Project: "-srv-old", Account: fileA},
			},
			FolderPins: []engine.PinView{{Key: "-srv-blog", Account: fileB}},
			Names:      map[string]string{"-srv-shop": "shop", "-srv-site": "site", "-srv-blog": "blog"},
			ProjectOf: map[string]string{"-srv-shop": "-srv-shop", "-wt-shop-fix": "-srv-shop",
				"-wt-shop-ab": "-srv-shop"},
		},
	}
}

func TestEachAccountHasItsWindowsAndPace(t *testing.T) {
	day := history.Series{Step: 3600, Accounts: map[string]*history.AccountSeries{
		fileA: {Main: points(30, 35, -1, 40, 50)}, // 20 points in 4 hours
	}}
	v := Build(status(), day, nil, now)
	alpha, beta := v.Accounts[0], v.Accounts[1]
	if alpha.Provider != "claude" || alpha.Name != "alpha" || alpha.Held || !beta.Held {
		t.Fatalf("%+v", v.Accounts)
	}
	week, five := alpha.Windows[0], alpha.Windows[1]
	// the cap that ends the account's work, not the one its reserve holds now
	if week.Minutes != 10080 || week.Used != 50 || week.Cap != 98 || !week.Ends.Equal(*in(68)) || *week.PerHour != 5 {
		t.Errorf("week %+v", week)
	}
	// no history of the 5 hours: 40 in the first 2 of 5
	if five.Minutes != 300 || five.Cap != 90 || *five.PerHour != 20 {
		t.Errorf("five %+v", five)
	}
	// a week that is over holds nothing, and a plan without a 5-hour limit has no such window
	if len(beta.Windows) != 1 || beta.Windows[0].Used != 0 || beta.Windows[0].Ends != nil || beta.Windows[0].PerHour != nil {
		t.Errorf("beta %+v", beta.Windows)
	}
	if alpha.ResetRight == nil || beta.ResetRight != nil {
		t.Error("a reset right counts until it ends")
	}
}

func TestWithoutHistoryTheWindowSoFarGivesThePace(t *testing.T) {
	week := Build(status(), history.Series{}, nil, now).Accounts[0].Windows[0]
	if want := 50.0 / 100; math.Abs(*week.PerHour-want) > 1e-9 { // 168-68 hours have passed
		t.Errorf("pace %v, want %v", *week.PerHour, want)
	}
	young := windowOf(quota.Reading{Util: 3, ResetsAt: in(167)}, weekMinutes, 98, now)
	if young.PerHour != nil {
		t.Errorf("a window an hour old told a pace: %v", *young.PerHour)
	}
}

func TestAPaceCountsWhatRoseAndNotTheReset(t *testing.T) {
	for name, c := range map[string]struct {
		points []*float64
		want   float64
		ok     bool
	}{
		"a reset and a correction": {points(80, 90, 89, 90, 2, 6, 6, 6), 2, true}, // 10 and 4 in 7 hours
		"idle":                     {points(5, 5, 5), 0, true},
		"too short":                {points(80, 90), 0, false},
		"nothing known":            {points(-1, -1), 0, false},
		"no points":                {nil, 0, false},
	} {
		if got, ok := paceOf(c.points, time.Hour); got != c.want || ok != c.ok {
			t.Errorf("%s: %v, %v", name, got, ok)
		}
	}
}

func TestAProjectIsWhereItIsPinnedElseAtHomeElseWhereItWasServed(t *testing.T) {
	v := Build(status(), history.Series{}, nil, now)
	want := []Project{
		{Name: "shop", Active: true, Folders: []string{"-srv-shop", "-wt-shop-ab", "-wt-shop-fix"}},
		{Name: "-srv-old", Folders: []string{"-srv-old"}},
	}
	if got := v.Accounts[0].Projects; !reflect.DeepEqual(got, want) {
		t.Errorf("alpha: %+v", got)
	}
	names := []string{}
	for _, p := range v.Accounts[1].Projects {
		names = append(names, p.Name)
	}
	if !reflect.DeepEqual(names, []string{"blog", "site"}) {
		t.Errorf("beta: %v", names)
	}
}

func TestTheLookAheadIsOfAllAccountsTogether(t *testing.T) {
	both := &outlook.Both{Week: &outlook.Outlook{Percent: 65, Verdict: "out", RunsOut: in(20),
		Dry: &outlook.Dry{Refill: "beta", At: *in(30)}},
		FiveHour: &outlook.Outlook{Percent: 25, Verdict: "lasts"}}
	got := Build(status(), history.Series{}, both, now).Ahead
	want := []Ahead{
		{Provider: "claude", Minutes: 10080, Used: 65, Verdict: "out", RunsOut: in(20), Refill: "beta", RefillAt: in(30)},
		{Provider: "claude", Minutes: 300, Used: 25, Verdict: "lasts"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}

func TestNoAddressAndNoReasonIsInIt(t *testing.T) {
	body, err := json.Marshal(Build(status(), history.Series{}, nil, now))
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []string{"@", "example.com", ".json", "signed out"} {
		if strings.Contains(string(body), hidden) {
			t.Errorf("%q is in %s", hidden, body)
		}
	}
	// lists are lists, also when they are empty
	empty, _ := json.Marshal(Build(engine.View{GeneratedAt: now}, history.Series{}, nil, now))
	if want := `{"generated_at":"2026-12-01T10:00:00Z","accounts":[],"ahead":[]}`; string(empty) != want {
		t.Errorf("%s", empty)
	}
}
