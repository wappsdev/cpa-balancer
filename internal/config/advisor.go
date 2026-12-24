package config

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/tidwall/gjson"
)

// DefaultAdvisorBeta starts the anthropic-beta value Claude Code sends with a request that carries
// the advisor tool.
const DefaultAdvisorBeta = "advisor-tool-"

// AdvisorPin pins the requests whose advisor tool uses an extra model to that model's accounts.
// Claude Code sends the advisor inside the main request, as a server-side tool with its own model,
// and the advisor runs on the account that serves the request. The scheduler never sees the body,
// so the plugin's request interceptor reads the advisor's model there and gives the scheduler its
// verdict in AdvisorMarker. A request with the pinned advisor goes to the extra model's accounts or
// is refused, like the extra model itself; a request whose advisor uses another model is placed as
// any other.
type AdvisorPin struct {
	// Model is the id of the extra model the advisor uses; its accounts serve the request.
	Model string `yaml:"model" json:"model"`
	// BetaPrefix starts the anthropic-beta value that turns the advisor on; DefaultAdvisorBeta if
	// empty. It pins a request only when the interceptor gave no verdict.
	BetaPrefix string `yaml:"beta_prefix,omitempty" json:"beta_prefix,omitempty"`
}

var betaPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// normalizeAdvisorPin fills in the default prefix and keeps it in lower case, as it is compared.
func (c *Config) normalizeAdvisorPin() {
	if p := c.AdvisorPin; p != nil {
		p.BetaPrefix = strings.ToLower(strings.TrimSpace(p.BetaPrefix))
		if p.BetaPrefix == "" {
			p.BetaPrefix = DefaultAdvisorBeta
		}
	}
}

func (c Config) validateAdvisorPin() error {
	p := c.AdvisorPin
	if p == nil {
		return nil
	}
	if !betaPattern.MatchString(p.BetaPrefix) {
		return fmt.Errorf("advisor_pin: beta_prefix must be one beta name or its start, got %q", p.BetaPrefix)
	}
	for _, m := range c.ExtraModels {
		if m.ID == p.Model {
			return nil
		}
	}
	return fmt.Errorf("advisor_pin: model must be the id of one of the extra_models, got %q", p.Model)
}

// AdvisorMarker is the header the plugin's request interceptor sets, before an account is chosen,
// to its verdict on the body: MarkPinned when the body carries the pinned advisor (or an advisor
// whose model it cannot read), MarkNotPinned when the request carries the advisor beta (or a marker
// a client sent) but no advisor of the pinned model. CPA adds the advisor beta itself, after the
// pick, when the body declares an advisor tool, so without the marker such a request would pass
// the pin. CPA's plugin host replaces a header of the same name with the interceptor's, so a client
// cannot set the verdict while the interceptor runs; when it does not run, the header holds what
// the client wrote, and that is no verdict, as only the process knows its values. The marker stays
// in the request's headers (CPA's plugin host drops an after-auth interceptor's ClearHeaders), but
// CPA's claude executor forwards only its own list of client headers, so it never reaches the
// upstream.
const AdvisorMarker = "X-Cpa-Balancer-Advisor"

// The values of AdvisorMarker that are a verdict, drawn anew by each process.
var MarkPinned, MarkNotPinned = verdictValues()

func verdictValues() (pinned, not string) {
	nonce := rand.Text()
	return "1." + nonce, "0." + nonce
}

// AdvisorModel is the extra model whose accounts a request must use because it carries the pinned
// advisor. See AdvisorRequested.
func (c Config) AdvisorModel(headers map[string][]string) (ExtraModel, bool) {
	p := c.AdvisorPin
	if p == nil || !AdvisorRequested(headers, p.BetaPrefix) {
		return ExtraModel{}, false
	}
	return c.ExtraModel(p.Model)
}

// AdvisorRequested reports whether request headers pin the request to the advisor's accounts. The
// interceptor's verdict decides: a marker holding MarkPinned pins, else one holding MarkNotPinned
// does not. Without a verdict (the interceptor did not run; any other marker value is none) the
// request is pinned when an anthropic-beta value (a header may hold several, comma-separated, and
// come more than once) starts with prefix, in any case.
func AdvisorRequested(headers map[string][]string, prefix string) bool {
	marked, beta := false, false
	for key, values := range headers {
		switch {
		case strings.EqualFold(key, AdvisorMarker):
			for _, value := range values {
				switch strings.TrimSpace(value) {
				case MarkPinned:
					return true
				case MarkNotPinned:
					marked = true
				}
			}
		case strings.EqualFold(key, "anthropic-beta"):
			for _, value := range values {
				for _, b := range strings.Split(value, ",") {
					beta = beta || strings.HasPrefix(strings.ToLower(strings.TrimSpace(b)), prefix)
				}
			}
		}
	}
	return !marked && beta
}

// PinnedAdvisorInBody reports whether a request body carries the advisor of the advisor pin: an
// advisor tool whose model is the pin's extra model, named as ExtraModel reads a requested model.
// See AdvisorInBody. Without advisor_pin it is false.
func (c Config) PinnedAdvisorInBody(body []byte) bool {
	p := c.AdvisorPin
	if p == nil {
		return false
	}
	return AdvisorInBody(body, func(model string) bool {
		m, ok := c.ExtraModel(model)
		return ok && m.ID == p.Model
	})
}

// maxBodyDepth bounds the scan of a body: a body nested deeper is taken to carry the advisor.
const maxBodyDepth = 64

