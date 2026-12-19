// Package claude drives Claude Code: one CLAUDE_CONFIG_DIR per account,
// limits read from the session transcript, and `claude --resume <id>`
// to continue the same conversation on the next account.
package claude

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jauharibill/aswap/internal/claudeargs"
	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/detect"
	"github.com/jauharibill/aswap/internal/profile"
	"github.com/jauharibill/aswap/internal/provider"
)

// Provider is the Claude Code adapter.
type Provider struct{}

func init() { provider.Register(Provider{}) }

func (Provider) Kind() string                     { return config.Claude }
func (Provider) Bin(cfg *config.Config) string    { return cfg.ClaudeBin }
func (Provider) LoginArgs() []string              { return []string{"/login"} }
func (Provider) NewProfileDir(name string) string { return filepath.Join(config.ProfilesDir(), name) }
func (Provider) Passthrough(args []string) bool   { return claudeargs.Parse(args).Subcommand }

// Prepare copies the user's MCP servers and per-folder trust into the
// profile's own .claude.json. The login there is left alone.
func (Provider) Prepare(_ *config.Config, p config.Profile) error {
	_, err := profile.SyncClaudeJSON(p)
	return err
}

// Start gives the session its own id when the run begins a new
// conversation, so only that transcript is watched.
func (Provider) Start(_ *config.Config, p config.Profile, args []string, cwd string) (provider.Launch, error) {
	parsed := claudeargs.Parse(args)
	l := provider.Launch{Args: args, Watch: true, Switch: true}
	if parsed.Worktree {
		l.Watch, l.Switch = false, false
		l.Note = "--worktree: Claude Code runs in another folder, so aswap cannot watch for limits in this run"
		return l, nil
	}
	id, args := pickSession(parsed, args, slugDir(p, cwd))
	l.Args, l.SessionID = args, id
	if parsed.Print {
		// A one-shot run still records the limit it hits, so the next
		// run starts on another account; there is nothing to continue.
		l.Switch = false
	}
	if id == "" {
		// The watcher finds the transcript this run writes or resumes
		// once Claude Code starts it, and the usage probe does not need
		// a transcript at all.
		l.Note = "cannot tell which session this run uses yet (resume picker, --fork-session, or a name instead of an id); aswap watches the transcript Claude Code writes and probes the account's usage"
	}
	return l, nil
}

func (Provider) Resume(args []string, sessionID, prompt string) []string {
	return claudeargs.Parse(args).ResumeArgs(sessionID, prompt)
}

func (Provider) Watch(_ *config.Config, p config.Profile, cwd, sessionID string, since time.Time) provider.Watcher {
	return &watcher{
		w:     detect.NewWatcher(slugDir(p, cwd), sessionID, since),
		probe: newProbe(p.ConfigDir()),
	}
}

func (Provider) AuthStatus(cfg *config.Config, p config.Profile) (provider.Auth, error) {
	a, err := profile.AuthStatus(cfg.ClaudeBin, p)
	return provider.Auth{
		LoggedIn: a.LoggedIn, Method: a.AuthMethod,
		Email: a.Email, Plan: a.SubscriptionType,
	}, err
}

type watcher struct {
	w     *detect.Watcher
	probe *probe
}

func (w *watcher) Poll() []provider.Limit {
	var out []provider.Limit
	for _, l := range w.w.Poll() {
		out = append(out, provider.Limit{
			SessionID: l.SessionID, At: l.At, ResetsAt: l.ResetsAt,
			Type: l.Type, Text: l.Text,
		})
	}
	// The usage probe catches the limits Claude Code only shows as a
	// banner — it may not write a transcript record for them.
	if lim := w.probe.poll(w.w.CurrentSession()); lim != (provider.Limit{}) {
		out = append(out, lim)
	}
	return out
}

func slugDir(p config.Profile, cwd string) string {
	return filepath.Join(p.ConfigDir(), "projects", profile.Slug(cwd))
}

// pickSession works out which transcript this run writes, so that only
// its limits count. A new conversation gets an id from aswap
// (--session-id). It returns "" when the session cannot be known up
// front; after /clear Claude Code also moves to a new id that aswap does
// not follow, so limits after /clear are not watched.
func pickSession(p claudeargs.Parsed, args []string, slugDir string) (string, []string) {
	exists := func(id string) bool {
		_, err := os.Stat(filepath.Join(slugDir, id+".jsonl"))
		return err == nil
	}
	switch {
	case p.SessionID != "":
		return p.SessionID, args
	case p.Fork:
		return "", args
	case p.Resume:
		if p.ResumeID != "" && exists(p.ResumeID) {
			return p.ResumeID, args
		}
		return "", args
	case p.Continue:
		return newestSession(slugDir), args
	}
	id := newUUID()
	return id, append([]string{"--session-id", id}, args...)
}

func newestSession(dir string) string {
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	var best string
	var bestT time.Time
	for _, f := range files {
		if fi, err := os.Stat(f); err == nil && fi.ModTime().After(bestT) {
			best, bestT = f, fi.ModTime()
		}
	}
	if best == "" {
		return ""
	}
	return strings.TrimSuffix(filepath.Base(best), ".jsonl")
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
