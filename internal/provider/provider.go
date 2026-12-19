// Package provider is the seam between aswap and the coding agents it
// drives. Each tool (Claude Code, Codex CLI, OpenCode) says how to point
// itself at one account, how to start a run, how to notice that the
// account ran out of usage, and how to continue the same session
// somewhere else with that tool's own resume mechanism.
package provider

import (
	"context"
	"time"

	"github.com/jauharibill/aswap/internal/config"
)

// Limit is one "this account is out of usage" record read from a tool's
// own session log.
type Limit struct {
	SessionID string    // the session to continue elsewhere
	At        time.Time // when the tool recorded it
	ResetsAt  time.Time // when the account may be used again
	Type      string    // five_hour, seven_day, primary, provider.quota, …
	Text      string    // what the tool showed the user, when it says
}

// Watcher follows one run and reports usage limits as they appear.
// Poll is called every second or so and returns only new records.
//
// A watcher may not know the session id when the run starts: Codex and
// OpenCode name a session themselves. Such a watcher finds the session
// that this run created and fills SessionID in on the records it
// returns, so the caller always learns what to resume.
type Watcher interface {
	Poll() []Limit
}

// Auth is who is signed in on a profile.
type Auth struct {
	LoggedIn bool
	Method   string
	Email    string
	Plan     string
}

// Launch says how to start one run.
type Launch struct {
	Args      []string // the tool's argv
	SessionID string   // known up front, or "" when the watcher must find it
	// Watch: follow this run and record the limits it hits, so the
	// account is known to be spent even when nothing can be switched.
	Watch bool
	// Switch: this run may be moved to another account. A one-shot run
	// (claude -p) is watched but not switched: it has already printed
	// its answer by the time the limit appears.
	Switch bool
	Note   string // shown to the user, e.g. why it cannot be switched
}

// Provider drives one coding agent.
type Provider interface {
	// Kind is config.Claude, config.Codex or config.Opencode.
	Kind() string
	// Bin is the executable to run.
	Bin(*config.Config) string
	// Passthrough reports whether args are one of the tool's own
	// subcommands, to be run as given without watching anything.
	Passthrough(args []string) bool
	// Prepare makes a profile usable for this run: shared files are
	// linked, settings copied, and for OpenCode the account is made the
	// active one. It is called before every launch on that profile.
	Prepare(*config.Config, config.Profile) error
	// Start says how to begin a run with the user's arguments.
	Start(cfg *config.Config, p config.Profile, args []string, cwd string) (Launch, error)
	// Resume says how to continue sessionID on another account, with the
	// same options but without the first prompt. prompt, when set, is
	// sent as the first message after the switch.
	Resume(args []string, sessionID, prompt string) []string
	// Watch follows the run for usage limits. since drops records the
	// tool wrote before this run started.
	Watch(cfg *config.Config, p config.Profile, cwd, sessionID string, since time.Time) Watcher
	// AuthStatus asks the tool who is signed in. It never reads
	// credentials itself.
	AuthStatus(cfg *config.Config, p config.Profile) (Auth, error)
	// LoginArgs is the command that signs a profile in.
	LoginArgs() []string
	// NewProfileDir is where `aswap add <name>` puts a new account's
	// config directory, or "" when the tool keeps accounts itself.
	NewProfileDir(name string) string
}

// QuotaProber is implemented by providers that can ask the API how much
// usage an account has left. aswap probes instead of trusting the
// limits recorded earlier, which a tool may no longer write down:
// Claude Code shows a "hit your limit" banner without recording one.
type QuotaProber interface {
	// ProbeQuota reports the limit in force on the account, when one
	// is. An error means the probe could not run (no login, no
	// network) and the recorded limits still stand.
	ProbeQuota(ctx context.Context, p config.Profile) (Limit, bool, error)
}

// Registry holds the providers aswap knows.
var registry = map[string]Provider{}

// Register adds a provider. Adapters call it from an init function.
func Register(p Provider) { registry[p.Kind()] = p }

// For returns the provider for a profile.
func For(p config.Profile) (Provider, bool) {
	pr, ok := registry[p.Kind()]
	return pr, ok
}

// ByKind returns a provider by name.
func ByKind(kind string) (Provider, bool) {
	pr, ok := registry[kind]
	return pr, ok
}

// Kinds lists the providers aswap supports, in a stable order.
func Kinds() []string { return []string{config.Claude, config.Codex, config.Opencode} }
