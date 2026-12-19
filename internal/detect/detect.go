// Package detect watches Claude Code transcripts for the "usage limit
// reached" record that Claude Code writes when an account runs out.
package detect

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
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
//
// One session id is not enough in practice: /clear and /resume move the
// conversation to a new id that aswap cannot know up front, and a limit
// hit there is still this account's limit. So the watcher also follows
// other transcripts in the same folder that belong to the same account,
// identified by the session-owner record Claude Code writes into each one.
type Watcher struct {
	Dir     string
	Session string
	Since   time.Time
	file    *tail.File
	account string
	others  map[string]*tail.File
	skipped map[string]bool
}

// NewWatcher starts watching dir/<session>.jsonl. Neither needs to exist
// yet. An empty session adopts the transcript this run writes or
// resumes, once Claude Code writes one.
func NewWatcher(dir, session string, since time.Time) *Watcher {
	w := &Watcher{Dir: dir, Session: session, Since: since,
		others: map[string]*tail.File{}, skipped: map[string]bool{}}
	if session != "" {
		w.file = tail.Open(w.path())
		w.account = readAccount(w.path())
	}
	return w
}

func (w *Watcher) path() string { return filepath.Join(w.Dir, w.Session+".jsonl") }

// CurrentSession is the transcript id this watcher reports; "" while it
// has found none. For a run without a known session this becomes the id
// of the transcript the run writes or resumes, so a switch can continue it.
func (w *Watcher) CurrentSession() string {
	if w.file == nil {
		return ""
	}
	return strings.TrimSuffix(filepath.Base(w.file.Path), ".jsonl")
}

// discover adopts the transcript most recently written in the project
// folder since the run started. Only transcripts Claude Code writes
// during this run qualify, so an older session of another account
// cannot move this one.
func (w *Watcher) discover() {
	if w.Dir == "" {
		return
	}
	entries, err := os.ReadDir(w.Dir)
	if err != nil {
		return
	}
	var best string
	var bestT time.Time
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		path := filepath.Join(w.Dir, name)
		if w.skipped[path] {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().Before(w.Since) {
			continue
		}
		if info.ModTime().After(bestT) {
			best, bestT = path, info.ModTime()
		}
	}
	if best == "" {
		return
	}
	w.file = tail.FromStart(best)
	w.account = readAccount(best)
}

func (w *Watcher) Poll() []Limit {
	var out []Limit
	if w.file == nil {
		if w.Session != "" {
			return nil
		}
		// A run without a known session (resume picker, /clear): adopt
		// the transcript Claude Code writes or resumes during this run.
		w.discover()
		if w.file == nil {
			return nil
		}
	}
	if w.account == "" {
		// The transcript may have appeared after the run started.
		w.account = readAccount(w.file.Path)
	}
	out = append(out, w.limits(w.file)...)
	out = append(out, w.limitsInFolder(out)...)
	return out
}

// limitsInFolder reports limit records from other transcripts of the same
// account in the same project folder, so /clear and /resume do not hide
// the limit from this run.
func (w *Watcher) limitsInFolder(found []Limit) []Limit {
	if w.Dir == "" || w.account == "" {
		return nil
	}
	entries, err := os.ReadDir(w.Dir)
	if err != nil {
		return nil
	}
	var out []Limit
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		path := filepath.Join(w.Dir, name)
		if path == w.file.Path || w.skipped[path] {
			continue
		}
		f, known := w.others[path]
		if !known {
			info, err := e.Info()
			if err != nil || info.ModTime().Before(w.Since) {
				w.skipped[path] = true
				continue
			}
			if acct := readAccount(path); acct != w.account {
				// Another account's session in the same folder. It
				// shares the project path but not the limit.
				w.skipped[path] = true
				continue
			}
			f = tail.FromStart(path)
			w.others[path] = f
		}
		out = append(out, w.limits(f)...)
	}
	return append(found, out...)
}

// limits parses the lines appended to f since the last call.
func (w *Watcher) limits(f *tail.File) []Limit {
	var out []Limit
	for _, line := range f.Lines() {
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
		l.File = f.Path
		if l.SessionID == "" {
			l.SessionID = strings.TrimSuffix(filepath.Base(f.Path), ".jsonl")
		}
		out = append(out, l)
	}
	return out
}

// readAccount is the accountUuid Claude Code records in a transcript, or
// "" when the file does not exist yet or has no owner record.
func readAccount(path string) string {
	fh, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer fh.Close()
	head, err := io.ReadAll(io.LimitReader(fh, 32<<10))
	if err != nil {
		return ""
	}
	i := bytes.Index(head, []byte(`"session-owner"`))
	if i < 0 {
		return ""
	}
	rest := head[i:]
	const marker = `"accountUuid":"`
	j := bytes.Index(rest, []byte(marker))
	if j < 0 {
		return ""
	}
	rest = rest[j+len(marker):]
	k := bytes.IndexByte(rest, '"')
	if k < 0 {
		return ""
	}
	return string(rest[:k])
}
