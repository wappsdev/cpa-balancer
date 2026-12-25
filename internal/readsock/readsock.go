// Package readsock serves the balancer's read routes on a Unix socket beside the state file, so that
// a program of the same user reads them without CPA's management key, which can change CPA.
//
// What a caller can do here is read, by construction: the server has a route table of its own, which
// names four reads, and shares no dispatch with the management API. Who can call is the user the
// plugin runs as: the folder is his alone (0700), the socket too (0600), and every connection's peer
// is asked for from the kernel.
package readsock

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// Name is the socket's file name, in the folder of the state file.
const Name = "read.sock"

const (
	maxHeader   = 4 << 10          // of a request; net/http reads up to 4 KB more before it refuses
	maxConns    = 16               // served at once; more wait in the socket's queue
	readTimeout = 5 * time.Second  // for a whole request
	answerTime  = 30 * time.Second // to build an answer and write it: a view can take seconds to build
	dialTimeout = time.Second      // to find out whether a socket that is there is served
)

// API is what the routes need from the running plugin.
type API interface {
	Status() any
	History(rangeName string) (any, error)
	Outlook() (any, error)
	Usage() (any, error)
}

// Server is an open socket.
type Server struct {
	http *http.Server
	done chan struct{}
}

// Open serves api on path until Close. A socket left by a process that is gone is replaced; one that
// is served, or a file that is not this user's socket, is left alone and is an error. report hears of
// a request that panicked and of a server that ended by itself.
func Open(path string, api API, report func(message string)) (*Server, error) {
	return open(path, api, report, peerUID)
}

func open(path string, api API, report func(string), peer func(*net.UnixConn) (int, error)) (*Server, error) {
	if err := ownFolder(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if err := clearStale(path); err != nil {
		return nil, err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	// Until here the folder alone kept others out; a socket's mode follows the umask.
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	s := &Server{done: make(chan struct{}), http: &http.Server{
		Handler:        handler(api, report),
		MaxHeaderBytes: maxHeader,
		ReadTimeout:    readTimeout,
		WriteTimeout:   answerTime,
		ErrorLog:       log.New(io.Discard, "", 0),
	}}
	s.http.SetKeepAlivesEnabled(false) // one request a connection, so no idle one holds a place
	guarded := &gate{UnixListener: ln, peer: peer, places: make(chan struct{}, maxConns), closed: make(chan struct{})}
	go func() {
		defer close(s.done)
		if err := s.http.Serve(guarded); err != nil && !errors.Is(err, http.ErrServerClosed) {
			report("the read socket ended: " + err.Error())
		}
	}()
	return s, nil
}

// Close ends every connection and removes the socket. It returns when the server has ended.
func (s *Server) Close() {
	s.http.Close()
	<-s.done
}

// Ended is closed when the server no longer serves.
func (s *Server) Ended() <-chan struct{} { return s.done }

// ownFolder makes the socket's folder, and refuses one that another user owns or can enter.
func ownFolder(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !ownedByMe(fi) {
		return errors.New("the state file's folder belongs to another user")
	}
	if mode := fi.Mode().Perm(); mode&0o077 != 0 {
		return fmt.Errorf("the state file's folder is open to other users (mode %#o); make it 0700", mode)
	}
	return nil
}

// clearStale removes a socket nobody serves any more.
func clearStale(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Mode().Type() != fs.ModeSocket || !ownedByMe(fi) {
		return fmt.Errorf("%s is there and is not a socket of this user", filepath.Base(path))
	}
	conn, err := net.DialTimeout("unix", path, dialTimeout)
	if err == nil {
		conn.Close()
		return errors.New("another balancer serves the read socket")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return err
	}
	return os.Remove(path)
}

func ownedByMe(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// gate admits the connections of this user, maxConns at a time.
type gate struct {
	*net.UnixListener
	peer   func(*net.UnixConn) (int, error)
	places chan struct{}
	once   sync.Once
	closed chan struct{}
}

func (g *gate) Accept() (net.Conn, error) {
	for {
		select {
		case g.places <- struct{}{}:
		case <-g.closed:
			return nil, net.ErrClosed
		}
		conn, err := g.AcceptUnix()
		if err != nil {
			<-g.places
			return nil, err
		}
		if uid, err := g.peer(conn); err != nil || uid != os.Getuid() {
			conn.Close()
			<-g.places
			continue
		}
		return &placed{UnixConn: conn, leave: sync.OnceFunc(func() { <-g.places })}, nil
	}
}

func (g *gate) Close() error {
	g.once.Do(func() { close(g.closed) })
	return g.UnixListener.Close()
}

// placed is a connection that gives its place back when it is closed.
type placed struct {
	*net.UnixConn
	leave func()
}

func (c *placed) Close() error {
	defer c.leave()
	return c.UnixConn.Close()
}

// routes are all there is. Each is a read; a route that changes something does not belong here.
var routes = map[string]func(API, *http.Request) (any, error){
	"/status":  func(api API, _ *http.Request) (any, error) { return api.Status(), nil },
	"/history": func(api API, r *http.Request) (any, error) { return api.History(r.URL.Query().Get("range")) },
	"/outlook": func(api API, _ *http.Request) (any, error) { return api.Outlook() },
	"/usage":   func(api API, _ *http.Request) (any, error) { return api.Usage() },
}

func handler(api API, report func(string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answered := false
		defer func() {
			if p := recover(); p != nil {
				report(fmt.Sprintf("panic answering %s on the read socket: %v", r.URL.Path, p))
				if !answered {
					refuse(w, http.StatusInternalServerError, "failed")
				}
			}
		}()
		route, known := routes[r.URL.Path]
		switch {
		case !known:
			refuse(w, http.StatusNotFound, "not found")
			return
		case r.Method != http.MethodGet:
			w.Header().Set("Allow", http.MethodGet)
			refuse(w, http.StatusMethodNotAllowed, "this socket only reads")
			return
		case r.ContentLength != 0:
			refuse(w, http.StatusBadRequest, "a read has no body")
			return
		}
		v, err := route(api, r)
		if err != nil {
			refuse(w, http.StatusBadRequest, err.Error())
			return
		}
		body, err := json.Marshal(v)
		if err != nil {
			refuse(w, http.StatusInternalServerError, err.Error())
			return
		}
		answered = true
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body)
	})
}

func refuse(w http.ResponseWriter, code int, why string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	_, _ = io.WriteString(w, why)
}
