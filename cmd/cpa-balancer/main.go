// Command cpa-balancer is a CLIProxyAPI v8 native plugin (go build -buildmode=c-shared).
package main

/*
#include <stdint.h>
#include <stdlib.h>
typedef struct { void* ptr; size_t len; } cliproxy_buffer;
typedef int (*cliproxy_host_call_fn)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_host_free_fn)(void*, size_t);
typedef struct { uint32_t abi_version; void* host_ctx; cliproxy_host_call_fn call; cliproxy_host_free_fn free_buffer; } cliproxy_host_api;
typedef int (*cliproxy_plugin_call_fn)(char*, uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_plugin_free_fn)(void*, size_t);
typedef void (*cliproxy_plugin_shutdown_fn)(void);
typedef struct { uint32_t abi_version; cliproxy_plugin_call_fn call; cliproxy_plugin_free_fn free_buffer; cliproxy_plugin_shutdown_fn shutdown; } cliproxy_plugin_api;
extern int cliproxyPluginCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void cliproxyPluginFree(void*, size_t);
extern void cliproxyPluginShutdown(void);
static const cliproxy_host_api* stored_host;
static void store_host_api(const cliproxy_host_api* host) { stored_host = host; }
static int call_host_api(const char* method, const uint8_t* request, size_t request_len, cliproxy_buffer* response) {
	if (stored_host == NULL || stored_host->call == NULL) { return 1; }
	return stored_host->call(stored_host->host_ctx, method, request, request_len, response);
}
static void free_host_buffer(void* ptr, size_t len) {
	if (stored_host != NULL && stored_host->free_buffer != NULL && ptr != NULL) { stored_host->free_buffer(ptr, len); }
}
*/
import "C"

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/wappsdev/cpa-balancer/internal/alert"
	"github.com/wappsdev/cpa-balancer/internal/config"
	"github.com/wappsdev/cpa-balancer/internal/engine"
	"github.com/wappsdev/cpa-balancer/internal/history"
	"github.com/wappsdev/cpa-balancer/internal/outlook"
	"github.com/wappsdev/cpa-balancer/internal/readsock"
	"github.com/wappsdev/cpa-balancer/internal/transcripts"
	"github.com/wappsdev/cpa-balancer/internal/usage"
	"github.com/wappsdev/cpa-balancer/internal/viewcache"
	"github.com/wappsdev/cpa-balancer/internal/web"
)

const tickInterval = 30 * time.Second

// The status and the outlook are asked for by every Claude Code session's HUD, each on its own
// timer, and building one reads about two weeks of history: tens of milliseconds on a quiet
// machine, many seconds on a loaded one. So each is built once for all callers (see viewcache).
//
// viewTTL is how long a built view counts as fresh. The state moves only on a tick (every 30 s),
// on traffic, and on a change the page asks for (which drops the view), so 5 s hides nothing the
// page could show and still bounds the work to one build per 5 s however many sessions ask.
// viewMaxAge is two ticks: past it a caller waits for a rebuild rather than see a view that old.
const (
	viewTTL    = 5 * time.Second
	viewMaxAge = 60 * time.Second
)

var (
	statusView  = viewcache.New(viewTTL, viewMaxAge, time.Now, buildStatus)
	outlookView = viewcache.New(viewTTL, viewMaxAge, time.Now, buildOutlook)
	usageView   = viewcache.New(viewTTL, viewMaxAge, time.Now, buildUsage)
)

// invalidateViews drops the cached views. Every change the next status or outlook must show calls
// it after the change is made.
func invalidateViews() {
	statusView.Invalidate()
	outlookView.Invalidate()
	usageView.Invalidate() // built from the two above
}

// cachedView reads a cache; a failed build is logged here, and the caller answers the error.
func cachedView(name string, c *viewcache.Cache[any]) (any, error) {
	v, err := c.Get()
	if err != nil {
		var p *viewcache.PanicError
		if errors.As(err, &p) {
			host.Log("error", fmt.Sprintf("cpa-balancer: panic building the %s: %v\n%s", name, p.Value, p.Stack))
		} else {
			host.Log("error", fmt.Sprintf("cpa-balancer: building the %s failed: %v", name, err))
		}
	}
	return v, err
}

