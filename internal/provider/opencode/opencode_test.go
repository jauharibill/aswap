package opencode

import (
	"fmt"
	"os/exec"
	"reflect"
	"testing"
	"time"

	"github.com/jauharibill/aswap/internal/config"
)

func TestParseReadsTheSessionAndKeepsOptions(t *testing.T) {
	p := Parse([]string{"run", "--model", "anthropic/claude", "-s", "ses_abc", "hello"})
	if !p.Run || p.SessionID != "ses_abc" {
		t.Fatalf("got %+v", p)
	}
	if !reflect.DeepEqual(p.Keep, []string{"--model", "anthropic/claude"}) {
		t.Errorf("Keep = %q", p.Keep)
	}
}

func TestResumeArgsNamesTheSession(t *testing.T) {
	got := Parse([]string{"--model", "m", "-c"}).ResumeArgs("ses_x", "")
	want := []string{"--model", "m", "--session", "ses_x"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	// `opencode run` with no message would exit at once; its message
	// is a positional argument, not a flag.
	got = Parse([]string{"run", "do the thing"}).ResumeArgs("ses_x", "")
	want = []string{"run", "--session", "ses_x", "continue"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestStartAddsStandalone(t *testing.T) {
	// Without --standalone the command talks to the background server,
	// which may still be signed in as the account we just left.
	l, err := Provider{}.Start(&config.Config{}, config.Profile{Provider: config.Opencode}, []string{"run", "hi"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The flag goes after the subcommand: opencode's first positional
	// is the directory to work in.
	want := []string{"run", "--standalone", "hi"}
	if !reflect.DeepEqual(l.Args, want) {
		t.Fatalf("got %q, want %q", l.Args, want)
	}
	l, _ = Provider{}.Start(&config.Config{}, config.Profile{Provider: config.Opencode}, nil, t.TempDir())
	if len(l.Args) != 1 || l.Args[0] != "--standalone" {
		t.Fatalf("an interactive run should just get --standalone, got %q", l.Args)
	}
	cfg := &config.Config{OpencodeSharedServer: true}
	l, _ = Provider{}.Start(cfg, config.Profile{Provider: config.Opencode}, []string{"run", "hi"}, t.TempDir())
	if !reflect.DeepEqual(l.Args, []string{"run", "hi"}) {
		t.Errorf("opencode_shared_server should leave the command alone, got %q", l.Args)
	}
}

// TestResumeFromTheArgumentsTheUserTyped guards the path that broke
// once: aswap resumes from the user's own command line, not from the
// one it launched, so the added --standalone does not hide the "run"
// subcommand from the parser.
func TestResumeFromTheArgumentsTheUserTyped(t *testing.T) {
	userArgs := []string{"run", "--model", "m", "write the tests"}
	l, err := Provider{}.Start(&config.Config{}, config.Profile{Provider: config.Opencode}, userArgs, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if l.Args[0] != "run" {
		t.Fatalf("launch args = %q", l.Args)
	}
	got := Provider{}.Resume(userArgs, "ses_x", "")
	want := []string{"run", "--standalone", "--model", "m", "--session", "ses_x", "continue"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	// With a resume_prompt the nudge is replaced by the user's message.
	got = Provider{}.Resume(userArgs, "ses_x", "carry on")
	if got[len(got)-1] != "carry on" {
		t.Errorf("got %q", got)
	}
}

func TestQuotaErrorsAreLimitsAndOthersAreNot(t *testing.T) {
	limits := []sessionError{
		{Type: "provider.quota", Message: "Rate limit exceeded. Please try again later.", Status: 429},
		{Type: "provider.error", Message: "Payment Required: You have depleted your monthly included credits.", Status: 402},
	}
	for _, e := range limits {
		if !e.IsLimit() {
			t.Errorf("%+v should be a usage limit", e)
		}
	}
	others := []sessionError{
		{Type: "aborted", Message: "Aborted"},
		{Type: "provider.auth", Message: "Request failed: 401", Status: 401},
		{Type: "provider.error", Message: "Your authentication token has been invalidated.", Status: 401},
		{Type: "provider.invalid-request", Message: "Model exo-free has been deprecated.", Status: 410},
		// A bare 429 from a provider is often a burst limit that clears
		// in seconds; switching the machine-wide account for it would
		// be too eager.
		{Type: "provider.error", Message: "Too Many Requests", Status: 429},
	}
	for _, e := range others {
		if e.IsLimit() {
			t.Errorf("%+v must not trigger a switch", e)
		}
	}
}

func TestResetsAtFromHeadersAndBody(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	var e sessionError
	e.Response.Headers = map[string]string{"retry-after": "120"}
	if got := e.ResetsAt(now); !got.Equal(now.Add(2 * time.Minute)) {
		t.Errorf("retry-after: got %v", got)
	}
	want := now.Add(time.Hour)
	e = sessionError{}
	e.Response.Headers = map[string]string{"anthropic-ratelimit-unified-reset": fmt.Sprint(want.Unix())}
	if got := e.ResetsAt(now); got.Unix() != want.Unix() {
		t.Errorf("unified-reset: got %v, want %v", got, want)
	}
	e = sessionError{}
	e.Response.Body = fmt.Sprintf(`{"error":{"type":"rate_limit"},"resets_at":%d}`, want.Unix())
	if got := e.ResetsAt(now); got.Unix() != want.Unix() {
		t.Errorf("body: got %v, want %v", got, want)
	}
	if got := (sessionError{}).ResetsAt(now); !got.IsZero() {
		t.Errorf("want the zero time when nobody says, got %v", got)
	}
}

func TestSessionIDIsCheckedBeforeItReachesSQL(t *testing.T) {
	for _, bad := range []string{"ses_x'; drop table session_v2;--", "", "a b"} {
		if ValidSessionID(bad) {
			t.Errorf("%q should be rejected", bad)
		}
	}
	if !ValidSessionID("ses_d96c61683ffeDvt182kmqGXAqN") {
		t.Error("a real OpenCode id should be accepted")
	}
}

// newDB builds a database with the tables aswap reads, in the shape
// OpenCode v2 uses.
func newDB(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("sqlite3 is not installed")
	}
	schema := `
create table session_v2 (id text primary key, project_id text not null default 'p',
  parent_id text, slug text not null default 's', directory text not null,
  title text, version text not null default '2', time_created integer not null,
  time_updated integer not null);
create table session_message (id text primary key, session_id text not null,
  type text not null, seq integer not null, time_created integer not null,
  time_updated integer not null, data text not null);`
	run(t, dir, schema)
}

func run(t *testing.T, dir, sql string) {
	t.Helper()
	cmd := exec.Command("sqlite3", dbPath(dir), sql)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v: %s", err, out)
	}
}

func TestWatcherFindsTheSessionAndItsQuotaError(t *testing.T) {
	dir := t.TempDir()
	newDB(t, dir)
	cwd := "/work/app"
	start := time.Now()

	// A session from before this run, with a quota error, must be left
	// alone.
	run(t, dir, fmt.Sprintf(`insert into session_v2 (id, directory, time_created, time_updated)
		values ('ses_old', '%s', %d, %d);
		insert into session_message (id, session_id, type, seq, time_created, time_updated, data)
		values ('msg_old','ses_old','assistant',1,%d,%d,'{"error":{"type":"provider.quota","message":"old"}}');`,
		cwd, start.Add(-time.Hour).UnixMilli(), start.Add(-time.Hour).UnixMilli(),
		start.Add(-time.Hour).UnixMilli(), start.Add(-time.Hour).UnixMilli()))

	w := &watcher{dataDir: dir, cwd: cwd, since: start, seen: start, fallback: time.Hour}
	if got := w.Poll(); len(got) != 0 {
		t.Fatalf("an older session must not count: %+v", got)
	}

	// This run's session hits the limit.
	at := start.Add(time.Minute)
	run(t, dir, fmt.Sprintf(`insert into session_v2 (id, directory, time_created, time_updated)
		values ('ses_new', '%s', %d, %d);
		insert into session_message (id, session_id, type, seq, time_created, time_updated, data)
		values ('msg_new','ses_new','assistant',1,%d,%d,'{"error":{"type":"provider.quota","message":"Rate limit exceeded. Please try again later.","status":429}}');`,
		cwd, start.Add(time.Second).UnixMilli(), at.UnixMilli(), at.UnixMilli(), at.UnixMilli()))

	got := w.Poll()
	if len(got) != 1 {
		t.Fatalf("want one limit, got %+v", got)
	}
	if got[0].SessionID != "ses_new" {
		t.Errorf("SessionID = %q, want ses_new", got[0].SessionID)
	}
	if d := time.Until(got[0].ResetsAt); d < 55*time.Minute || d > 61*time.Minute {
		t.Errorf("want the 1h fallback, got %v", d)
	}
	if again := w.Poll(); len(again) != 0 {
		t.Errorf("a limit should be reported once, got %+v", again)
	}
}

func TestWatcherSeesASubAgentsLimit(t *testing.T) {
	dir := t.TempDir()
	newDB(t, dir)
	cwd := "/work/app"
	start := time.Now()
	at := start.Add(time.Minute)
	run(t, dir, fmt.Sprintf(`insert into session_v2 (id, directory, time_created, time_updated)
		values ('ses_main', '%s', %d, %d);
		insert into session_v2 (id, parent_id, directory, time_created, time_updated)
		values ('ses_child', 'ses_main', '%s', %d, %d);
		insert into session_message (id, session_id, type, seq, time_created, time_updated, data)
		values ('m1','ses_child','assistant',1,%d,%d,'{"error":{"type":"provider.quota","message":"limit","status":429}}');`,
		cwd, start.Add(time.Second).UnixMilli(), at.UnixMilli(),
		cwd, start.Add(2*time.Second).UnixMilli(), at.UnixMilli(), at.UnixMilli(), at.UnixMilli()))

	w := &watcher{dataDir: dir, cwd: cwd, since: start, seen: start, fallback: time.Hour}
	got := w.Poll()
	if len(got) != 1 || got[0].SessionID != "ses_main" {
		t.Fatalf("want the parent session to be resumed, got %+v", got)
	}
}

func TestWatcherIgnoresNonLimitErrors(t *testing.T) {
	dir := t.TempDir()
	newDB(t, dir)
	cwd := "/work/app"
	start := time.Now()
	at := start.Add(time.Minute)
	run(t, dir, fmt.Sprintf(`insert into session_v2 (id, directory, time_created, time_updated)
		values ('ses_a', '%s', %d, %d);
		insert into session_message (id, session_id, type, seq, time_created, time_updated, data)
		values ('m1','ses_a','assistant',1,%d,%d,'{"error":{"type":"aborted","message":"Aborted"}}'),
		       ('m2','ses_a','assistant',2,%d,%d,'{"error":{"type":"provider.auth","message":"Request failed: 401","status":401}}');`,
		cwd, start.Add(time.Second).UnixMilli(), at.UnixMilli(),
		at.UnixMilli(), at.UnixMilli(), at.UnixMilli(), at.UnixMilli()))

	w := &watcher{dataDir: dir, cwd: cwd, since: start, seen: start, fallback: time.Hour}
	if got := w.Poll(); len(got) != 0 {
		t.Fatalf("an abort or a signed-out account must not switch: %+v", got)
	}
}
