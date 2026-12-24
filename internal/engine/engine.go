// Package engine keeps the live snapshot and decision, and answers CPA's per-request picks.
package engine

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/wappsdev/cpa-balancer/internal/affinity"
	"github.com/wappsdev/cpa-balancer/internal/alert"
	"github.com/wappsdev/cpa-balancer/internal/anchor"
	"github.com/wappsdev/cpa-balancer/internal/config"
	"github.com/wappsdev/cpa-balancer/internal/history"
	"github.com/wappsdev/cpa-balancer/internal/policy"
	"github.com/wappsdev/cpa-balancer/internal/probe"
	"github.com/wappsdev/cpa-balancer/internal/quota"
	"github.com/wappsdev/cpa-balancer/internal/state"
)

// Host is the subset of CPA host callbacks the engine uses.
type Host interface {
	AuthList() ([]pluginapi.HostAuthFileEntry, error)
	AuthGet(authIndex string) ([]byte, error) // raw credential JSON
	HTTPDo(pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error)
	ModelExecute(pluginapi.HostModelExecutionRequest) (pluginapi.HostModelExecutionResponse, error)
	Log(level, message string)
}

type credential struct {
	index       string
	unavailable bool
	disabled    bool   // switched off by hand, as opposed to cooled down
	why         string // CPA's reason for holding it back, in words; "" while available
	loginFailed bool   // the reason is a refused login, which only the owner can fix
}

type Engine struct {
	cfg  config.Config // immutable; reconfigure builds a new engine
	host Host
	// names turns auth file names into account names, for the log
	names *strings.Replacer
	now   func() time.Time
	rec   *history.Recorder // shared across engines; nil disables history

	tickMu      sync.Mutex // serializes Tick
	mu          sync.RWMutex
	st          *state.State
	credentials map[string]credential // auth file -> host view
	snaps       map[string]policy.Snapshot
	notifier    alert.Notifier // tells the owner about a failed login; nil: alerts are off
	decision    policy.Decision
	switchedTo  map[string]bool // accounts that became active since the last tick, to probe if stale
	dirty       bool
	retired     bool                   // another engine took over: nothing is saved any more
	projects    *affinity.Projects     // finds a session's project folder by name
	repos       *affinity.Repos        // finds the main repository of a folder: a worktree's sessions belong to it
	picks       map[string]SessionPick // each recent session's last pick, in memory only; bounded
	starts      map[string]started     // the account each recent main session started on, under fill; in memory, bounded
	pinStarts   map[string]started     // the pinned account each recent main session started on, per extra model; in memory, bounded
	held        map[string]heldSpell   // each pinned account's current spell at a limit, for affinity.hold_pins; in memory
	loads       map[string]int64       // each project's tokens over the last 7 days, read by Tick; placement weighs the homes by it
	loadsAt     time.Time
	plannedAt   time.Time          // when the projects were last planned (see assign.go)
	paces       map[string]float64 // each project's pace at the last plan, in Pro points an hour
	shares      map[string]float64 // what a full 5-hour window holds of each account's week, measured
	sharesAt    time.Time
}

// locked and rlocked run f under the engine's lock. dispatch and safeTick recover a panic and carry
// on, and a lock left held would then stop every pick: so a region takes the lock through one of
// these, or defers the unlock itself.
func (e *Engine) locked(f func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f()
}

func (e *Engine) rlocked(f func()) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	f()
}

// saveMu serializes the writes of the state file, so that an older state cannot land last. It is
// one for all engines: a replaced one and its successor write the same file.
var saveMu sync.Mutex

// writeState writes the state file; a test swaps it for one that waits.
var writeState = state.Write

// unconfigured is an auth file name with an e-mail in it: one of an account no longer configured.
var unconfigured = regexp.MustCompile(`[^\s"']*@[^\s"']*\.json`)

// log writes to CPA's log with each account by its name, as the page shows it: an auth file's name
// holds the account's e-mail.
func (e *Engine) log(level, message string) {
	e.host.Log(level, unconfigured.ReplaceAllString(e.names.Replace(message), "(another account)"))
}

// accountNames replaces each configured auth file's name by the account's name.
func accountNames(cfg config.Config) *strings.Replacer {
	names := cfg.Names()
	files := slices.Sorted(maps.Keys(names))
	// the longest first: one file's name may end another's
	slices.SortStableFunc(files, func(a, b string) int { return len(b) - len(a) })
	var pairs []string
	for _, file := range files {
		pairs = append(pairs, file, names[file])
	}
	return strings.NewReplacer(pairs...)
}