// mu guards the pointers below. It is held only to read or swap them: every pick takes it.
// building is held for as long as a configuration is being applied, which reads files.
var building sync.Mutex

var (
	mu         sync.Mutex
	current    *engine.Engine
	configYAML string // the config current was built from
	configErr  string // why the last config was rejected; "" when it was applied
	recorder   *history.Recorder
	transcript string // the transcript store's directory, next to the history
	stop       chan struct{}
	host       hostClient
	ticks      sync.WaitGroup // the first tick of each engine, so that a test can wait for it
)

// newEngine builds an engine; a test swaps it for one that waits or panics.
var newEngine = engine.New

// alertNotifier reads the alert channels from CPA's environment once, at the first engine; nil when
// none is set (it logs that once). Engines made by a later config change share it.
var alertNotifier = sync.OnceValue(func() alert.Notifier { return alert.FromEnv(os.Getenv, userHome(), host.Log) })

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(h *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if plugin == nil {
		return 1
	}
	C.store_host_api(h)
	plugin.abi_version = C.uint32_t(pluginabi.ABIVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.cliproxyPluginCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.cliproxyPluginFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.cliproxyPluginShutdown)
	return 0
}

//export cliproxyPluginCall
func cliproxyPluginCall(method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) (rc C.int) {
	var req []byte
	if request != nil && requestLen > 0 {
		req = C.GoBytes(unsafe.Pointer(request), C.int(requestLen))
	}
	name := C.GoString(method)
	raw := dispatch(name, req)
	buf := C.malloc(C.size_t(len(raw)))
	copy(unsafe.Slice((*byte)(buf), len(raw)), raw)
	response.ptr, response.len = buf, C.size_t(len(raw))
	return 0
}

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, _ C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
}

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() { shutdown() }

func ok(v any) []byte {
	result, err := json.Marshal(v)
	if err != nil {
		return fail(err)
	}
	raw, _ := json.Marshal(pluginabi.Envelope{OK: true, Result: result})
	return raw
}

func fail(err error) []byte {
	raw, _ := pluginabi.NewErrorEnvelope("plugin_error", err.Error())
	return raw
}

// dispatch never lets a panic cross into the host: picks fall back to the built-in scheduler.
func dispatch(method string, req []byte) (raw []byte) {
	defer func() {
		if r := recover(); r != nil {
			host.Log("error", fmt.Sprintf("cpa-balancer: panic in %s: %v\n%s", method, r, debug.Stack()))
			switch method {
			case pluginabi.MethodSchedulerPick:
				raw = failedPick(req)
				return
			case pluginabi.MethodRequestInterceptBefore:
				raw = ok(markAdvisor) // the body could not be read: pinned, as a request with the advisor
				return
			}
			raw = fail(fmt.Errorf("panic: %v", r))
		}
	}()
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		return configure(req)
	case pluginabi.MethodSchedulerPick:
		var r pluginapi.SchedulerPickRequest
		if err := json.Unmarshal(req, &r); err != nil {
			return fail(err)
		}
		if e := engineNow(); e != nil {
			return ok(enginePick(e, r))
		}
		if refusal, refused := engine.RefuseUnconfigured(r); refused {
			return ok(refusal)
		}
		return ok(pluginapi.SchedulerPickResponse{DelegateBuiltin: pluginapi.SchedulerBuiltinFillFirst, Handled: true})
	case pluginabi.MethodRequestInterceptBefore:
		var r pluginapi.RequestInterceptRequest
		if err := json.Unmarshal(req, &r); err != nil {
			return ok(markAdvisor)
		}
		return ok(interceptBefore(r))
	case pluginabi.MethodUsageHandle:
		var r pluginapi.UsageRecord
		if err := json.Unmarshal(req, &r); err != nil {
			return fail(err)
		}
		if e := engineNow(); e != nil {
			e.OnUsage(r)
		}
		return ok(map[string]any{})
	case pluginabi.MethodModelRegister:
		return ok(registration())
	case pluginabi.MethodManagementRegister:
		return ok(web.Registration())
	case pluginabi.MethodManagementHandle:
		var r pluginapi.ManagementRequest
		if err := json.Unmarshal(req, &r); err != nil {
			return fail(err)
		}
		return ok(web.Handle(r, pluginAPI{}))
	case pluginabi.MethodPluginShutdown, pluginabi.MethodPluginQuiesce:
		shutdown()
		return ok(map[string]any{})
	}
	return ok(map[string]any{})
}

