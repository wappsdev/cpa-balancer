// Package state persists what the engine must remember across restarts.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/wappsdev/cpa-balancer/internal/atomicfile"
	"github.com/wappsdev/cpa-balancer/internal/policy"
	"github.com/wappsdev/cpa-balancer/internal/probe"
	"github.com/wappsdev/cpa-balancer/internal/quota"
)

const MaxChanges = 50

type Account struct {
	Headers          quota.Readings `json:"headers,omitempty"` // latest rate-limit headers from real traffic
	Probe            quota.Readings `json:"probe,omitempty"`
	LastProbe        time.Time      `json:"last_probe,omitzero"`
	RetryAfter       time.Time      `json:"retry_after,omitzero"`
	LastAnchor       time.Time      `json:"last_anchor,omitzero"`
	AnchorRetryAfter time.Time      `json:"anchor_retry_after,omitzero"`
	AnchorMainModel  bool           `json:"anchor_main_model,omitempty"`
	AnchorReading    *quota.Reading `json:"anchor_reading,omitempty"`
	Plan             probe.Plan     `json:"plan,omitzero"` // empty until the profile was read
	PlanCheckedAt    time.Time      `json:"plan_checked_at,omitzero"`
	NoFiveHour       bool           `json:"no_five_hour,omitempty"`  // the usage endpoint lists no 5-hour limit
	NoFable          bool           `json:"no_fable,omitempty"`      // nor a Fable weekly limit
	Resets           []Reset        `json:"resets,omitempty"`        // the last weekly resets seen, the oldest first
	LoginAlerted     bool           `json:"login_alerted,omitempty"` // the owner was told this login failed; cleared when it recovers
	// ResetRight is the last moment an unused reset right can be used (set on the page). Using one
	// sets the week's use back to 0, so until then the use of this account costs nothing.
	ResetRight *time.Time `json:"reset_right,omitempty"`
	RightAlert int        `json:"right_alert,omitempty"` // how many times the owner was told to use it
}

type Change struct {
	At     time.Time    `json:"at"`
	Bucket quota.Bucket `json:"bucket"`
	From   string       `json:"from"`
	To     string       `json:"to"`
	Reason string       `json:"reason"`
}

type State struct {
	Active   map[quota.Bucket]policy.Active `json:"active"`
	Accounts map[string]*Account            `json:"accounts"`
	Changes  []Change                       `json:"changes"`
	Affinity Affinity                       `json:"affinity,omitzero"`
}

func New() *State {
	return &State{Active: map[quota.Bucket]policy.Active{}, Accounts: map[string]*Account{}}
}

// maxFile is the largest state file read. A full one (homes, pins, links) stays under 1 MB.
const maxFile = 16 << 20

// Load reads the state file; with none there is an empty state. A file that cannot be used is
// renamed aside before the error is returned: the caller starts empty, and its next save must not
// write over the pins, the hold and the reset rights the file still holds.
func Load(path string) (*State, error) {
	s, err := read(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return New(), nil
	case err != nil:
		return nil, setAside(path, err)
	}
	return s, nil
}

var errNotAFile = errors.New("the state path is not a file")

func read(path string) (*State, error) {
	// without blocking: the open of a FIFO waits for a writer
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, errNotAFile
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxFile {
		return nil, fmt.Errorf("the state file is larger than %d bytes", maxFile)
	}
	s := New()
	if err := json.Unmarshal(raw, s); err != nil {
		return nil, err
	}
	if s.Active == nil {
		s.Active = map[quota.Bucket]policy.Active{}
	}
	if s.Accounts == nil {
		s.Accounts = map[string]*Account{}
	}
	// a null entry is a nil pointer that every reader would dereference
	maps.DeleteFunc(s.Accounts, func(_ string, a *Account) bool { return a == nil })
	s.Affinity.normalize()
	return s, nil
}

// setAside renames a state file that could not be used and says so in the error. Only a file is
// moved: a directory at the path may hold the history.
func setAside(path string, cause error) error {
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return cause
	}
	aside := path + ".bad-" + time.Now().UTC().Format("20060102T150405.000000000")
	if err := os.Rename(path, aside); err != nil {
		return fmt.Errorf("%w; it could not be renamed aside: %v", cause, err)
	}
	return fmt.Errorf("%w; kept as %s", cause, filepath.Base(aside))
}

// Encode is the content of the state's file.
func (s *State) Encode() ([]byte, error) { return json.MarshalIndent(s, "", "  ") }

// Clone is a copy of the state that shares nothing with it.
func (s *State) Clone() (*State, error) {
	raw, err := s.Encode()
	if err != nil {
		return nil, err
	}
	c := New()
	if err := json.Unmarshal(raw, c); err != nil {
		return nil, err
	}
	return c, nil
}

// Write puts an encoded state in its file, whole or not at all.
func Write(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.Replace(path, data)
}

func (s *State) Save(path string) error {
	raw, err := s.Encode()
	if err != nil {
		return err
	}
	return Write(path, raw)
}

func (s *State) Account(name string) *Account {
	a, ok := s.Accounts[name]
	if !ok {
		a = &Account{}
		s.Accounts[name] = a
	}
	return a
}

func (s *State) AddChange(c Change) {
	s.Changes = append(s.Changes, c)
	if len(s.Changes) > MaxChanges {
		s.Changes = s.Changes[len(s.Changes)-MaxChanges:]
	}
}
