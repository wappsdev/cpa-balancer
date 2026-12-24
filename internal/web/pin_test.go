package web

import (
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func post(api API, path, body string) pluginapi.ManagementResponse {
	return Handle(pluginapi.ManagementRequest{Method: "POST", Path: "/v0/management/plugins/cpa-balancer" + path, Body: []byte(body)}, api)
}

func TestPinRouteTakesTheFolderInTheBodyAndAnswersWithTheStatus(t *testing.T) {
	api := &fakeAPI{}
	res := post(api, "/pin", `{"kind":"folder","key":"-work-alpha","account":"claude-a.json"}`)
	if res.StatusCode != 200 || string(res.Body) != `{"mode":"apply"}` {
		t.Fatalf("%d %s", res.StatusCode, res.Body)
	}
	post(api, "/pin", `{"kind":"session","key":"abc","account":""}`)
	if strings.Join(api.pins, ",") != "folder/-work-alpha/claude-a.json,session/abc/" {
		t.Fatalf("%q", api.pins)
	}
}

func TestRebalanceRoutePlansUnlessTheBodyAsksToApply(t *testing.T) {
	api := &fakeAPI{}
	if res := post(api, "/rebalance", `{"apply":false}`); res.StatusCode != 200 || string(res.Body) != `{"applied":false}` {
		t.Fatalf("%d %s", res.StatusCode, res.Body)
	}
	if res := post(api, "/rebalance", `{"apply":true}`); res.StatusCode != 200 || string(res.Body) != `{"applied":true}` {
		t.Fatalf("%d %s", res.StatusCode, res.Body)
	}
	if res := post(api, "/rebalance", `{}`); res.StatusCode != 200 {
		t.Fatalf("an empty object is a plan: %d", res.StatusCode)
	}
	if len(api.rebalance) != 3 || api.rebalance[0] || !api.rebalance[1] || api.rebalance[2] {
		t.Fatalf("only an explicit apply applies: %v", api.rebalance)
	}
	for name, body := range map[string]string{"not json": `nope`, "empty": ``, "a body past a bound": `{"apply":true,"x":"` + strings.Repeat("a", 5000) + `"}`} {
		if res := post(api, "/rebalance", body); res.StatusCode != 400 {
			t.Errorf("%s: %d", name, res.StatusCode)
		}
	}
	if len(api.rebalance) != 3 {
		t.Fatalf("a body it cannot read reaches nothing: %v", api.rebalance)
	}
	if call(api, "GET", "/v0/management/plugins/cpa-balancer/rebalance", nil).StatusCode != 404 {
		t.Fatal("rebalance is POST only")
	}
}

func TestPinRouteRefusesWhatItCannotRead(t *testing.T) {
	api := &fakeAPI{}
	for name, body := range map[string]string{
		"not json":            `nope`,
		"empty":               ``,
		"an account refused":  `{"kind":"folder","key":"k","account":"claude-bad.json"}`,
		"a body past a bound": `{"kind":"folder","key":"` + strings.Repeat("a", 5000) + `","account":"x"}`,
	} {
		if res := post(api, "/pin", body); res.StatusCode != 400 {
			t.Errorf("%s: %d", name, res.StatusCode)
		}
	}
	if len(api.pins) != 1 {
		t.Fatalf("only the call the API refused reached it: %q", api.pins)
	}
	if call(api, "GET", "/v0/management/plugins/cpa-balancer/pin", nil).StatusCode != 404 {
		t.Fatal("pin is POST only")
	}
}

func TestHoldRouteTakesTheDurationInTheBodyAndAnswersWithTheStatus(t *testing.T) {
	api := &fakeAPI{}
	for _, body := range []string{`{"hold":"20m"}`, `{"hold":"0"}`, `{"hold":""}`} {
		if res := post(api, "/hold", body); res.StatusCode != 200 || string(res.Body) != `{"mode":"apply"}` {
			t.Fatalf("%s: %d %s", body, res.StatusCode, res.Body)
		}
	}
	if strings.Join(api.holds, ",") != "20m,0," {
		t.Fatalf("%q", api.holds)
	}
}

func TestHoldRouteRefusesWhatItCannotReadOrTheAPIRefuses(t *testing.T) {
	api := &fakeAPI{}
	for name, body := range map[string]string{
		"not json":            `nope`,
		"empty":               ``,
		"no hold field":       `{}`,
		"a number":            `{"hold":20}`,
		"a bad duration":      `{"hold":"soon"}`,
		"a body past a bound": `{"hold":"20m","x":"` + strings.Repeat("a", 5000) + `"}`,
	} {
		res := post(api, "/hold", body)
		if res.StatusCode != 400 || len(res.Body) == 0 {
			t.Errorf("%s: %d %q", name, res.StatusCode, res.Body)
		}
	}
	if res := post(api, "/hold", `{"hold":"soon"}`); !strings.Contains(string(res.Body), "duration") {
		t.Errorf("the refusal says why: %q", res.Body)
	}
	if strings.Join(api.holds, ",") != "soon,soon" {
		t.Fatalf("only a readable body reaches the API: %q", api.holds)
	}
	if call(api, "GET", "/v0/management/plugins/cpa-balancer/hold", nil).StatusCode != 404 {
		t.Fatal("hold is POST only")
	}
}

func TestRightRouteTakesAnAccountAndTheEnd(t *testing.T) {
	api := &fakeAPI{}
	for _, body := range []string{`{"account":"claude-a.json","until":"2026-12-25T10:59:00+03:00"}`, `{"account":"claude-a.json","until":""}`} {
		if res := post(api, "/right", body); res.StatusCode != 200 || string(res.Body) != `{"mode":"apply"}` {
			t.Fatalf("%s: %d %s", body, res.StatusCode, res.Body)
		}
	}
	if strings.Join(api.rights, ",") != "claude-a.json 2026-12-25T07:59:00Z,claude-a.json none" {
		t.Fatalf("%q", api.rights)
	}
}

func TestRightRouteRefusesWhatItCannotReadOrTheAPIRefuses(t *testing.T) {
	api := &fakeAPI{}
	for name, body := range map[string]string{
		"not json":   `nope`,
		"no end":     `{"account":"claude-a.json"}`,
		"a number":   `{"account":"claude-a.json","until":5}`,
		"not a time": `{"account":"claude-a.json","until":"tomorrow"}`,
	} {
		if res := post(api, "/right", body); res.StatusCode != 400 || len(res.Body) == 0 {
			t.Errorf("%s: %d %q", name, res.StatusCode, res.Body)
		}
	}
	if len(api.rights) != 0 {
		t.Fatalf("none of them reached the API: %q", api.rights)
	}
	if res := post(api, "/right", `{"account":"claude-bad.json","until":""}`); res.StatusCode != 400 || !strings.Contains(string(res.Body), "configured") {
		t.Fatalf("%d %s", res.StatusCode, res.Body)
	}
}