// markAdvisor is the interceptor's answer for a request that carries the pinned advisor: the marker
// the scheduler pins it by.
var markAdvisor = pluginapi.RequestInterceptResponse{Headers: http.Header{config.AdvisorMarker: {config.MarkPinned}}}

// noAdvisor is the interceptor's answer for a request whose headers would pin it (the advisor beta,
// a marker a client sent) while its body carries no advisor of the pinned model.
var noAdvisor = pluginapi.RequestInterceptResponse{Headers: http.Header{config.AdvisorMarker: {config.MarkNotPinned}}}

// anyModel takes every advisor model: with no configuration the accounts of none are known.
func anyModel(string) bool { return true }

// interceptBefore gives the scheduler its verdict on the body, before an account is chosen: CPA
// adds the advisor beta itself only after the pick, and the beta does not say which model the
// advisor uses. A body with the pinned advisor, or an advisor whose model it cannot read, is marked
// to be pinned; a request whose headers would pin it otherwise is marked not to be. Without
// advisor_pin nothing is marked; with no configuration at all every advisor model counts, and the
// pick refuses the request. A pinned request none of whose accounts can take it is ended here with
// 429 and an Anthropic error body, rather than by the scheduler's refusal, which CPA answers with
// 500.
func interceptBefore(r pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	e := engineNow()
	if e == nil {
		return verdict(r.Headers, config.DefaultAdvisorBeta, config.AdvisorInBody(r.Body, anyModel))
	}
	cfg := e.Config()
	pinned := cfg.PinnedAdvisorInBody(r.Body)
	if reason, refused := e.EarlyRefusal(r.Model, pinned, r.Metadata); refused {
		body, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": "rate_limit_error", "message": reason}})
		return pluginapi.RequestInterceptResponse{Terminate: true, StatusCode: http.StatusTooManyRequests,
			ResponseHeaders: http.Header{"Content-Type": {"application/json"}}, ResponseBody: body}
	}
	if cfg.AdvisorPin == nil {
		return pluginapi.RequestInterceptResponse{}
	}
	return verdict(r.Headers, cfg.AdvisorPin.BetaPrefix, pinned)
}

// verdict is the marker for a request: pinned, else not pinned when its headers would pin it, else
// none (CPA's host leaves the request's headers as they are).
func verdict(headers map[string][]string, prefix string, pinned bool) pluginapi.RequestInterceptResponse {
	switch {
	case pinned:
		return markAdvisor
	case config.AdvisorRequested(headers, prefix):
		return noAdvisor
	}
	return pluginapi.RequestInterceptResponse{}
}

// enginePick is the engine's pick; a test swaps it for one that panics, to reach the recovery in
// dispatch.
var enginePick = (*engine.Engine).Pick

// failedPick answers a pick that panicked. CPA's own order may choose any account, so an extra
// model, and a request with the pinned advisor, is refused instead.
func failedPick(req []byte) []byte {
	var r pluginapi.SchedulerPickRequest
	if e := engineNow(); e != nil && json.Unmarshal(req, &r) == nil {
		if refusal, isExtra := engine.RefuseExtra(e.Config(), r); isExtra {
			return ok(refusal)
		}
	}
	return ok(pluginapi.SchedulerPickResponse{DelegateBuiltin: pluginapi.SchedulerBuiltinFillFirst, Handled: true})
}

