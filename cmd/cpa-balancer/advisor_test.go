package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/wappsdev/cpa-balancer/internal/config"
	"github.com/wappsdev/cpa-balancer/internal/engine"
)

const (
	advisorBody      = `{"model":"claude-opus-5-5","tools":[{"type":"advisor_20260301","name":"advisor","model":"claude-mythos-9-1"}]}`
	otherAdvisorBody = `{"model":"claude-opus-5-5","tools":[{"type":"advisor_20260301","name":"advisor","model":"claude-fable-5-2"}]}`
)

func interceptBeforeVia(t *testing.T, body string, headers map[string][]string) pluginapi.RequestInterceptResponse {
	t.Helper()
	raw, _ := json.Marshal(pluginapi.RequestInterceptRequest{Model: "claude-opus-5-5", Headers: headers, Body: []byte(body)})
	return envelope[pluginapi.RequestInterceptResponse](t, dispatch(pluginabi.MethodRequestInterceptBefore, raw))
}

// noEngine runs the rest of a test as if no configuration had ever been accepted.
func noEngine(t *testing.T) {
	mu.Lock()
	previous := current
	current = nil
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		current = previous
		mu.Unlock()
	})
}

func TestThePluginDeclaresTheRequestInterceptor(t *testing.T) {
	req, _ := json.Marshal(lifecycleRequest{ConfigYAML: []byte(extraConfig(t, ""))})
	got := envelope[struct {
		Capabilities map[string]bool `json:"capabilities"`
	}](t, configure(req))
	t.Cleanup(func() { shutdown(); ticks.Wait() })
	if !got.Capabilities["request_interceptor"] {
		t.Fatalf("capabilities = %v", got.Capabilities)
	}
}

func TestTheInterceptorMarksARequestWhoseBodyCarriesTheAdvisor(t *testing.T) {
	configureYAML(t, extraConfig(t, extraYAML+"advisor_pin: {model: claude-mythos-9-1}\n"))
	t.Cleanup(func() { shutdown(); ticks.Wait() })
	got := interceptBeforeVia(t, advisorBody, map[string][]string{"Content-Type": {"application/json"}})
	if !slices.Equal(got.Headers[config.AdvisorMarker], []string{config.MarkPinned}) || got.Terminate || len(got.Body) != 0 {
		t.Fatalf("response = %+v, want the marker and nothing else", got)
	}
	for _, body := range []string{
		`{"model":"claude-opus-5-5","tools":[{"type":"web_search_20250305"}]}`,
		`{"model":"claude-opus-5-5","betas":["advisor-tool-2026-03-01"]}`, // the beta alone selects no advisor model
	} {
		if got := interceptBeforeVia(t, body, nil); len(got.Headers) != 0 || len(got.ClearHeaders) != 0 {
			t.Fatalf("%s: a request without the advisor is left as it is: %+v", body, got)
		}
	}
	// the marker pins the request: the advisor's account takes it
	raw, _ := json.Marshal(pluginapi.SchedulerPickRequest{Providers: []string{"claude"}, Model: "m",
		Options:    pluginapi.SchedulerOptions{Headers: map[string][]string{config.AdvisorMarker: {config.MarkPinned}}},
		Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "a.json", Provider: "claude"}, {ID: "b.json", Provider: "claude"}}})
	if got := envelope[pluginapi.SchedulerPickResponse](t, dispatch(pluginabi.MethodSchedulerPick, raw)); got.AuthID != "b.json" {
		t.Fatalf("a marked request = %+v, want the advisor's account", got)
	}
}

func TestTheInterceptorLeavesRequestsAloneWithoutAnAdvisorPin(t *testing.T) {
	configureYAML(t, extraConfig(t, extraYAML))
	t.Cleanup(func() { shutdown(); ticks.Wait() })
	if got := interceptBeforeVia(t, advisorBody, nil); len(got.Headers) != 0 {
		t.Fatalf("without advisor_pin nothing changes: %+v", got)
	}
}

