package codex

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"
)

// A rollout file is JSON lines, one per record:
//
//	{"timestamp":"…","type":"session_meta","payload":{"id":"…","cwd":"…"}}
//	{"timestamp":"…","type":"event_msg","payload":{"type":"token_count",…}}
//
// Codex does not persist its Error events: they are marked transient in
// the rollout policy. What it does persist, and what aswap reads, is
// the token_count snapshot of the rate limit windows and the error on a
// turn that ended badly (turn_complete / turn_aborted).
type line struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type sessionMeta struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	CWD       string `json:"cwd"`
	Timestamp string `json:"timestamp"`
}

type eventPayload struct {
	Type       string      `json:"type"`
	RateLimits *rateLimits `json:"rate_limits"`
	Error      *errorEvent `json:"error"`
}

type rateLimits struct {
	Primary              *window         `json:"primary"`
	Secondary            *window         `json:"secondary"`
	RateLimitReachedType *string         `json:"rate_limit_reached_type"`
	PlanType             json.RawMessage `json:"plan_type"`
}

type window struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes *int64  `json:"window_minutes"`
	ResetsAt      *int64  `json:"resets_at"`
}

type errorEvent struct {
	Message string          `json:"message"`
	Info    json.RawMessage `json:"codex_error_info"`
}

// limitErrorCodes are the CodexErrorInfo values that mean this account
// is out of usage until a window resets. A plain rate_limit_exceeded is
// not here: that can be a short 429 that codex retries by itself.
var limitErrorCodes = map[string]bool{
	"usage_limit_exceeded": true,
	"quota_exceeded":       true,
}

// errorCode reads the error's CodexErrorInfo. The enum has unit
// variants and variants with fields, so it can appear as "code",
// {"type":"code"} or {"code":{…}}; all three are accepted.
func (e *errorEvent) errorCode() string {
	if e == nil || len(e.Info) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(e.Info, &s) == nil {
		return s
	}
	var tagged struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(e.Info, &tagged) == nil && tagged.Type != "" {
		return tagged.Type
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(e.Info, &m) == nil && len(m) == 1 {
		for k := range m {
			return k
		}
	}
	return ""
}

// isLimit reports whether this error means the account ran out.
func (e *errorEvent) isLimit() bool {
	if e == nil {
		return false
	}
	if limitErrorCodes[e.errorCode()] {
		return true
	}
	// Older or unknown builds may only have the message.
	msg := strings.ToLower(e.Message)
	return strings.Contains(msg, "usage limit") || strings.Contains(msg, "quota")
}

// hit is what one rollout line told us.
type hit struct {
	limit    bool
	resetsAt time.Time
	kind     string
	text     string
	at       time.Time
	// snapshot is a rate-limit reading with no limit reached yet; the
	// watcher keeps the newest one to date a later error.
	snapshot bool
}

// parseLine reads one rollout record.
func parseLine(b []byte) (hit, bool) {
	if !bytes.Contains(b, []byte(`"rate_limits"`)) && !bytes.Contains(b, []byte(`"error"`)) {
		return hit{}, false
	}
	var ln line
	if json.Unmarshal(b, &ln) != nil || ln.Type != "event_msg" {
		return hit{}, false
	}
	var ev eventPayload
	if json.Unmarshal(ln.Payload, &ev) != nil {
		return hit{}, false
	}
	h := hit{at: parseTime(ln.Timestamp)}
	switch ev.Type {
	case "token_count":
		if ev.RateLimits == nil {
			return hit{}, false
		}
		return fromRateLimits(ev.RateLimits, h)
	case "turn_complete", "turn_aborted":
		if !ev.Error.isLimit() {
			return hit{}, false
		}
		h.limit, h.text, h.kind = true, ev.Error.Message, ev.Error.errorCode()
		if h.kind == "" {
			h.kind = "usage_limit"
		}
		return h, true
	}
	return hit{}, false
}

// fromRateLimits turns a usage snapshot into a limit when a window is
// full, or into a snapshot that dates a later error.
func fromRateLimits(rl *rateLimits, h hit) (hit, bool) {
	type named struct {
		name string
		w    *window
	}
	reached := rl.RateLimitReachedType != nil && *rl.RateLimitReachedType != ""
	var best *window
	var bestName string
	for _, c := range []named{{"five_hour", rl.Primary}, {"weekly", rl.Secondary}} {
		if c.w == nil {
			continue
		}
		full := c.w.UsedPercent >= 100
		if !full && !reached {
			continue
		}
		// Prefer the window that resets last: that is the one really
		// blocking the account.
		if best == nil || later(c.w, best) {
			best, bestName = c.w, c.name
		}
	}
	if best == nil {
		// Nothing is full. Remember the newest reset times anyway.
		h.snapshot = true
		if w := firstWindow(rl); w != nil && w.ResetsAt != nil {
			h.resetsAt = time.Unix(*w.ResetsAt, 0)
		}
		return h, true
	}
	h.limit, h.kind = true, bestName
	if best.ResetsAt != nil {
		h.resetsAt = time.Unix(*best.ResetsAt, 0)
	}
	if rl.RateLimitReachedType != nil && *rl.RateLimitReachedType != "" {
		h.kind = *rl.RateLimitReachedType
	}
	return h, true
}

func firstWindow(rl *rateLimits) *window {
	if rl.Primary != nil {
		return rl.Primary
	}
	return rl.Secondary
}

func later(a, b *window) bool {
	if a.ResetsAt == nil {
		return false
	}
	if b.ResetsAt == nil {
		return true
	}
	return *a.ResetsAt > *b.ResetsAt
}

func parseTime(s string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000Z"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// readMeta reads the session_meta record that opens a rollout file.
func readMeta(b []byte) (sessionMeta, bool) {
	var ln line
	if json.Unmarshal(b, &ln) != nil || ln.Type != "session_meta" {
		return sessionMeta{}, false
	}
	var m sessionMeta
	if json.Unmarshal(ln.Payload, &m) != nil || m.ID == "" {
		return sessionMeta{}, false
	}
	if m.Timestamp == "" {
		m.Timestamp = ln.Timestamp
	}
	return m, true
}

// isRollout reports whether a file name is a rollout file.
func isRollout(name string) bool {
	return strings.HasPrefix(filepath.Base(name), "rollout-") && strings.HasSuffix(name, ".jsonl")
}
