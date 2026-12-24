package engine

import (
	"testing"
	"time"
)

// A client names its project root, so it can fill the table with homes nobody uses; each counts as
// load. A home unused for two weeks goes: its week has reset since, so a session that returns is
// placed afresh either way.
func TestUnusedHomesAgeOut(t *testing.T) {
	day := 24 * time.Hour
	for _, mode := range []string{"apply", "shadow"} {
		cfg := testConfig(t)
		cfg.Mode = mode
		c := &clock{t0}
		e := New(cfg, newHost(), c.now, nil)
		e.st.SetHome("-work-old", W, t0.Add(-15*day))
		e.st.SetHome("-work-recent", W, t0.Add(-13*day))
		e.Tick()
		_, old := e.st.Affinity.Homes["-work-old"]
		if _, recent := e.st.Affinity.Homes["-work-recent"]; !recent {
			t.Fatalf("%s: a home used 13 days ago stays", mode)
		}
		// outside apply nothing places or touches a home, so nothing is judged unused
		if old != (mode == "shadow") {
			t.Fatalf("%s: home of 15 days ago present = %v", mode, old)
		}
	}
}
