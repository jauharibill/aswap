package opencode

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/provider"
)

// Provider is the OpenCode adapter.
type Provider struct{}

func init() { provider.Register(Provider{}) }

func (Provider) Kind() string                   { return config.Opencode }
func (Provider) Bin(cfg *config.Config) string  { return cfg.OpencodeBin }
func (Provider) LoginArgs() []string            { return []string{"auth", "login"} }
func (Provider) NewProfileDir(string) string    { return "" } // accounts live in OpenCode
func (Provider) Passthrough(args []string) bool { return Parse(args).Subcommand }

// Prepare makes this profile's account the active one. OpenCode holds
// several accounts per integration and switches between them itself, so
// this is the switch: it changes the active account for every OpenCode
// run on this machine, not only aswap's.
func (Provider) Prepare(cfg *config.Config, p config.Profile) error {
	if p.Integration == "" || p.Credential == "" {
		return fmt.Errorf("profile %q is missing its OpenCode account: set integration and credential to the integration id and the account label `opencode auth list` shows", p.Name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cfg.OpencodeBin, "auth", "switch", p.Integration, p.Credential)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("opencode auth switch %s %s: %w: %s",
			p.Integration, p.Credential, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Start runs opencode as asked. OpenCode names a session itself, so
// unless the user named one the watcher finds the session this run
// created. aswap adds --standalone: without it the command talks to the
// background server, which may still be signed in as another account.
func (Provider) Start(cfg *config.Config, p config.Profile, args []string, cwd string) (provider.Launch, error) {
	parsed := Parse(args)
	l := provider.Launch{Args: args, Watch: true, Switch: true}
	if !parsed.Standalone && !cfg.OpencodeSharedServer {
		l.Args = withStandalone(args)
	}
	switch {
	case parsed.SessionID != "":
		l.SessionID = parsed.SessionID
	case parsed.Continue:
		id, err := lastSession(config.OpencodeDataDir(), cwd)
		if err == nil {
			l.SessionID = id
		}
	}
	if parsed.Worktree {
		l.Watch, l.Switch = false, false
		l.Note = "--worktree: opencode runs in another folder, so aswap cannot watch for limits in this run"
		return l, nil
	}
	if !haveSQLite() {
		l.Watch, l.Switch = false, false
		l.Note = ErrNoSQLite.Error()
	}
	return l, nil
}

func (Provider) Resume(args []string, sessionID, prompt string) []string {
	parsed := Parse(args)
	out := parsed.ResumeArgs(sessionID, prompt)
	if !parsed.Standalone {
		out = withStandalone(out)
	}
	return out
}

// withStandalone adds --standalone. The flag goes after the
// subcommand: before it, "run" would be read as the directory to work
// in, which is opencode's first positional argument.
func withStandalone(args []string) []string {
	if len(args) > 0 && args[0] == "run" {
		return append([]string{"run", "--standalone"}, args[1:]...)
	}
	return append([]string{"--standalone"}, args...)
}

func (Provider) Watch(cfg *config.Config, p config.Profile, cwd, sessionID string, since time.Time) provider.Watcher {
	return &watcher{
		dataDir: config.OpencodeDataDir(), cwd: cwd, session: sessionID,
		since: since, seen: since, fallback: cfg.FallbackWait(),
	}
}

// AuthStatus reports whether this profile's account is one OpenCode
// knows about. OpenCode has no per-account "am I signed in" command, so
// aswap checks that `opencode auth list` still lists the credential.
// Credentials themselves are never read.
func (Provider) AuthStatus(cfg *config.Config, p config.Profile) (provider.Auth, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cfg.OpencodeBin, "auth", "list")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return provider.Auth{}, fmt.Errorf("opencode auth list: %w", err)
	}
	a := provider.Auth{Method: p.Integration, Email: p.Credential}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(strings.ToLower(line), strings.ToLower(p.Credential)) {
			a.LoggedIn = true
			break
		}
	}
	return a, nil
}

// watcher polls OpenCode's session database for an error that means the
// account ran out of usage.
type watcher struct {
	dataDir  string
	cwd      string
	session  string
	since    time.Time
	seen     time.Time // newest message already reported
	fallback time.Duration
	failed   bool
}

func (w *watcher) Poll() []provider.Limit {
	if w.failed {
		return nil
	}
	if w.session == "" {
		id, _, err := newestSession(w.dataDir, w.cwd, w.since)
		if err != nil || id == "" {
			return nil
		}
		w.session = id
	}
	rows, err := errorsSince(w.dataDir, w.session, w.seen)
	if err != nil {
		w.failed = true // a database we cannot read will not start working
		return nil
	}
	var out []provider.Limit
	for _, r := range rows {
		if r.At.After(w.seen) {
			w.seen = r.At
		}
		if !r.Error.IsLimit() {
			continue
		}
		at := r.At
		if at.IsZero() {
			at = time.Now()
		}
		resets := r.Error.ResetsAt(at)
		if resets.IsZero() || !resets.After(time.Now()) {
			resets = time.Now().Add(w.fallback)
		}
		kind := r.Error.Type
		if kind == "" {
			kind = "quota"
		}
		out = append(out, provider.Limit{
			SessionID: w.session, At: at, ResetsAt: resets,
			Type: kind, Text: r.Error.Message,
		})
	}
	return out
}
