package detect

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Shape copied from a real Claude Code 2.1.x transcript (values made up).
const limitLine = `{"type":"assistant","isApiErrorMessage":true,"error":"rate_limit","apiError":"usage_limit_reached","apiErrorStatus":429,"sessionId":"11111111-2222-3333-4444-555555555555","timestamp":"2026-12-11T05:46:21.725Z","quotaLimits":{"status":"rejected","resetsAt":1796973000,"rateLimitType":"five_hour"},"apiErrorParams":{"rate_limit_info":{"status":"rejected","resetsAt":1796973000,"rateLimitType":"five_hour"},"plan_limit_line":"You've hit your 5-hour limit · resets 2:10pm (Asia/Jakarta)"},"message":{"model":"<synthetic>","content":[{"type":"text","text":"You've hit your 5-hour limit · resets 2:10pm (Asia/Jakarta)"}]}}`

func TestParseLine(t *testing.T) {
	l, ok := ParseLine([]byte(limitLine))
	if !ok {
		t.Fatal("limit line not recognised")
	}
	if l.SessionID != "11111111-2222-3333-4444-555555555555" || l.Type != "five_hour" {
		t.Fatalf("got %+v", l)
	}
	if !l.ResetsAt.Equal(time.Unix(1796973000, 0)) {
		t.Fatalf("resetsAt %v", l.ResetsAt)
	}
	if l.Text == "" {
		t.Fatal("no text")
	}
}

func TestParseLineIgnoresOtherErrors(t *testing.T) {
	for _, s := range []string{
		`{"type":"assistant","isApiErrorMessage":true,"error":"rate_limit","timestamp":"2026-12-11T05:46:21Z"}`,
		`{"type":"assistant","isApiErrorMessage":true,"apiError":"computer_slept"}`,
		`{"type":"user","message":{"content":"why do I see usage_limit_reached?"}}`,
		`not json usage_limit_reached`,
	} {
		if _, ok := ParseLine([]byte(s)); ok {
			t.Errorf("treated as limit: %s", s)
		}
	}
}

func TestParseLineFallbacks(t *testing.T) {
	l, ok := ParseLine([]byte(`{"type":"assistant","apiError":"usage_limit_reached","timestamp":"2026-12-11T05:00:00Z","message":{"content":"You've hit your weekly limit"}}`))
	if !ok {
		t.Fatal("not recognised")
	}
	want := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	if !l.ResetsAt.Equal(want) || l.Text != "You've hit your weekly limit" {
		t.Fatalf("got %+v", l)
	}
}

func TestWatcher(t *testing.T) {
	dir := t.TempDir()
	own := filepath.Join(dir, "own.jsonl")
	// An old limit already in the file before the watcher starts: ignored.
	if err := os.WriteFile(own, []byte(limitLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	w := NewWatcher(dir, "own", since)
	if got := w.Poll(); len(got) != 0 {
		t.Fatalf("old record reported: %+v", got)
	}

	// Another session in the same folder hits a limit: not ours.
	if err := os.WriteFile(filepath.Join(dir, "other.jsonl"), []byte(limitLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := w.Poll(); len(got) != 0 {
		t.Fatalf("other session's limit reported: %+v", got)
	}

	// Appended in two pieces: nothing until the line is complete.
	f, _ := os.OpenFile(own, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"type":"user"}` + "\n" + limitLine[:40])
	if got := w.Poll(); len(got) != 0 {
		t.Fatalf("partial line reported: %+v", got)
	}
	f.WriteString(limitLine[40:] + "\n")
	f.Close()
	if got := w.Poll(); len(got) != 1 || got[0].File != own {
		t.Fatalf("want 1 limit from own.jsonl, got %+v", got)
	}
	if got := w.Poll(); len(got) != 0 {
		t.Fatalf("reported twice: %+v", got)
	}
}

func TestWatcherNewFileAndSince(t *testing.T) {
	dir := t.TempDir()
	// The session file appears after the watcher started: read from the start.
	w := NewWatcher(dir, "s", time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC))
	os.WriteFile(filepath.Join(dir, "s.jsonl"), []byte(limitLine+"\n"), 0o600)
	if got := w.Poll(); len(got) != 1 {
		t.Fatalf("want 1, got %+v", got)
	}
	// Records older than Since (history copied by a fork) are skipped.
	w2 := NewWatcher(dir, "f", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	os.WriteFile(filepath.Join(dir, "f.jsonl"), []byte(limitLine+"\n"), 0o600)
	if got := w2.Poll(); len(got) != 0 {
		t.Fatalf("copied old record reported: %+v", got)
	}
}

func TestWatcherNoSession(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "x.jsonl"), []byte(limitLine+"\n"), 0o600)
	if got := NewWatcher(dir, "", time.Time{}).Poll(); len(got) != 0 {
		t.Fatal(got)
	}
	if got := NewWatcher(filepath.Join(dir, "not-yet"), "s", time.Now()).Poll(); len(got) != 0 {
		t.Fatal(got)
	}
}
