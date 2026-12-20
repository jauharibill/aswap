package run_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/run"

	_ "github.com/jauharibill/aswap/internal/provider/claude"
	_ "github.com/jauharibill/aswap/internal/provider/codex"
	_ "github.com/jauharibill/aswap/internal/provider/opencode"
)

// These tests drive aswap end to end against stand-in tools: small
// shell scripts that record the argv and the environment they were
// given, write the limit record their real counterpart would write, and
// then wait to be stopped. They check what cannot be checked against
// the real tools here, which need two signed-in accounts: that aswap
// notices the limit, stops the tool, starts the next account with the
// right environment, and resumes the same session.

func writeScript(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
}

// runLog is the record each stand-in tool appends per invocation.
func runLog(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the tool was never run: %v", err)
	}
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func TestCodexSwitchesAccountAndResumesTheSameThread(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ASWAP_HOME", home)
	mainCodex := filepath.Join(home, "main-codex")
	t.Setenv("ASWAP_MAIN_CODEX_DIR", mainCodex)
	if err := os.MkdirAll(filepath.Join(mainCodex, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	t.Chdir(cwd)

	log := filepath.Join(home, "codex.log")
	thread := "11111111-2222-3333-4444-555555555555"
	// The stand-in codex: on a fresh run it writes a rollout file whose
	// usage snapshot is full, as codex does when an account runs out.
	// On `resume <id>` it only records how it was called.
	writeScript(t, filepath.Join(home, "codex"), `
echo "ARGS:$* CODEX_HOME=$CODEX_HOME" >> `+log+`
case "$1" in
  login) echo "Logged in with ChatGPT (tester@example.com)"; exit 0 ;;
esac
case "$*" in
  *resume*) exit 0 ;;
esac
dir="$CODEX_HOME/sessions/2026/12/12"
mkdir -p "$dir"
f="$dir/rollout-2026-12-12T10-00-00-`+thread+`.jsonl"
now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
printf '{"timestamp":"%s","type":"session_meta","payload":{"session_id":"%s","id":"%s","timestamp":"%s","cwd":"%s"}}\n' \
  "$now" "`+thread+`" "`+thread+`" "$now" "$PWD" > "$f"
printf '{"timestamp":"%s","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":100,"window_minutes":300,"resets_at":%s},"secondary":null,"rate_limit_reached_type":"rate_limit_reached"}}}\n' \
  "$now" "$(( $(date +%s) + 7200 ))" >> "$f"
trap 'kill $sleeper 2>/dev/null; exit 0' TERM
sleep 30 &
sleeper=$!
wait $sleeper
`)
	// `codex login status` must answer for profile b to be chosen.
	cfg := &config.Config{
		AutoSwitch: true,
		CodexBin:   filepath.Join(home, "codex"),
		Profiles: []config.Profile{
			{Name: "a", Provider: config.Codex, Dir: filepath.Join(home, "codex-a")},
			{Name: "b", Provider: config.Codex, Dir: filepath.Join(home, "codex-b")},
		},
	}

	done := make(chan int, 1)
	go func() {
		code, err := run.Run(cfg, run.Options{Kind: config.Codex}, []string{"--model", "gpt-5"})
		if err != nil {
			t.Error(err)
		}
		done <- code
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("aswap did not finish: it probably never switched accounts")
	}

	lines := runLog(t, log)
	if len(lines) < 2 {
		t.Fatalf("want a first run and a resumed run, got %q", lines)
	}
	first, last := lines[0], lines[len(lines)-1]
	if !strings.Contains(first, "CODEX_HOME="+filepath.Join(home, "codex-a")) {
		t.Errorf("the first run should use account a: %s", first)
	}
	if !strings.Contains(last, "CODEX_HOME="+filepath.Join(home, "codex-b")) {
		t.Errorf("after the limit the run should move to account b: %s", last)
	}
	if !strings.Contains(last, "ARGS:resume") {
		t.Errorf("the switch should use codex's own resume: %s", last)
	}
	if !strings.Contains(last, thread) {
		t.Errorf("it should resume the same thread %s: %s", thread, last)
	}
	if !strings.Contains(last, "--model gpt-5") {
		t.Errorf("the original options should be kept: %s", last)
	}

	// The limit must be remembered, so the next aswap run starts on b.
	s, err := config.UpdateState(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, limited := s.Limited("codex:a", time.Now()); !limited {
		t.Errorf("account a should be recorded as limited: %+v", s.Limits)
	}
	if _, limited := s.Limited("codex:b", time.Now()); limited {
		t.Error("account b should not be marked limited")
	}
}

func TestClaudeStillSwitchesAfterTheProviderRefactor(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ASWAP_HOME", home)
	mainClaude := filepath.Join(home, "main-claude")
	t.Setenv("ASWAP_MAIN_CLAUDE_DIR", mainClaude)
	t.Setenv("ASWAP_MAIN_CLAUDE_JSON", filepath.Join(home, "main.claude.json"))
	if err := os.MkdirAll(filepath.Join(mainClaude, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "main.claude.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	t.Chdir(cwd)

	log := filepath.Join(home, "claude.log")
	// The stand-in claude writes the usage-limit record Claude Code
	// writes into the session transcript, under the session id aswap
	// gave it with --session-id.
	writeScript(t, filepath.Join(home, "claude"), `
echo "ARGS:$* DIR=$CLAUDE_CONFIG_DIR" >> `+log+`
case "$1 $2" in
  "auth status") echo '{"loggedIn":true,"authMethod":"claude.ai","email":"t@example.com","subscriptionType":"max"}'; exit 0 ;;
esac
case "$*" in
  *--resume*) exit 0 ;;
esac
id=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--session-id" ]; then id="$2"; fi
  shift
done
slug=$(printf '%s' "$PWD" | sed 's/[^a-zA-Z0-9]/-/g')
dir="$CLAUDE_CONFIG_DIR/projects/$slug"
mkdir -p "$dir"
now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
printf '{"type":"assistant","sessionId":"%s","timestamp":"%s","isApiErrorMessage":true,"apiError":"usage_limit_reached","quotaLimits":{"resetsAt":%s,"rateLimitType":"five_hour"},"apiErrorParams":{"plan_limit_line":"You have hit your 5-hour limit"}}
'   "$id" "$now" "$(( $(date +%s) + 7200 ))" >> "$dir/$id.jsonl"
trap 'kill $sleeper 2>/dev/null; exit 0' TERM
sleep 30 &
sleeper=$!
wait $sleeper
`)
	cfg := &config.Config{
		AutoSwitch: true,
		ClaudeBin:  filepath.Join(home, "claude"),
		Profiles: []config.Profile{
			{Name: "main", Dir: filepath.Join(home, "claude-a")},
			{Name: "work", Dir: filepath.Join(home, "claude-b")},
		},
	}

	done := make(chan int, 1)
	go func() {
		code, err := run.Run(cfg, run.Options{}, []string{"--model", "opus"})
		if err != nil {
			t.Error(err)
		}
		done <- code
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("aswap did not finish: it probably never switched accounts")
	}

	lines := runLog(t, log)
	first, last := lines[0], lines[len(lines)-1]
	if !strings.Contains(first, "--session-id") {
		t.Errorf("a new conversation should get its own session id: %s", first)
	}
	if !strings.Contains(first, "DIR="+filepath.Join(home, "claude-a")) {
		t.Errorf("the first run should use the first profile: %s", first)
	}
	if !strings.Contains(last, "DIR="+filepath.Join(home, "claude-b")) {
		t.Errorf("after the limit it should move to the second profile: %s", last)
	}
	if !strings.Contains(last, "--resume") || !strings.Contains(last, "--model opus") {
		t.Errorf("the switch should resume the session with the same options: %s", last)
	}
	// A claude profile keeps its bare name in the state file.
	s, err := config.UpdateState(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, limited := s.Limited("main", time.Now()); !limited {
		t.Errorf("profile main should be recorded as limited: %+v", s.Limits)
	}
}

// Claude Code shows a "hit your limit" banner and keeps the session
// open without writing anything to the transcript, so aswap asks the
// account's API how much usage is left instead: at start, it skips
// accounts the API says are full; mid-run, a probe that finds a full
// account moves the session to one with usage. No transcript record
// is involved.
func TestClaudeUsesTheUsageAPIWhenNoTranscriptRecordIsWritten(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ASWAP_HOME", home)
	mainClaude := filepath.Join(home, "main-claude")
	t.Setenv("ASWAP_MAIN_CLAUDE_DIR", mainClaude)
	t.Setenv("ASWAP_MAIN_CLAUDE_JSON", filepath.Join(home, "main.claude.json"))
	if err := os.MkdirAll(filepath.Join(mainClaude, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "main.claude.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	// One stored login per profile, so the usage probe has a token.
	for dir, tok := range map[string]string{
		"claude-a": "tok-a", "claude-b": "tok-b", "claude-c": "tok-c",
	} {
		p := filepath.Join(home, dir)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		cred := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"%s","refreshToken":"","expiresAt":%d}}`,
			tok, time.Now().Add(24*time.Hour).UnixMilli())
		if err := os.WriteFile(filepath.Join(p, ".credentials.json"), []byte(cred), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cwd := t.TempDir()
	t.Chdir(cwd)

	// The limit must still be in force when the run ends, so the reset
	// time is relative to now, not a date that can age out.
	resetAt := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	full := fmt.Sprintf(`{"five_hour":{"utilization_precise":100,"resets_at":%q},"seven_day":{"utilization_precise":9}}`, resetAt)
	open := fmt.Sprintf(`{"five_hour":{"utilization_precise":40,"resets_at":%q},"seven_day":{"utilization_precise":9}}`, resetAt)
	hits := map[string]int{}
	var hitsMu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		hitsMu.Lock()
		hits[tok]++
		n := hits[tok]
		hitsMu.Unlock()
		// a is spent; b spends itself on the second probe; c has usage.
		if tok == "tok-a" || (tok == "tok-b" && n > 1) {
			fmt.Fprint(w, full)
		} else {
			fmt.Fprint(w, open)
		}
	}))
	defer srv.Close()
	t.Setenv("ASWAP_USAGE_URL", srv.URL)
	t.Setenv("ASWAP_QUOTA_PROBE_EVERY", "1s")

	log := filepath.Join(home, "claude.log")
	// The stand-in claude writes no limit record at all: it answers
	// auth questions, resumes instantly, and otherwise just waits.
	writeScript(t, filepath.Join(home, "claude"), `
echo "ARGS:$* DIR=$CLAUDE_CONFIG_DIR" >> `+log+`
case "$1 $2" in
  "auth status") echo '{"loggedIn":true,"authMethod":"claude.ai","email":"t@example.com","subscriptionType":"max"}'; exit 0 ;;
esac
case "$*" in
  *--resume*) exit 0 ;;
esac
trap 'kill $sleeper 2>/dev/null; exit 0' TERM
sleep 30 &
sleeper=$!
wait $sleeper
`)

	cfg := &config.Config{
		AutoSwitch: true,
		ClaudeBin:  filepath.Join(home, "claude"),
		Profiles: []config.Profile{
			{Name: "main", Dir: filepath.Join(home, "claude-a")},
			{Name: "work", Dir: filepath.Join(home, "claude-b")},
			{Name: "extra", Dir: filepath.Join(home, "claude-c")},
		},
	}
	done := make(chan int, 1)
	go func() {
		code, err := run.Run(cfg, run.Options{}, []string{"--model", "opus"})
		if err != nil {
			t.Error(err)
		}
		done <- code
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("aswap did not finish: the usage probe should have moved it to the account with usage left")
	}

	var runs []string
	for _, l := range runLog(t, log) {
		if !strings.Contains(l, "auth status") {
			runs = append(runs, l)
		}
	}
	if len(runs) != 2 {
		t.Fatalf("expected exactly two runs, got %d: %v", len(runs), runs)
	}
	if !strings.Contains(runs[0], "DIR="+filepath.Join(home, "claude-b")) {
		t.Errorf("the API says main is spent, so the run should start on work: %s", runs[0])
	}
	if !strings.Contains(runs[1], "DIR="+filepath.Join(home, "claude-c")) || !strings.Contains(runs[1], "--resume") {
		t.Errorf("mid-run the probe finds work spent, so the session continues on extra: %s", runs[1])
	}
	s, err := config.UpdateState(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, limited := s.Limited("main", time.Now()); !limited {
		t.Errorf("main should be recorded as limited from the start probe: %+v", s.Limits)
	}
	if _, limited := s.Limited("work", time.Now()); !limited {
		t.Errorf("work should be recorded as limited from the mid-run probe: %+v", s.Limits)
	}
}

// The user can move the conversation to another session id (/clear,
// /resume). The limit is still this account's limit, so the run has to
// switch accounts and continue the session that hit it.
func TestClaudeSwitchesWhenTheLimitLandsInAResumedSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ASWAP_HOME", home)
	mainClaude := filepath.Join(home, "main-claude")
	t.Setenv("ASWAP_MAIN_CLAUDE_DIR", mainClaude)
	t.Setenv("ASWAP_MAIN_CLAUDE_JSON", filepath.Join(home, "main.claude.json"))
	if err := os.MkdirAll(filepath.Join(mainClaude, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "main.claude.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	t.Chdir(cwd)

	log := filepath.Join(home, "claude.log")
	// The stand-in starts under the id aswap passed, then records the
	// limit under a different id — the shape /resume leaves behind.
	writeScript(t, filepath.Join(home, "claude"), `
echo "ARGS:$* DIR=$CLAUDE_CONFIG_DIR" >> `+log+`
case "$1 $2" in
  "auth status") echo '{"loggedIn":true,"authMethod":"claude.ai","email":"t@example.com","subscriptionType":"max"}'; exit 0 ;;
esac
case "$*" in
  *--resume*) exit 0 ;;
esac
id=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--session-id" ]; then id="$2"; fi
  shift
done
slug=$(printf '%s' "$PWD" | sed 's/[^a-zA-Z0-9]/-/g')
dir="$CLAUDE_CONFIG_DIR/projects/$slug"
mkdir -p "$dir"
moved="aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
printf '{"type":"session-owner","accountUuid":"acct-1","sessionId":"%s"}\n' "$id" > "$dir/$id.jsonl"
printf '{"type":"session-owner","accountUuid":"acct-1","sessionId":"%s"}\n' "$moved" > "$dir/$moved.jsonl"
now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
printf '{"type":"assistant","sessionId":"%s","timestamp":"%s","isApiErrorMessage":true,"apiError":"usage_limit_reached","quotaLimits":{"resetsAt":%s,"rateLimitType":"five_hour"},"apiErrorParams":{"plan_limit_line":"You have hit your 5-hour limit"}}\n' \
  "$moved" "$now" "$(( $(date +%s) + 7200 ))" >> "$dir/$moved.jsonl"
trap 'kill $sleeper 2>/dev/null; exit 0' TERM
sleep 30 &
sleeper=$!
wait $sleeper
`)
	cfg := &config.Config{
		AutoSwitch: true,
		ClaudeBin:  filepath.Join(home, "claude"),
		Profiles: []config.Profile{
			{Name: "main", Dir: filepath.Join(home, "claude-a")},
			{Name: "work", Dir: filepath.Join(home, "claude-b")},
		},
	}

	done := make(chan int, 1)
	go func() {
		if _, err := run.Run(cfg, run.Options{}, []string{"--model", "opus"}); err != nil {
			t.Error(err)
		}
		done <- 0
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("aswap did not switch accounts after the limit")
	}

	lines := runLog(t, log)
	last := lines[len(lines)-1]
	if !strings.Contains(last, "DIR="+filepath.Join(home, "claude-b")) {
		t.Errorf("the run should move to the second profile: %s", last)
	}
	if !strings.Contains(last, "--resume aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee") {
		t.Errorf("it should continue the session that hit the limit: %s", last)
	}
}

func TestOpencodeSwitchesAccountAndResumesTheSameSession(t *testing.T) {
	if _, err := os.Stat("/usr/bin/sqlite3"); err != nil {
		if _, err := os.Stat("/opt/homebrew/bin/sqlite3"); err != nil {
			t.Skip("sqlite3 is not installed")
		}
	}
	home := t.TempDir()
	t.Setenv("ASWAP_HOME", home)
	data := filepath.Join(home, "opencode-data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASWAP_OPENCODE_DATA_DIR", data)
	cwd := t.TempDir()
	t.Chdir(cwd)

	log := filepath.Join(home, "opencode.log")
	db := filepath.Join(data, "opencode.db")
	// The stand-in opencode: it creates a session row and an assistant
	// message carrying the quota error OpenCode records (type
	// provider.quota, status 429), then waits.
	writeScript(t, filepath.Join(home, "opencode"), `
echo "ARGS:$*" >> `+log+`
case "$1 $2" in
  "auth switch") exit 0 ;;
  "auth list") echo "OpenCode  Work  stored"; echo "OpenCode  Spare  stored"; exit 0 ;;
esac
case "$*" in
  *--session*) exit 0 ;;
esac
now=$(( $(date +%s) * 1000 ))
sqlite3 `+db+` "insert into session_v2 (id, directory, time_created, time_updated) values ('ses_new', '$PWD', $now, $now);
insert into session_message (id, session_id, type, seq, time_created, time_updated, data)
values ('m1','ses_new','assistant',1,$now,$now,'{\"error\":{\"type\":\"provider.quota\",\"message\":\"Rate limit exceeded. Please try again later.\",\"status\":429}}');"
trap 'kill $sleeper 2>/dev/null; exit 0' TERM
sleep 30 &
sleeper=$!
wait $sleeper
`)
	schema := `create table session_v2 (id text primary key, parent_id text, directory text not null,
	  time_created integer not null, time_updated integer not null);
	create table session_message (id text primary key, session_id text not null, type text not null,
	  seq integer not null, time_created integer not null, time_updated integer not null, data text not null);`
	mustSQL(t, db, schema)

	cfg := &config.Config{
		AutoSwitch:  true,
		OpencodeBin: filepath.Join(home, "opencode"),
		Profiles: []config.Profile{
			{Name: "work", Provider: config.Opencode, Integration: "opencode", Credential: "Work"},
			{Name: "spare", Provider: config.Opencode, Integration: "opencode", Credential: "Spare"},
		},
	}

	done := make(chan int, 1)
	go func() {
		code, err := run.Run(cfg, run.Options{Kind: config.Opencode}, []string{"run", "--model", "anthropic/sonnet", "do the thing"})
		if err != nil {
			t.Error(err)
		}
		done <- code
	}()
	select {
	case <-done:
	case <-time.After(40 * time.Second):
		t.Fatal("aswap did not finish: it probably never switched accounts")
	}

	lines := runLog(t, log)
	var switched []string
	for _, l := range lines {
		if strings.HasPrefix(l, "ARGS:auth switch") {
			switched = append(switched, l)
		}
	}
	if len(switched) < 2 {
		t.Fatalf("want an auth switch for each account, got %q", lines)
	}
	if !strings.Contains(switched[0], "Work") || !strings.Contains(switched[len(switched)-1], "Spare") {
		t.Errorf("want the active account to move from Work to Spare, got %q", switched)
	}
	last := lines[len(lines)-1]
	// The resumed run must still be `opencode run …`: aswap builds it
	// from what the user typed, not from the arguments it added.
	wantLast := "ARGS:run --standalone --model anthropic/sonnet --session ses_new continue"
	if last != wantLast {
		t.Errorf("resumed run\n got: %s\nwant: %s", last, wantLast)
	}
	first := lines[0]
	if !strings.HasPrefix(first, "ARGS:auth switch") && !strings.Contains(first, "--standalone") {
		t.Errorf("the first run should be standalone too: %s", first)
	}
}

// When every account of the tool that was asked for is at its usage
// limit, aswap starts an account of another tool that still has usage,
// so `aswap run` keeps working across tools instead of failing.
func TestRunFallsBackToAnotherToolWhenEveryAccountIsLimited(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ASWAP_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "claude-a"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASWAP_OPENCODE_DATA_DIR", filepath.Join(home, "opencode-data"))
	cwd := t.TempDir()
	t.Chdir(cwd)

	claudeLog := filepath.Join(home, "claude.log")
	writeScript(t, filepath.Join(home, "claude"), `
echo "ARGS:$*" >> `+claudeLog+`
exit 0
`)
	opencodeLog := filepath.Join(home, "opencode.log")
	writeScript(t, filepath.Join(home, "opencode"), `
echo "ARGS:$*" >> `+opencodeLog+`
case "$1 $2" in
  "auth switch") exit 0 ;;
