package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/provider"
)

// limitLine is shaped like a real Claude Code 2.1.x usage-limit record.
const limitLine = `{"type":"assistant","isApiErrorMessage":true,"error":"rate_limit","apiError":"usage_limit_reached","sessionId":"s1","timestamp":"2026-12-11T05:46:21.725Z","quotaLimits":{"status":"rejected","resetsAt":1796973000,"rateLimitType":"five_hour"},"apiErrorParams":{"rate_limit_info":{"status":"rejected","resetsAt":1796973000,"rateLimitType":"five_hour"},"plan_limit_line":"You've hit your 5-hour limit"},"message":{"content":[{"type":"text","text":"You've hit your 5-hour limit"}]}}`

// profileDir makes a profile whose config dir is a temp directory, so a
// test never reads the real ~/.claude.
func profileDir(t *testing.T) config.Profile {
	t.Helper()
	t.Setenv("ASWAP_HOME", t.TempDir())
	dir := t.TempDir()
	return config.Profile{Name: "work", Dir: dir}
}

func TestStartNamesANewSessionAndWatchesIt(t *testing.T) {
	p := profileDir(t)
	l, err := (Provider{}).Start(nil, p, []string{"--model", "opus", "hello"}, "/tmp/x")
	if err != nil {
		t.Fatal(err)
	}
	if l.SessionID == "" {
		t.Fatal("a new conversation needs an id so only its transcript is watched")
	}
	if l.Args[0] != "--session-id" || l.Args[1] != l.SessionID {
		t.Fatalf("args = %v, want --session-id %s first", l.Args, l.SessionID)
	}
	// The user's own flags and prompt are kept after the id.
	if strings.Join(l.Args[2:], " ") != "--model opus hello" {
		t.Fatalf("user args changed: %v", l.Args)
	}
	if !l.Watch || !l.Switch {
		t.Fatalf("launch = %+v, want watch and switch", l)
	}
	if len(l.SessionID) != 36 || l.SessionID[14] != '4' {
		t.Fatalf("session id %q does not look like a v4 uuid", l.SessionID)
	}
}

func TestStartKeepsTheSessionIdTheUserGave(t *testing.T) {
	p := profileDir(t)
	l, _ := (Provider{}).Start(nil, p, []string{"--session-id", "mine", "hi"}, "/tmp/x")
	if l.SessionID != "mine" {
		t.Fatalf("session = %q, want the user's own id", l.SessionID)
	}
	if strings.Join(l.Args, " ") != "--session-id mine hi" {
		t.Fatalf("args = %v, want them untouched", l.Args)
	}
}

func TestStartFollowsAResumedSessionThatExists(t *testing.T) {
	p := profileDir(t)
	dir := filepath.Join(p.Dir, "projects", "-tmp-x")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "old.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, _ := (Provider{}).Start(nil, p, []string{"--resume", "old"}, "/tmp/x")
	if l.SessionID != "old" || !l.Watch || !l.Switch {
		t.Fatalf("launch = %+v, want the existed session watched", l)
	}
	if strings.Join(l.Args, " ") != "--resume old" {
		t.Fatalf("args = %v, want them untouched", l.Args)
	}
}

func TestStartStillWatchesASessionItCannotName(t *testing.T) {
	p := profileDir(t)
	cases := map[string][]string{
		"resume picker":     {"--resume"},
		"--fork-session":    {"--resume", "old", "--fork-session"},
		"unknown resume id": {"--resume", "gone"},
	}
	for name, args := range cases {
		l, err := (Provider{}).Start(nil, p, args, "/tmp/x")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !l.Watch || !l.Switch {
			t.Errorf("%s: launch = %+v, want watch and switch kept: the transcript is found as Claude Code writes it, and the usage probe does not need it", name, l)
		}
		if l.Note == "" {
			t.Errorf("%s: no note explains how an unnamed session is followed", name)
		}
	}
}

func TestStartFollowsTheNewestTranscriptOnContinue(t *testing.T) {
	p := profileDir(t)
	dir := filepath.Join(p.Dir, "projects", "-tmp-x")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]time.Time{
		"older.jsonl": time.Now().Add(-time.Hour),
		"newer.jsonl": time.Now(),
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	l, _ := (Provider{}).Start(nil, p, []string{"-c"}, "/tmp/x")
	if l.SessionID != "newer" {
		t.Fatalf("session = %q, want the newest transcript", l.SessionID)
	}
	if !l.Watch || !l.Switch {
		t.Fatalf("launch = %+v", l)
	}
}