var delegate = pluginapi.SchedulerPickResponse{DelegateBuiltin: pluginapi.SchedulerBuiltinFillFirst, Handled: true}

func New(cfg config.Config, host Host, now func() time.Time, rec *history.Recorder) *Engine {
	st, err := state.Load(cfg.StatePath)
	if err != nil {
		host.Log("warn", "cpa-balancer: state not loaded, starting empty: "+err.Error())
		st = state.New()
	}
	e := &Engine{cfg: cfg, host: host, names: accountNames(cfg), now: now, rec: rec, st: st, credentials: map[string]credential{}, switchedTo: map[string]bool{}, projects: affinity.NewProjects(cfg.Affinity.ProjectsDir, now), repos: affinity.NewRepos(now)}
	e.repos.Restore(st.Affinity.Links)
	if rec != nil { // sessions a header placed in a project, before a transcript could, keep it across a restart
		for _, root := range rec.Sessions(now()).Week.AllRoots {
			e.projects.Restore(root.ID, root.Project, root.Last)
		}
	}
	e.locked(func() { e.recompute(now()) })
	return e
}

func (e *Engine) bucketOf(model string) (quota.Bucket, bool) {
	switch {
	case slices.Contains(e.cfg.Buckets.Main, model):
		return quota.Main, true
	case slices.Contains(e.cfg.Buckets.Fable, model):
		return quota.Fable, true
	}
	return "", false
}

// recompute rebuilds snapshots and the decision; callers hold e.mu.
func (e *Engine) recompute(now time.Time) {
	snaps := map[string]policy.Snapshot{}
	for _, a := range e.cfg.Accounts {
		acc := e.st.Account(a.AuthFile)
		e.noteResets(a.AuthFile, acc, now)
		var anchored quota.Readings
		if acc.AnchorReading != nil {
			anchored = quota.Readings{quota.Session: *acc.AnchorReading}
		}
		readings := quota.RollForward(quota.Merge(acc.Headers, acc.Probe, anchored), now)
		if acc.NoFiveHour {
			// a reading kept from before the plan lost its 5-hour limit would read as a closed window
			delete(readings, quota.Session)
		}
		if acc.NoFable {
			delete(readings, quota.Fable)
		}
		e.noteRight(a.AuthFile, acc, e.snaps[a.AuthFile].Readings[quota.Main], readings[quota.Main], now)
		snaps[a.AuthFile] = policy.Snapshot{Readings: readings, Unavailable: e.credentials[a.AuthFile].unavailable, Why: e.credentials[a.AuthFile].why, NoFiveHour: acc.NoFiveHour,
			Weight: probe.WeightOf(acc.Plan.Name)}
	}
	for name, snap := range snaps {
		for b, r := range snap.Readings {
			if old, ok := e.snaps[name].Readings[b]; ok && r.Source == "estimate" && old.Source != "estimate" {
				e.rec.AddEvent(history.Event{At: now, Kind: "reset", Account: name, Bucket: string(b)})
			}
		}
	}
	d := policy.Decide(snaps, e.cfg, now, e.st.Active)
	for _, x := range []struct {
		b quota.Bucket
		c policy.Choice
	}{{quota.Main, d.Main}, {quota.Fable, d.Fable}} {
		if e.cfg.Paused {
			break // nothing is applied while paused, so nothing is recorded as a change
		}
		prev := e.st.Active[x.b]
		if prev.Account == x.c.Account {
			if prev.Provisional != x.c.Provisional {
				prev.Provisional = x.c.Provisional
				e.st.Active[x.b] = prev
				e.dirty = true
			}
			continue
		}
		e.st.Active[x.b] = policy.Active{Account: x.c.Account, Since: now, Provisional: x.c.Provisional}
		if x.c.Account != "" {
			e.switchedTo[x.c.Account] = true
		}
		e.st.AddChange(state.Change{At: now, Bucket: x.b, From: prev.Account, To: x.c.Account, Reason: x.c.Reason})
		e.rec.AddEvent(history.Event{At: now, Kind: "switch", Bucket: string(x.b), From: prev.Account, To: x.c.Account, Reason: x.c.Reason})
		e.log("info", fmt.Sprintf("cpa-balancer: %s %q -> %q (%s)", x.b, prev.Account, x.c.Account, x.c.Reason))
		e.dirty = true
	}
	e.snaps, e.decision = snaps, d
}

