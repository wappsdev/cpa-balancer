package web

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func get(path string) pluginapi.ManagementResponse {
	return Handle(pluginapi.ManagementRequest{Method: http.MethodGet, Path: path}, nil)
}

// The page's origin holds the management key in localStorage: no script but its own files may run
// there, and no other site may frame it.
func TestThePageAllowsOnlyItsOwnScripts(t *testing.T) {
	page := get(resourceBase + pagePath)
	policy := map[string]string{}
	for _, directive := range strings.Split(page.Headers.Get("Content-Security-Policy"), ";") {
		name, value, _ := strings.Cut(strings.TrimSpace(directive), " ")
		policy[name] = value
	}
	for name, want := range map[string]string{
		"default-src": "'none'", "script-src": "'self'", "connect-src": "'self'", "frame-ancestors": "'self'",
		"base-uri": "'none'", "style-src": "'self' 'unsafe-inline'",
	} {
		if policy[name] != want {
			t.Errorf("%s = %q, want %q", name, policy[name], want)
		}
	}
	for path := range resources {
		if got := get(resourceBase + path).Headers.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q", path, got)
		}
	}
}

// What the policy forbids must not be in the page, or that part of it silently stops working.
func TestThePageHasNoInlineScript(t *testing.T) {
	html := string(get(resourceBase + pagePath).Body)
	for _, m := range regexp.MustCompile(`(?s)<script([^>]*)>(.*?)</script>`).FindAllStringSubmatch(html, -1) {
		if !strings.Contains(m[1], `src="`) || strings.TrimSpace(m[2]) != "" || strings.Contains(m[1], "//") {
			t.Errorf("a script that is not one of the page's files: %s", m[0])
		}
	}
	for _, path := range []string{pagePath, "/app.js"} {
		body := string(get(resourceBase + path).Body)
		if found := regexp.MustCompile(`<[a-z][^<>]*\son[a-z]+=|javascript:|\beval\(|new Function`).FindString(body); found != "" {
			t.Errorf("%s: %q needs a looser policy", path, found)
		}
	}
}
