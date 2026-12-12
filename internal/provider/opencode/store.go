package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// OpenCode keeps its sessions in one SQLite database in its data
// directory. aswap reads it through the sqlite3 command, read-only, so
// it never opens the database OpenCode is writing to for writing and
// needs no cgo. The tables are session_v2 (one row per session) and
// session_message (one row per message, with the assistant's error in
// its JSON data).
const (
	sessionsTable = "session_v2"
	messagesTable = "session_message"
)

// ErrNoSQLite says the sqlite3 command is missing, so limits cannot be
// watched.
var ErrNoSQLite = errors.New("the sqlite3 command was not found: aswap needs it to read OpenCode's session database")

func dbPath(dataDir string) string { return filepath.Join(dataDir, "opencode.db") }

// haveSQLite reports whether the sqlite3 command is available.
func haveSQLite() bool {
	_, err := exec.LookPath("sqlite3")
	return err == nil
}

// query runs one read-only SQL statement and returns its rows as JSON.
func query(dataDir, sql string) ([]map[string]any, error) {
	if !haveSQLite() {
		return nil, ErrNoSQLite
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sqlite3", "-readonly", "-json", dbPath(dataDir), sql)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("reading OpenCode's session database: %w", err)
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return nil, nil
	}
	var rows []map[string]any
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// quote makes a SQL string literal.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// sessionIDRe matches the ids OpenCode gives its sessions (ses_…), so a
// value taken from the command line is never pasted into SQL unchecked.
var sessionIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidSessionID reports whether s is safe to use as a session id.
func ValidSessionID(s string) bool { return sessionIDRe.MatchString(s) }

// newestSession is the session most recently created in dir at or after
// notBefore. Sub-agent sessions (those with a parent) are skipped: the
// session to continue after a switch is the one the user is in, even
// when a sub-agent was the one that ran into the limit.
func newestSession(dataDir, dir string, notBefore time.Time) (string, time.Time, error) {
	sql := fmt.Sprintf(
		"select id, time_created from %s where directory = %s and parent_id is null and time_created >= %d order by time_created desc limit 1;",
		sessionsTable, quote(dir), notBefore.UnixMilli())
	rows, err := query(dataDir, sql)
	if err != nil || len(rows) == 0 {
		return "", time.Time{}, err
	}
	id, _ := rows[0]["id"].(string)
	return id, msTime(rows[0]["time_created"]), nil
}

// lastSession is the session most recently updated in dir, whenever it
// was created: what `opencode --continue` picks up.
func lastSession(dataDir, dir string) (string, error) {
	sql := fmt.Sprintf(
		"select id from %s where directory = %s and parent_id is null order by time_updated desc limit 1;",
		sessionsTable, quote(dir))
	rows, err := query(dataDir, sql)
	if err != nil || len(rows) == 0 {
		return "", err
	}
	id, _ := rows[0]["id"].(string)
	return id, nil
}

// errorRow is one message that ended in an error.
type errorRow struct {
	At    time.Time
	Error sessionError
}

// sessionError is the error OpenCode stores on an assistant message:
//
//	{"type":"provider.quota","message":"Rate limit exceeded…","status":429,
//	 "response":{"body":"…"}}
type sessionError struct {
	Type     string `json:"type"`
	Message  string `json:"message"`
	Status   int    `json:"status"`
	Response struct {
		Body    string            `json:"body"`
		Headers map[string]string `json:"headers"`
	} `json:"response"`
}

// errorsSince returns the error messages written for a session (and the
// sub-sessions it spawned) after a point in time.
func errorsSince(dataDir, sessionID string, after time.Time) ([]errorRow, error) {
	if !ValidSessionID(sessionID) {
		return nil, fmt.Errorf("unexpected OpenCode session id %q", sessionID)
	}
	id := quote(sessionID)
	sql := fmt.Sprintf(`select time_created, data from %s
		where (session_id = %s or session_id in (select id from %s where parent_id = %s))
		  and time_created > %d and data like '%%"error"%%'
		order by time_created;`,
		messagesTable, id, sessionsTable, id, after.UnixMilli())
	rows, err := query(dataDir, sql)
	if err != nil {
		return nil, err
	}
	var out []errorRow
	for _, r := range rows {
		raw, _ := r["data"].(string)
		var msg struct {
			Error *sessionError `json:"error"`
		}
		if json.Unmarshal([]byte(raw), &msg) != nil || msg.Error == nil {
			continue
		}
		out = append(out, errorRow{At: msTime(r["time_created"]), Error: *msg.Error})
	}
	return out, nil
}

func msTime(v any) time.Time {
	switch n := v.(type) {
	case float64:
		return time.UnixMilli(int64(n))
	case string:
		if i, err := strconv.ParseInt(n, 10, 64); err == nil {
			return time.UnixMilli(i)
		}
	}
	return time.Time{}
}

// IsLimit reports whether an error means this account is out of usage
// for now.
//
// Only OpenCode's own quota type counts, plus 402 Payment Required,
// which is how a depleted plan is reported. A bare 429 does not: a
// provider may answer that to a burst of requests and serve the next
// one, and switching here changes the account every OpenCode run on
// this machine uses. An expired login (provider.auth), an abort or a
// bad request is not a limit either.
func (e sessionError) IsLimit() bool {
	return e.Type == "provider.quota" || e.Status == 402
}

// resetsAtRe finds a reset time in a provider's error body: a unix
// timestamp in seconds, which is how Anthropic and OpenAI report one.
var resetsAtRe = regexp.MustCompile(`"(?:resets_at|resetsAt|reset_at|resetAt)"\s*:\s*"?(\d{9,13})"?`)

// ResetsAt works out when the account may be used again, from the
// error's own fields. It returns the zero time when the provider did
// not say, and the caller falls back to a fixed wait.
func (e sessionError) ResetsAt(now time.Time) time.Time {
	if v := e.Response.Headers["retry-after"]; v != "" {
		if secs, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && secs > 0 {
			return now.Add(time.Duration(secs) * time.Second)
		}
	}
	for _, h := range []string{"anthropic-ratelimit-unified-reset", "x-ratelimit-reset", "x-ratelimit-reset-requests"} {
		if v := e.Response.Headers[h]; v != "" {
			if secs, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && secs > 0 {
				return epoch(secs)
			}
		}
	}
	if m := resetsAtRe.FindStringSubmatch(e.Response.Body); m != nil {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			return epoch(n)
		}
	}
	return time.Time{}
}

// epoch reads a unix timestamp given in seconds or milliseconds.
func epoch(n int64) time.Time {
	if n > 1e11 {
		return time.UnixMilli(n)
	}
	return time.Unix(n, 0)
}