// OnUsage records the rate-limit headers of a completed request and re-decides at once.
func (e *Engine) OnUsage(rec pluginapi.UsageRecord) {
	if rec.Provider != "claude" || !e.cfg.Managed(rec.AuthID) {
		return
	}
	now := e.now()
	traffic := history.Traffic{Requests: 1, InputTokens: rec.Detail.InputTokens, OutputTokens: rec.Detail.OutputTokens,
		CacheReadTokens: rec.Detail.CacheReadTokens, CacheCreationTokens: rec.Detail.CacheCreationTokens}
	if rec.Failed {
		traffic.Failed = 1
	}
	session, parent := history.CanonicalSession(rec.SessionID, rec.ParentSessionID)
	root, _, _ := strings.Cut(session, "/")
	e.rec.AddTraffic(now, history.Source{Account: rec.AuthID, Model: rec.Model, Session: session, Parent: parent, Project: e.projects.Tagged(root)}, traffic)
	_, bucketed := e.bucketOf(rec.Model)
	readings := quota.FromHeaders(rec.ResponseHeaders, bucketed || e.cfg.InFableShare(rec.Model), now)
	if len(readings) == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	acc := e.st.Account(rec.AuthID)
	acc.Headers = quota.Merge(acc.Headers, readings)
	e.dirty = true
	e.recompute(now)
}

func isClaude(req pluginapi.SchedulerPickRequest) bool {
	return req.Provider == "claude" || (len(req.Providers) == 1 && req.Providers[0] == "claude")
}

