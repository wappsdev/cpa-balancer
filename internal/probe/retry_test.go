package probe

import (
	"net/http"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// One Retry-After must not stop the probes of an account for years.
func TestRetryAfterIsBounded(t *testing.T) {
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	for header, want := range map[string]time.Duration{
		"120": 2 * time.Minute, "3600": time.Hour, "3601": time.Hour,
		"315360000": time.Hour, "9223372036854775807": time.Hour,
	} {
		res := Parse(pluginapi.HTTPResponse{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": {header}}}, now)
		if got := res.RetryAfter.Sub(now); got != want {
			t.Errorf("Retry-After %s: wait %v, want %v", header, got, want)
		}
	}
	for _, header := range []string{"", "soon", "0", "-5"} {
		res := Parse(pluginapi.HTTPResponse{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": {header}}}, now)
		if !res.RetryAfter.IsZero() {
			t.Errorf("Retry-After %q: %v", header, res.RetryAfter)
		}
	}
}
