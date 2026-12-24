package config

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

const advisorPin = "advisor_pin: {model: claude-mythos-9-1}\n"

func TestTheAdvisorPinNamesAnExtraModelAndHasADefaultPrefix(t *testing.T) {
	cfg, err := Parse([]byte(extraBase + extraOne + advisorPin))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdvisorPin == nil || cfg.AdvisorPin.Model != "claude-mythos-9-1" || cfg.AdvisorPin.BetaPrefix != "advisor-tool-" {
		t.Fatalf("advisor pin = %+v", cfg.AdvisorPin)
	}
	cfg, err = Parse([]byte(extraBase + extraOne + "advisor_pin: {model: claude-mythos-9-1, beta_prefix: Advisor-Tool-2026}\n"))
	if err != nil || cfg.AdvisorPin.BetaPrefix != "advisor-tool-2026" {
		t.Fatalf("a given prefix is kept, in lower case: %+v %v", cfg.AdvisorPin, err)
	}
}

func TestNoAdvisorPinByDefault(t *testing.T) {
	cfg, err := Parse([]byte(extraBase + extraOne))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdvisorPin != nil {
		t.Fatalf("advisor pin = %+v", cfg.AdvisorPin)
	}
	if _, ok := cfg.AdvisorModel(map[string][]string{"Anthropic-Beta": {"advisor-tool-2026-03-01"}}); ok {
		t.Fatal("without an advisor pin no request is pinned by its beta")
	}
}

func TestTheAdvisorPinIsChecked(t *testing.T) {
	for _, bad := range []string{
		"advisor_pin: {model: claude-mythos-7-7}\n",                             // not an extra model
		"advisor_pin: {beta_prefix: advisor-tool-}\n",                           // no model
		"advisor_pin: {model: claude-mythos-9-1, beta_prefix: \"a b\"}\n",       // a space
		"advisor_pin: {model: claude-mythos-9-1, beta_prefix: \"x,advisor\"}\n", // a comma
	} {
		if _, err := Parse([]byte(extraBase + extraOne + bad)); err == nil || !strings.Contains(err.Error(), "advisor_pin") {
			t.Fatalf("%q must be refused, got %v", bad, err)
		}
	}
}

func TestTheAdvisorMarkerPinsARequestLikeTheBeta(t *testing.T) {
	cfg, err := Parse([]byte(extraBase + extraOne + advisorPin))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{AdvisorMarker, "x-cpa-balancer-advisor"} {
		if m, ok := cfg.AdvisorModel(map[string][]string{key: {MarkPinned}}); !ok || m.ID != "claude-mythos-9-1" {
			t.Fatalf("%s: got %+v %v", key, m, ok)
		}
	}
}