func TestStartRecordsButDoesNotSwitchAPrintRun(t *testing.T) {
	p := profileDir(t)
	l, _ := (Provider{}).Start(nil, p, []string{"-p", "hi"}, "/tmp/x")
	if !l.Watch {
		t.Fatal("a one-shot run should still record the limit it hits")
	}
	if l.Switch {
		t.Fatal("a one-shot run has already printed its answer, so it cannot be resumed")
	}
}

func TestStartLeavesWorktreesAlone(t *testing.T) {
	p := profileDir(t)
	l, _ := (Provider{}).Start(nil, p, []string{"--worktree", "fix"}, "/tmp/x")
	if l.Watch || l.Switch {
		t.Fatalf("launch = %+v: another folder cannot be watched from here", l)
	}
	if !strings.Contains(l.Note, "--worktree") {
		t.Fatalf("note = %q", l.Note)
	}
	if strings.Join(l.Args, " ") != "--worktree fix" {
		t.Fatalf("args = %v", l.Args)
	}
}

func TestResumeKeepsOptionsButNotTheFirstPrompt(t *testing.T) {
	got := (Provider{}).Resume([]string{"--model", "opus", "--", "hi", "there"}, "abc", "")
	if strings.Join(got, " ") != "--model opus --resume abc" {
		t.Fatalf("resume args = %v", got)
	}
	withPrompt := (Provider{}).Resume([]string{"--model", "opus", "hi"}, "abc", "go on")
	if strings.Join(withPrompt, " ") != "--model opus --resume abc -- go on" {
		t.Fatalf("resume args with a prompt = %v", withPrompt)
	}
}

func TestPassthroughOnlyForClaudeSubcommands(t *testing.T) {
	if !(Provider{}).Passthrough([]string{"mcp", "list"}) {
		t.Error("a subcommand should be passed through")
	}
	if (Provider{}).Passthrough([]string{"--model", "opus"}) {
		t.Error("a normal run is not a subcommand")
	}
}

func TestIdentityAndLoginArgs(t *testing.T) {
	p := Provider{}
	if p.Kind() != config.Claude {
		t.Errorf("kind = %q", p.Kind())
	}
	if got := p.Bin(&config.Config{ClaudeBin: "/opt/claude"}); got != "/opt/claude" {
		t.Errorf("bin = %q", got)
	}
	if got := p.LoginArgs(); strings.Join(got, " ") != "/login" {
		t.Errorf("login args = %v", got)
	}
	t.Setenv("ASWAP_HOME", "/tmp/aswap-home")
	if got := p.NewProfileDir("work"); got != "/tmp/aswap-home/profiles/work" {
		t.Errorf("new profile dir = %q", got)
	}
}

func TestWatchReportsTheLimitsTheTranscriptGains(t *testing.T) {
	p := profileDir(t)
	dir := filepath.Join(p.Dir, "projects", "-tmp-x")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w := (Provider{}).Watch(nil, p, "/tmp/x", "s1", time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC))
	if err := os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(limitLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := w.Poll()
	if len(got) != 1 {
		t.Fatalf("limits = %+v", got)
	}
	l := got[0]
	if l.SessionID != "s1" || l.Type != "five_hour" || l.Text == "" {
		t.Fatalf("limit = %+v", l)
	}
	if !l.ResetsAt.Equal(time.Unix(1796973000, 0)) {
		t.Fatalf("resetsAt = %v", l.ResetsAt)
	}
	// Poll only returns new records.
	if again := w.Poll(); len(again) != 0 {
		t.Fatalf("the same record came back twice: %+v", again)
	}
}

func TestWatchIgnoresRecordsFromBeforeTheRun(t *testing.T) {
	p := profileDir(t)
	dir := filepath.Join(p.Dir, "projects", "-tmp-x")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(limitLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := (Provider{}).Watch(nil, p, "/tmp/x", "s1", time.Now())
	if got := w.Poll(); len(got) != 0 {
		t.Fatalf("an old limit must not count: %+v", got)
	}
}

// The adapter must satisfy the interface aswap's runner relies on.
var _ provider.Provider = Provider{}
