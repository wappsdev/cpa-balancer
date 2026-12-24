package config

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The marker is a header, and a client can send any header. When the interceptor did not run (the
// host failed to call it), what the client wrote must not be taken for the plugin's verdict.
func TestOnlyThePluginsOwnValuesAreAVerdict(t *testing.T) {
	cfg := pinnedConfig(t)
	beta := "advisor-tool-2026-03-01"
	for _, sent := range []string{"0", "1", "", "no", "0.", MarkNotPinned + "x"} {
		if _, ok := cfg.AdvisorModel(map[string][]string{"Anthropic-Beta": {beta}, AdvisorMarker: {sent}}); !ok {
			t.Errorf("marker %q with the advisor beta: it unpinned the request", sent)
		}
		if _, ok := cfg.AdvisorModel(map[string][]string{AdvisorMarker: {sent}}); ok {
			t.Errorf("marker %q alone: it pinned the request", sent)
		}
	}
}

const markerChild = "CPA_BALANCER_MARKER_CHILD"

func TestEachProcessHasItsOwnVerdictValues(t *testing.T) {
	if os.Getenv(markerChild) != "" {
		os.Stdout.WriteString("marks " + MarkPinned + " " + MarkNotPinned + "\n")
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), markerChild+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	_, line, _ := strings.Cut(string(out), "marks ")
	line, _, _ = strings.Cut(line, "\n")
	other := strings.Fields(line)
	if len(other) != 2 || other[0] == MarkPinned || other[1] == MarkNotPinned || MarkPinned == MarkNotPinned {
		t.Fatalf("this process %q %q, another %q", MarkPinned, MarkNotPinned, other)
	}
	if len(MarkPinned) < 20 || len(MarkNotPinned) < 20 {
		t.Fatalf("too short to be unguessable: %q %q", MarkPinned, MarkNotPinned)
	}
}
