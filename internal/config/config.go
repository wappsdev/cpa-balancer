// Package config parses the plugin's block from plugins.configs.cpa-balancer.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/wappsdev/cpa-balancer/internal/affinity"
	"gopkg.in/yaml.v3"
)

type Account struct {
	AuthFile string `yaml:"auth_file" json:"auth_file"`
	// Label names the account in the Management Center, the HUD and its commands; empty means a
	// name taken from the e-mail (Names).
	Label string `yaml:"label,omitempty" json:"label,omitempty"`
	// Reserve holds quota back until the weekly reset is near: off, default (the thresholds'
	// steps) or custom (ReserveSteps, this account's own).
	Reserve      string        `yaml:"reserve" json:"reserve"` // empty is off
	ReserveSteps []ReserveStep `yaml:"reserve_steps,omitempty" json:"reserve_steps,omitempty"`
	// SessionSteps are this account's own 5-hour steps (hours before the 5-hour reset); none means
	// the thresholds' session_cap all through the window.
	SessionSteps []ReserveStep `yaml:"session_steps,omitempty" json:"session_steps,omitempty"`
	// ExtraUsage: the account has extra-usage credits on, so it keeps answering past its plan
	// limits. It is used only when no account has plan quota left.
	ExtraUsage bool `yaml:"extra_usage" json:"extra_usage"`
}

const (
	ReserveOff     = "off"
	ReserveDefault = "default"
	ReserveCustom  = "custom"
)

// ReserveStep caps an account's weekly use at Cap until Hours before its reset. Of a list, the
// step with the most hours that have not yet run out is in force; after the last, the final cap.
type ReserveStep struct {
	Cap   float64 `yaml:"cap" json:"cap"`
	Hours float64 `yaml:"hours" json:"hours"`
}

type Thresholds struct {
	// Reserve is the default reserve's steps, for every account set to default.
	Reserve         []ReserveStep `yaml:"reserve" json:"reserve"`
	FinalCap        float64       `yaml:"final_cap" json:"final_cap"`
	SessionCap      float64       `yaml:"session_cap" json:"session_cap"`
	MinDwellMinutes int           `yaml:"min_dwell_minutes" json:"min_dwell_minutes"`
	StaleHours      float64       `yaml:"stale_hours" json:"stale_hours"`
	// FableWarn is the share of the Fable/Mythos weekly limit, in percent, at which the page warns
	// about an account. It only informs: it changes no routing.
	FableWarn float64 `yaml:"fable_warn" json:"fable_warn"`
}

func (t Thresholds) MinDwell() time.Duration { return time.Duration(t.MinDwellMinutes) * time.Minute }
func (t Thresholds) Stale() time.Duration    { return time.Duration(t.StaleHours * float64(time.Hour)) }

type Anchor struct {
	Enabled       bool   `yaml:"enabled" json:"enabled"`
	Model         string `yaml:"model" json:"model"`
	FallbackModel string `yaml:"fallback_model" json:"fallback_model"`
}

type Buckets struct {
	Main  []string `yaml:"main" json:"main"`
	Fable []string `yaml:"fable" json:"fable"`
}

// Pins a project folder, or a single session, to an account. A pin holds until the account is
// full; then the project falls back like any other. More pins can be set on the page (the
// state's), and those win over these for the same key.
const (
	MaxFolderPins  = 100
	MaxSessionPins = 200
)

// Affinity binds every Claude Code session to an account through its project folder.
type Affinity struct {
	// ProjectsDir is Claude Code's projects directory; a session's folder is the directory in it
	// that holds `<session id>.jsonl`.
	ProjectsDir string `yaml:"projects_dir" json:"projects_dir"`
	// FolderPins maps a folder name to the auth file of its account.
	FolderPins map[string]string `yaml:"folder_pins,omitempty" json:"folder_pins,omitempty"`
	// SessionPins maps a main session's id to the auth file of its account; its subagents follow it.
	SessionPins map[string]string `yaml:"session_pins,omitempty" json:"session_pins,omitempty"`
	// MoveIdleAfter is a Go duration ("60m"). A running session that sent no request for longer is
	// placed again at its next one, as a session that starts: its prompt cache has expired, so the
	// move costs none. "0" or empty turns the rule off.
	MoveIdleAfter string `yaml:"move_idle_after" json:"move_idle_after"`
	// HoldPins is a Go duration ("20m"). When a pinned project's account reaches a limit (a cap or a
	// CPA cooldown), its requests are refused for up to this long after the limit was first seen,
	// so the work waits for its account; after that they fall back to another account as usual.
	// Missing quota data never holds. "0" or empty turns the rule off (the default).
	HoldPins string `yaml:"hold_pins,omitempty" json:"hold_pins,omitempty"`
}

