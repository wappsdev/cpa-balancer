package engine

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/wappsdev/cpa-balancer/internal/config"
	"github.com/wappsdev/cpa-balancer/internal/state"
)

// dispatch and safeTick recover a panic and carry on. A lock taken without a deferred unlock would
// stay held after it, and every pick from then on would wait for ever. So every Lock of a mutex
// named mu is followed, as the next statement, by the deferred unlock.
func TestEveryLockOfTheEngineIsReleasedByDefer(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	// call is "x.mu.Lock" for a statement that calls it
	call := func(e ast.Expr) string {
		c, ok := e.(*ast.CallExpr)
		if !ok {
			return ""
		}
		return types.ExprString(c.Fun)
	}
	locks := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			block, ok := n.(*ast.BlockStmt)
			if !ok {
				return true
			}
			for i, s := range block.List {
				x, ok := s.(*ast.ExprStmt)
				if !ok {
					continue
				}
				fun := call(x.X)
				for _, lock := range []string{"Lock", "RLock"} {
					owner, ok := strings.CutSuffix(fun, ".mu."+lock)
					if !ok {
						continue
					}
					locks++
					want := owner + ".mu." + strings.Replace(lock, "Lock", "Unlock", 1)
					if i+1 < len(block.List) {
						if d, ok := block.List[i+1].(*ast.DeferStmt); ok && call(d.Call) == want {
							continue
						}
					}
					t.Errorf("%s: %s() without defer %s()", fset.Position(s.Pos()), fun, want)
				}
			}
			return true
		})
	}
	if locks == 0 {
		t.Fatal("found no lock: the check looks for the wrong thing")
	}
}

// Each case breaks the engine's memory so that one locked region panics, as a future bug would.
// After the panic is recovered the lock must be free and the next pick must answer.
func TestAPanicInALockedRegionLeavesTheNextPickWorking(t *testing.T) {
	nilAccount := func(e *Engine) { e.st.Accounts[W] = nil }
	nilState := func(e *Engine) { e.st = nil }
	unlisted := func(h *fakeHost) { h.files = nil }
	later := t0.Add(24 * time.Hour)
	for _, c := range []struct {
		name  string
		host  func(*fakeHost)
		spoil func(*Engine)
		run   func(*Engine)
	}{
		{"tick, the failed-login notice", nil, nilAccount, func(e *Engine) { e.alertLogins() }},
		{"tick, re-deciding", unlisted, nilAccount, func(e *Engine) { e.Tick() }},
		{"tick, a probe's result", nil, nilAccount, func(e *Engine) { e.probeDue(t0, nil) }},
		{"tick, the anchor targets", nil, nilAccount, func(e *Engine) { e.anchorIdle(t0) }},
		{"tick, the projects' paces", nil, nilAccount, func(e *Engine) { e.readPaces(t0) }},
		{"recheck", unlisted, nilAccount, func(e *Engine) { e.Recheck("") }},
		{"a reset right from the page", nil, nilAccount, func(e *Engine) { _ = e.SetRight(W, &later) }},
		{"a hold from the page", nil, nilState, func(e *Engine) { _ = e.SetHold("10m") }},
		{"a pin from the page", nil, nilState, func(e *Engine) { _ = e.SetPin(state.PinFolder, "-work-alpha", W) }},
		{"looking up the homes", nil, nilState, func(e *Engine) { e.knowHomes() }},
		{"a pick of an extra model", nil, nilState, func(e *Engine) {
			req := pickRequest(Extra, W, G)
			req.Options.Headers = map[string][]string{"X-Claude-Code-Session-Id": {"11111111-2222-3333-4444-555555555555"}}
			e.Pick(req)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHost()
			if c.host != nil {
				c.host(h)
			}
			cfg := testConfig(t)
			cfg.ExtraModels = []config.ExtraModel{{ID: Extra, Accounts: []string{G}, ContextLength: 1000, MaxCompletionTokens: 100}}
			clk := &clock{t0}
			e := New(cfg, h, clk.now, nil)
			e.refreshCredentials()
			good, account := e.st, e.st.Accounts[W]
			c.spoil(e)
			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("the case no longer panics: it tests nothing")
					}
				}()
				c.run(e)
			}()
			if !e.mu.TryLock() {
				t.Fatal("the lock is still held after the panic")
			}
			e.st = good
			e.st.Accounts[W] = account
			e.mu.Unlock()
			if got := pick(e, Opus, W, G); !got.Handled {
				t.Fatalf("pick = %+v", got)
			}
		})
	}
}

func TestAStateFileWithANullAccountStartsAndPicks(t *testing.T) {
	cfg := testConfig(t)
	if err := os.WriteFile(cfg.StatePath, []byte(`{"accounts":{"`+W+`":null}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	clk := &clock{t0}
	e := New(cfg, newHost(), clk.now, nil)
	warm(e, t0, 30)
	if got := pick(e, Opus, W, G); got.AuthID != G {
		t.Fatalf("pick = %+v", got)
	}
}

func pickRequest(model string, ids ...string) pluginapi.SchedulerPickRequest {
	req := pluginapi.SchedulerPickRequest{Providers: []string{"claude"}, Model: model}
	for _, id := range ids {
		req.Candidates = append(req.Candidates, pluginapi.SchedulerAuthCandidate{ID: id, Provider: "claude"})
	}
	return req
}