func TestTheInterceptorChangesNothingAfterThePick(t *testing.T) {
	configureYAML(t, extraConfig(t, extraYAML+"advisor_pin: {model: claude-mythos-9-1}\n"))
	t.Cleanup(func() { shutdown(); ticks.Wait() })
	raw, _ := json.Marshal(pluginapi.RequestInterceptRequest{Model: "claude-opus-5-5", Headers: map[string][]string{config.AdvisorMarker: {config.MarkPinned}}, Body: []byte(advisorBody)})
	got := envelope[pluginapi.RequestInterceptResponse](t, dispatch(pluginabi.MethodRequestInterceptAfter, raw))
	if len(got.Headers) != 0 || len(got.ClearHeaders) != 0 || len(got.Body) != 0 || got.Terminate {
		t.Fatalf("after the pick = %+v, want no change", got)
	}
}

func TestWithoutAnEngineARequestWithTheAdvisorIsRefused(t *testing.T) {
	noEngine(t)
	if got := interceptBeforeVia(t, advisorBody, nil); len(got.Headers[config.AdvisorMarker]) != 1 {
		t.Fatalf("with no configuration the default rule marks the request: %+v", got)
	}
	pick := func(headers map[string][]string) pluginapi.SchedulerPickResponse {
		raw, _ := json.Marshal(pluginapi.SchedulerPickRequest{Providers: []string{"claude"}, Model: "m",
			Options:    pluginapi.SchedulerOptions{Headers: headers},
			Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "a.json", Provider: "claude"}}})
		return envelope[pluginapi.SchedulerPickResponse](t, dispatch(pluginabi.MethodSchedulerPick, raw))
	}
	for _, h := range []map[string][]string{{"Anthropic-Beta": {"oauth-2025-04-20,advisor-tool-2026-03-01"}}, {config.AdvisorMarker: {config.MarkPinned}}} {
		if got := pick(h); !got.Handled || !got.Reject || got.RejectCode != engine.ExtraModelUnavailable || got.DelegateBuiltin != "" {
			t.Fatalf("%v: pick = %+v, want a refusal", h, got)
		}
	}
	if got := pick(nil); got.Reject || got.DelegateBuiltin != pluginapi.SchedulerBuiltinFillFirst {
		t.Fatalf("any other request goes to CPA's order: %+v", got)
	}
	// the beta with no advisor in the body: the interceptor's verdict lets it through
	beta := "advisor-tool-2026-03-01"
	got := interceptBeforeVia(t, `{"model":"m"}`, map[string][]string{"Anthropic-Beta": {beta}})
	if !slices.Equal(got.Headers[config.AdvisorMarker], []string{config.MarkNotPinned}) {
		t.Fatalf("the verdict for the beta alone: %+v", got)
	}
	if got := pick(map[string][]string{"Anthropic-Beta": {beta}, config.AdvisorMarker: {config.MarkNotPinned}}); got.Reject {
		t.Fatalf("with the verdict not pinned the request goes to CPA's order: %+v", got)
	}
}

func TestTheInterceptorEndsAnAdvisorRequestNoPinnedAccountCanTake(t *testing.T) {
	affinitySetup(t, extraYAML+"advisor_pin: {model: claude-mythos-9-1}\n")
	usageVia(t, "b.json", 99) // the advisor's only account is at its final cap
	got := interceptBeforeVia(t, advisorBody, nil)
	if !got.Terminate || got.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("response = %+v, want a 429 that ends the request", got)
	}
	var body struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(got.ResponseBody, &body); err != nil || body.Type != "error" || body.Error.Type != "rate_limit_error" ||
		!strings.Contains(body.Error.Message, "advisor are unavailable until ") ||
		!strings.Contains(body.Error.Message, "switch the advisor to another model (/advisor) to keep working") || got.ResponseHeaders.Get("Content-Type") != "application/json" {
		t.Fatalf("an Anthropic error body with the message: %s %+v %v", got.ResponseBody, got.ResponseHeaders, err)
	}
	// the beta in the header with no advisor in the body is not pinned: served, and given the verdict
	beta := map[string][]string{"Anthropic-Beta": {"advisor-tool-2026-03-01"}}
	if got := interceptBeforeVia(t, `{"model":"m"}`, beta); got.Terminate || !slices.Equal(got.Headers[config.AdvisorMarker], []string{config.MarkNotPinned}) {
		t.Fatalf("a request with only the beta: %+v", got)
	}
	// nor is an advisor of another model, while the pinned advisor's accounts are out
	if got := interceptBeforeVia(t, otherAdvisorBody, beta); got.Terminate || !slices.Equal(got.Headers[config.AdvisorMarker], []string{config.MarkNotPinned}) {
		t.Fatalf("a request with another advisor: %+v", got)
	}
	// CPA's own pin is the scheduler's to answer
	raw, _ := json.Marshal(pluginapi.RequestInterceptRequest{Model: "m", Body: []byte(advisorBody), Metadata: map[string]any{"pinned_auth_id": "b.json"}})
	if got := envelope[pluginapi.RequestInterceptResponse](t, dispatch(pluginabi.MethodRequestInterceptBefore, raw)); got.Terminate {
		t.Fatalf("with CPA's pin the interceptor only marks: %+v", got)
	}
	usageVia(t, "b.json", 50)
	if got := interceptBeforeVia(t, advisorBody, nil); got.Terminate || len(got.Headers[config.AdvisorMarker]) != 1 {
		t.Fatalf("with room the request is only marked: %+v", got)
	}
	if got := interceptBeforeVia(t, `{"model":"m"}`, nil); got.Terminate || len(got.Headers) != 0 {
		t.Fatalf("another request is left alone: %+v", got)
	}
}