// MoveIdle is MoveIdleAfter as a duration; 0 when the rule is off. Validate has checked it.
func (a Affinity) MoveIdle() time.Duration {
	d, _ := parseIdle(a.MoveIdleAfter)
	return d
}

// HoldFor is HoldPins as a duration; 0 when the rule is off. Validate has checked it.
func (a Affinity) HoldFor() time.Duration {
	d, _ := ParseHold(a.HoldPins)
	return d
}

// ParseHold checks a hold_pins value, from the config or the page: a Go duration such as "20m",
// or "0" (or empty) for off.
func ParseHold(s string) (time.Duration, error) { return parseDuration("affinity.hold_pins", s) }

func parseIdle(s string) (time.Duration, error) { return parseDuration("affinity.move_idle_after", s) }

func parseDuration(key, s string) (time.Duration, error) {
	if s == "" || s == "0" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%s must be a duration such as 60m, or 0 to turn it off", key)
	}
	return d, nil
}

type Config struct {
	Enabled    bool       `yaml:"enabled" json:"enabled"`
	Paused     bool       `yaml:"paused" json:"paused"` // stay loaded, delegate every pick, no probes or anchors
	Mode       string     `yaml:"mode" json:"mode"`
	StatePath  string     `yaml:"state_path" json:"state_path"`
	Accounts   []Account  `yaml:"accounts" json:"accounts"`
	Buckets    Buckets    `yaml:"buckets" json:"buckets"`
	Thresholds Thresholds `yaml:"thresholds" json:"thresholds"`
	Anchor     Anchor     `yaml:"anchor" json:"anchor"`
	Affinity   Affinity   `yaml:"affinity" json:"affinity"`
	// ExtraModels are models outside CPA's catalog, each pinned to its own accounts.
	ExtraModels []ExtraModel `yaml:"extra_models,omitempty" json:"extra_models,omitempty"`
	// AdvisorPin pins the requests whose advisor tool uses an extra model to that model's accounts.
	AdvisorPin *AdvisorPin `yaml:"advisor_pin,omitempty" json:"advisor_pin,omitempty"`
	Fill       Fill        `yaml:"fill" json:"fill"`
}

// Fill puts a session that starts without a pin on the usable account whose weekly reset comes
// first, so an account's week is spent before it resets. Off, a new project goes to the account
// with the most room against its load.
type Fill struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
	// MinRoom is the least room under its cap, in percent of the weekly window, that makes an
	// account a fill target: one with less would take new sessions only to fill up within minutes.
	MinRoom float64 `yaml:"min_room" json:"min_room"`
}

func Default() Config {
	return Config{
		Enabled:   true,
		Mode:      "apply",
		StatePath: "~/.cli-proxy-api/cpa-balancer/state.json",
		Thresholds: Thresholds{
			Reserve:  []ReserveStep{{Cap: 85, Hours: 48}, {Cap: 90, Hours: 12}},
			FinalCap: 99, SessionCap: 98,
			MinDwellMinutes: 60, StaleHours: 6, FableWarn: 80,
		},
		Anchor:   Anchor{Enabled: true, Model: "claude-haiku-4-5-20251001", FallbackModel: "claude-sonnet-5-5"},
		Affinity: Affinity{ProjectsDir: "~/.claude/projects", MoveIdleAfter: "60m"},
		Fill:     Fill{Enabled: true, MinRoom: 10},
	}
}

