package engine

import (
	"testing"
	"time"

	"github.com/wappsdev/cpa-balancer/internal/state"
)

// The state file is synced to disk, which can take a long while on a busy one. No pick waits for it.
func TestAPickIsAnsweredWhileTheStateIsWritten(t *testing.T) {
	cfg := testConfig(t)
	c := &clock{t0}
	e := New(cfg, newHost(), c.now, nil)
	warm(e, t0, 30)
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	original := writeState
	writeState = func(path string, data []byte) error { close(started); <-release; return original(path, data) }
	t.Cleanup(func() { writeState = original })
	go func() { defer close(done); e.save() }()
	<-started
	picked := make(chan string, 1)
	go func() { picked <- pick(e, Opus, W, G).AuthID }()
	select {
	case got := <-picked:
		if got != G {
			t.Errorf("pick = %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Error("a pick waits for the state file to be written")
	}
	close(release)
	<-done
	if saved, err := state.Load(cfg.StatePath); err != nil || len(saved.Accounts) != 2 {
		t.Fatalf("saved: %+v %v", saved, err)
	}
}
