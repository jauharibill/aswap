// Package config holds aswap's paths, its profile list and the shared
// limit state that every aswap process reads and writes.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Provider kinds. An empty Provider means Claude Code, so config files
// written before aswap supported other tools keep working.
const (
	Claude   = "claude"
	Codex    = "codex"
	Opencode = "opencode"
)

// Profile is one account of one coding agent.
//
// Dir is the tool's own config directory: CLAUDE_CONFIG_DIR for Claude
// Code, CODEX_HOME for Codex. An empty Dir means the tool's default
// (~/.claude, ~/.codex), which is the account you were already using.
//
// OpenCode keeps every account in one place and switches between them
// itself, so an opencode profile names an account instead of a
// directory: Integration is the provider id as `opencode auth list`
// shows it (for example "opencode" or "anthropic") and Credential is the
// account's label or id.
type Profile struct {
	Name     string `json:"name"`
	Provider string `json:"provider,omitempty"`
	Dir      string `json:"dir,omitempty"`

	Integration string `json:"integration,omitempty"`
	Credential  string `json:"credential,omitempty"`
}

// Kind is the profile's provider, defaulting to Claude Code.
func (p Profile) Kind() string {
	if p.Provider == "" {
		return Claude
	}
	return p.Provider
}

// StateKey names this profile in state.json. Claude profiles keep their
// bare name so limits recorded by older versions still count; the other
// providers are namespaced, so a codex profile and a claude profile may
// share a name without sharing a limit.
func (p Profile) StateKey() string {
	if p.Kind() == Claude {
		return p.Name
	}
	return p.Kind() + ":" + p.Name
}

// Label is how a profile is shown when providers are mixed.
func (p Profile) Label() string {
	if p.Kind() == Claude {
		return p.Name
	}
	return p.Kind() + "/" + p.Name
}

// Config is ~/.aswap/config.json.
type Config struct {
	Profiles []Profile `json:"profiles,omitempty"`
	// AutoSwitch: when false, aswap only records limits and tells you;
	// it does not restart Claude Code on another account.
	AutoSwitch bool `json:"auto_switch"`
	// ClaudeBin is the claude executable (default "claude" from PATH).
	ClaudeBin string `json:"claude_bin,omitempty"`
	// CodexBin and OpencodeBin are the same for the other tools.
	CodexBin    string `json:"codex_bin,omitempty"`
	OpencodeBin string `json:"opencode_bin,omitempty"`
	// OpencodeSharedServer keeps OpenCode's background server: without
	// it aswap runs opencode with --standalone, so each run reads the
	// account that is active now rather than the one the running server
	// signed in as.
	OpencodeSharedServer bool `json:"opencode_shared_server,omitempty"`
	// QuotaFallback is how long a profile is treated as limited when the
	// tool reports a quota error without saying when it resets. OpenCode
	// reports provider quota errors this way. Empty means 1h.
	QuotaFallback string `json:"quota_fallback,omitempty"`
	// ResumePrompt, if set, is sent as the first message after a switch
	// (for example "continue"). Empty: you type the next message yourself.
	ResumePrompt string `json:"resume_prompt,omitempty"`
	// Providers configures the local model proxy (`aswap serve`). Entries
	// here are merged over the built-in providers by name.
	Providers []Provider `json:"providers,omitempty"`
	// ProxyAddr is the default listen address for `aswap serve`.
	ProxyAddr string `json:"proxy_addr,omitempty"`
	// ProxyAliases maps a model name clients can ask for to an ordered
	// list of targets ("provider/model" or a bare model). Each request
	// goes to the next target; a failed target falls through to the
	// next one.
	ProxyAliases map[string][]string `json:"proxy_aliases,omitempty"`
	// Telemetry, when nil (the default) or true, lets aswap send an
	// anonymous ping (version, platform, random install id, event) so
	// the project can count its users. `aswap telemetry off` stores an
	// explicit false; `on` stores true.
	Telemetry *bool `json:"telemetry,omitempty"`
	// InstallID is a random UUID-shaped string stored with the config.
	// It counts installs without identifying anyone.
	InstallID string `json:"install_id,omitempty"`
}

