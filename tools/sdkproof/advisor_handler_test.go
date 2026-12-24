//go:build sdkproof

// This test runs inside a copy of the CLIProxyAPI module (see run.sh), through CPA's real request
// path: the API handler, the plugin host's request interceptors and scheduler, and the auth
// manager. It proves what the advisor pin relies on when the advisor is only in the body (CPA adds
// its beta after the pick):
//   - a header a before-auth request interceptor adds reaches the scheduler's pick;
//   - a scheduler reject ends the request with HTTP 500, and its reason is the error's message;
//   - an interceptor that ends the request itself answers the client with its status (429) and body;
//   - the interceptor's header replaces a client's header of the same name, so the scheduler sees
//     only the interceptor's verdict: "0" (not pinned) for a request with the advisor beta whose
//     advisor uses another model, even when the client sent the marker itself.
//
// An after-auth interceptor cannot remove that header again: the plugin host drops ClearHeaders on
// that path. The claude executor forwards only its own list of client headers, which the marker is
// not on (advisor_body_test.go proves it), so it never reaches the upstream.
//
// The interceptor and the scheduler here stand in for the plugin's: they follow the same rule.
package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/pluginhost"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	marker      = "X-Cpa-Balancer-Advisor"
	advisorText = "All accounts approved for the claude-proof-advisor advisor are unavailable; switch the advisor to another model (/advisor) to keep working"
)

// The plugin's two verdict values are drawn by its process; these stand for them.
const (
	markPinned    = "1.proof"
	markNotPinned = "0.proof"
)

// headersPin is the scheduler's rule: the verdict "pinned" pins, else the verdict "not pinned" does
// not; without a verdict (no marker, or one a client wrote) the advisor beta pins.
func headersPin(h http.Header) bool {
	switch values := h.Values(marker); {
	case slices.Contains(values, markPinned):
		return true
	case slices.Contains(values, markNotPinned):
		return false
	}
	return strings.Contains(strings.ToLower(h.Get("Anthropic-Beta")), "advisor-tool-")
}

// markInterceptor marks a body whose advisor_ tool uses claude-proof-advisor before the pick, or,
// while out is set, ends the request with 429 as the plugin does when no pinned account can take
// it. A request whose headers would pin it otherwise gets the verdict "0".
type markInterceptor struct{ out *bool }

func (m markInterceptor) InterceptRequestBeforeAuth(_ context.Context, req pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
	if strings.Contains(string(req.Body), `"type":"advisor_`) && strings.Contains(string(req.Body), `"model":"claude-proof-advisor"`) {
		if *m.out {
			return pluginapi.RequestInterceptResponse{Terminate: true, StatusCode: http.StatusTooManyRequests,
				ResponseHeaders: http.Header{"Content-Type": {"application/json"}},
				ResponseBody:    []byte(`{"type":"error","error":{"type":"rate_limit_error","message":"` + advisorText + `"}}`)}, nil
		}
		return pluginapi.RequestInterceptResponse{Headers: http.Header{marker: {markPinned}}}, nil
	}
	if headersPin(req.Headers) {
		return pluginapi.RequestInterceptResponse{Headers: http.Header{marker: {markNotPinned}}}, nil
	}
	return pluginapi.RequestInterceptResponse{}, nil
}

func (markInterceptor) InterceptRequestAfterAuth(context.Context, pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
	return pluginapi.RequestInterceptResponse{}, nil
}

// pinScheduler pins a request by headersPin to auth-b (or refuses it while out is set); any other to
// auth-a. It records whether each pick pinned, and the marker values it saw.
type pinScheduler struct {
	mu      sync.Mutex
	out     bool
	marked  []bool
	markers [][]string
}

func (s *pinScheduler) Pick(_ context.Context, req pluginapi.SchedulerPickRequest) (pluginapi.SchedulerPickResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	isMarked := headersPin(http.Header(req.Options.Headers))
	s.marked = append(s.marked, isMarked)
	s.markers = append(s.markers, http.Header(req.Options.Headers).Values(marker))
	if !isMarked {
		return pluginapi.SchedulerPickResponse{AuthID: "auth-a", Handled: true}, nil
	}
	if s.out {
		return pluginapi.SchedulerPickResponse{Handled: true, Reject: true, RejectCode: "extra_model_unavailable", RejectReason: advisorText}, nil
	}
	return pluginapi.SchedulerPickResponse{AuthID: "auth-b", Handled: true}, nil
}

// headerExecutor records the auth and the headers each call reached the executor with.
type headerExecutor struct {
	mu      sync.Mutex
	auths   []string
	markers []string
}

func (e *headerExecutor) record(auth *coreauth.Auth, opts cliproxyexecutor.Options) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.auths = append(e.auths, auth.ID)
	e.markers = append(e.markers, opts.Headers.Get(marker))
}
func (e *headerExecutor) Identifier() string { return "claude" }
func (e *headerExecutor) Execute(_ context.Context, auth *coreauth.Auth, _ cliproxyexecutor.Request, opts cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	e.record(auth, opts)
	return cliproxyexecutor.Response{Payload: []byte(`{}`)}, nil
}
func (e *headerExecutor) ExecuteStream(context.Context, *coreauth.Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	return nil, &coreauth.Error{Message: "not used"}
}
func (e *headerExecutor) Refresh(_ context.Context, a *coreauth.Auth) (*coreauth.Auth, error) {
	return a, nil
}
func (e *headerExecutor) CountTokens(context.Context, *coreauth.Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	return cliproxyexecutor.Response{}, &coreauth.Error{Message: "not used"}
}
func (e *headerExecutor) HttpRequest(context.Context, *coreauth.Auth, *http.Request) (*http.Response, error) {
	return nil, &coreauth.Error{Message: "not used"}
}
func (e *headerExecutor) take() (auths, markers []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	auths, markers, e.auths, e.markers = e.auths, e.markers, nil, nil
	return auths, markers
}

