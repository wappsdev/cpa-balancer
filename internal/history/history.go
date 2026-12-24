// Package history records 5-minute slots of balancer data and reads them back downsampled.
package history

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wappsdev/cpa-balancer/internal/lines"
)

const (
	SlotLength = 5 * time.Minute
	Retention  = 90 * 24 * time.Hour
	dateLayout = "2006-01-02"
	maxPending = 288 // a day of unwritten slots; older ones are dropped while writes keep failing
	// maxDayLines is how many lines of one day file are read: a day has 288 slots, and a restart or a
	// second writer adds few.
	maxDayLines = 5 * 288
)

type Traffic struct {
	Requests        int64 `json:"requests"`
	Failed          int64 `json:"failed,omitempty"`
	InputTokens     int64 `json:"input_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
	CacheReadTokens int64 `json:"cache_read_tokens,omitempty"`
	// tokens written to the prompt cache: a cold cache after a switch spends them, so the use of
	// a window cannot be measured without them
	CacheCreationTokens int64 `json:"cache_creation_tokens,omitempty"`
}

func (t *Traffic) Add(o Traffic) {
	t.Requests += o.Requests
	t.Failed += o.Failed
	t.InputTokens += o.InputTokens
	t.OutputTokens += o.OutputTokens
	t.CacheReadTokens += o.CacheReadTokens
	t.CacheCreationTokens += o.CacheCreationTokens
}

// Levels are an account's quota values at the end of a slot; nil means unknown.
type Levels struct {
	Main        *float64 `json:"main,omitempty"`
	MainCap     *float64 `json:"main_cap,omitempty"`
	Fable       *float64 `json:"fable,omitempty"`
	FableCap    *float64 `json:"fable_cap,omitempty"`
	Session     *float64 `json:"session,omitempty"`
	SessionOpen bool     `json:"session_open,omitempty"`
}

type AccountSlot struct {
	Levels
	Models map[string]Traffic `json:"models,omitempty"`
}

type Event struct {
	At      time.Time `json:"t"`
	Kind    string    `json:"kind"` // switch | anchor | reset
	Bucket  string    `json:"bucket,omitempty"`
	Account string    `json:"account,omitempty"`
	From    string    `json:"from,omitempty"`
	To      string    `json:"to,omitempty"`
	Model   string    `json:"model,omitempty"`
	Reason  string    `json:"reason,omitempty"`
}

type Slot struct {
	T        time.Time               `json:"t"`
	Active   map[string]string       `json:"active,omitempty"`
	Accounts map[string]*AccountSlot `json:"accounts,omitempty"`
	Events   []Event                 `json:"events,omitempty"`
	// Sessions holds the slot's traffic per client session; a slot written before sessions were
	// recorded has none.
	Sessions map[string]*SessionSlot `json:"sessions,omitempty"`
}

func newSlot(t time.Time) *Slot {
	return &Slot{T: t, Active: map[string]string{}, Accounts: map[string]*AccountSlot{}}
}

func (s *Slot) account(name string) *AccountSlot {
	a, ok := s.Accounts[name]
	if !ok {
		a = &AccountSlot{Models: map[string]Traffic{}}
		s.Accounts[name] = a
	}
	return a
}

// dropNulls removes the null entries a damaged or edited line can hold: each would be a nil pointer
// to every reader.
func (s *Slot) dropNulls() {
	maps.DeleteFunc(s.Accounts, func(_ string, a *AccountSlot) bool { return a == nil })
	maps.DeleteFunc(s.Sessions, func(_ string, ss *SessionSlot) bool { return ss == nil })
}

// Recorder is shared by every engine instance, so a reconfiguration does not lose the open slot.
type Recorder struct {
	dir string

	mu         sync.Mutex
	open       *Slot
	pending    []*Slot // closed slots not yet written
	prunedDate string
}

func NewRecorder(dir string) *Recorder { return &Recorder{dir: dir} }

func slotStart(t time.Time) time.Time { return t.UTC().Truncate(SlotLength) }

// current returns the slot for now, closing the previous one; callers hold r.mu.
func (r *Recorder) current(now time.Time) *Slot {
	start := slotStart(now)
	if r.open == nil {
		r.open = newSlot(start)
	} else if start.After(r.open.T) {
		r.pending = append(r.pending, r.open)
		if len(r.pending) > maxPending {
			r.pending = r.pending[len(r.pending)-maxPending:]
		}
		r.open = newSlot(start)
	}
	return r.open
}

// Source says where traffic came from: the account and model that served it and the client
// session (with its parent, for a subagent) that sent it. An empty Session is a request without one.
// Project is the project folder a header gave the session when no transcript could ("" if none); the
// slot keeps it with the session so the session's grouping survives a restart.
type Source struct {
	Account, Model, Session, Parent, Project string
}

// AddTraffic counts requests for the account and for the session in one step, so the two views
// of a slot always agree.
func (r *Recorder) AddTraffic(now time.Time, src Source, t Traffic) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.current(now).AddTraffic(now, src, t)
}

func (r *Recorder) AddEvent(e Event) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.current(e.At)
	s.Events = append(s.Events, e)
}

// Snapshot stores the latest levels and active accounts; the last call in a slot wins.
func (r *Recorder) Snapshot(now time.Time, active map[string]string, levels map[string]Levels) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.current(now)
	for b, a := range active {
		s.Active[b] = a
	}
	for name, l := range levels {
		s.account(name).Levels = l
	}
}

// Flush writes closed slots and prunes old files once a day. Failed writes are retried next time.
func (r *Recorder) Flush(now time.Time) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.current(now)
	if len(r.pending) > 0 {
		if err := os.MkdirAll(r.dir, 0o700); err != nil {
			return err
		}
		for len(r.pending) > 0 {
			if err := r.appendSlot(r.pending[0]); err != nil {
				return err
			}
			r.pending = r.pending[1:]
		}
	}
	today := now.UTC().Format(dateLayout)
	if r.prunedDate != today {
		r.prune(now)
		r.prunedDate = today
	}
	return nil
}

func (r *Recorder) appendSlot(s *Slot) error {
	line, err := json.Marshal(s)
	if err != nil {
		return err
	}
	// The caps keep a slot far below MaxLine, but a line the reader cannot take would be lost
	// whole. So make it fit: without its session detail (the reader counts such a slot's traffic
	// as having no session), then without its events.
	for _, drop := range []func(*Slot){func(c *Slot) { c.Sessions = nil }, func(c *Slot) { c.Events = nil }} {
		if len(line) <= MaxLine {
			break
		}
		c := *s
		drop(&c)
		s = &c
		if line, err = json.Marshal(s); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(filepath.Join(r.dir, s.T.Format(dateLayout)+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if torn(f) {
		line = append([]byte{'\n'}, line...)
	}
	if _, err := f.Write(line); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// torn reports whether the file ends inside a line: a write that a full disk cut short. The next
// line must not be written onto it, or both are lost.
func torn(f *os.File) bool {
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return false
	}
	last := []byte{0}
	_, err = f.ReadAt(last, info.Size()-1)
	return err == nil && last[0] != '\n'
}

func (r *Recorder) prune(now time.Time) {
	cutoff := now.UTC().Add(-Retention).Format(dateLayout)
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		date := strings.TrimSuffix(e.Name(), ".jsonl")
		if date != e.Name() && date < cutoff {
			os.Remove(filepath.Join(r.dir, e.Name()))
		}
	}
}

// slots returns stored and in-memory slots with T in [from, to).
func (r *Recorder) slots(from, to time.Time) []*Slot {
	out, _ := r.readSlots(from, to)
	return out
}

// readSlots is slots, and also counts the stored lines it could not use: broken, or longer than
// MaxLine. Those are skipped, and the lines after them are still read.
func (r *Recorder) readSlots(from, to time.Time) ([]*Slot, int) {
	skipped := 0
	r.mu.Lock()
	memory := append([]*Slot{}, r.pending...)
	if r.open != nil {
		memory = append(memory, r.open)
	}
	data, _ := json.Marshal(memory) // deep copy: taken under the lock, decoded after it
	r.mu.Unlock()
	// A flush may write a copied slot to disk while the files are read; the copy wins.
	inMemory := map[time.Time]bool{}
	for _, s := range memory {
		inMemory[s.T] = true
	}
	var out []*Slot
	for day := from.UTC().Truncate(24 * time.Hour); day.Before(to); day = day.Add(24 * time.Hour) {
		f, err := os.Open(filepath.Join(r.dir, day.Format(dateLayout)+".jsonl"))
		if err != nil {
			continue
		}
		read := 0
		bad, err := lines.Each(f, MaxLine, func(line []byte) {
			if read++; read > maxDayLines {
				skipped++
				return
			}
			var s Slot
			if json.Unmarshal(line, &s) != nil {
				skipped++
				return
			}
			s.dropNulls()
			if !s.T.Before(from) && s.T.Before(to) && !inMemory[s.T] {
				out = append(out, &s)
			}
		})
		if err != nil {
			skipped++
		}
		skipped += bad
		f.Close()
	}
	var copies []*Slot
	_ = json.Unmarshal(data, &copies)
	for _, s := range copies {
		if !s.T.Before(from) && s.T.Before(to) {
			out = append(out, s)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].T.Before(out[j].T) })
	return out, skipped
}