// pickVia sends a pick with headers, offering candidates.
func pickVia(t *testing.T, headers map[string][]string, candidates ...string) pluginapi.SchedulerPickResponse {
	t.Helper()
	r := pluginapi.SchedulerPickRequest{Providers: []string{"claude"}, Model: "m", Options: pluginapi.SchedulerOptions{Headers: headers}}
	for _, c := range candidates {
		r.Candidates = append(r.Candidates, pluginapi.SchedulerAuthCandidate{ID: c, Provider: "claude"})
	}
	raw, _ := json.Marshal(r)
	return envelope[pluginapi.SchedulerPickResponse](t, dispatch(pluginabi.MethodSchedulerPick, raw))
}

// interceptThenPick runs a request as CPA does: the interceptor before the pick, its headers
// replacing the request's of the same name, then the pick among a.json only (b.json, the pinned
// advisor's account, is not offered).
func interceptThenPick(t *testing.T, body string, headers map[string][]string) pluginapi.SchedulerPickResponse {
	t.Helper()
	got := interceptBeforeVia(t, body, headers)
	if got.Terminate {
		t.Fatalf("%s: the interceptor ended the request: %s", body, got.ResponseBody)
	}
	merged := http.Header{}
	for k, v := range headers {
		merged[http.CanonicalHeaderKey(k)] = v
	}
	for k, v := range got.Headers {
		merged[http.CanonicalHeaderKey(k)] = v
	}
	return pickVia(t, merged, "a.json")
}

func TestARequestWhoseAdvisorUsesAnotherModelGetsANormalAccount(t *testing.T) {
	affinitySetup(t, extraYAML+"advisor_pin: {model: claude-mythos-9-1}\n")
	usageVia(t, "a.json", 10)
	usageVia(t, "b.json", 50)
	beta := map[string][]string{"Anthropic-Beta": {"oauth-2025-04-20,advisor-tool-2026-03-01"}}
	for _, c := range []struct {
		name    string
		body    string
		headers map[string][]string
	}{
		{"another advisor model, with the beta", otherAdvisorBody, beta},
		{"another advisor model, only in the body", otherAdvisorBody, nil},
		{"the beta without an advisor in the body", `{"model":"claude-opus-5-5"}`, beta},
		{"a client's own marker", otherAdvisorBody, map[string][]string{config.AdvisorMarker: {"1"}}},
	} {
		if got := interceptThenPick(t, c.body, c.headers); got.AuthID != "a.json" || got.Reject {
			t.Fatalf("%s: pick = %+v, want a.json", c.name, got)
		}
	}
	for _, c := range []struct{ name, body string }{
		{"the pinned advisor", advisorBody},
		{"an advisor without a model", `{"tools":[{"type":"advisor_20260301","name":"advisor"}]}`},
		{"a body that is not JSON", `{"tools":[{"type":"advisor_20260301","model":"claude-fable-5-2"}]`},
	} {
		if got := interceptThenPick(t, c.body, beta); !got.Reject || got.RejectCode != engine.ExtraModelUnavailable ||
			!strings.Contains(got.RejectReason, "(/advisor)") {
			t.Fatalf("%s: pick = %+v, want it pinned to b.json and refused as b.json is not offered", c.name, got)
		}
	}
}
