package web

import (
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// The host checks the key on the management routes only; the plugin checks none. A path that is not
// one of those must reach nothing.
func TestARouteWithoutTheManagementPrefixIsNotFound(t *testing.T) {
	for _, route := range routes {
		for _, path := range []string{route.path, "/plugins/" + PluginID + route.path, resourceBase + "/x" + route.path} {
			// a nil API: a route that is reached panics
			got := Handle(pluginapi.ManagementRequest{Method: route.method, Path: path, Body: []byte(`{}`)}, nil)
			if got.StatusCode != http.StatusNotFound {
				t.Errorf("%s %s: %d", route.method, path, got.StatusCode)
			}
		}
	}
}
