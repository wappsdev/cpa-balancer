package config

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const deepBodyChild = "CPA_BALANCER_DEEP_BODY_CHILD"

// A stack overflow is fatal in Go: no recover catches it, and the process that dies is CPA. So the
// scan of a deeply nested body runs in a child process of the test.
func TestABodyNestedByMillionsIsPinnedAndDoesNotKillTheProcess(t *testing.T) {
	if opening := os.Getenv(deepBodyChild); opening != "" {
		started := time.Now()
		pinned := AdvisorInBody(bytes.Repeat([]byte(opening), 8<<20/len(opening)), func(string) bool { return false })
		t.Logf("pinned=%v after %s", pinned, time.Since(started))
		if !pinned {
			t.Fatal("a body nested past the limit must be pinned")
		}
		return
	}
	for _, opening := range []string{`[`, `{"a":`} {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
		cmd.Env = append(os.Environ(), deepBodyChild+"="+opening)
		out, err := cmd.CombinedOutput()
		if err != nil {
			head := string(out)
			if len(head) > 600 {
				head = head[:600]
			}
			t.Fatalf("8 MB of %q: the child process ended with %v:\n%s", opening, err, head)
		}
		t.Logf("8 MB of %q: %s", opening, strings.TrimSpace(string(out)))
	}
}

// The count is of containers outside strings, and the limit is the one the scan itself has.
func TestTheDepthLimitCountsContainersAndNotBracketsInStrings(t *testing.T) {
	nothing := func(string) bool { return false }
	deep := func(levels int, inner string) []byte {
		return []byte(strings.Repeat("[", levels) + inner + strings.Repeat("]", levels))
	}
	brackets := strings.Repeat("[{", 100)
	for _, c := range []struct {
		name string
		body []byte
		want bool
	}{
		{"brackets in a string", []byte(`{"text":"` + brackets + `"}`), false},
		{"brackets after an escaped quote in a string", []byte(`{"text":"\"` + brackets + `"}`), false},
		{"brackets after a string that ends in a backslash", []byte(`{"a":"\\","b":` + string(deep(80, "")) + `}`), true},
		{"a key of brackets", []byte(`{"` + brackets + `":1}`), false},
		{"many siblings", []byte(`[` + strings.Repeat(`[],`, 500) + `[]]`), false},
		{"a value at the limit", deep(maxBodyDepth, "1"), false},
		{"a value past the limit", deep(maxBodyDepth+1, "1"), true},
		{"an empty container at the limit", deep(maxBodyDepth+1, ""), false},
		{"a container past the limit", deep(maxBodyDepth+2, ""), true},
	} {
		if got := AdvisorInBody(c.body, nothing); got != c.want {
			t.Errorf("%s: pinned = %v, want %v", c.name, got, c.want)
		}
	}
}
