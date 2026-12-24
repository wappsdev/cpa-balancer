package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/wappsdev/cpa-balancer/internal/config"
	"github.com/wappsdev/cpa-balancer/internal/engine"
	"github.com/wappsdev/cpa-balancer/internal/history"
)

// swapNewEngine makes the next engines be built by build, which gets the real constructor.
func swapNewEngine(t *testing.T, build func(real func() *engine.Engine) *engine.Engine) {
	t.Helper()
	original := newEngine
	newEngine = func(cfg config.Config, h engine.Host, now func() time.Time, rec *history.Recorder) *engine.Engine {
		return build(func() *engine.Engine { return original(cfg, h, now, rec) })
	}
	t.Cleanup(func() { newEngine = original })
}

// pickInBackground sends a pick and hands back its answer when it comes.
func pickInBackground() chan []byte {
	raw, _ := json.Marshal(pluginapi.SchedulerPickRequest{Providers: []string{"claude"}, Model: "m",
		Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "a.json"}, {ID: "b.json"}}})
	got := make(chan []byte, 1)
	go func() { got <- dispatch(pluginabi.MethodSchedulerPick, raw) }()
	return got
}

// An engine reads the state file and a week of history. The running one serves picks meanwhile.
func TestPicksAreAnsweredWhileTheNextEngineIsBuilt(t *testing.T) {
	first, next := extraConfig(t, ""), extraConfig(t, "mode: shadow\n")
	t.Cleanup(func() { shutdown(); ticks.Wait() })
	configureYAML(t, first)
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	swapNewEngine(t, func(real func() *engine.Engine) *engine.Engine { close(started); <-release; return real() })
	go func() { defer close(done); configureYAML(t, next) }()
	<-started
	select {
	case <-pickInBackground():
	case <-time.After(5 * time.Second):
		t.Error("a pick waits for the engine that is being built")
	}
	close(release)
	<-done
	if got := engineNow().Config().Mode; got != "shadow" {
		t.Fatalf("the built engine is installed: mode %q", got)
	}
}

// With no engine yet, CPA's own order would ignore every pin: a request waits for the first one.
func TestAPickWaitsForTheFirstEngine(t *testing.T) {
	noEngine(t)
	first := extraConfig(t, "")
	t.Cleanup(func() { shutdown(); ticks.Wait() })
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	swapNewEngine(t, func(real func() *engine.Engine) *engine.Engine { close(started); <-release; return real() })
	go func() { defer close(done); configureYAML(t, first) }()
	<-started
	got := pickInBackground()
	select {
	case raw := <-got:
		t.Errorf("answered before there was an engine: %s", raw)
		got <- raw
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	<-done
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting pick was never answered")
	}
}

func TestAPanicWhileAnEngineIsBuiltLeavesThePluginWorking(t *testing.T) {
	first, bad, next := extraConfig(t, ""), extraConfig(t, "mode: shadow\n"), extraConfig(t, "mode: shadow\n")
	t.Cleanup(func() { shutdown(); ticks.Wait() })
	configureYAML(t, first)
	running := engineNow()
	broken := true
	swapNewEngine(t, func(real func() *engine.Engine) *engine.Engine {
		if broken {
			panic("made up")
		}
		return real()
	})
	req, _ := json.Marshal(lifecycleRequest{ConfigYAML: []byte(bad)})
	dispatch(pluginabi.MethodPluginReconfigure, req)
	select {
	case <-pickInBackground():
	case <-time.After(5 * time.Second):
		t.Fatal("a panic in the build stops every pick")
	}
	if engineNow() != running {
		t.Fatal("the running engine stays")
	}
	// and the next good configuration is taken
	broken = false
	configured := make(chan struct{})
	go func() { defer close(configured); configureYAML(t, next) }()
	select {
	case <-configured:
	case <-time.After(5 * time.Second):
		t.Fatal("a panic in the build blocks the next configuration")
	}
}
