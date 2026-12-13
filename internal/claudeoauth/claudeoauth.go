// Package claudeoauth reads the Claude Code subscription login that is
// already on this machine, keeps it fresh, and says whether the API
// still accepts it.
//
// Claude Code keeps its tokens in the macOS keychain, under a service
// named after the config directory, or in .credentials.json on Linux.
// Refreshing rotates the refresh token, so a new pair is written back
// where it came from; otherwise Claude Code is left holding a token
// that no longer works and clears it.
package claudeoauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/jauharibill/aswap/internal/config"
)

const (
	// Version is the Claude Code build aswap imitates. The billing
	// header, the beta list and the user agent must agree on it.
	Version = "2.1.346.1d4"
	// Beta is the beta list Claude Code sends. A subscription token is
	// refused without it.
	Beta = "claude-code-20250219,oauth-2025-04-20," +
		"interleaved-thinking-2025-05-14,context-management-2025-06-27," +
		"per-turn-control-2026-07-01,mid-conversation-tool-changes-2026-07-01," +
		"thinking-token-count-2026-05-13,advanced-tool-use-2025-11-20," +
		"effort-2025-11-24,extended-cache-ttl-2025-04-11"

	clientID     = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	tokenURL     = "https://platform.claude.com/v1/oauth/token"
	defaultAPI   = "https://api.anthropic.com"
	probeTimeout = 20 * time.Second
)

// CLIVersion is the user agent version, without the build hash.
func CLIVersion() string {
	if i := strings.LastIndex(Version, "."); i > 0 {
		return Version[:i]
	}
	return Version
}

// UserAgent is the user agent Claude Code sends.
func UserAgent() string { return "claude-cli/" + CLIVersion() + " (external, cli)" }

// credential is one Claude Code login.
type credential struct {
	dir       string
	service   string // keychain service, macOS
	account   string // keychain account, macOS
	file      string // credentials file, Linux or a profile dir
	access    string
	refresh   string
	expiresAt int64 // milliseconds
	raw       map[string]any
}

func (c *credential) label() string {
	switch {
	case c.service != "":
		return c.service
	case c.file != "":
		return c.file
	default:
		return "Claude Code login"
	}
}

// Store holds the logins found in a set of config directories.
type Store struct {
	mu     sync.Mutex
	dirs   []string
	creds  []*credential
	loaded bool
	client *http.Client
	// API is the base URL a probe calls. Empty means api.anthropic.com.
	API string
	// TokenURL is the refresh endpoint. Empty means the public one.
	TokenURL string
	// ReadOnly stops the store from refreshing. A refresh rotates the
	// refresh token, and a Claude Code session that is already running
	// still holds the old one, so commands that only look (aswap status,
	// aswap set) leave refreshing to Claude Code and aswap serve.
	ReadOnly bool
}

// NewStore builds a store for the given Claude config directories.
func NewStore(dirs ...string) *Store {
	return &Store{dirs: dirs, client: &http.Client{Timeout: 60 * time.Second}}
}

// SetDirs replaces the config dirs to look in and forgets what was
// loaded, so a login made after startup is picked up.
func (s *Store) SetDirs(dirs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dirs = dirs
	s.loaded = false
	s.creds = nil
}

// ServiceName is the keychain service Claude Code uses for dir.
func ServiceName(dir string) string {
	if dir == config.MainClaudeDir() {
		return "Claude Code-credentials"
	}
	sum := sha256.Sum256([]byte(dir))
	return "Claude Code-credentials-" + hex.EncodeToString(sum[:])[:8]
}

func (s *Store) ensureLocked() {
	if s.loaded {
		return
	}
	s.loaded = true
	seen := map[string]bool{}
	add := func(c *credential) {
		if c == nil || c.access == "" || seen[c.access] {
			return
		}
		seen[c.access] = true
		s.creds = append(s.creds, c)
	}
	for _, dir := range s.dirs {
		if dir == "" {
			continue
		}
		if c := readCredFile(filepath.Join(dir, ".credentials.json")); c != nil {
			c.dir = dir
			add(c)
		}
		if runtime.GOOS != "darwin" {
			continue
		}
		if c := readCredKeychain(ServiceName(dir)); c != nil {
			c.dir = dir
			add(c)
		}
		// The default login may live under the bare service even when a
		// config dir is set.
		if dir == config.MainClaudeDir() {
			if c := readCredKeychain("Claude Code-credentials"); c != nil {
				c.dir = dir
				add(c)
			}
		}
	}
}

