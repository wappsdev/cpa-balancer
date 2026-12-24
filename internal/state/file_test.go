package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

func asides(t *testing.T, path string) []string {
	t.Helper()
	found, err := filepath.Glob(path + ".bad-*")
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// The state file of the version before loads and is written back as it was: nothing is lost by
// the checks. testdata/state-today.json is hand-made, with every field.
func TestAStateFileOfTodayLoadsUnchanged(t *testing.T) {
	want, err := os.ReadFile("testdata/state-today.json")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, want, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	if err := json.Unmarshal(want, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(got, &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("the state changed:\n%s", got)
	}
	if found := asides(t, path); len(found) != 0 {
		t.Fatalf("a good file was renamed aside: %v", found)
	}
}

// The next save writes over the state's path: what could not be read must still be there after it,
// with its pins, its hold and its reset rights.
func TestABadStateIsRenamedAsideNotOverwritten(t *testing.T) {
	for name, content := range map[string][]byte{
		"cut short": []byte(`{"affinity":{"folder_pins":{"-work-alpha":"a.json"`),
		"too large": append([]byte(`{}`), make([]byte, maxFile)...),
	} {
		path := filepath.Join(t.TempDir(), "state.json")
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if err == nil {
			t.Fatalf("%s: loaded", name)
		}
		if err := New().Save(path); err != nil {
			t.Fatal(err)
		}
		found := asides(t, path)
		if len(found) != 1 || !strings.Contains(err.Error(), filepath.Base(found[0])) {
			t.Fatalf("%s: kept as %v, error %v", name, found, err)
		}
		if got, _ := os.ReadFile(found[0]); len(got) != len(content) {
			t.Fatalf("%s: the copy holds %d of %d bytes", name, len(got), len(content))
		}
	}
}

// Only a file is renamed: a directory at the state's path is a mistake in the config, and it may
// be the one that holds the history. A FIFO would wait for a writer for ever.
func TestAPathThatIsNoFileIsLeftWhereItIs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(t.TempDir(), "state.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip("no FIFOs here:", err)
	}
	for _, path := range []string{dir, fifo} {
		done := make(chan error, 1)
		go func() { _, err := Load(path); done <- err }()
		select {
		case err := <-done:
			if err == nil {
				t.Fatalf("%s loaded", path)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("loading %s blocks", path)
		}
		if _, err := os.Lstat(path); err != nil || len(asides(t, path)) != 0 {
			t.Fatalf("%s was moved: %v", path, err)
		}
	}
}

func TestSaveDoesNotWriteThroughAPlantedLink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	if err := os.Symlink(victim, path+".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := New().Save(path); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(victim); string(got) != "mine" {
		t.Fatalf("the save wrote through the link: %q", got)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("state: %v %v", info, err)
	}
}