// registration lists the extra models for CPA's claude provider. CPA asks when it loads the
// plugin and after each configuration change.
func registration() pluginapi.ModelRegistrationResponse {
	resp := pluginapi.ModelRegistrationResponse{Provider: "claude"}
	if e := engineNow(); e != nil {
		resp.Models = engine.ModelInfos(e.Config().ExtraModels)
	}
	return resp
}

type lifecycleRequest struct {
	ConfigYAML []byte `json:"config_yaml"`
}

func configure(req []byte) []byte {
	var lr lifecycleRequest
	if err := json.Unmarshal(req, &lr); err != nil {
		return fail(err)
	}
	cfg, err := config.Parse(lr.ConfigYAML)
	apply(cfg, err, string(lr.ConfigYAML))
	invalidateViews() // the engine or the config error the views were built from may be gone
	return ok(map[string]any{
		"schema_version": pluginabi.SchemaVersion,
		"metadata": pluginapi.Metadata{Name: web.PluginID, Version: "0.3.0", Author: "Adnan Kurt",
			GitHubRepository: "https://github.com/wappsdev/cpa-balancer"},
		"capabilities": map[string]bool{"scheduler": true, "scheduler_across_priorities": true,
			"usage_plugin": true, "management_api": true, "model_registrar": true, "request_interceptor": true},
	})
}

// apply puts a configuration in force: a rejected one is only reported, the same one again keeps the
// running engine, a new one gets a new engine.
func apply(cfg config.Config, parseErr error, yaml string) {
	building.Lock()
	defer building.Unlock()
	switch {
	case parseErr != nil:
		host.Log("error", "cpa-balancer: "+parseErr.Error()+"; keeping the previous configuration")
		reject(parseErr.Error())
	case !keep(yaml):
		rebuild(cfg, yaml)
	}
}

func reject(why string) {
	mu.Lock()
	defer mu.Unlock()
	configErr = why
}

// keep reports whether the running engine was built from yaml. CPA re-sends the same config several
// times at startup; the engine stays, and the loop is restarted if a quiesce stopped it (a
// rolled-back hot replacement).
func keep(yaml string) bool {
	mu.Lock()
	defer mu.Unlock()
	if current == nil || configYAML != yaml {
		return false
	}
	configErr = ""
	startLoop()
	return true
}

// startLoop starts the tick loop unless it runs; callers hold mu.
func startLoop() {
	if stop == nil {
		stop = make(chan struct{})
		go loop(stop)
	}
}

// rebuild builds the engine of a new configuration and puts it in place of the running one. The
// engine reads the state file and a week of history, so it is built outside mu, and the running
// engine answers the picks meanwhile. Callers hold building.
func rebuild(cfg config.Config, yaml string) {
	// The new engine reads the state file, so what the running one has not saved yet (a project
	// placed in the last half minute) is written first.
	if running := installed(); running != nil {
		running.Shutdown()
	}
	e := newEngine(cfg, host, time.Now, recorderFor(cfg))
	e.SetNotifier(alertNotifier())
	if previous := swap(e, yaml); previous != nil {
		previous.Retire()
	}
	ticks.Go(safeTick)
}

// recorderFor is the history recorder, made for the first configuration. It outlives engines: a
// config change must not drop the open history slot.
func recorderFor(cfg config.Config) *history.Recorder {
	mu.Lock()
	defer mu.Unlock()
	if recorder == nil {
		recorder = history.NewRecorder(filepath.Join(filepath.Dir(cfg.StatePath), "history"))
		transcript = filepath.Join(filepath.Dir(cfg.StatePath), transcripts.Dir)
	}
	return recorder
}

// swap makes e the running engine and returns the one it replaces.
func swap(e *engine.Engine, yaml string) (previous *engine.Engine) {
	mu.Lock()
	defer mu.Unlock()
	previous = current
	if previous != nil {
		e.Inherit(previous) // a running session stays where it started across a config change
	}
	current, configYAML, configErr = e, yaml, ""
	startLoop()
	return previous
}

