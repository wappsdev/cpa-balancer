package config

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const sid = "11111111-2222-3333-4444-555555555555"

func TestAffinityDefaultsToClaudeCodesProjectsDirectory(t *testing.T) {
	cfg, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(cfg.Affinity.ProjectsDir, "~") || !strings.HasSuffix(cfg.Affinity.ProjectsDir, "/.claude/projects") {
		t.Fatalf("projects dir: %q", cfg.Affinity.ProjectsDir)
	}
	if len(cfg.Affinity.FolderPins) != 0 || len(cfg.Affinity.SessionPins) != 0 {
		t.Fatalf("no pins by default: %+v", cfg.Affinity)
	}
}

func TestAffinityReadsItsDirectoryAndPinsFromTheConfig(t *testing.T) {
	cfg, err := Parse([]byte(minimal + fmt.Sprintf(`affinity:
  projects_dir: /data/projects
  folder_pins: {-work-alpha: claude-w.json}
  session_pins: {%s: claude-w.json}
`, sid)))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Affinity.ProjectsDir != "/data/projects" || cfg.Affinity.FolderPins["-work-alpha"] != "claude-w.json" || cfg.Affinity.SessionPins[sid] != "claude-w.json" {
		t.Fatalf("%+v", cfg.Affinity)
	}
}

func TestAffinityRejectsWhatItCannotUse(t *testing.T) {
	many := func(n int, key func(int) string) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "%q: claude-w.json, ", key(i))
		}
		return b.String()
	}
	for name, block := range map[string]string{
		"a folder pin on an account that is not configured":     "folder_pins: {-work-alpha: claude-other.json}",
		"a session pin on an account that is not configured":    fmt.Sprintf("session_pins: {%s: claude-other.json}", sid),
		"a folder that is a path":                               "folder_pins: {\"a/b\": claude-w.json}",
		"an empty folder name":                                  "folder_pins: {\"\": claude-w.json}",
		"a session id that is not plain":                        "session_pins: {\"a b\": claude-w.json}",
		"a subagent id is not pinned on its own, its parent is": "session_pins: {\"" + sid + "/ab12\": claude-w.json}",
		"too many folder pins":                                  "folder_pins: {" + many(MaxFolderPins+1, func(i int) string { return fmt.Sprintf("-work-%d", i) }) + "}",
		"too many session pins":                                 "session_pins: {" + many(MaxSessionPins+1, func(i int) string { return fmt.Sprintf("s%d", i) }) + "}",
		"an empty projects dir":                                 "projects_dir: \"\"",
	} {
		if _, err := Parse([]byte(minimal + "affinity:\n  " + block + "\n")); err == nil {
			t.Errorf("%s: must be rejected", name)
		}
	}
}

func TestAnIdleSessionIsMovedAfterAnHourByDefault(t *testing.T) {
	cfg, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Affinity.MoveIdle(); got != time.Hour {
		t.Fatalf("move_idle_after defaults to 60m, got %v", got)
	}
}

func TestMoveIdleAfterTakesADurationAndZeroOrEmptyTurnsItOff(t *testing.T) {
	for block, want := range map[string]time.Duration{
		"move_idle_after: 90m":     90 * time.Minute,
		"move_idle_after: 2h30m":   150 * time.Minute,
		"move_idle_after: \"0\"":   0,
		"move_idle_after: 0":       0,
		"move_idle_after: \"\"":    0,
		"move_idle_after: \"0s\"":  0,
		"move_idle_after: \"45s\"": 45 * time.Second,
	} {
		cfg, err := Parse([]byte(minimal + "affinity:\n  " + block + "\n"))
		if err != nil {
			t.Errorf("%s: %v", block, err)
			continue
		}
		if got := cfg.Affinity.MoveIdle(); got != want {
			t.Errorf("%s: got %v, want %v", block, got, want)
		}
	}
}

func TestMoveIdleAfterRejectsWhatIsNotADuration(t *testing.T) {
	for _, block := range []string{
		"move_idle_after: -5m",
		"move_idle_after: soon",
		"move_idle_after: 60",
		"move_idle_after: \"1 hour\"",
	} {
		if _, err := Parse([]byte(minimal + "affinity:\n  " + block + "\n")); err == nil {
			t.Errorf("%s: must be rejected", block)
		}
	}
}
