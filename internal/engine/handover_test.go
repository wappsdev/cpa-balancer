package engine

import (
	"testing"
	"time"

	"github.com/wappsdev/cpa-balancer/internal/state"
)

// The next engine reads the state file while the running one still answers picks. What the running
// one learns meanwhile must be in the next one: a project's home, a new reading, a sent alert.
func TestWhatTheRunningEngineLearnsWhileTheNextIsBuiltIsKept(t *testing.T) {
	cfg := testConfig(t)
	h, c := newHost(), &clock{t0}
	running := New(cfg, h, c.now, nil)
	warm(running, t0, 30)
	running.save()
	next := New(cfg, h, c.now, nil) // built from the file

	// meanwhile
	req := pickRequest(Opus, W, G)
	req.Options.Headers = map[string][]string{"X-Claude-Code-Session-Id": {"11111111-2222-3333-4444-555555555555"}, "X-Wapps-Project-Root": {"/home/u/proj"}}
	home := running.Pick(req).AuthID
	running.OnUsage(usage(G, Opus, headers(99.5, 90, 30, 3, t0)))
	running.locked(func() { running.st.Account(W).LoginAlerted = true })

	next.Inherit(running)
	if got := next.st.Affinity.Homes[rootFolder]; got == nil || got.Account != home {
		t.Fatalf("home %+v, the running engine placed it on %s", got, home)
	}
	if !next.st.Accounts[W].LoginAlerted {
		t.Fatal("the sent alert is forgotten")
	}
	if got := pick(next, Opus, W, G).AuthID; got != W {
		t.Fatalf("G is full now; pick = %s", got)
	}
	running.Retire()
	next.save()
	saved, err := state.Load(cfg.StatePath)
	if err != nil || saved.Affinity.Homes[rootFolder] == nil || saved.Accounts[G].Headers["main"].Util != 99.5 {
		t.Fatalf("saved: %+v %v", saved, err)
	}
}

func TestAReplacedEngineWritesNothingOverItsSuccessor(t *testing.T) {
	cfg := testConfig(t)
	h, c := newHost(), &clock{t0}
	running := New(cfg, h, c.now, nil)
	warm(running, t0, 30)
	next := New(cfg, h, c.now, nil)

	// a write of the running engine is under way when the next one takes over
	started, release := make(chan struct{}), make(chan struct{})
	original := writeState
	block := true
	writeState = func(path string, data []byte) error {
		if block {
			block = false
			close(started)
			<-release
		}
		return original(path, data)
	}
	t.Cleanup(func() { writeState = original })
	old := make(chan struct{})
	go func() { defer close(old); running.save() }()
	<-started
	next.Inherit(running)
	changed := make(chan error, 1)
	go func() { changed <- next.SetHold("30m") }() // a change that saves at once
	select {                                       // it must wait for the write under way
	case err := <-changed:
		changed <- err
		t.Error("the new engine wrote while the older write was under way")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	<-old
	if err := <-changed; err != nil {
		t.Fatal(err)
	}
	// and a late change on the replaced engine is not written
	running.locked(func() { running.dirty = true })
	running.Retire()
	saved, err := state.Load(cfg.StatePath)
	if err != nil || saved.Affinity.HoldPins != "30m" {
		t.Fatalf("the older state landed last: %q %v", saved.Affinity.HoldPins, err)
	}
}
