package config

import (
	"strings"
	"testing"
	"time"
)

// A name CPA may route to the model must not miss the pin because of the order of its suffixes.
func TestSuffixesAreStrippedUntilNothingChanges(t *testing.T) {
	cfg := pinnedConfig(t)
	const id = "claude-mythos-9-1"
	for _, name := range []string{
		id + "(high)[1m]", id + "[1m](high)", id + " [1m] (high) ", "p/" + id + "(high)[1m]", "p/" + id + "[1m](low)[1m]",
		id + "(a)(b)", "q/p/" + id + " (high) [1m]",
	} {
		if m, ok := cfg.ExtraModel(name); !ok || m.ID != id {
			t.Errorf("%q does not match", name)
		}
	}
	for _, name := range []string{id + "x", "x" + id, id + "/x", "(high)" + id, ""} {
		if _, ok := cfg.ExtraModel(name); ok {
			t.Errorf("%q matches", name)
		}
	}
	// the name is the client's: a long one stays cheap
	started := time.Now()
	cfg.ExtraModel(id + strings.Repeat("()", 1<<19))
	if spent := time.Since(started); spent > time.Second {
		t.Errorf("a name of 1 MB took %v", spent)
	}
}
