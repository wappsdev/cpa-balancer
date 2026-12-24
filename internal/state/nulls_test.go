package state

import (
	"os"
	"path/filepath"
	"testing"
)

// A null entry decodes to a nil pointer, which every reader of the map would dereference.
func TestLoadDropsNullEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	raw := `{"accounts":{"a.json":null,"b.json":{}},"affinity":{"homes":{"-work-alpha":null}}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if a, held := s.Accounts["a.json"]; held || len(s.Accounts) != 1 {
		t.Fatalf("a null account is dropped: %v %v", a, s.Accounts)
	}
	if len(s.Affinity.Homes) != 0 {
		t.Fatalf("a null home is dropped: %v", s.Affinity.Homes)
	}
}