// Pick answers scheduler.pick. Its only I/O is the directory-name lookup of a session not seen before.
func (e *Engine) Pick(req pluginapi.SchedulerPickRequest) pluginapi.SchedulerPickResponse {
	e.tagProject(req) // before any early return, so the status groups the session in every mode
	// An extra model is answered here even when a bucket lists it, so bucket balancing never sees it.
	if resp, ok := e.pinnedPick(req); ok {
		return resp
	}
	candidates := map[string]bool{}
	for _, c := range req.Candidates {
		candidates[c.ID] = true
	}
	if pinned, _ := req.Options.Metadata["pinned_auth_id"].(string); pinned != "" {
		if candidates[pinned] {
			return pluginapi.SchedulerPickResponse{AuthID: pinned, Handled: true}
		}
		return delegate
	}
	b, ok := e.bucketOf(req.Model)
	if e.cfg.Mode != "apply" || e.cfg.Paused || !isClaude(req) || !ok {
		return delegate
	}
	// CPA hands the scheduler the client's headers; the session is in them. The folder is looked up
	// before the lock is taken: it reads directory names, and the folder's git files.
	if id, root := affinity.SessionID(req.Options.Headers); root != "" {
		folder, _ := e.projects.Folder(root)
		project := e.repos.Of(folder).Project
		e.mu.Lock()
		defer e.mu.Unlock()
		return e.place(b, id, root, folder, project, candidates, e.now())
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.existing(b, candidates)
}

// tagProject remembers the project a claude request's X-Wapps-Project-Root header names as its
// session's, unless a transcript already names one. A client that cannot write transcripts, such
// as a job runner, sends the header; the folder then groups the session and picks its project's
// account like a transcript's folder (see affinity.RootFolder, Projects.Folder).
func (e *Engine) tagProject(req pluginapi.SchedulerPickRequest) {
	if !isClaude(req) {
		return
	}
	folder := affinity.RootFolder(req.Options.Headers)
	if _, root := affinity.SessionID(req.Options.Headers); folder != "" && root != "" {
		e.projects.Resolve(root, folder)
	}
}

// Tick runs the periodic work: refresh credentials, probe, re-decide, anchor, persist.
func (e *Engine) Tick() {
	e.tickMu.Lock()
	defer e.tickMu.Unlock()
	now := e.now()
	e.refreshCredentials()
	defer e.record(now)
	if e.cfg.Paused {
		e.locked(func() { e.recompute(now) })
		e.alertRights(now)
		e.save()
		return
	}
	if e.cfg.Mode == "apply" { // only then are homes placed and touched
		e.locked(func() { e.dirty = e.st.ExpireHomes(now) || e.dirty })
	}
	e.probeDue(now, nil)
	// Accounts switched to here or by OnUsage since the last tick, if they are still chosen.
	switched := map[string]bool{}
	e.locked(func() {
		e.recompute(now)
		for account := range e.switchedTo {
			if account == e.st.Active[quota.Main].Account || account == e.st.Active[quota.Fable].Account {
				switched[account] = true
			}
		}
		e.switchedTo = map[string]bool{}
	})
	if len(switched) > 0 && e.probeDue(now, switched) {
		e.locked(func() { e.recompute(now) })
	}
	e.anchorIdle(now)
	e.checkPlans(now)
	if e.loadsDue(now) {
		e.refreshLoads(now)
	}
	e.refreshHomes(now)
	e.alertRights(now)
	e.save()
}

func (e *Engine) refreshCredentials() {
	files, err := e.host.AuthList()
	if err != nil {
		e.log("warn", "cpa-balancer: auth list failed: "+err.Error())
		return
	}
	now := e.now()
	creds := map[string]credential{}
	for _, f := range files {
		if e.cfg.Managed(f.ID) {
			why, loginFailed := describeUnavailable(f, now)
			creds[f.ID] = credential{index: f.AuthIndex, unavailable: f.Disabled || f.Unavailable, disabled: f.Disabled, why: why, loginFailed: loginFailed}
		}
	}
	e.locked(func() { e.credentials = creds })
	e.alertLogins()
}

// probeDue probes every due account (only those in onlySwitched when given); reports any success.
func (e *Engine) probeDue(now time.Time, onlySwitched map[string]bool) bool {
	type job struct{ name, index string }
	var jobs []job
	weekly := []quota.Bucket{quota.Main}
	if len(e.cfg.FableShareModels()) > 0 { // the Fable/Mythos share is read only here
		weekly = append(weekly, quota.Fable)
	}
	e.rlocked(func() {
		for _, a := range e.cfg.Accounts {
			cred, ok := e.credentials[a.AuthFile]
			if !ok || (onlySwitched != nil && !onlySwitched[a.AuthFile]) {
				continue
			}
			snap, acc := e.snaps[a.AuthFile], e.st.Accounts[a.AuthFile]
			var lastProbe, retryAfter time.Time
			if acc != nil {
				lastProbe, retryAfter = acc.LastProbe, acc.RetryAfter
			}
			// Data is only as fresh as the oldest weekly bucket; a missing one counts as stale.
			var reference time.Time
			for i, b := range weekly {
				r, ok := snap.Readings[b]
				if !ok {
					reference = time.Time{}
					break
				}
				if i == 0 || r.ObservedAt.Before(reference) {
					reference = r.ObservedAt
				}
			}
			estimated := false
			for _, r := range snap.Readings {
				estimated = estimated || r.Source == "estimate"
			}
			if probe.Due(now, lastProbe, retryAfter, reference, estimated, onlySwitched != nil) {
				jobs = append(jobs, job{a.AuthFile, cred.index})
			}
		}
	})

	anySuccess := false
	for _, j := range jobs {
		res := e.runProbe(j.index, now)
		e.locked(func() {
			acc := e.st.Account(j.name)
			acc.LastProbe, acc.RetryAfter = now, res.RetryAfter
			if res.Err != nil {
				e.log("warn", fmt.Sprintf("cpa-balancer: probe %s failed: %v", j.name, res.Err))
			} else {
				acc.Probe = res.Readings
				acc.NoFiveHour, acc.NoFable = !res.Limits[quota.Session], !res.Limits[quota.Fable]
				session, has := res.Readings[quota.Session]
				if !acc.AnchorMainModel && policy.AnchorDidNotStartWindow(session, has, acc.AnchorReading, acc.LastAnchor) {
					acc.AnchorMainModel = true
					e.log("warn", fmt.Sprintf("cpa-balancer: anchor %s: Haiku did not start the 5-hour window; using %s from now on",
						j.name, e.cfg.Anchor.FallbackModel))
				}
				anySuccess = true
			}
			e.dirty = true
		})
	}
	return anySuccess
}

func (e *Engine) runProbe(index string, now time.Time) probe.Result {
	raw, err := e.host.AuthGet(index)
	if err != nil {
		return probe.Result{Err: fmt.Errorf("auth get: %w", err)}
	}
	token, err := probe.AccessToken(raw)
	if err != nil {
		return probe.Result{Err: err}
	}
	resp, err := e.host.HTTPDo(probe.Request(token))
	if err != nil {
		return probe.Result{Err: fmt.Errorf("http: %w", err)}
	}
	return probe.Parse(resp, now)
}

func (e *Engine) anchorIdle(now time.Time) {
	last, retry, useMain := map[string]time.Time{}, map[string]time.Time{}, map[string]bool{}
	var targets []string
	e.rlocked(func() {
		for name, acc := range e.st.Accounts {
			last[name], retry[name], useMain[name] = acc.LastAnchor, acc.AnchorRetryAfter, acc.AnchorMainModel
		}
		targets = policy.AnchorTargets(e.decision, e.snaps, e.cfg, now, last, retry)
	})

	anchored := false
	for _, name := range targets {
		if e.cfg.Mode != "apply" {
			e.log("info", "cpa-balancer: would anchor "+name)
			continue
		}
		req := anchor.Request(name, useMain[name], e.cfg.Anchor.Model, e.cfg.Anchor.FallbackModel)
		resp, err := e.host.ModelExecute(req)
		e.locked(func() {
			acc := e.st.Account(name)
			acc.LastAnchor, acc.AnchorRetryAfter = now, time.Time{}
			switch {
			case err != nil:
				e.log("warn", fmt.Sprintf("cpa-balancer: anchor %s failed: %v", name, err))
			case resp.StatusCode != http.StatusOK:
				acc.AnchorRetryAfter = probe.RetryAfter(resp.Headers, now)
				e.log("warn", fmt.Sprintf("cpa-balancer: anchor %s failed: HTTP %d", name, resp.StatusCode))
			default:
				if r, ok := anchor.WindowReading(resp, now); ok {
					acc.AnchorReading = &r
				}
				e.log("info", fmt.Sprintf("cpa-balancer: anchored %s with %s", name, req.Model))
				e.rec.AddEvent(history.Event{At: now, Kind: "anchor", Account: name, Model: req.Model})
				anchored = true
			}
			e.dirty = true
		})
	}
	if anchored {
		e.locked(func() { e.recompute(now) })
	}
}

// Save persists state if anything changed.
func (e *Engine) save() {
	saveMu.Lock()
	defer saveMu.Unlock()
	e.write()
}

// write is save under saveMu. The state is encoded under e.mu and written outside it: the file is
// synced to disk, and no pick waits for that.
func (e *Engine) write() {
	var data []byte
	var err error
	e.locked(func() {
		if links, changed := e.repos.Take(); changed {
			e.st.Affinity.Links = links
			e.dirty = true
		}
		if !e.dirty || e.retired {
			return
		}
		if data, err = e.st.Encode(); err == nil {
			e.dirty = false
		}
	})
	if err == nil && data != nil {
		if err = writeState(e.cfg.StatePath, data); err != nil {
			e.locked(func() { e.dirty = true })
		}
	}
	if err != nil {
		e.log("warn", "cpa-balancer: state not saved: "+err.Error())
	}
}

// Shutdown persists state before the plugin is unloaded or replaced.
func (e *Engine) Shutdown() { e.save() }

// Retire is the last save of an engine that another one has replaced: a tick of it that is still
// running must not write its older state over the new engine's. One that handed its state over
// (see Inherit) has nothing left to write.
func (e *Engine) Retire() {
	saveMu.Lock()
	defer saveMu.Unlock()
	e.write()
	e.locked(func() { e.retired = true })
}

// record stores the end-of-tick levels and writes closed history slots.
func (e *Engine) record(now time.Time) {
	if e.rec == nil {
		return
	}
	var active map[string]string
	levels := map[string]history.Levels{}
	e.rlocked(func() {
		active = map[string]string{
			string(quota.Main): e.st.Active[quota.Main].Account, string(quota.Fable): e.st.Active[quota.Fable].Account,
		}
		for _, a := range e.cfg.Accounts {
			snap := e.snaps[a.AuthFile]
			var l history.Levels
			weekly := func(b quota.Bucket) (*float64, *float64) {
				r, ok := snap.Readings[b]
				if !ok || r.ResetsAt == nil {
					return nil, nil
				}
				util, limit := r.Util, policy.Cap(a, *r.ResetsAt, now, e.cfg.Thresholds)
				return &util, &limit
			}
			l.Main, l.MainCap = weekly(quota.Main)
			l.Fable, l.FableCap = weekly(quota.Fable)
			if s, ok := snap.Readings[quota.Session]; ok && s.Running(now) {
				util := s.Util
				l.Session, l.SessionOpen = &util, true
			}
			levels[a.AuthFile] = l
		}
	})
	e.rec.Snapshot(now, active, levels)
	if err := e.rec.Flush(now); err != nil {
		e.log("warn", "cpa-balancer: history not written: "+err.Error())
	}
}