// loaded is what the page's read routes answer from.
func loaded() (e *engine.Engine, cfgErr string, rec *history.Recorder, transcriptDir string) {
	mu.Lock()
	defer mu.Unlock()
	return current, configErr, recorder, transcript
}

// settled is the engine a change from the page goes to, once no configuration is being applied: an
// engine that is being built has read the state file already, and would write over a change made to
// the running one. The caller calls done when the change is made.
func settled() (e *engine.Engine, done func()) {
	building.Lock()
	return installed(), building.Unlock
}

// pluginAPI answers the page's routes from the running engine.
type pluginAPI struct{}

func (pluginAPI) Status() any {
	v, err := cachedView("status", statusView)
	if err != nil {
		return map[string]string{"error": err.Error()}
	}
	return v
}

// buildStatus assembles the status view. The engine's lock is held only inside e.Status, which
// reads memory; the history is read after it is released.
func buildStatus() (any, error) {
	e, cfgErr, rec, _ := loaded()
	if e == nil {
		return map[string]string{"error": "not configured", "config_error": cfgErr}, nil
	}
	v := e.Status()
	v.ConfigError = cfgErr
	if rec != nil {
		e.AddSessions(&v, e.ReadSessions(time.Now()))
	}
	return v, nil
}

// Pin pins a folder or a main session to an account; an empty account removes the pin. Nothing but
// the pin itself is named in an error.
func (pluginAPI) Pin(kind, key, account string) error {
	defer invalidateViews()
	e, done := settled()
	defer done()
	if e == nil {
		return errors.New("not configured")
	}
	if account == "" {
		return e.ClearPin(kind, key)
	}
	return e.SetPin(kind, key, account)
}

// Hold sets affinity.hold_pins from the page; "" uses the config's value again.
func (pluginAPI) Hold(value string) error {
	defer invalidateViews()
	e, done := settled()
	defer done()
	if e == nil {
		return errors.New("not configured")
	}
	return e.SetHold(value)
}

// Right sets when an account's unused reset right ends; nil removes it.
func (pluginAPI) Right(account string, until *time.Time) error {
	defer invalidateViews()
	e, done := settled()
	defer done()
	if e == nil {
		return errors.New("not configured")
	}
	return e.SetRight(account, until)
}

// Rebalance plans a fresh placement of the projects without a folder pin, and applies it when asked.
func (pluginAPI) Rebalance(apply bool) (any, error) {
	if apply {
		defer invalidateViews()
	}
	e, done := settled()
	defer done()
	if e == nil {
		return nil, errors.New("not configured")
	}
	return e.Rebalance(apply), nil
}

func (pluginAPI) History(rangeName string) (any, error) {
	_, _, rec, _ := loaded()
	if rec == nil {
		return nil, errors.New("not configured")
	}
	return rec.Query(rangeName, time.Now())
}

// Transcripts reads the transcript store: what Claude Code's transcripts say, which no account's
// quota figure includes. It never touches the history. The path is copied under the lock and the
// files are read outside it, bounded by transcripts.Query.
func (pluginAPI) Transcripts(rangeName string) (any, error) {
	days, ok := map[string]int{"7d": 7, "30d": 30}[rangeName]
	if !ok {
		return nil, errors.New("range must be one of 7d, 30d")
	}
	_, _, _, dir := loaded()
	if dir == "" {
		return nil, errors.New("not configured")
	}
	return transcripts.Query(dir, time.Now(), days), nil
}

// Outlook looks a week ahead at all accounts together.
func (pluginAPI) Outlook() (any, error) { return cachedView("outlook", outlookView) }

func buildOutlook() (any, error) {
	e, _, rec, _ := loaded()
	if e == nil || rec == nil {
		return nil, errors.New("not configured")
	}
	now := time.Now()
	h, err := rec.Query("7d", now)
	if err != nil {
		return nil, err
	}
	both, err := outlook.Build(e.Status(), e.Config(), h, now)
	return both, err
}

