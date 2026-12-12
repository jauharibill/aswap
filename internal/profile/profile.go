// Package profile prepares Claude Code config dirs so that every account
// sees the same settings, skills, plugins, MCP servers and transcripts,
// while each keeps its own login.
package profile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/jauharibill/aswap/internal/config"
)

// Shared lists the entries of ~/.claude linked into every other profile.
// projects/ is the important one: it holds the transcripts, so a session
// started on one account can be resumed on another (and tokmon sees all).
var Shared = []string{
	"settings.json", "settings.local.json", "keybindings.json",
	"CLAUDE.md", "RTK.md",
	"skills", "plugins", "commands", "agents", "hooks", "output-styles",
	"projects", "plans", "todos", "file-history",
}

// alwaysShared entries are created in the main dir when missing, so the
// link exists before Claude Code writes the first file there.
var alwaysShared = map[string]bool{"projects": true}

// LinkResult says what Link did with one entry.
type LinkResult struct {
	Name   string
	Action string // "linked", "ok", "skipped", "backed-up"
	Backup string // where a diverged file was moved, for "backed-up"
}

// Link makes dir/<name> a symlink to main/<name> for every Shared entry
// of the main Claude Code directory.
func Link(dir string) ([]LinkResult, error) {
	return LinkInto(dir, config.MainClaudeDir(), Shared, alwaysShared)
}

// LinkInto makes dir/<name> a symlink to main/<name> for every entry in
// shared, so several accounts of one tool see the same settings and the
// same session history. A real file or non-empty folder already in its
// place (for example a settings.json that the tool rewrote instead of
// writing through the link) is moved aside to <name>.aswap-bak-<time>,
// never deleted. Entries in always are created in the main directory
// when missing, so the link exists before the tool writes there.
func LinkInto(dir, main string, shared []string, always map[string]bool) ([]LinkResult, error) {
	if filepath.Clean(dir) == filepath.Clean(main) {
		return nil, errors.New("refusing to link a tool's main config dir into itself")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	var out []LinkResult
	for _, name := range shared {
		src := filepath.Join(main, name)
		dst := filepath.Join(dir, name)
		if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
			if !always[name] {
				out = append(out, LinkResult{Name: name, Action: "skipped"})
				continue
			}
			if err := os.MkdirAll(src, 0o700); err != nil {
				return out, err
			}
		}
		if target, err := os.Readlink(dst); err == nil && filepath.Clean(target) == filepath.Clean(src) {
			out = append(out, LinkResult{Name: name, Action: "ok"})
			continue
		}
		res := LinkResult{Name: name, Action: "linked"}
		if fi, err := os.Lstat(dst); err == nil {
			if fi.IsDir() && isEmptyDir(dst) {
				if err := os.Remove(dst); err != nil {
					return out, err
				}
			} else {
				bak := fmt.Sprintf("%s.aswap-bak-%s", dst, time.Now().Format("20060102-150405"))
				if err := os.Rename(dst, bak); err != nil {
					return out, err
				}
				res.Action, res.Backup = "backed-up", bak
			}
		}
		if err := os.Symlink(src, dst); err != nil {
			return out, err
		}
		out = append(out, res)
	}
	return out, nil
}

func isEmptyDir(p string) bool {
	es, err := os.ReadDir(p)
	return err == nil && len(es) == 0
}

// copyIfMissing are top-level .claude.json keys copied once, so a new
// profile skips first-run onboarding.
var copyIfMissing = []string{"hasCompletedOnboarding", "lastOnboardingVersion", "theme"}

// projectKeys are per-folder settings in .claude.json kept in step with
// the main profile (trust, local-scope MCP servers, tool approvals).
var projectKeys = []string{
	"hasTrustDialogAccepted", "mcpServers", "enabledMcpjsonServers",
	"disabledMcpjsonServers", "allowedTools",
	"hasClaudeMdExternalIncludesApproved", "hasClaudeMdExternalIncludesWarningShown",
}

// SyncClaudeJSON copies the user-scope MCP servers and per-folder trust
// from the main ~/.claude.json into the profile's own .claude.json. Its
// login (oauthAccount) and everything else are left alone. It reports
// whether the file changed. Values are copied as raw JSON and never
// printed: MCP server entries can hold tokens.
func SyncClaudeJSON(p config.Profile) (bool, error) {
	if p.Dir == "" {
		return false, nil
	}
	mainDoc, err := readJSONObject(config.MainClaudeJSON())
	if err != nil {
		return false, fmt.Errorf("main .claude.json: %w", err)
	}
	path := p.ClaudeJSON()
	before, _ := os.ReadFile(path)
	doc := map[string]json.RawMessage{}
	if len(before) > 0 {
		if err := json.Unmarshal(before, &doc); err != nil {
			return false, fmt.Errorf("%s: %w", path, err)
		}
	}

	if v, ok := mainDoc["mcpServers"]; ok {
		doc["mcpServers"] = v
	}
	for _, k := range copyIfMissing {
		if _, has := doc[k]; !has {
			if v, ok := mainDoc[k]; ok {
				doc[k] = v
			}
		}
	}
	if raw, ok := mainDoc["projects"]; ok {
		var mainProjects map[string]map[string]json.RawMessage
		if err := json.Unmarshal(raw, &mainProjects); err == nil {
			projects := map[string]map[string]json.RawMessage{}
			if r, ok := doc["projects"]; ok {
				_ = json.Unmarshal(r, &projects)
			}
			for dir, mp := range mainProjects {
				pp := projects[dir]
				if pp == nil {
					pp = map[string]json.RawMessage{}
				}
				for _, k := range projectKeys {
					if v, ok := mp[k]; ok {
						pp[k] = v
					}
				}
				projects[dir] = pp
			}
			b, err := json.Marshal(projects)
			if err != nil {
				return false, err
			}
			doc["projects"] = b
		}
	}

	after, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return false, err
	}
	if len(before) > 0 && sameJSON(before, after) {
		return false, nil
	}
	return true, config.WriteFileAtomic(path, after, 0o600)
}

func readJSONObject(path string) (map[string]json.RawMessage, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m := map[string]json.RawMessage{}
	return m, json.Unmarshal(b, &m)
}

// sameJSON compares two documents ignoring formatting and key order.
func sameJSON(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return bytes.Equal(xa, ya)
}

// Auth is the part of `claude auth status --json` aswap shows.
type Auth struct {
	LoggedIn         bool   `json:"loggedIn"`
	AuthMethod       string `json:"authMethod"`
	Email            string `json:"email"`
	SubscriptionType string `json:"subscriptionType"`
}

// AuthStatus asks Claude Code who is signed in for p. It never reads
// credentials itself.
func AuthStatus(claudeBin string, p config.Profile) (Auth, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, claudeBin, "auth", "status", "--json")
	cmd.Env = p.Env()
	out, err := cmd.Output()
	var a Auth
	if jerr := json.Unmarshal(out, &a); jerr != nil {
		if err != nil {
			return a, err
		}
		return a, jerr
	}
	return a, nil // exit status is non-zero when signed out; the JSON says so
}

// Slug is the folder name Claude Code uses under projects/ for cwd:
// every character other than a letter or digit becomes "-".
func Slug(cwd string) string {
	out := make([]rune, 0, len(cwd))
	for _, c := range cwd {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			c = '-'
		}
		out = append(out, c)
	}
	return string(out)
}