// Parse overlays the YAML block on the defaults. Unknown keys (CPA adds `priority`) are ignored.
func Parse(raw []byte) (Config, error) {
	cfg := Default()
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}
	for i := range cfg.Accounts {
		if cfg.Accounts[i].Reserve == "" {
			cfg.Accounts[i].Reserve = ReserveOff
		}
	}
	cfg.normalizeAdvisorPin()
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	if strings.HasPrefix(cfg.StatePath, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return Config{}, fmt.Errorf("resolve state_path: %w", err)
		}
		cfg.StatePath = filepath.Join(home, cfg.StatePath[2:])
	}
	if strings.HasPrefix(cfg.Affinity.ProjectsDir, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return Config{}, fmt.Errorf("resolve affinity.projects_dir: %w", err)
		}
		cfg.Affinity.ProjectsDir = filepath.Join(home, cfg.Affinity.ProjectsDir[2:])
	}
	return cfg, nil
}

// Validate checks the rules the settings form also enforces.
func (c Config) Validate() error {
	if c.Mode != "apply" && c.Mode != "shadow" {
		return fmt.Errorf("mode must be apply or shadow, got %q", c.Mode)
	}
	th := c.Thresholds
	for _, p := range []struct {
		name  string
		value float64
	}{{"final_cap", th.FinalCap}, {"session_cap", th.SessionCap}} {
		if p.value < 0 || p.value > 100 {
			return fmt.Errorf("%s must be within 0-100, got %v", p.name, p.value)
		}
	}
	if err := validSteps(th.Reserve, th.FinalCap, 7*24); err != nil {
		return fmt.Errorf("default reserve: %w", err)
	}
	if th.MinDwellMinutes < 0 {
		return fmt.Errorf("min_dwell_minutes must not be negative")
	}
	if th.StaleHours <= 0 {
		return fmt.Errorf("stale_hours must be positive")
	}
	if th.FableWarn <= 0 || th.FableWarn > 100 {
		return fmt.Errorf("fable_warn must be above 0 and at most 100, got %v", th.FableWarn)
	}
	if c.Fill.MinRoom < 0 || c.Fill.MinRoom > 100 {
		return fmt.Errorf("fill.min_room must be within 0-100, got %v", c.Fill.MinRoom)
	}
	if len(c.Accounts) == 0 {
		return fmt.Errorf("at least one account is required")
	}
	if len(c.Buckets.Main) == 0 {
		return fmt.Errorf("the main bucket needs at least one model")
	}
	seen := map[string]bool{}
	for _, a := range c.Accounts {
		if a.AuthFile == "" || seen[a.AuthFile] {
			return fmt.Errorf("account auth files must be unique and non-empty, got %q", shortName(a))
		}
		seen[a.AuthFile] = true
		switch {
		case a.Reserve != "" && a.Reserve != ReserveOff && a.Reserve != ReserveDefault && a.Reserve != ReserveCustom:
			return fmt.Errorf("%s: reserve must be off, default or custom, got %q", shortName(a), a.Reserve)
		case a.Reserve == ReserveCustom:
			if err := validSteps(a.ReserveSteps, th.FinalCap, 7*24); err != nil {
				return fmt.Errorf("%s: %w", shortName(a), err)
			}
		case len(a.ReserveSteps) > 0:
			return fmt.Errorf("%s: reserve_steps go only with a custom reserve", shortName(a))
		}
		if len(a.SessionSteps) > 0 {
			if err := validSteps(a.SessionSteps, 100, 5); err != nil {
				return fmt.Errorf("%s: 5-hour limit: %w", shortName(a), err)
			}
		}
		if a.Label != "" && !labelPattern.MatchString(a.Label) {
			return fmt.Errorf("label %q must be one word of up to 20 letters, digits, - or _", a.Label)
		}
	}
	taken := map[string]bool{}
	for _, name := range c.Names() {
		if taken[strings.ToLower(name)] {
			return fmt.Errorf("two accounts are both named %q; give one a label", name)
		}
		taken[strings.ToLower(name)] = true
	}
	if err := c.validateExtraModels(); err != nil {
		return err
	}
	if err := c.validateAdvisorPin(); err != nil {
		return err
	}
	return c.validateAffinity()
}