func parseCred(data []byte) *credential {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil
	}
	oauth, _ := raw["claudeAiOauth"].(map[string]any)
	if oauth == nil {
		return nil
	}
	access, _ := oauth["accessToken"].(string)
	refresh, _ := oauth["refreshToken"].(string)
	var expires int64
	switch v := oauth["expiresAt"].(type) {
	case float64:
		expires = int64(v)
	case int64:
		expires = v
	case json.Number:
		expires, _ = v.Int64()
	}
	if access == "" {
		return nil
	}
	return &credential{access: access, refresh: refresh, expiresAt: expires, raw: raw}
}

func readCredFile(path string) *credential {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	c := parseCred(b)
	if c != nil {
		c.file = path
	}
	return c
}

// readCredKeychain reads the newest login stored under service. Claude
// Code can leave more than one item under the same service name (an old
// login with no account, and the current one), and `security` answers
// with whichever it finds first, so every account is tried and the one
// that expires last wins.
func readCredKeychain(service string) *credential {
	if runtime.GOOS != "darwin" {
		return nil
	}
	var best *credential
	tried := map[string]bool{}
	for _, account := range []string{userName(), ""} {
		// An item stored with this user's account wins; the unqualified
		// lookup is only the fallback for older installs.
		if account == "" && best != nil {
			continue
		}
		if tried[account] {
			continue
		}
		tried[account] = true
		args := []string{"find-generic-password", "-s", service}
		if account != "" {
			args = append(args, "-a", account)
		}
		out, err := exec.Command("security", append(args, "-w")...).Output()
		if err != nil {
			continue
		}
		c := parseCred(out)
		if c == nil {
			continue
		}
		c.service = service
		c.account = account
		best = newest(best, c)
	}
	if best == nil {
		return nil
	}
	if best.account == "" {
		best.account = keychainAccount(service)
	}
	return best
}

// newest picks the login that stays valid longest, so a stale item left
// behind by an older Claude Code does not shadow the current one.
func newest(a, b *credential) *credential {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if b.expiresAt > a.expiresAt {
		return b
	}
	return a
}

// userName is the account a keychain item written by this user carries.
func userName() string {
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return ""
}

// keychainAccount is the account of the item `security` finds for
// service, or "" when the item has none.
func keychainAccount(service string) string {
	out, err := exec.Command("security", "find-generic-password", "-s", service).Output()
	if err != nil {
		return ""
	}
	const marker = `"acct"<blob>="`
	text := string(out)
	i := strings.Index(text, marker)
	if i < 0 {
		return ""
	}
	rest := text[i+len(marker):]
	if j := strings.Index(rest, `"`); j >= 0 {
		return rest[:j]
	}
	return ""
}

// Tokens returns live access tokens, refreshing those that are about to
// expire. Logins that cannot be refreshed are skipped.
func (s *Store) Tokens() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLocked()
	var out []string
	var problems []string
	for _, c := range s.creds {
		if c.expiresAt > 0 && c.expiresAt < time.Now().Add(5*time.Minute).UnixMilli() {
			if s.ReadOnly {
				problems = append(problems, c.label()+": token expired")
				continue
			}
			if err := s.refreshLocked(c); err != nil {
				problems = append(problems, err.Error())
				continue
			}
		}
		out = append(out, c.access)
	}
	if len(out) == 0 {
		if len(problems) > 0 {
			return nil, fmt.Errorf("no Claude Code login could be refreshed: %s", strings.Join(problems, "; "))
		}
		return nil, errors.New("no Claude Code subscription login found: run `claude` and sign in, then restart aswap serve")
	}
	return out, nil
}

// Available reports whether at least one usable token is known. A
// read-only store also counts an expired login that still has a refresh
// token, since Claude Code or aswap serve will refresh it on next use.
func (s *Store) Available() bool {
	if s.ReadOnly {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.ensureLocked()
		now := time.Now().UnixMilli()
		for _, c := range s.creds {
			if c.refresh != "" || c.expiresAt == 0 || c.expiresAt > now {
				return true
			}
		}
		return false
	}
	tokens, err := s.Tokens()
	return err == nil && len(tokens) > 0
}

// Count is how many logins answered with a token.
func (s *Store) Count() int {
	tokens, err := s.Tokens()
	if err != nil {
		return 0
	}
	return len(tokens)
}