func TestProofAnAdvisorOnlyInTheBodyIsPinnedThroughTheHandler(t *testing.T) {
	const model = "claude-proof-handler-1"
	ctx := context.Background()
	host := pluginhost.New()
	sched := &pinScheduler{}
	interceptorOut := false
	host.RegisterPluginForTest("balancer", pluginapi.Plugin{
		Metadata:     pluginapi.Metadata{Name: "balancer", Version: "1.0.0"},
		Capabilities: pluginapi.Capabilities{RequestInterceptor: markInterceptor{out: &interceptorOut}, Scheduler: sched},
	})
	manager := coreauth.NewManager(nil, nil, nil)
	manager.SetPluginScheduler(host)
	exec := &headerExecutor{}
	manager.RegisterExecutor(exec)
	for _, id := range []string{"auth-a", "auth-b"} {
		if _, err := manager.Register(ctx, &coreauth.Auth{ID: id, Provider: "claude", Status: coreauth.StatusActive}); err != nil {
			t.Fatal(err)
		}
		registry.GetGlobalRegistry().RegisterClient(id, "claude", []*registry.ModelInfo{{ID: model}})
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(id) })
	}
	handler := handlers.NewBaseAPIHandlers(&sdkconfig.SDKConfig{}, manager)
	handler.SetPluginHost(host)
	// runWith sends body with the client's headers, which the handler reads from the gin context.
	runWith := func(body string, client http.Header) error {
		callCtx := ctx
		if client != nil {
			gin.SetMode(gin.TestMode)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			c.Request.Header = client.Clone()
			callCtx = context.WithValue(ctx, "gin", c)
		}
		_, _, errMsg := handler.ExecuteWithAuthManager(callCtx, "claude", model, []byte(body), "")
		if errMsg != nil {
			if interceptorOut {
				if errMsg.StatusCode != http.StatusTooManyRequests || !errMsg.DirectResponse || !strings.Contains(string(errMsg.Body), advisorText) {
					t.Fatalf("an interceptor's end answered %d %q, want 429 with its body", errMsg.StatusCode, errMsg.Body)
				}
				return &coreauth.Error{Message: string(errMsg.Body)} // CPA leaves Error nil for an interceptor's end
			}
			if errMsg.StatusCode != http.StatusInternalServerError {
				t.Fatalf("a scheduler reject answered HTTP %d, want 500 (the status a scheduler cannot set)", errMsg.StatusCode)
			}
			return errMsg.Error
		}
		return nil
	}
	run := func(body string) error { return runWith(body, nil) }

	advisorBody := `{"model":"` + model + `","tools":[{"type":"advisor_20260301","name":"advisor","model":"claude-proof-advisor"}],"messages":[]}`
	for i := 0; i < 2; i++ {
		if err := run(advisorBody); err != nil {
			t.Fatalf("a body with the advisor: %v", err)
		}
	}
	auths, _ := exec.take()
	if !slices.Equal(auths, []string{"auth-b", "auth-b"}) {
		t.Fatalf("a body with the advisor and no header was served by %v, want only auth-b", auths)
	}
	if !slices.Equal(sched.marked, []bool{true, true}) {
		t.Fatalf("the scheduler saw the marker %v, want it on every pick", sched.marked)
	}

	if err := run(`{"model":"` + model + `","messages":[]}`); err != nil {
		t.Fatalf("a body without the advisor: %v", err)
	}
	if auths, _ := exec.take(); !slices.Equal(auths, []string{"auth-a"}) {
		t.Fatalf("a body without the advisor was served by %v, want auth-a", auths)
	}

	// The advisor beta and the client's own marker, with an advisor of another model in the body:
	// the interceptor's verdict replaces the client's marker, so the request is not pinned. Then the
	// beta alone, with no advisor in the body: without the verdict the beta would pin it.
	client := http.Header{"Anthropic-Beta": {"oauth-2025-04-20,advisor-tool-2026-03-01"}, marker: {"1"}}
	otherBody := `{"model":"` + model + `","tools":[{"type":"advisor_20260301","name":"advisor","model":"claude-proof-other"}],"messages":[]}`
	for _, c := range []struct {
		name   string
		body   string
		client http.Header
	}{
		{"another advisor model with the beta and the client's marker", otherBody, client},
		{"the beta without an advisor in the body", `{"model":"` + model + `","messages":[]}`, http.Header{"Anthropic-Beta": client["Anthropic-Beta"]}},
	} {
		sched.markers = nil
		if err := runWith(c.body, c.client); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if auths, _ := exec.take(); !slices.Equal(auths, []string{"auth-a"}) {
			t.Fatalf("%s: served by %v, want auth-a", c.name, auths)
		}
		if len(sched.markers) != 1 || !slices.Equal(sched.markers[0], []string{markNotPinned}) {
			t.Fatalf("%s: the scheduler saw the marker %q, want only the verdict not pinned", c.name, sched.markers)
		}
	}

	sched.out = true
	err := run(advisorBody)
	if err == nil || !strings.Contains(err.Error(), advisorText) {
		t.Fatalf("with no pinned account the request ends with %v, want the scheduler's reason", err)
	}
	if auths, _ := exec.take(); len(auths) != 0 {
		t.Fatalf("a refused request reached %v", auths)
	}
	t.Logf("refusal: %v", err)

	interceptorOut = true
	if err := run(advisorBody); err == nil {
		t.Fatal("the interceptor's end did not end the request")
	}
	if auths, _ := exec.take(); len(auths) != 0 {
		t.Fatalf("a request the interceptor ended reached %v", auths)
	}
}
