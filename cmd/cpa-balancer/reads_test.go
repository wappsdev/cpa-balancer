package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wappsdev/cpa-balancer/internal/readsock"
	"github.com/wappsdev/cpa-balancer/internal/transcripts"
)

// readsSetup runs a configured plugin whose state lies in a folder short enough for a socket's path.
func readsSetup(t *testing.T) (yaml, socket string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "rs")
	if err != nil {
		t.Fatal(err)
	}
	// The recorder outlives engines, and with it the folder: this test's is its own.
	mu.Lock()
	oldRecorder, oldTranscript := recorder, transcript
	recorder, transcript = nil, ""
	mu.Unlock()
	t.Cleanup(func() {
		shutdown()
		ticks.Wait()
		mu.Lock()
		recorder, transcript = oldRecorder, oldTranscript
		mu.Unlock()
		os.RemoveAll(dir)
	})
	yaml = fmt.Sprintf("state_path: %s/state.json\naccounts: [{auth_file: claude-alpha@example.com.json, label: alpha}]\nbuckets: {main: [m]}\n", dir)
	configureYAML(t, yaml)
	return yaml, filepath.Join(dir, readsock.Name)
}

func readSocket(socket, route string) (int, string, error) {
	c := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}}
	res, err := c.Get("http://balancer" + route)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	return res.StatusCode, string(body), err
}

// opened waits for the loop, which opens the socket on its own goroutine.
func opened(t *testing.T, socket string) {
	t.Helper()
	for range 500 {
		if _, _, err := readSocket(socket, "/"); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the read socket did not open")
}

func TestTheReadSocketAnswersFromTheRunningEngine(t *testing.T) {
	_, socket := readsSetup(t)
	opened(t, socket)
	for _, route := range []string{"/status", "/history?range=24h", "/usage"} {
		code, body, err := readSocket(socket, route)
		if err != nil || code != http.StatusOK || !json.Valid([]byte(body)) {
			t.Errorf("%s: %d %s %v", route, code, body, err)
		}
	}
	_, body, _ := readSocket(socket, "/usage")
	if !strings.Contains(body, `"name":"alpha"`) || strings.Contains(body, "example.com") {
		t.Errorf("usage: %s", body)
	}
	if filepath.Base(transcripts.Dir) != transcripts.Dir {
		t.Errorf("the transcripts no longer lie beside the state file: %s", transcripts.Dir)
	}
}

func TestTheReadSocketLivesAsLongAsTheLoop(t *testing.T) {
	yaml, socket := readsSetup(t)
	opened(t, socket)

	configureYAML(t, yaml+"mode: shadow\n")
	if code, body, err := readSocket(socket, "/status"); err != nil || code != http.StatusOK || !strings.Contains(body, `"mode":"shadow"`) {
		t.Errorf("after a configuration change: %d %v", code, err)
	}

	shutdown()
	if _, err := os.Lstat(socket); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the socket outlived the loop: %v", err)
	}
	// A hot replacement that was rolled back sends the same configuration again.
	configureYAML(t, yaml+"mode: shadow\n")
	opened(t, socket)
}

func TestASocketThatIsInTheWayIsTriedAgain(t *testing.T) {
	_, socket := readsSetup(t)
	opened(t, socket)
	stopReads()
	other, err := readsock.Open(socket, pluginAPI{}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	serveReads(done)
	reads.Lock()
	refused := reads.server == nil && reads.trouble != ""
	reads.Unlock()
	other.Close()
	if !refused {
		t.Fatal("a socket somebody serves was taken")
	}
	serveReads(done)
	opened(t, socket)

	close(done)
	stopReads()
	serveReads(done)
	if _, err := os.Lstat(socket); !errors.Is(err, fs.ErrNotExist) {
		t.Error("a stopped loop opened the socket")
	}
}
