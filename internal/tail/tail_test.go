package tail

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenSkipsWhatWasAlreadyThere(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.jsonl")
	if err := os.WriteFile(p, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := Open(p)
	if got := f.Lines(); len(got) != 0 {
		t.Fatalf("want no lines from before the start, got %q", got)
	}
	appendTo(t, p, "new\n")
	lines := f.Lines()
	if len(lines) != 1 || string(lines[0]) != "new" {
		t.Fatalf("want [new], got %q", lines)
	}
}

func TestFromStartReadsEverything(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.jsonl")
	if err := os.WriteFile(p, []byte("one\ntwo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := FromStart(p).Lines(); len(got) != 2 {
		t.Fatalf("want 2 lines, got %q", got)
	}
}

func TestPartialLineWaitsForTheRest(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.jsonl")
	f := Open(p)
	appendTo(t, p, `{"half":`)
	if got := f.Lines(); len(got) != 0 {
		t.Fatalf("want nothing while the line is incomplete, got %q", got)
	}
	appendTo(t, p, "1}\n")
	lines := f.Lines()
	if len(lines) != 1 || string(lines[0]) != `{"half":1}` {
		t.Fatalf("want the whole line once finished, got %q", lines)
	}
}

func TestRewrittenFileIsReadAgain(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.jsonl")
	if err := os.WriteFile(p, []byte("first\nsecond\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := Open(p)
	if err := os.WriteFile(p, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lines := f.Lines()
	if len(lines) != 1 || string(lines[0]) != "x" {
		t.Fatalf("want the shorter file read from the start, got %q", lines)
	}
}

func TestMissingFileIsNotAnError(t *testing.T) {
	f := Open(filepath.Join(t.TempDir(), "later.jsonl"))
	if got := f.Lines(); got != nil {
		t.Fatalf("want nil for a file that does not exist, got %q", got)
	}
	appendTo(t, f.Path, "hello\n")
	if got := f.Lines(); len(got) != 1 {
		t.Fatalf("want the line once the file appears, got %q", got)
	}
}

func appendTo(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}