// Refresh returns a live token to replace one the API rejected. Claude
// Code may have refreshed the same login in the meantime, so the stored
// credentials are re-read first and their newer token wins; only a login
// that is still on the rejected token is refreshed here.
func (s *Store) Refresh(token string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fresh, ok := s.rereadLocked(token); ok {
		return fresh, nil
	}
	if s.ReadOnly {
		return "", errors.New("token rejected and not refreshed (read-only check)")
	}
	for _, c := range s.creds {
		if c.access != token {
			continue
		}
		if err := s.refreshLocked(c); err != nil {
			return "", err
		}
		return c.access, nil
	}
	return "", errors.New("unknown Claude Code token")
}

// rereadLocked reloads the stored credentials and returns the newer
// token of the login that held token, when Claude Code has rotated it.
func (s *Store) rereadLocked(token string) (string, bool) {
	s.ensureLocked()
	label := ""
	for _, c := range s.creds {
		if c.access == token {
			label = c.label()
		}
	}
	s.loaded = false
	s.creds = nil
	s.ensureLocked()
	if label != "" {
		for _, c := range s.creds {
			if c.label() == label && c.access != token {
				return c.access, true
			}
		}
	}
	return "", false
}

// expiryOf is the stored expiry of the login that currently holds token.
func (s *Store) expiryOf(token string) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.creds {
		if c.access == token {
			return c.expiresAt, true
		}
	}
	return 0, false
}

func (s *Store) refreshLocked(c *credential) error {
	if c.refresh == "" {
		return errors.New("no refresh token")
	}
	body, _ := json.Marshal(map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": c.refresh,
		"client_id":     clientID,
	})
	endpoint := s.TokenURL
	if endpoint == "" {
		endpoint = tokenURL
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", UserAgent())
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("refresh failed: %s", oauthError(resp))
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return err
	}
	if out.AccessToken == "" {
		return errors.New("refresh returned no access token")
	}
	c.access = out.AccessToken
	if out.RefreshToken != "" {
		c.refresh = out.RefreshToken
	}
	if out.ExpiresIn > 0 {
		c.expiresAt = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second).UnixMilli()
	}
	s.persist(c)
	return nil
}

// persist writes refreshed tokens back where they came from, so Claude
// Code keeps working with the same login.
func (s *Store) persist(c *credential) {
	oauth, _ := c.raw["claudeAiOauth"].(map[string]any)
	if oauth == nil {
		oauth = map[string]any{}
		c.raw["claudeAiOauth"] = oauth
	}
	oauth["accessToken"] = c.access
	oauth["refreshToken"] = c.refresh
	oauth["expiresAt"] = c.expiresAt
	b, err := json.Marshal(c.raw)
	if err != nil {
		return
	}
	if c.file != "" {
		_ = os.WriteFile(c.file, b, 0o600)
		return
	}
	if c.service != "" && runtime.GOOS == "darwin" {
		args := []string{"add-generic-password", "-U", "-s", c.service}
		if c.account != "" {
			args = append(args, "-a", c.account)
		}
		_ = exec.Command("security", append(args, "-w", string(b))...).Run()
	}
}

// State is what one login looks like right now.
type State struct {
	Dir       string // Claude config dir this login belongs to
	Label     string // keychain service or file it came from
	SignedIn  bool   // a credential exists and has an access token
	Checked   bool   // the API was asked about this token
	ExpiresAt time.Time
	Valid     bool   // api.anthropic.com accepted the token
	Err       string // why it is not valid
}

// SignedIn reports whether a login exists for dir, without calling the
// API: only the stored credentials are read.
func (s *Store) SignedIn(dir string) State {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLocked()
	for _, c := range s.creds {
		if c.dir == dir {
			return State{
				Dir: dir, Label: c.label(), SignedIn: true,
				ExpiresAt: millis(c.expiresAt),
			}
		}
	}
	return State{Dir: dir}
}

// States refreshes expired logins and asks the API whether each token is
// still accepted. Every login is checked in parallel.
func (s *Store) States(ctx context.Context) []State {
	s.mu.Lock()
	s.ensureLocked()
	creds := make([]*credential, len(s.creds))
	copy(creds, s.creds)
	s.mu.Unlock()

	out := make([]State, len(creds))
	var wg sync.WaitGroup
	for i, c := range creds {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = s.check(ctx, c)
		}()
	}
	wg.Wait()
	return out
}

// State is the state of the login that belongs to dir.
func (s *Store) State(ctx context.Context, dir string) State {
	s.mu.Lock()
	s.ensureLocked()
	var found *credential
	for _, c := range s.creds {
		if c.dir == dir {
			found = c
			break
		}
	}
	s.mu.Unlock()
	if found == nil {
		return State{Dir: dir}
	}
	return s.check(ctx, found)
}

