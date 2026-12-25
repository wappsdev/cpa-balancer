package readsock

import (
	"bufio"
	"context"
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
)

type fakeAPI struct {
	// hold, when set, keeps a status waiting, and entered tells that one waits.
	hold, entered chan struct{}
	crash         bool
}

func (f fakeAPI) Status() any {
	if f.crash {
		panic("boom")
	}
	if f.hold != nil {
		f.entered <- struct{}{}
		<-f.hold
	}
	return map[string]string{"view": "status"}
}
func (fakeAPI) History(r string) (any, error) {
	if r != "24h" {
		return nil, errors.New("no such range")
	}
	return map[string]string{"view": "history", "range": r}, nil
}
func (fakeAPI) Outlook() (any, error) { return map[string]string{"view": "outlook"}, nil }
func (fakeAPI) Usage() (any, error)   { return map[string]string{"view": "usage"}, nil }

// socketPath is a path in a private folder of its own: short, since a socket's path holds 104 bytes
// on macOS and a test's own folder is longer.
func socketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "rs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, Name)
}

func serve(t *testing.T, path string, api API) *Server {
	t.Helper()
	s, err := Open(path, api, func(m string) { t.Log(m) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func clientOf(path string) *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}}}
}

func ask(t *testing.T, path, method, route string, body io.Reader) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://balancer"+route, body)
	if err != nil {
		t.Fatal(err)
	}
	res, err := clientOf(path).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	got, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(got)
}

func TestTheFourReadsAreAnswered(t *testing.T) {
	path := socketPath(t)
	serve(t, path, fakeAPI{})
	for route, want := range map[string]string{
		"/status":            `{"view":"status"}`,
		"/history?range=24h": `{"range":"24h","view":"history"}`,
		"/outlook":           `{"view":"outlook"}`,
		"/usage":             `{"view":"usage"}`,
	} {
		if code, body := ask(t, path, http.MethodGet, route, nil); code != http.StatusOK || body != want {
			t.Errorf("%s: %d %s", route, code, body)
		}
	}
	if code, body := ask(t, path, http.MethodGet, "/history?range=9y", nil); code != http.StatusBadRequest || body != "no such range" {
		t.Errorf("a wrong range: %d %s", code, body)
	}
}

func TestNothingButTheReadsIsThere(t *testing.T) {
	path := socketPath(t)
	serve(t, path, fakeAPI{})
	for route := range routes {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead} {
			if code, _ := ask(t, path, method, route, nil); code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s: %d", method, route, code)
			}
		}
	}
	for _, route := range []string{"/", "/run", "/recheck", "/pin", "/hold", "/right", "/rebalance", "/credentials",
		"/transcripts", "/status/", "//status", "/v0/management/plugins/cpa-balancer/status"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if code, _ := ask(t, path, method, route, nil); code != http.StatusNotFound {
				t.Errorf("%s %s: %d", method, route, code)
			}
		}
	}
	if code, _ := ask(t, path, http.MethodGet, "/status", strings.NewReader("{}")); code != http.StatusBadRequest {
		t.Errorf("a read with a body: %d", code)
	}
}

func TestTheSocketAndItsFolderAreTheUsersAlone(t *testing.T) {
	path := filepath.Join(filepath.Dir(socketPath(t)), "made", Name)
	serve(t, path, fakeAPI{})
	for file, want := range map[string]fs.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		fi, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s: mode %#o, want %#o", filepath.Base(file), got, want)
		}
	}
}