// validateAffinity checks the directory and the pins. Messages never name a folder or a session:
// they reach the log and the page, and a folder name is user data.
func (c Config) validateAffinity() error {
	a := c.Affinity
	if a.ProjectsDir == "" {
		return fmt.Errorf("affinity.projects_dir must not be empty")
	}
	if _, err := parseIdle(a.MoveIdleAfter); err != nil {
		return err
	}
	if _, err := ParseHold(a.HoldPins); err != nil {
		return err
	}
	if len(a.FolderPins) > MaxFolderPins {
		return fmt.Errorf("affinity.folder_pins holds at most %d pins", MaxFolderPins)
	}
	if len(a.SessionPins) > MaxSessionPins {
		return fmt.Errorf("affinity.session_pins holds at most %d pins", MaxSessionPins)
	}
	for folder, account := range a.FolderPins {
		if !affinity.ValidProject(folder) {
			return fmt.Errorf("affinity.folder_pins: a folder name is not valid")
		}
		if !c.Managed(account) {
			return fmt.Errorf("affinity.folder_pins: a pin names an account that is not configured")
		}
	}
	for session, account := range a.SessionPins {
		if !affinity.ValidSID(session) {
			return fmt.Errorf("affinity.session_pins: a session id is not valid")
		}
		if !c.Managed(account) {
			return fmt.Errorf("affinity.session_pins: a pin names an account that is not configured")
		}
	}
	return nil
}

// validSteps: at least one step, each capping above 0 and at most maxCap, until 0 (the reset
// itself) to under window hours before the reset, no two at the same hours.
func validSteps(steps []ReserveStep, maxCap, window float64) error {
	if len(steps) == 0 {
		return fmt.Errorf("a reserve needs at least one step")
	}
	seen := map[float64]bool{}
	for _, s := range steps {
		switch {
		case s.Cap <= 0 || s.Cap > maxCap:
			return fmt.Errorf("a step's cap must be above 0 and at most %v, got %v", maxCap, s.Cap)
		case s.Hours < 0 || s.Hours >= window:
			return fmt.Errorf("a step ends from 0 to under %v hours before the reset, got %v", window, s.Hours)
		case seen[s.Hours]:
			return fmt.Errorf("two steps end %v hours before the reset", s.Hours)
		}
		seen[s.Hours] = true
	}
	// use only grows toward the reset, so a later step allowing less than an earlier one would
	// just stop the account
	sorted := append([]ReserveStep(nil), steps...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Hours > sorted[j].Hours })
	for i := 1; i < len(sorted); i++ {
		if sorted[i].Cap < sorted[i-1].Cap {
			return fmt.Errorf("a later step allows less (%v%%) than an earlier one (%v%%)", sorted[i].Cap, sorted[i-1].Cap)
		}
	}
	return nil
}

var labelPattern = regexp.MustCompile(`^[\p{L}\p{N}_-]{1,20}$`)

var authPrefix = regexp.MustCompile(`^(claude|codex)-[0-9a-f]+-`)

// emailOf is the e-mail inside a CPA auth file name, or the name itself.
func emailOf(authFile string) string {
	return strings.TrimSuffix(authPrefix.ReplaceAllString(authFile, ""), ".json")
}

// shortName names an account in an error message, which reaches the log: its label, else the local
// part of its e-mail.
func shortName(a Account) string {
	if a.Label != "" {
		return a.Label
	}
	name := emailOf(a.AuthFile)
	if at := strings.LastIndex(name, "@"); at >= 0 {
		name = name[:at]
	}
	return name
}

// Names is each account's name, by auth file: its label, else the e-mail's local part (user for
// user@example.com), with the domain added when two unlabelled accounts share a local part
// (user-example, user-sample). The Management Center, the HUD and their commands all use these.
func (c Config) Names() map[string]string {
	split := func(authFile string) (local, domain string) {
		e := emailOf(authFile)
		at := strings.LastIndex(e, "@")
		if at < 0 {
			return e, ""
		}
		return e[:at], strings.SplitN(e[at+1:], ".", 2)[0]
	}
	count := map[string]int{}
	for _, a := range c.Accounts {
		if a.Label == "" {
			local, _ := split(a.AuthFile)
			count[strings.ToLower(local)]++
		}
	}
	out := map[string]string{}
	for _, a := range c.Accounts {
		local, domain := split(a.AuthFile)
		switch {
		case a.Label != "":
			out[a.AuthFile] = a.Label
		case count[strings.ToLower(local)] > 1 && domain != "":
			out[a.AuthFile] = local + "-" + domain
		default:
			out[a.AuthFile] = local
		}
	}
	return out
}

func (c Config) Managed(authFile string) bool {
	for _, a := range c.Accounts {
		if a.AuthFile == authFile {
			return true
		}
	}
	return false
}