// tooDeep reports whether a body opens containers inside containers past what the scan takes,
// counting brackets outside strings in one pass. It runs before gjson, whose validator recurses
// once per level with no limit: a few million "[" overflow the stack, and that ends the process
// (CPA), which no recover can stop. It reads strings as JSON does, so up to the first byte that
// makes a body invalid its count is the validator's depth.
func tooDeep(body []byte) bool {
	depth, inString := 0, false
	for i := 0; i < len(body); i++ {
		switch c := body[i]; {
		case inString && c == '\\':
			i++ // the escaped byte, a quote too, does not end the string
		case c == '"':
			inString = !inString
		case inString:
		case c == '[' || c == '{':
			// maxBodyDepth+1 containers hold values at maxBodyDepth+1 levels, which advisorIn
			// pins; an empty one there it lets through, so the first container past it is one more
			if depth++; depth > maxBodyDepth+1 {
				return true
			}
		case c == ']' || c == '}':
			depth--
		}
	}
	return false
}

// advisorResults are the types of the blocks an advisor's earlier calls leave in the turns. They
// carry no model, and in the turns they do not turn the advisor on: the tool in the request does.
// In a tool list they count as the advisor tool, as CPA reads them there (see AdvisorInBody).
var advisorResults = []string{"advisor_tool_result", "advisor_result", "advisor_redacted_result", "advisor_tool_result_error"}

// advisorToolType is the type of an advisor tool: advisor_ and its version, digits.
var advisorToolType = regexp.MustCompile(`^advisor_[0-9]+$`)

// AdvisorInBody reports whether a request body declares an advisor tool whose model pinned accepts.
// CPA decides on the body after it is translated to Claude's format
// (internal/runtime/executor/claude_executor_request.go reads the translated "tools"), and a
// translator may move a tool from anywhere (the Responses API's input[].additional_tools, for one),
// so the whole body in the client's format is read, with gjson as CPA does: any object, at any
// depth, whose "type", trimmed and in lower case, starts with "advisor_". Such an object is an
// advisor tool when its type is advisor_ and digits, a block an earlier call left
// (advisorResults) when its type is one of those and it is outside every value named "tools",
// which is skipped, and of unknown use otherwise.
//
// Inside a value named "tools" a result type is not skipped. CPA v8.0.5's claudeBodyHasAdvisorTool
// (internal/runtime/executor/claude_executor_request.go) takes every element of the translated
// top-level "tools" whose "type", trimmed and in lower case, starts with "advisor_" as the advisor
// tool, whatever follows the prefix. Its translators to Claude's format take that list only from
// arrays named "tools": the top-level one, input[].additional_tools[].tools and a namespace tool's
// "tools" (internal/translator/claude/openai/responses/claude_openai-responses_request.go,
// responsesToolSources), tool_choice's "tools" (claude/openai/chat-completions) and the
// Interactions API's "tools". So an advisor_ object anywhere under a "tools" key must be read as
// a tool: one of a result type fails closed like any other advisor_ type that is not a version.
//
// It fails closed, reporting the advisor, for a body it cannot read the way CPA would: one that is
// not valid JSON or is nested deeper than maxBodyDepth, an object with "type" twice or under an
// escaped name, "tools" twice at the top or a top-level "tools" of another type; and for an
// advisor whose model it cannot read: an advisor tool whose "model" is not one string (absent,
// another type, twice or under an escaped name), and an advisor_ object of unknown use. An empty
// body, and null, carry nothing. The advisor beta alone (in "betas" or a header) selects no model,
// so it is not read here.
func AdvisorInBody(body []byte, pinned func(model string) bool) bool {
	if len(bytes.TrimSpace(body)) == 0 {
		return false
	}
	if tooDeep(body) || !gjson.ValidBytes(body) {
		return true
	}
	root := gjson.ParseBytes(body)
	if root.IsObject() {
		if ambiguous(root, "tools") {
			return true
		}
		if tools := root.Get("tools"); tools.Exists() && tools.Type != gjson.Null && !tools.IsArray() {
			return true
		}
	}
	return advisorIn(root, pinned, false, 0)
}

// advisorIn scans a value of a body for the advisor; inTools: the value is under a key named
// "tools". See AdvisorInBody.
func advisorIn(v gjson.Result, pinned func(string) bool, inTools bool, depth int) bool {
	if depth > maxBodyDepth {
		return true
	}
	if !v.IsObject() && !v.IsArray() {
		return false
	}
	if v.IsObject() {
		if ambiguous(v, "type") {
			return true
		}
		if t := v.Get("type"); t.Type == gjson.String {
			if kind := strings.ToLower(strings.TrimSpace(t.String())); strings.HasPrefix(kind, "advisor_") && (inTools || !slices.Contains(advisorResults, kind)) {
				if !advisorToolType.MatchString(kind) || ambiguous(v, "model") {
					return true
				}
				if m := v.Get("model"); m.Type != gjson.String || pinned(m.String()) {
					return true
				}
			}
		}
	}
	found := false
	v.ForEach(func(key, value gjson.Result) bool {
		found = advisorIn(value, pinned, inTools || (v.IsObject() && key.String() == "tools"), depth+1)
		return !found
	})
	return found
}

// ambiguous reports whether an object holds one of the names twice, or under an escaped spelling:
// readers then disagree on which value counts.
func ambiguous(object gjson.Result, names ...string) bool {
	seen := map[string]int{}
	odd := false
	object.ForEach(func(key, _ gjson.Result) bool {
		name := key.String()
		if slices.Contains(names, name) {
			seen[name]++
			odd = odd || key.Raw != `"`+name+`"` || seen[name] > 1
		}
		return !odd
	})
	return odd
}