// advisorBodies is the corpus tools/sdkproof checks against CPA's own reading of a body (`cpa`: CPA
// finds an advisor tool in it). With a pin that accepts every model, the plugin marks (`marked`)
// every body CPA would, and fails closed on a body it cannot read as CPA does: invalid JSON,
// duplicate or escaped keys, an unexpected type, an advisor whose model it cannot read.
func TestTheAdvisorIsFoundInTheBodyWhereverCPAWouldFindIt(t *testing.T) {
	raw, err := os.ReadFile("../../tools/sdkproof/advisor_bodies.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name   string `json:"name"`
		Format string `json:"format"` // the client's format; empty is Claude's
		Body   string `json:"body"`
		CPA    bool   `json:"cpa"`
		Marked bool   `json:"marked"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) < 30 {
		t.Fatalf("corpus: %d cases, %v", len(cases), err)
	}
	for _, c := range cases {
		if c.CPA && !c.Marked {
			t.Fatalf("%s: the corpus must mark every body CPA enables the advisor for", c.Name)
		}
		if got := AdvisorInBody([]byte(c.Body), func(string) bool { return true }); got != c.Marked {
			t.Fatalf("%s: marked = %v, want %v", c.Name, got, c.Marked)
		}
	}
}

func TestTheAdvisorBetaIsFoundInAnyValueAndAnyCase(t *testing.T) {
	cfg, err := Parse([]byte(extraBase + extraOne + advisorPin))
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []map[string][]string{
		{"Anthropic-Beta": {"advisor-tool-2026-03-01"}},
		{"anthropic-beta": {"oauth-2025-04-20, Advisor-Tool-2026-03-01 ,fine-grained-tool-streaming-2025-05-14"}},
		{"ANTHROPIC-BETA": {"oauth-2025-04-20", "  ADVISOR-TOOL-2026-03-01"}},
	} {
		if m, ok := cfg.AdvisorModel(h); !ok || m.ID != "claude-mythos-9-1" {
			t.Fatalf("%v: got %+v %v", h, m, ok)
		}
	}
	for _, h := range []map[string][]string{
		nil,
		{"Anthropic-Beta": {"oauth-2025-04-20,fine-grained-tool-streaming-2025-05-14"}},
		{"Anthropic-Beta": {"x-advisor-tool-2026-03-01"}}, // the prefix starts a value, nowhere else
		{"X-Other": {"advisor-tool-2026-03-01"}},
	} {
		if _, ok := cfg.AdvisorModel(h); ok {
			t.Fatalf("%v must not match", h)
		}
	}
}

func pinnedConfig(t *testing.T) Config {
	t.Helper()
	cfg, err := Parse([]byte(extraBase + extraOne + advisorPin))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// advisorTool is a Messages API body whose advisor tool names model (a raw JSON value).
func advisorTool(model string) string {
	return `{"model":"claude-opus-5-5","tools":[{"type":"web_search_20250305"},{"type":"advisor_20260301","name":"advisor","model":` + model + `}]}`
}

// history is an assistant turn with advisor calls and their results, as Claude Code sends it back.
const history = `"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[` +
	`{"type":"server_tool_use","id":"srvtoolu_1","name":"advisor","input":{}},` +
	`{"type":"advisor_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"advisor_redacted_result","encrypted_content":"e"}},` +
	`{"type":"advisor_tool_result","tool_use_id":"srvtoolu_2","content":{"type":"advisor_result","text":"t"}},` +
	`{"type":"advisor_tool_result","tool_use_id":"srvtoolu_3","content":{"type":"advisor_tool_result_error","error_code":"x"}},` +
	`{"type":"text","text":"ok"}]}]`

func TestTheBodyPinsAnAdvisorOfThePinnedModel(t *testing.T) {
	cfg := pinnedConfig(t)
	for _, body := range []string{
		advisorTool(`"claude-mythos-9-1"`),
		advisorTool(`"Claude-Mythos-9-1"`),   // case, as the extra model's id is compared
		advisorTool(`" claude-mythos-9-1 "`), // spaces
		`{"tools":[{"type":"advisor_20260301","model":"claude-fable-5-2"},{"type":"advisor_20260301","model":"claude-mythos-9-1"}]}`,
		`{"model":"m","input":[{"type":"additional_tools","tools":[{"type":"advisor_20260301","name":"advisor","model":"claude-mythos-9-1"}]}]}`,
		`{"model":"m",` + history + `,"tools":[{"type":"advisor_20260301","name":"advisor","model":"claude-mythos-9-1"}]}`,
	} {
		if !cfg.PinnedAdvisorInBody([]byte(body)) {
			t.Fatalf("%s: want pinned", body)
		}
	}
}

func TestTheBodyDoesNotPinAnAdvisorOfAnotherModel(t *testing.T) {
	cfg := pinnedConfig(t)
	for _, body := range []string{
		advisorTool(`"claude-fable-5-2"`),
		advisorTool(`"claude-mythos-9-10"`), // another id that starts like it
		`{"model":"m","input":[{"type":"additional_tools","tools":[{"type":"advisor_20260301","name":"advisor","model":"claude-fable-5-2"}]}]}`,
		// earlier results of the pinned advisor do not pin: the tool in this request decides
		`{"model":"m",` + history + `,"tools":[{"type":"advisor_20260301","name":"advisor","model":"claude-fable-5-2"}]}`,
		`{"model":"m",` + history + `}`,
		// the beta alone selects no advisor model
		`{"model":"m","betas":["advisor-tool-2026-03-01"]}`,
		`{"model":"m"}`,
		``,
	} {
		if cfg.PinnedAdvisorInBody([]byte(body)) {
			t.Fatalf("%s: want not pinned", body)
		}
	}
}

func TestTheBodyPinsAnAdvisorWhoseModelCannotBeRead(t *testing.T) {
	cfg := pinnedConfig(t)
	for _, body := range []string{
		`{"tools":[{"type":"advisor_20260301","name":"advisor"}]}`, // no model
		advisorTool(`7`),    // not a string
		advisorTool(`null`), // null
		`{"tools":[{"type":"advisor_20260301","model":"claude-fable-5-2","model":"claude-mythos-9-1"}]}`, // twice
		`{"tools":[{"type":"advisor_20260301","\u006dodel":"claude-fable-5-2"}]}`,                        // an escaped name
		`{"messages":[{"role":"user","content":[{"type":"advisor_note","text":"x"}]}]}`,                  // an advisor_ type of unknown use
		`{"tools":[{"type":"advisor_20260301","model":"claude-fable-5-2"}]`,                              // invalid JSON
		`{"tools":{"type":"advisor_20260301","model":"claude-fable-5-2"}}`,                               // tools of another type
		`{"tools":[],"tools":[{"type":"advisor_20260301","model":"claude-fable-5-2"}]}`,                  // tools twice
	} {
		if !cfg.PinnedAdvisorInBody([]byte(body)) {
			t.Fatalf("%s: an advisor whose model cannot be read must stay pinned", body)
		}
	}
}

// CPA takes any object in tools whose type starts with advisor_ as the advisor tool, a result type
// too, so a result type is skipped only outside tools: in the turns.
func TestAnAdvisorResultTypeInToolsIsPinned(t *testing.T) {
	cfg := pinnedConfig(t)
	for _, kind := range []string{"advisor_tool_result", "advisor_result", "advisor_redacted_result", "advisor_tool_result_error"} {
		block := `{"type":"` + kind + `","name":"advisor","model":"claude-fable-5-2"}`
		for _, body := range []string{
			`{"tools":[` + block + `]}`,
			`{"model":"m","input":[{"type":"additional_tools","tools":[` + block + `]}]}`,
			`{"tools":[{"type":"namespace","name":"n","tools":[` + block + `]}]}`,
			`{"tool_choice":{"type":"allowed_tools","tools":[` + block + `]}}`,
		} {
			if !cfg.PinnedAdvisorInBody([]byte(body)) {
				t.Fatalf("%s: a result type in tools must be pinned", body)
			}
		}
		if body := `{"messages":[{"role":"assistant","content":[` + block + `]}]}`; cfg.PinnedAdvisorInBody([]byte(body)) {
			t.Fatalf("%s: a result type in the turns is not pinned", body)
		}
	}
}

func TestWithoutAnAdvisorPinNoBodyIsPinned(t *testing.T) {
	cfg, err := Parse([]byte(extraBase + extraOne))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PinnedAdvisorInBody([]byte(advisorTool(`"claude-mythos-9-1"`))) {
		t.Fatal("without advisor_pin no body is pinned")
	}
}

func TestTheInterceptorsVerdictDecidesOverTheBeta(t *testing.T) {
	cfg := pinnedConfig(t)
	beta := "oauth-2025-04-20,advisor-tool-2026-03-01"
	for _, h := range []map[string][]string{
		{"Anthropic-Beta": {beta}, AdvisorMarker: {MarkNotPinned}},
		{"anthropic-beta": {beta}, "x-cpa-balancer-advisor": {" " + MarkNotPinned + " "}},
		{AdvisorMarker: {MarkNotPinned}},
	} {
		if _, ok := cfg.AdvisorModel(h); ok {
			t.Fatalf("%v: the interceptor found no advisor of the pinned model, so the beta does not pin", h)
		}
	}
	for _, h := range []map[string][]string{
		{"Anthropic-Beta": {beta}, AdvisorMarker: {MarkPinned}},
		{AdvisorMarker: {MarkPinned}},
		{AdvisorMarker: {MarkNotPinned, MarkPinned}},     // the verdict pinned wins
		{"Anthropic-Beta": {beta}, AdvisorMarker: {"0"}}, // a client's value is no verdict
		{"Anthropic-Beta": {beta}},                       // no verdict (the interceptor did not run): the beta pins
	} {
		if _, ok := cfg.AdvisorModel(h); !ok {
			t.Fatalf("%v: want pinned", h)
		}
	}
}
