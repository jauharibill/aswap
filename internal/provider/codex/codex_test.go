package codex

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jauharibill/aswap/internal/config"
)

func TestParseKeepsOptionsAndFindsTheResumeID(t *testing.T) {
	id := "11111111-2222-3333-4444-555555555555"
	p := Parse([]string{"resume", "--model", "gpt-5", id, "carry on"})
	if !p.Resume || p.ResumeID != id {
		t.Fatalf("resume = %v, id = %q", p.Resume, p.ResumeID)
	}
	if !reflect.DeepEqual(p.Keep, []string{"--model", "gpt-5"}) {
		t.Errorf("Keep = %q", p.Keep)
	}
	if !reflect.DeepEqual(p.Prompt, []string{"carry on"}) {
		t.Errorf("Prompt = %q", p.Prompt)
	}
}

func TestConfigFlagTakesItsValue(t *testing.T) {
	// -c is --config in codex, not --continue: its value must not be
	// read as the first prompt.
	p := Parse([]string{"-c", `model="o3"`, "fix the build"})
	if !reflect.DeepEqual(p.Keep, []string{"-c", `model="o3"`}) {
		t.Errorf("Keep = %q", p.Keep)
	}
	if !reflect.DeepEqual(p.Prompt, []string{"fix the build"}) {
		t.Errorf("Prompt = %q", p.Prompt)
	}
}

func TestSubcommandsArePassedThrough(t *testing.T) {
	for _, cmd := range []string{"exec", "mcp", "login", "apply"} {
		if !Parse([]string{cmd, "x"}).Subcommand {
			t.Errorf("%q should be a subcommand", cmd)
		}
	}
	for _, cmd := range []string{"resume", "fork"} {
		if Parse([]string{cmd}).Subcommand {
			t.Errorf("%q should be watched, not passed through", cmd)
		}
	}
}

