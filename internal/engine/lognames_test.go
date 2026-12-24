package engine

import (
	"net/http"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/wappsdev/cpa-balancer/internal/config"
	"github.com/wappsdev/cpa-balancer/internal/policy"
	"github.com/wappsdev/cpa-balancer/internal/quota"
)

// An auth file's name holds the account's e-mail, and CPA's log is read and copied more widely than
// the state. The log names accounts the way the page does.
func TestTheLogNamesAccountsNotAuthFiles(t *testing.T) {
	const first, second, gone = "claude-0a-first@example.com.json", "claude-0b-second@example.com.json", "claude-0c-gone@example.com.json"
	cfg := testConfig(t)
	cfg.Accounts = []config.Account{{AuthFile: first}, {AuthFile: second, Label: "work"}}
	h := newHost()
	h.files = []pluginapi.HostAuthFileEntry{{ID: first, AuthIndex: "idx-w", Provider: "claude"}, {ID: second, AuthIndex: "idx-g", Provider: "claude"}}
	// a probe that fails, an anchor that fails, a plan that cannot be read
	h.probeBody["tok-w-secret"] = idleProbe
	h.probeBody["tok-g-secret"] = `not json`
	h.execResp = pluginapi.HostModelExecutionResponse{StatusCode: http.StatusBadGateway}
	c := &clock{t0}
	e := New(cfg, h, c.now, nil)
	// an account that is no longer configured, still active in the state
	e.st.Active[quota.Main] = policy.Active{Account: gone, Since: t0}
	e.OnUsage(usage(second, Opus, headers(52, 90, 30, 3, t0)))
	e.Tick()
	all := strings.Join(h.logs, "\n")
	for _, secret := range []string{"@example.com", first, second, gone} {
		if strings.Contains(all, secret) {
			t.Errorf("the log holds %q:\n%s", secret, all)
		}
	}
	for _, name := range []string{"first", "work", "probe", "anchor", "plan of"} {
		if !strings.Contains(all, name) {
			t.Errorf("the log lost %q:\n%s", name, all)
		}
	}
}