// Usage is the small view of the read socket (see package usage).
func (pluginAPI) Usage() (any, error) { return cachedView("usage", usageView) }

func buildUsage() (any, error) {
	v, err := cachedView("status", statusView)
	if err != nil {
		return nil, err
	}
	status, built := v.(engine.View)
	_, _, rec, _ := loaded()
	if !built || rec == nil {
		return nil, errors.New("not configured")
	}
	now := time.Now()
	day, err := rec.Query("24h", now)
	if err != nil {
		return nil, err
	}
	// Without a look-ahead the accounts are still told; cachedView logged why there is none.
	var ahead *outlook.Both
	if o, err := cachedView("outlook", outlookView); err == nil {
		if both, ok := o.(outlook.Both); ok {
			ahead = &both
		}
	}
	return usage.Build(status, day, ahead, now), nil
}

func (a pluginAPI) Run() any {
	safeTick()
	invalidateViews()
	return a.Status()
}

func (pluginAPI) Recheck(authFile string) any {
	e := engineNow()
	if e == nil {
		return map[string]string{"error": "not configured"}
	}
	defer invalidateViews()
	return e.Recheck(authFile)
}

func (pluginAPI) Credentials() (any, error) {
	files, err := host.AuthList()
	if err != nil {
		return nil, err
	}
	return web.ClaudeCredentials(files), nil
}

// engineNow is the running engine; nil with no accepted configuration. While the first engine is
// being built it waits for it: CPA's own order would pass the pins by.
func engineNow() *engine.Engine {
	if e := installed(); e != nil {
		return e
	}
	building.Lock()
	defer building.Unlock()
	return installed()
}

func installed() *engine.Engine {
	mu.Lock()
	defer mu.Unlock()
	return current
}

func loop(done chan struct{}) {
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	serveReads(done)
	for {
		select {
		case <-ticker.C:
			serveReads(done)
			safeTick()
		case <-done:
			return
		}
	}
}

// safeTick recovers here because a panic in a plugin goroutine would take down CPA itself.
func safeTick() {
	defer func() {
		if r := recover(); r != nil {
			host.Log("error", fmt.Sprintf("cpa-balancer: panic in tick: %v\n%s", r, debug.Stack()))
		}
	}()
	if e := engineNow(); e != nil {
		e.Tick()
	}
}

func shutdown() {
	defer invalidateViews()
	building.Lock() // an engine being built would start the loop again
	defer building.Unlock()
	e, done := stopLoop()
	if done != nil {
		close(done)
	}
	stopReads()
	if e != nil {
		e.Shutdown()
	}
}

func stopLoop() (*engine.Engine, chan struct{}) {
	mu.Lock()
	defer mu.Unlock()
	done := stop
	stop = nil
	return current, done
}

// callHost invokes a host callback; it lives here because the C helpers are static to this file.
func callHost(method string, payload []byte) ([]byte, error) {
	cMethod := C.CString(method)
	defer C.free(unsafe.Pointer(cMethod))
	var reqPtr *C.uint8_t
	if len(payload) > 0 {
		reqPtr = (*C.uint8_t)(C.CBytes(payload))
		defer C.free(unsafe.Pointer(reqPtr))
	}
	var resp C.cliproxy_buffer
	rc := C.call_host_api(cMethod, reqPtr, C.size_t(len(payload)), &resp)
	var raw []byte
	if resp.ptr != nil {
		raw = C.GoBytes(resp.ptr, C.int(resp.len))
		C.free_host_buffer(resp.ptr, resp.len)
	}
	if rc != 0 && len(raw) == 0 {
		return nil, fmt.Errorf("host call %s failed (rc=%d)", method, int(rc))
	}
	return raw, nil
}

// userHome is the home directory, or "" when it cannot be found (alerts then read only the env).
func userHome() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return h
}