func TestResumeArgsDropsThePromptAndLast(t *testing.T) {
	id := "11111111-2222-3333-4444-555555555555"
	got := Parse([]string{"--model", "gpt-5", "--search", "write the docs"}).ResumeArgs(id, "")
	want := []string{"resume", "--model", "gpt-5", "--search", id}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	// --last belongs to the first run only; the switch names the id.
	got = Parse([]string{"resume", "--last"}).ResumeArgs(id, "continue")
	want = []string{"resume", id, "continue"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// writeRollout makes a rollout file like codex's own, under
// sessions/YYYY/MM/DD/.
func writeRollout(t *testing.T, root, id, cwd string, when time.Time, lines ...string) string {
	t.Helper()
	dir := filepath.Join(root, when.Format("2006"), when.Format("01"), when.Format("02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fmt.Sprintf("rollout-%s-%s.jsonl", when.Format("2006-01-02T15-04-05"), id))
	meta := fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"session_id":%q,"id":%q,"timestamp":%q,"cwd":%q}}`,
		when.Format(time.RFC3339), id, id, when.Format(time.RFC3339), cwd)
	body := meta + "\n" + strings.Join(lines, "\n")
	if len(lines) > 0 {
		body += "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWatcherFindsTheThreadThisRunStarted(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "sessions")
	cwd := t.TempDir()
	start := time.Now()

	// An older thread in the same folder must be ignored, even though
	// it holds a limit record.
	full := win(100, 300, time.Now().Add(3*time.Hour).Unix())
	writeRollout(t, root, "00000000-0000-4000-8000-000000000000", cwd,
		start.Add(-2*time.Hour), tokenCount(full, "null"))

	cfg := &config.Config{}
	p := config.Profile{Name: "a", Provider: config.Codex, Dir: home}
	w := Provider{}.Watch(cfg, p, cwd, "", start.Add(-time.Second))
	if got := w.Poll(); len(got) != 0 {
		t.Fatalf("an older thread must not count: %+v", got)
	}

	// Now this run's thread appears and hits the limit.
	id := "11111111-2222-3333-4444-555555555555"
	writeRollout(t, root, id, cwd, start, tokenCount(full, "null"))
	got := w.Poll()
	if len(got) != 1 {
		t.Fatalf("want one limit, got %+v", got)
	}
	if got[0].SessionID != id {
		t.Errorf("SessionID = %q, want the thread this run created (%s)", got[0].SessionID, id)
	}
	if got[0].Type != "five_hour" {
		t.Errorf("Type = %q", got[0].Type)
	}
	// The same record must not be reported twice.
	if again := w.Poll(); len(again) != 0 {
		t.Errorf("a limit should be reported once, got %+v", again)
	}
}

func TestWatcherIgnoresAnotherFolder(t *testing.T) {
	home, cwd, other := t.TempDir(), t.TempDir(), t.TempDir()
	root := filepath.Join(home, "sessions")
	start := time.Now()
	writeRollout(t, root, "22222222-2222-4222-8222-222222222222", other, start,
		tokenCount(win(100, 300, time.Now().Add(time.Hour).Unix()), "null"))

	w := Provider{}.Watch(&config.Config{}, config.Profile{Provider: config.Codex, Dir: home},
		cwd, "", start.Add(-time.Second))
	if got := w.Poll(); len(got) != 0 {
		t.Fatalf("a thread from another folder must not count: %+v", got)
	}
}

func TestWatcherUsesTheLastSnapshotToDateAnError(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	root := filepath.Join(home, "sessions")
	start := time.Now()
	reset := time.Now().Add(90 * time.Minute).Unix()
	id := "33333333-3333-4333-8333-333333333333"
	writeRollout(t, root, id, cwd, start,
		tokenCount(win(99, 300, reset), "null"),
		`{"timestamp":"`+time.Now().Format(time.RFC3339)+`","type":"event_msg","payload":{"type":"turn_complete","turn_id":"t1","error":{"message":"You have hit your usage limit.","codex_error_info":"usage_limit_exceeded"}}}`)

	w := Provider{}.Watch(&config.Config{}, config.Profile{Provider: config.Codex, Dir: home},
		cwd, "", start.Add(-time.Second))
	got := w.Poll()
	if len(got) != 1 {
		t.Fatalf("want one limit, got %+v", got)
	}
	if got[0].ResetsAt.Unix() != reset {
		t.Errorf("ResetsAt = %v, want the time from the last usage snapshot (%v)", got[0].ResetsAt.Unix(), reset)
	}
}

func TestWatcherFallsBackWhenNobodySaysWhenItResets(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	root := filepath.Join(home, "sessions")
	start := time.Now()
	writeRollout(t, root, "44444444-4444-4444-8444-444444444444", cwd, start,
		`{"timestamp":"`+time.Now().Format(time.RFC3339)+`","type":"event_msg","payload":{"type":"turn_complete","turn_id":"t1","error":{"message":"usage limit reached","codex_error_info":"usage_limit_exceeded"}}}`)

	cfg := &config.Config{QuotaFallback: "30m"}
	w := Provider{}.Watch(cfg, config.Profile{Provider: config.Codex, Dir: home}, cwd, "", start.Add(-time.Second))
	got := w.Poll()
	if len(got) != 1 {
		t.Fatalf("want one limit, got %+v", got)
	}
	if d := time.Until(got[0].ResetsAt); d < 25*time.Minute || d > 31*time.Minute {
		t.Errorf("want the configured 30m fallback, got %v", d)
	}
}

func TestStartKeepsTheResumedID(t *testing.T) {
	id := "55555555-5555-4555-8555-555555555555"
	l, err := Provider{}.Start(&config.Config{}, config.Profile{Provider: config.Codex, Dir: t.TempDir()},
		[]string{"resume", id}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if l.SessionID != id || !l.Watch {
		t.Fatalf("got %+v", l)
	}
}
