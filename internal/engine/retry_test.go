package engine

import (
	"net/http"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestAnAnchorsRetryAfterIsBounded(t *testing.T) {
	c := &clock{t0}
	h := newHost()
	h.probeBody["tok-w-secret"] = idleProbe
	h.execResp = pluginapi.HostModelExecutionResponse{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": {"315360000"}}}
	e := New(testConfig(t), h, c.now, nil)
	e.OnUsage(usage(G, Opus, headers(52, 90, 30, 3, t0)))
	fableProbe(e, G, 0, 90, t0)
	e.Tick()
	if len(h.execs) != 1 {
		t.Fatalf("expected one anchor, got %d", len(h.execs))
	}
	if got := e.st.Accounts[W].AnchorRetryAfter.Sub(t0); got != time.Hour {
		t.Fatalf("the anchor waits %v, want 1h", got)
	}
}
