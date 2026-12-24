// Package quota turns Anthropic rate-limit data into per-account, per-bucket readings.
package quota

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Bucket string

const (
	Main    Bucket = "main"
	Fable   Bucket = "fable"
	Session Bucket = "session"
)

const week = 7 * 24 * time.Hour

// The upstream's numbers are not trusted. A utilization is a percent of a limit: not finite, it
// never reaches a cap and cannot be written as JSON; use past 100 comes with extra usage, but not
// ten times over. A reset is at most a week ahead, or just passed.
const (
	maxUtil   = 1000.0
	resetSpan = 8 * 24 * time.Hour
)

func saneUtil(percent float64) bool { return percent >= 0 && percent <= maxUtil } // NaN is neither

// saneReset compares whole seconds: a time built from an absurd number would overflow.
func saneReset(unix int64, now time.Time) bool {
	span := int64(resetSpan / time.Second)
	return unix >= now.Unix()-span && unix <= now.Unix()+span
}

// Reading is one quota observation. ResetsAt is nil only for Session: no 5-hour window is running.
type Reading struct {
	Util       float64    `json:"util"`
	ResetsAt   *time.Time `json:"resets_at"`
	ObservedAt time.Time  `json:"observed_at"`
	Source     string     `json:"source"` // header | probe | anchor | estimate
}

func (r Reading) Running(now time.Time) bool { return r.ResetsAt != nil && r.ResetsAt.After(now) }

type Readings map[Bucket]Reading

const headerPrefix = "Anthropic-Ratelimit-Unified-"

func headerReading(h http.Header, window string, now time.Time) (Reading, bool) {
	util, errUtil := strconv.ParseFloat(h.Get(headerPrefix+window+"-Utilization"), 64)
	reset, errReset := strconv.ParseInt(h.Get(headerPrefix+window+"-Reset"), 10, 64)
	if errUtil != nil || errReset != nil || !saneUtil(util*100) || !saneReset(reset, now) {
		return Reading{}, false
	}
	at := time.Unix(reset, 0).UTC()
	return Reading{Util: util * 100, ResetsAt: &at, ObservedAt: now, Source: "header"}, true
}

// FromHeaders reads the shared 5-hour window and, when weekly is set, the all-models weekly window.
// The caller sets weekly for a model of a configured bucket or of the Fable/Mythos share: the
// unified 7d header is the all-models window on a Fable or Mythos request too (their use counts
// toward it); the Fable/Mythos share's own weekly limit is only in the usage endpoint (FromProbe).
func FromHeaders(h http.Header, weekly bool, now time.Time) Readings {
	out := Readings{}
	if r, ok := headerReading(h, "5h", now); ok {
		out[Session] = r
	}
	if r, ok := headerReading(h, "7d", now); ok && weekly {
		out[Main] = r
	}
	return out
}

type usageLimit struct {
	Kind     string   `json:"kind"`
	Percent  *float64 `json:"percent"`
	ResetsAt string   `json:"resets_at"`
	Scope    *struct {
		Model *struct {
			DisplayName string `json:"display_name"`
		} `json:"model"`
	} `json:"scope"`
}

func (l usageLimit) bucket() (Bucket, bool) {
	switch l.Kind {
	case "session":
		return Session, true
	case "weekly_all":
		return Main, true
	case "weekly_scoped":
		if l.Scope != nil && l.Scope.Model != nil && strings.EqualFold(l.Scope.Model.DisplayName, "fable") {
			return Fable, true
		}
	}
	return "", false
}

// FromProbe parses GET /api/oauth/usage. A session limit without resets_at is a closed window.
// limits names every bucket the plan has a limit for: a plan may have no 5-hour or no Fable limit.
func FromProbe(body []byte, now time.Time) (readings Readings, limits map[Bucket]bool, err error) {
	var payload struct {
		Limits []usageLimit `json:"limits"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, nil, err
	}
	out := Readings{}
	limits = map[Bucket]bool{}
	for _, l := range payload.Limits {
		b, ok := l.bucket()
		if ok {
			limits[b] = true
		}
		if !ok || l.Percent == nil || !saneUtil(*l.Percent) {
			continue
		}
		r := Reading{Util: *l.Percent, ObservedAt: now, Source: "probe"}
		if l.ResetsAt != "" {
			at, err := time.Parse(time.RFC3339Nano, l.ResetsAt)
			if err != nil || !saneReset(at.Unix(), now) {
				continue
			}
			at = at.UTC()
			r.ResetsAt = &at
		} else if b != Session {
			continue
		}
		out[b] = r
	}
	return out, limits, nil
}

// Merge keeps the newest reading per bucket; on equal times the later source wins.
func Merge(sources ...Readings) Readings {
	out := Readings{}
	for _, src := range sources {
		for b, r := range src {
			if cur, ok := out[b]; !ok || !r.ObservedAt.Before(cur.ObservedAt) {
				out[b] = r
			}
		}
	}
	return out
}

// RollForward: weekly windows run on a fixed schedule; a 5-hour window only runs after use.
func RollForward(in Readings, now time.Time) Readings {
	out := Readings{}
	for b, r := range in {
		switch {
		case r.ResetsAt == nil || r.ResetsAt.After(now):
			out[b] = r
		case b == Session:
			out[b] = Reading{ObservedAt: now, Source: "estimate"}
		default:
			at := nextWeekly(*r.ResetsAt, now)
			out[b] = Reading{ResetsAt: &at, ObservedAt: now, Source: "estimate"}
		}
	}
	return out
}

// nextWeekly is the first reset after now on the weekly schedule that the reset at, not after now,
// is on. It is computed, not stepped to: at may be any time a state file holds.
func nextWeekly(at, now time.Time) time.Time {
	const seconds = int64(week / time.Second)
	whole := (now.Unix() - at.Unix()) / seconds
	next := time.Unix(at.Unix()+whole*seconds, int64(at.Nanosecond())).In(at.Location())
	if !next.After(now) {
		next = next.Add(week)
	}
	return next
}