func TestAFolderOthersCanEnterIsRefused(t *testing.T) {
	path := socketPath(t)
	if err := os.Chmod(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(path, fakeAPI{}, func(string) {}); err == nil {
		s.Close()
		t.Fatal("a folder open to others was taken")
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a socket was made")
	}
}

func TestAnotherUserIsNotServed(t *testing.T) {
	path := socketPath(t)
	peers := make(chan int, 3)
	peers <- os.Getuid() + 1
	peers <- -1 // the kernel did not say
	peers <- os.Getuid()
	s, err := open(path, fakeAPI{}, func(m string) { t.Log(m) }, func(*net.UnixConn) (int, error) {
		uid := <-peers
		if uid < 0 {
			return 0, errors.New("unknown")
		}
		return uid, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	for range 2 {
		if res, err := clientOf(path).Get("http://balancer/status"); err == nil {
			res.Body.Close()
			t.Fatalf("a stranger was answered: %d", res.StatusCode)
		}
	}
	if code, _ := ask(t, path, http.MethodGet, "/status", nil); code != http.StatusOK {
		t.Fatalf("the user after them: %d", code)
	}
}

func TestTheKernelNamesThisUser(t *testing.T) {
	path := socketPath(t)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dialed, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer dialed.Close()
	conn, err := ln.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if uid, err := peerUID(conn); err != nil || uid != os.Getuid() {
		t.Fatalf("peer %d, %v", uid, err)
	}
}

func TestAStaleSocketIsReplacedAndAServedOneIsNot(t *testing.T) {
	path := socketPath(t)
	left, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	left.SetUnlinkOnClose(false) // as a process that was killed leaves it
	left.Close()
	serve(t, path, fakeAPI{})

	if second, err := Open(path, fakeAPI{}, func(string) {}); err == nil {
		second.Close()
		t.Fatal("a served socket was taken over")
	}
	if code, _ := ask(t, path, http.MethodGet, "/status", nil); code != http.StatusOK {
		t.Fatalf("the first one no longer answers: %d", code)
	}
}

func TestAFileThatIsNoSocketIsLeftAlone(t *testing.T) {
	path := socketPath(t)
	if err := os.WriteFile(path, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(path, fakeAPI{}, func(string) {}); err == nil {
		s.Close()
		t.Fatal("a file was replaced")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "mine" {
		t.Fatalf("the file changed: %q, %v", got, err)
	}
}

func TestCloseRemovesTheSocketAndItOpensAgain(t *testing.T) {
	path := socketPath(t)
	s := serve(t, path, fakeAPI{})
	s.Close()
	select {
	case <-s.Ended():
	default:
		t.Fatal("closed and not ended")
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the socket is still there: %v", err)
	}
	serve(t, path, fakeAPI{})
	if code, _ := ask(t, path, http.MethodGet, "/usage", nil); code != http.StatusOK {
		t.Fatalf("after opening again: %d", code)
	}
}

func TestAPanicIsAnAnswerAndTheServerGoesOn(t *testing.T) {
	path := socketPath(t)
	reports := make(chan string, 1)
	s, err := Open(path, fakeAPI{crash: true}, func(m string) { reports <- m })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if code, _ := ask(t, path, http.MethodGet, "/status", nil); code != http.StatusInternalServerError {
		t.Fatalf("a panic: %d", code)
	}
	if m := <-reports; !strings.Contains(m, "boom") {
		t.Fatalf("reported %q", m)
	}
	if code, _ := ask(t, path, http.MethodGet, "/usage", nil); code != http.StatusOK {
		t.Fatalf("after a panic: %d", code)
	}
}

func TestALongHeaderIsRefused(t *testing.T) {
	path := socketPath(t)
	serve(t, path, fakeAPI{})
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// The server may close before all of it is written.
	_, _ = fmt.Fprintf(conn, "GET /status HTTP/1.1\r\nHost: balancer\r\nX-Long: %s\r\n\r\n", strings.Repeat("a", 64<<10))
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, _ := bufio.NewReader(conn).ReadString('\n')
	if strings.Contains(line, " 200 ") {
		t.Fatalf("a header of 64 KB was taken: %q", line)
	}
}

func TestOnlySoManyAreServedAtOnce(t *testing.T) {
	path := socketPath(t)
	api := fakeAPI{hold: make(chan struct{}), entered: make(chan struct{}, maxConns+1)}
	serve(t, path, api)
	answers := make(chan error, maxConns+1)
	for range maxConns + 1 {
		go func() {
			res, err := clientOf(path).Get("http://balancer/status")
			if err == nil {
				res.Body.Close()
			}
			answers <- err
		}()
	}
	for range maxConns {
		<-api.entered
	}
	select {
	case <-api.entered:
		t.Error("one more than the limit was served")
	case <-time.After(200 * time.Millisecond):
	}
	close(api.hold)
	for range maxConns + 1 {
		if err := <-answers; err != nil {
			t.Error(err) // the one that waited is served too
		}
	}
}