func (s *Store) check(ctx context.Context, c *credential) State {
	st := State{Dir: c.dir, Label: c.label(), SignedIn: true, Checked: true, ExpiresAt: millis(c.expiresAt)}
	token, err := s.liveToken(c)
	if errors.Is(err, errNotRefreshed) {
		// Read-only: an expired token is reported as such, not refreshed.
		st.Checked = false
		return st
	}
	if err != nil {
		st.Err = err.Error()
		return st
	}
	st.ExpiresAt = millis(c.expiresAt)
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	err = s.probe(ctx, token)
	if err != nil && isUnauthorized(err) {
		// The stored token was rejected: Claude Code may have rotated
		// it, or it may need a refresh.
		if fresh, rerr := s.Refresh(token); rerr == nil {
			token = fresh
			err = s.probe(ctx, token)
			if ms, ok := s.expiryOf(token); ok {
				st.ExpiresAt = millis(ms)
			}
		}
	}
	if err != nil {
		st.Err = err.Error()
		return st
	}
	st.Valid = true
	return st
}

// liveToken returns a token that is not about to expire, refreshing it
// first when needed.
func (s *Store) liveToken(c *credential) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.expiresAt > 0 && c.expiresAt < time.Now().Add(time.Minute).UnixMilli() {
		if s.ReadOnly {
			if c.expiresAt < time.Now().UnixMilli() {
				return "", errNotRefreshed
			}
			// Still valid for under a minute: probe it as it is.
			return c.access, nil
		}
		if err := s.refreshLocked(c); err != nil {
			return "", err
		}
	}
	return c.access, nil
}

// errNotRefreshed marks an expired token a read-only store left alone.
var errNotRefreshed = errors.New("token expired, not refreshed")

// oauthError reads the error body the token endpoint sends, which names
// the cause ("Refresh token expired") better than the status does.
func oauthError(resp *http.Response) string {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	var out struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
		Message     string `json:"message"`
	}
	if json.Unmarshal(b, &out) == nil {
		switch {
		case out.Description != "":
			return out.Error + ": " + out.Description
		case out.Message != "":
			return out.Error + ": " + out.Message
		case out.Error != "":
			return out.Error
		}
	}
	return fmt.Sprintf("status %d", resp.StatusCode)
}

type unauthorized struct{ status int }

func (u unauthorized) Error() string { return fmt.Sprintf("token rejected by the API (%d)", u.status) }

func isUnauthorized(err error) bool {
	var u unauthorized
	return errors.As(err, &u)
}

// probe asks the models endpoint, which needs no message quota, whether
// the API accepts the token.
func (s *Store) probe(ctx context.Context, token string) error {
	base := strings.TrimRight(s.API, "/")
	if base == "" {
		base = defaultAPI
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/models", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("anthropic-beta", "oauth-2025-04-20,claude-code-20250219")
	req.Header.Set("anthropic-dangerous-direct-browser-access", "true")
	req.Header.Set("x-app", "cli")
	req.Header.Set("User-Agent", UserAgent())
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
		return nil
	case resp.StatusCode == http.StatusUnauthorized:
		return unauthorized{status: resp.StatusCode}
	default:
		return fmt.Errorf("check failed (status %d)", resp.StatusCode)
	}
}

func millis(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// Dirs are the config directories this store reads.
func (s *Store) Dirs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.dirs))
	copy(out, s.dirs)
	return out
}

// Describe is a short human reading of the state, for `aswap status` and
// the proxy banner.
func (st State) Describe() string {
	switch {
	case !st.SignedIn:
		return "not signed in"
	case st.Valid:
		if st.ExpiresAt.IsZero() {
			return "valid"
		}
		return "valid until " + when(st.ExpiresAt)
	case !st.Checked:
		if st.ExpiresAt.IsZero() {
			return "logged in, not checked"
		}
		if st.ExpiresAt.Before(time.Now()) {
			return "expired " + when(st.ExpiresAt) + ", not checked"
		}
		return "expires " + when(st.ExpiresAt) + ", not checked"
	case st.Err != "":
		return "not valid: " + st.Err
	default:
		return "not valid"
	}
}

// when prints a timestamp near enough to matter by time, and one further
// out by day.
func when(t time.Time) string {
	t = t.Local()
	if t.Before(time.Now().Add(24 * time.Hour)) {
		return t.Format("15:04")
	}
	return t.Format("Mon 15:04")
}
