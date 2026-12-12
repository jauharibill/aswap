package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jauharibill/aswap/internal/config"
)

func setup(t *testing.T) (main, mainJSON, home string) {
	t.Helper()
	root := t.TempDir()
	main = filepath.Join(root, "dot-claude")
	mainJSON = filepath.Join(root, "dot-claude.json")
	home = filepath.Join(root, "aswap")
	t.Setenv("ASWAP_MAIN_CLAUDE_DIR", main)
	t.Setenv("ASWAP_MAIN_CLAUDE_JSON", mainJSON)
	t.Setenv("ASWAP_HOME", home)
	os.MkdirAll(filepath.Join(main, "skills"), 0o700)
	os.WriteFile(filepath.Join(main, "settings.json"), []byte(`{"a":1}`), 0o600)
	return
}

func TestLink(t *testing.T) {
	main, _, home := setup(t)
	dir := filepath.Join(home, "profiles", "b")
	os.MkdirAll(dir, 0o700)
	// Claude Code wrote its own settings.json in the profile: kept as a backup.
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"own":true}`), 0o600)
	os.MkdirAll(filepath.Join(dir, "projects"), 0o700) // empty: replaced

	res, err := Link(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range res {
		got[r.Name] = r.Action
	}
	if got["settings.json"] != "backed-up" || got["skills"] != "linked" || got["projects"] != "linked" || got["plugins"] != "skipped" {
		t.Fatalf("actions %v", got)
	}
	for _, n := range []string{"settings.json", "skills", "projects"} {
		if target, err := os.Readlink(filepath.Join(dir, n)); err != nil || target != filepath.Join(main, n) {
			t.Errorf("%s -> %q, %v", n, target, err)
		}
	}
	baks, _ := filepath.Glob(filepath.Join(dir, "settings.json.aswap-bak-*"))
	if len(baks) != 1 {
		t.Fatalf("backup missing: %v", baks)
	}
	// Second run changes nothing.
	res, _ = Link(dir)
	for _, r := range res {
		if r.Action != "ok" && r.Action != "skipped" {
			t.Errorf("second run %s: %s", r.Name, r.Action)
		}
	}
	if _, err := Link(main); err == nil {
		t.Error("linking main into itself must fail")
	}
}

func TestSyncClaudeJSON(t *testing.T) {
	_, mainJSON, home := setup(t)
	os.WriteFile(mainJSON, []byte(`{
	  "oauthAccount": {"emailAddress": "a@example.com"},
	  "mcpServers": {"tokmon": {"command": "tokmon", "args": ["mcp"]}},
	  "hasCompletedOnboarding": true,
	  "projects": {"/w": {"hasTrustDialogAccepted": true, "lastCost": 9, "mcpServers": {"x": {}}}}
	}`), 0o600)
	p := config.Profile{Name: "b", Dir: filepath.Join(home, "profiles", "b")}
	os.MkdirAll(p.Dir, 0o700)
	os.WriteFile(p.ClaudeJSON(), []byte(`{"oauthAccount":{"emailAddress":"b@example.com"},"hasCompletedOnboarding":false,"projects":{"/w":{"lastCost":1}}}`), 0o600)

	changed, err := SyncClaudeJSON(p)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	b, _ := os.ReadFile(p.ClaudeJSON())
	var doc struct {
		OauthAccount           struct{ EmailAddress string }
		McpServers             map[string]any
		HasCompletedOnboarding bool
		Projects               map[string]map[string]any
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.OauthAccount.EmailAddress != "b@example.com" {
		t.Error("login was overwritten")
	}
	if doc.McpServers["tokmon"] == nil {
		t.Error("MCP server not copied")
	}
	if doc.HasCompletedOnboarding {
		t.Error("an existing key was overwritten")
	}
	w := doc.Projects["/w"]
	if w["hasTrustDialogAccepted"] != true || w["lastCost"] != float64(1) || w["mcpServers"] == nil {
		t.Errorf("project entry %v", w)
	}
	if fi, _ := os.Stat(p.ClaudeJSON()); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	if changed, _ := SyncClaudeJSON(p); changed {
		t.Error("second sync reported a change")
	}
	if strings.Contains(string(b), "a@example.com") {
		t.Error("main account leaked into the profile")
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"/home/dev/work":        "-home-dev-work",
		"/home/dev/work/my-api": "-home-dev-work-my-api",
		"/home/dev/.claude":     "-home-dev--claude",
		"/tmp/a_b c":            "-tmp-a-b-c",
	} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}
