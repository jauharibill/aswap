// Package config holds aswap's paths, its profile list and the shared
// limit state that every aswap process reads and writes.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Profile is one Claude account. Dir is used as CLAUDE_CONFIG_DIR; an
// empty Dir means Claude Code's default (~/.claude, CLAUDE_CONFIG_DIR unset).
type Profile struct {
	Name string `json:"name"`
	Dir  string `json:"dir,omitempty"`
}

// Config is ~/.aswap/config.json.
type Config struct {
	Profiles []Profile `json:"profiles"`
	// AutoSwitch: when false, aswap only records limits and tells you;
	// it does not restart Claude Code on another account.
	AutoSwitch bool `json:"auto_switch"`
	// ClaudeBin is the claude executable (default "claude" from PATH).
	ClaudeBin string `json:"claude_bin,omitempty"`
	// ResumePrompt, if set, is sent as the first message after a switch
	// (for example "continue"). Empty: you type the next message yourself.
	ResumePrompt string `json:"resume_prompt,omitempty"`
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

// ConfigDir returns the directory Claude Code really uses for p.
func (p Profile) ConfigDir() string {
	if p.Dir == "" {
		return MainClaudeDir()
	}
	return p.Dir
}

// ClaudeJSON returns the .claude.json path Claude Code uses for p.
func (p Profile) ClaudeJSON() string {
	if p.Dir == "" {
		return MainClaudeJSON()
	}
	return filepath.Join(p.Dir, ".claude.json")
}

// Env returns os.Environ() with CLAUDE_CONFIG_DIR set for p (or removed
// for the default profile).
func (p Profile) Env() []string {
	var out []string
	for _, kv := range os.Environ() {
		if len(kv) >= 18 && kv[:18] == "CLAUDE_CONFIG_DIR=" {
			continue
		}
		out = append(out, kv)
	}
	if p.Dir != "" {
		out = append(out, "CLAUDE_CONFIG_DIR="+p.Dir)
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
	if c.ClaudeBin == "" {
		c.ClaudeBin = "claude"
	}
	return &c, nil
}

// Save writes config.json.
func (c *Config) Save() error {
	return writeJSON(configPath(), c)
}

// Find returns the profile with this name.
func (c *Config) Find(name string) (Profile, bool) {
	for _, p := range c.Profiles {
		if p.Name == name {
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
