package proxy

import (
	"os"
	"testing"
)

func TestLoadOrCreateTokenPersistsWithPrivateMode(t *testing.T) {
	home := t.TempDir()
	first, err := LoadOrCreateToken(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) < 32 {
		t.Fatalf("token too short: %q", first)
	}
	second, err := LoadOrCreateToken(home)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("token changed between runs; clients would break")
	}
	info, err := os.Stat(TokenPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode = %o, want 600", info.Mode().Perm())
	}
}