// Provider API dialects. An OpenAI-dialect upstream speaks
// /v1/chat/completions; an Anthropic-dialect one speaks /v1/messages.
const (
	APIOpenAI    = "openai"
	APIAnthropic = "anthropic"
)

// Auth kinds. An empty Auth is an API key.
const (
	AuthAPIKey      = "api_key"
	AuthClaudeOAuth = "claude_oauth"
)

// Provider is one upstream API `aswap serve` can call.
//
// Type is the wire dialect: "openai" or "anthropic". BaseURL is the API
// root without a trailing slash (for example
// https://api.deepseek.com/v1). APIKeyEnv names an environment variable;
// APIKeyEnvs lists several, tried in order when one is rate limited, so
// the proxy can rotate accounts the way aswap rotates CLI logins.
//
// Models are glob patterns (path.Match) used to route a bare model name
// to this provider. A request may also name the provider explicitly as
// "provider/model".
type Provider struct {
	Name       string            `json:"name"`
	Type       string            `json:"type,omitempty"`
	BaseURL    string            `json:"base_url"`
	APIKeyEnv  string            `json:"api_key_env,omitempty"`
	APIKeyEnvs []string          `json:"api_key_envs,omitempty"`
	APIKey     string            `json:"api_key,omitempty"`
	Models     []string          `json:"models,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	// DefaultModel is the model the implicit "round-robin" alias uses
	// for this provider. Empty falls back to the provider's first
	// literal model pattern.
	DefaultModel string `json:"default_model,omitempty"`
	// Auth says how requests are authorized. Empty (or "api_key") uses
	// APIKeyEnv/APIKeyEnvs/APIKey. AuthClaudeOAuth reuses a Claude Code
	// subscription login from this machine instead of an API key.
	Auth string `json:"auth,omitempty"`
	// Priority overrides Tier. 0 means the default: a subscription
	// login first, then API keys.
	Priority int `json:"priority,omitempty"`
	// ExactURL says BaseURL already ends in the API's version path, as
	// the models.dev catalog writes it (https://api.z.ai/api/paas/v4),
	// so requests go to BaseURL + "/chat/completions" without "/v1".
	ExactURL bool `json:"exact_url,omitempty"`
}

// Round-robin tiers. Every request starts on the lowest tier that has a
// usable target, so a subscription login is spent before any API key;
// the next tier is only reached when the ones above cannot answer.
const (
	TierSubscription = 1
	TierAPIKey       = 2
)

// Tier is the round-robin group this provider belongs to.
func (p Provider) Tier() int {
	if p.Priority > 0 {
		return p.Priority
	}
	if p.Auth == AuthClaudeOAuth {
		return TierSubscription
	}
	return TierAPIKey
}

// TierLabel names a tier for humans: "subscription" or "api key".
func TierLabel(tier int) string {
	switch tier {
	case TierSubscription:
		return "subscription"
	case TierAPIKey:
		return "api key"
	}
	return fmt.Sprintf("priority %d", tier)
}

// Home is aswap's own directory: $ASWAP_HOME or ~/.aswap.
func Home() string {
	if h := os.Getenv("ASWAP_HOME"); h != "" {
		return h
	}
	return filepath.Join(userHome(), ".aswap")
}

// MainClaudeDir is the default Claude Code config dir (~/.claude); shared
// files are linked from here into every other profile.
func MainClaudeDir() string {
	if d := os.Getenv("ASWAP_MAIN_CLAUDE_DIR"); d != "" {
		return d
	}
	return filepath.Join(userHome(), ".claude")
}

// MainClaudeJSON is where Claude Code keeps .claude.json when
// CLAUDE_CONFIG_DIR is unset: next to ~/.claude, not inside it.
func MainClaudeJSON() string {
	if f := os.Getenv("ASWAP_MAIN_CLAUDE_JSON"); f != "" {
		return f
	}
	return filepath.Join(userHome(), ".claude.json")
}

// MainCodexDir is the Codex home of the default profile: ~/.codex.
// The ambient CODEX_HOME is deliberately ignored, because a profile
// with no directory of its own runs codex with CODEX_HOME unset, and
// the two would otherwise point at different accounts.
func MainCodexDir() string {
	if d := os.Getenv("ASWAP_MAIN_CODEX_DIR"); d != "" {
		return d
	}
	return filepath.Join(userHome(), ".codex")
}

// OpencodeDataDir is where OpenCode keeps its accounts and its session
// database ($XDG_DATA_HOME/opencode, by default ~/.local/share/opencode).
func OpencodeDataDir() string {
	if d := os.Getenv("ASWAP_OPENCODE_DATA_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "opencode")
	}
	return filepath.Join(userHome(), ".local", "share", "opencode")
}

func userHome() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

// ProfilesDir is where new profile dirs are created.
func ProfilesDir() string { return filepath.Join(Home(), "profiles") }

func configPath() string { return filepath.Join(Home(), "config.json") }
func statePath() string  { return filepath.Join(Home(), "state.json") }

// ConfigDir returns the directory the tool really uses for p.
func (p Profile) ConfigDir() string {
	if p.Dir != "" {
		return p.Dir
	}
	switch p.Kind() {
	case Codex:
		return MainCodexDir()
	case Opencode:
		return OpencodeDataDir()
	default:
		return MainClaudeDir()
	}
}

// ClaudeJSON returns the .claude.json path Claude Code uses for p.
func (p Profile) ClaudeJSON() string {
	if p.Dir == "" {
		return MainClaudeJSON()
	}
	return filepath.Join(p.Dir, ".claude.json")
}

// DirEnv is the environment variable that points a tool at a config
// directory. OpenCode has none: it switches accounts itself.
func (p Profile) DirEnv() string {
	switch p.Kind() {
	case Codex:
		return "CODEX_HOME"
	case Opencode:
		return ""
	default:
		return "CLAUDE_CONFIG_DIR"
	}
}

// Env returns os.Environ() with the profile's config dir set (or removed
// for the default profile, so the tool uses its own default).
func (p Profile) Env() []string {
	key := p.DirEnv()
	out := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if key != "" && strings.HasPrefix(kv, key+"=") {
			continue
		}
		out = append(out, kv)
	}
	if key != "" && p.Dir != "" {
		out = append(out, key+"="+p.Dir)
	}
	return out
}

// ErrNoConfig means `aswap init` has not run yet.
var ErrNoConfig = errors.New("aswap is not set up yet: run `aswap init`")

// Load reads config.json.
func Load() (*Config, error) {
	b, err := os.ReadFile(configPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoConfig
	}
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", configPath(), err)
	}
	c.fillDefaults()
	return &c, nil
}

func (c *Config) fillDefaults() {
	if c.ProxyAddr == "" {
		c.ProxyAddr = "127.0.0.1:8787"
	}
	if c.ClaudeBin == "" {
		c.ClaudeBin = "claude"
	}
	if c.CodexBin == "" {
		c.CodexBin = "codex"
	}
	if c.OpencodeBin == "" {
		c.OpencodeBin = "opencode"
	}
}

// Bin is the executable for a profile's provider.
func (c *Config) Bin(p Profile) string {
	c.fillDefaults()
	switch p.Kind() {
	case Codex:
		return c.CodexBin
	case Opencode:
		return c.OpencodeBin
	default:
		return c.ClaudeBin
	}
}

// FallbackWait is how long to wait out a limit with no reset time.
func (c *Config) FallbackWait() time.Duration {
	if c.QuotaFallback != "" {
		if d, err := time.ParseDuration(c.QuotaFallback); err == nil && d > 0 {
			return d
		}
	}
	return time.Hour
}

// ProfilesOf returns the profiles belonging to one provider, in order.
func (c *Config) ProfilesOf(kind string) []Profile {
	var out []Profile
	for _, p := range c.Profiles {
		if p.Kind() == kind {
			out = append(out, p)
		}
	}
	return out
}

// Save writes config.json.
func (c *Config) Save() error {
	return writeJSON(configPath(), c)
}

// Find returns the profile with this name. A name may be given as
// "codex/work" to pick one provider's profile when names repeat.
func (c *Config) Find(name string) (Profile, bool) {
	for _, p := range c.Profiles {
		if p.Name == name || p.Label() == name {
			return p, true
		}
	}
	return Profile{}, false
}

// FindIn returns the profile with this name belonging to one provider.
func (c *Config) FindIn(kind, name string) (Profile, bool) {
	name = strings.TrimPrefix(name, kind+"/")
	for _, p := range c.Profiles {
		if p.Kind() == kind && p.Name == name {
			return p, true
		}
	}
	return Profile{}, false
}

// Limit is what aswap knows about one profile's usage limit.
type Limit struct {
	LimitedUntil time.Time `json:"limited_until"`
	Type         string    `json:"type,omitempty"` // five_hour, seven_day, …
	SeenAt       time.Time `json:"seen_at"`
}

// State is ~/.aswap/state.json.
type State struct {
	Limits  map[string]Limit     `json:"limits"`
	LastUse map[string]time.Time `json:"last_use,omitempty"`
	// LastPing records when telemetry last reported each event, so one
	// long session pings at most hourly.
	LastPing map[string]time.Time `json:"last_ping,omitempty"`
}

// Limited reports whether profile name is still limited at now.
func (s *State) Limited(name string, now time.Time) (Limit, bool) {
	l, ok := s.Limits[name]
	return l, ok && now.Before(l.LimitedUntil)
}

// UpdateState reads state.json under an exclusive lock, lets fn change
// it, and writes it back. A nil fn just reads.
func UpdateState(fn func(*State)) (State, error) {
	if err := os.MkdirAll(Home(), 0o700); err != nil {
		return State{}, err
	}
	lf, err := os.OpenFile(filepath.Join(Home(), "state.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return State{}, err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return State{}, err
	}
	defer syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)

	var s State
	if b, err := os.ReadFile(statePath()); err == nil {
		_ = json.Unmarshal(b, &s) // a broken state file starts over
	}
	if s.Limits == nil {
		s.Limits = map[string]Limit{}
	}
	if s.LastUse == nil {
		s.LastUse = map[string]time.Time{}
	}
	if s.LastPing == nil {
		s.LastPing = map[string]time.Time{}
	}
	if fn == nil {
		return s, nil
	}
	fn(&s)
	return s, writeJSON(statePath(), &s)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, append(b, '\n'), 0o600)
}

// WriteFileAtomic writes via a temp file and rename.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// OpencodeConfigDir is where OpenCode keeps opencode.json.
func OpencodeConfigDir() string {
	if d := os.Getenv("ASWAP_OPENCODE_CONFIG_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "opencode")
	}
	return filepath.Join(userHome(), ".config", "opencode")
}

// HermesConfigDir is where Hermes Agent keeps config.yaml ($HERMES_HOME,
// by default ~/.hermes).
func HermesConfigDir() string {
	if d := os.Getenv("ASWAP_HERMES_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("HERMES_HOME"); d != "" {
		return d
	}
	return filepath.Join(userHome(), ".hermes")
}

// PiConfigDir is where pi keeps models.json and settings.json.
func PiConfigDir() string {
	if d := os.Getenv("ASWAP_PI_DIR"); d != "" {
		return d
	}
	return filepath.Join(userHome(), ".pi", "agent")
}

// HxConfigDir is where Helix keeps config.toml ($HX_HOME, by default
// ~/.hx).
func HxConfigDir() string {
	if d := os.Getenv("ASWAP_HX_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("HX_HOME"); d != "" {
		return d
	}
	return filepath.Join(userHome(), ".hx")
}
