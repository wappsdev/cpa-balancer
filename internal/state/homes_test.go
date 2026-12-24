package state

import (
	"fmt"
	"testing"
	"time"
)

// Homes whose last use is later than now (a clock set back, an edited file) must not push out the
// home that is being placed: the next line writes to it.
func TestAPlacedHomeIsNeverTheOneEvicted(t *testing.T) {
	s := New()
	for i := range MaxHomes {
		s.SetHome(fmt.Sprintf("-work-%d", i), "a.json", now.Add(time.Hour))
	}
	s.PlaceHome("-work-new", "b.json", &Fill{Room: 5}, now)
	if h := s.Affinity.Homes["-work-new"]; h == nil || h.Account != "b.json" || h.Fill == nil {
		t.Fatalf("placed home: %+v", h)
	}
	if len(s.Affinity.Homes) != MaxHomes {
		t.Fatalf("homes: %d", len(s.Affinity.Homes))
	}
}