esac
exit 0
`)

	// Both Claude accounts are recorded as limited; the OpenCode account
	// is the one with usage left.
	until := time.Now().Add(time.Hour)
	if _, err := config.UpdateState(func(s *config.State) {
		s.Limits["main"] = config.Limit{LimitedUntil: until, Type: "five_hour", SeenAt: time.Now()}
		s.Limits["work"] = config.Limit{LimitedUntil: until, Type: "seven_day", SeenAt: time.Now()}
	}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		AutoSwitch:  true,
		ClaudeBin:   filepath.Join(home, "claude"),
		OpencodeBin: filepath.Join(home, "opencode"),
		Profiles: []config.Profile{
			{Name: "main", Dir: filepath.Join(home, "claude-a")},
			{Name: "work", Dir: filepath.Join(home, "claude-b")},
			{Name: "free", Provider: config.Opencode, Integration: "OpenCode", Credential: "Default"},
		},
	}

	code, err := run.Run(cfg, run.Options{}, nil)
	if err != nil {
		t.Fatalf("run.Run: %v", err)
	}
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if _, err := os.Stat(claudeLog); err == nil {
		t.Errorf("claude should not have been started: %q", runLog(t, claudeLog))
	}
	started := false
	for _, l := range runLog(t, opencodeLog) {
		if strings.Contains(l, "ARGS:--standalone") {
			started = true
		}
	}
	if !started {
		t.Errorf("the limit should fall back to opencode, got %q", runLog(t, opencodeLog))
	}
}

// The fallback is only for a tool that still has usage: when every tool
// is at its limit, aswap still says so and starts nothing.
func TestRunStillFailsWhenEveryToolIsLimited(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ASWAP_HOME", home)
	cwd := t.TempDir()
	t.Chdir(cwd)

	claudeLog := filepath.Join(home, "claude.log")
	writeScript(t, filepath.Join(home, "claude"), "exit 0\n")
	opencodeLog := filepath.Join(home, "opencode.log")
	writeScript(t, filepath.Join(home, "opencode"), "exit 0\n")

	until := time.Now().Add(time.Hour)
	if _, err := config.UpdateState(func(s *config.State) {
		s.Limits["main"] = config.Limit{LimitedUntil: until, Type: "five_hour", SeenAt: time.Now()}
		s.Limits["opencode:free"] = config.Limit{LimitedUntil: until, Type: "quota", SeenAt: time.Now()}
	}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		AutoSwitch:  true,
		ClaudeBin:   filepath.Join(home, "claude"),
		OpencodeBin: filepath.Join(home, "opencode"),
		Profiles: []config.Profile{
			{Name: "main", Dir: filepath.Join(home, "claude-a")},
			{Name: "free", Provider: config.Opencode, Integration: "OpenCode", Credential: "Default"},
		},
	}

	code, err := run.Run(cfg, run.Options{}, nil)
	if err == nil || !strings.Contains(err.Error(), "usage limit") {
		t.Fatalf("want the every-account-limited error, got code %d err %v", code, err)
	}
	for _, log := range []string{claudeLog, opencodeLog} {
		if _, statErr := os.Stat(log); statErr == nil {
			t.Errorf("nothing should have started, but %s was run", filepath.Base(log))
		}
	}
}

func mustSQL(t *testing.T, db, sql string) {
	t.Helper()
	cmd := execCommand("sqlite3", db, sql)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v: %s", err, out)
	}
}

var execCommand = exec.Command
