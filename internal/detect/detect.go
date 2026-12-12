// Package detect watches Claude Code transcripts for the "usage limit
// reached" record that Claude Code writes when an account runs out.
package detect

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/jauharibill/aswap/internal/tail"
)

// Limit is one usage-limit record from a transcript.
type Limit struct {
	SessionID string
	At        time.Time // when Claude Code wrote it
	ResetsAt  time.Time
	Type      string // five_hour, seven_day, … ("" if Claude Code did not say)
	Text      string // the line Claude Code showed, e.g. "You've hit your 5-hour limit · resets 2:10pm (Asia/Jakarta)"
	File      string
}

// fallbackWait is used when a record carries no reset time.
const fallbackWait = 5 * time.Hour

type record struct {
	Type              string    `json:"type"`
	IsAPIErrorMessage bool      `json:"isApiErrorMessage"`
	APIError          string    `json:"apiError"`
	SessionID         string    `json:"sessionId"`
	Timestamp         time.Time `json:"timestamp"`
	QuotaLimits       *quota    `json:"quotaLimits"`
	APIErrorParams    struct {
		RateLimitInfo *quota `json:"rate_limit_info"`
		PlanLimitLine string `json:"plan_limit_line"`
	} `json:"apiErrorParams"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type quota struct {
	ResetsAt      int64  `json:"resetsAt"`
	RateLimitType string `json:"rateLimitType"`
}

// ParseLine returns the limit in one transcript line, if it is one.
// Only apiError "usage_limit_reached" counts: a bare rate_limit error can
// be a short-lived 429 that Claude Code retries by itself.
func ParseLine(line []byte) (Limit, bool) {
	if !bytes.Contains(line, []byte(`"usage_limit_reached"`)) {
		return Limit{}, false
	}
	var r record
	if err := json.Unmarshal(line, &r); err != nil {
		return Limit{}, false
	}
	if r.APIError != "usage_limit_reached" {
		return Limit{}, false
	}
	l := Limit{SessionID: r.SessionID, At: r.Timestamp, Text: r.APIErrorParams.PlanLimitLine}
	q := r.QuotaLimits
	if q == nil || q.ResetsAt == 0 {
		q = r.APIErrorParams.RateLimitInfo
	}
	if q != nil && q.ResetsAt > 0 {
		l.ResetsAt = time.Unix(q.ResetsAt, 0)
		l.Type = q.RateLimitType
	}
	if l.Text == "" {
		l.Text = contentText(r.Message.Content)
	}
	if l.ResetsAt.IsZero() {
		base := l.At
		if base.IsZero() {
			base = time.Now()
		}
		l.ResetsAt = base.Add(fallbackWait)
	}
	return l, true
}

func contentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var out []string
		for _, p := range parts {
			if p.Text != "" {
				out = append(out, p.Text)
			}
		}
		return strings.Join(out, " ")
	}
	return ""
}

// Watcher tails one session's transcript, projects/<slug>/<Session>.jsonl,
// and reports limit records written after Since. It reads only that file:
// projects/ is shared by every account and other sessions may run in the
// same folder, so their limits must not move this one. If the file existed
// when the watcher started it is read from its size at that moment.
// Partial last lines wait for the rest.
type Watcher struct {
	Dir     string
	Session string
	Since   time.Time
	file    *tail.File
}

// NewWatcher starts watching dir/<session>.jsonl. Neither needs to exist
// yet. An empty session watches nothing.
func NewWatcher(dir, session string, since time.Time) *Watcher {
	w := &Watcher{Dir: dir, Session: session, Since: since}
	if session != "" {
		w.file = tail.Open(w.path())
	}
	return w
}

func (w *Watcher) path() string { return filepath.Join(w.Dir, w.Session+".jsonl") }

// Poll reads what was appended since the last call.
func (w *Watcher) Poll() []Limit {
	if w.file == nil {
		return nil
	}
	var out []Limit
	for _, line := range w.file.Lines() {
		l, ok := ParseLine(line)
		if !ok {
			continue
		}
		if l.At.IsZero() {
			l.At = time.Now()
		}
		// Since also drops old records copied into a new file, e.g. by
		// --fork-session.
		if l.At.Before(w.Since) {
			continue
		}
		l.File = w.file.Path
		if l.SessionID == "" {
			l.SessionID = strings.TrimSuffix(filepath.Base(w.file.Path), ".jsonl")
		}
		out = append(out, l)
	}
	return out
}
