package proxy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/jauharibill/aswap/internal/config"
)

const (
	claudeOAuthClientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	claudeOAuthTokenURL = "https://platform.claude.com/v1/oauth/token"
	// claudeVersion is the Claude Code build aswap imitates. The
	// billing header and the user agent must agree on it.
	claudeVersion = "2.1.346.1d4"
	// claudeBeta mirrors the betas Claude Code sends, so the API treats
	// the request like a Claude Code request.
	claudeBeta = "claude-code-20250219,oauth-2025-04-20," +
		"interleaved-thinking-2025-05-14,context-management-2025-06-27," +
		"per-turn-control-2026-07-01,mid-conversation-tool-changes-2026-07-01," +
		"thinking-token-count-2026-05-13,advanced-tool-use-2025-11-20," +
		"effort-2025-11-24,extended-cache-ttl-2025-04-11"
)

// claudeCred is one Claude Code subscription login.
type claudeCred struct {
	service   string // keychain service, macOS
	account   string // keychain account, macOS
	file      string // credentials file, Linux or a profile dir
	access    string
	refresh   string
	expiresAt int64 // milliseconds
	raw       map[string]any
}

// claudeAuth loads Claude Code's own OAuth tokens and refreshes them.
// Tokens are read from this machine only; they are never taken from the
// client and never written anywhere but where Claude Code keeps them.
type claudeAuth struct {
	mu     sync.Mutex
	dirs   []string
	creds  []*claudeCred
	loaded bool
	client *http.Client
}

func newClaudeAuth(dirs []string) *claudeAuth {
	return &claudeAuth{dirs: dirs, client: &http.Client{Timeout: 60 * time.Second}}
}

// SetDirs replaces the config dirs to look in and forgets what was
// loaded, so a login made after startup is picked up on reload.
func (a *claudeAuth) SetDirs(dirs []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.dirs = dirs
	a.loaded = false
	a.creds = nil
}

func keychainService(dir string) string {
	if dir == config.MainClaudeDir() {
		return "Claude Code-credentials"
	}
	sum := sha256.Sum256([]byte(dir))
	return "Claude Code-credentials-" + hex.EncodeToString(sum[:])[:8]
}

func (a *claudeAuth) ensureLocked() {
	if a.loaded {
		return
	}
	a.loaded = true
	seen := map[string]bool{}
	add := func(c *claudeCred) {
		if c == nil || c.access == "" || seen[c.access] {
			return
		}
		seen[c.access] = true
		a.creds = append(a.creds, c)
	}
	for _, dir := range a.dirs {
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, ".credentials.json")
		if c := readCredFile(path); c != nil {
			add(c)
		}
		if runtime.GOOS == "darwin" {
			svc := keychainService(dir)
			if c := readCredKeychain(svc); c != nil {
				add(c)
			}
			// The default login may live under the bare service even
			// when a config dir is set.
			if dir == config.MainClaudeDir() {
				if c := readCredKeychain("Claude Code-credentials"); c != nil {
					add(c)
				}
			}
		}
	}
}

func parseCred(data []byte) *claudeCred {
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
	return &claudeCred{access: access, refresh: refresh, expiresAt: expires, raw: raw}
}

func readCredFile(path string) *claudeCred {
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

func readCredKeychain(service string) *claudeCred {
	if runtime.GOOS != "darwin" {
		return nil
	}
	out, err := exec.Command("security", "find-generic-password", "-s", service, "-w").Output()
	if err != nil {
		return nil
	}
	c := parseCred(out)
	if c == nil {
		return nil
	}
	c.service = service
	c.account = keychainAccount(service)
	return c
}

func keychainAccount(service string) string {
	out, err := exec.Command("security", "find-generic-password", "-s", service).Output()
	if err != nil {
		return "unknown"
	}
	const marker = `"acct"<blob>="`
	text := string(out)
	i := strings.Index(text, marker)
	if i < 0 {
		return "unknown"
	}
	rest := text[i+len(marker):]
	if j := strings.Index(rest, `"`); j >= 0 {
		return rest[:j]
	}
	return "unknown"
}

// Tokens returns live access tokens, refreshing those that are about to
// expire. Credentials that cannot be refreshed are skipped.
func (a *claudeAuth) Tokens() ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ensureLocked()
	var out []string
	var problems []string
	for _, c := range a.creds {
		if c.expiresAt > 0 && c.expiresAt < time.Now().Add(5*time.Minute).UnixMilli() {
			if err := a.refreshLocked(c); err != nil {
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

// Available reports whether at least one usable token is known.
func (a *claudeAuth) Available() bool {
	tokens, err := a.Tokens()
	return err == nil && len(tokens) > 0
}

// Count is how many Claude Code logins answered with a token.
func (a *claudeAuth) Count() int {
	tokens, err := a.Tokens()
	if err != nil {
		return 0
	}
	return len(tokens)
}

// Refresh returns a live token to replace one the API rejected. Claude
// Code may have refreshed the same login in the meantime, so the stored
// credentials are re-read first and their newer token wins; only a login
// that is still on the rejected token is refreshed here.
func (a *claudeAuth) Refresh(token string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ensureLocked()
	label := ""
	for _, c := range a.creds {
		if c.access == token {
			label = c.label()
		}
	}
	a.loaded = false
	a.creds = nil
	a.ensureLocked()
	if label != "" {
		for _, c := range a.creds {
			if c.label() == label && c.access != token {
				return c.access, nil
			}
		}
	}
	for _, c := range a.creds {
		if c.access != token {
			continue
		}
		if err := a.refreshLocked(c); err != nil {
			return "", err
		}
		return c.access, nil
	}
	return "", errors.New("unknown Claude Code token")
}

func (a *claudeAuth) refreshLocked(c *claudeCred) error {
	if c.refresh == "" {
		return errors.New("no refresh token")
	}
	body, _ := json.Marshal(map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": c.refresh,
		"client_id":     claudeOAuthClientID,
	})
	req, err := http.NewRequest(http.MethodPost, claudeOAuthTokenURL, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "claude-cli/2.1.346 (external, cli)")
	resp, err := a.client.Do(req)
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
		return fmt.Errorf("refresh %s: status %d", c.label(), resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return err
	}
	if out.AccessToken == "" {
		return fmt.Errorf("refresh %s: empty access token", c.label())
	}
	c.access = out.AccessToken
	if out.RefreshToken != "" {
		c.refresh = out.RefreshToken
	}
	if out.ExpiresIn > 0 {
		c.expiresAt = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second).UnixMilli()
	}
	a.persist(c)
	return nil
}

func (c *claudeCred) label() string {
	switch {
	case c.service != "":
		return c.service
	case c.file != "":
		return c.file
	default:
		return "Claude Code login"
	}
}

// persist writes the refreshed tokens back where they came from, so
// Claude Code keeps working with the same login.
func (a *claudeAuth) persist(c *claudeCred) {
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
		_ = exec.Command("security", "add-generic-password", "-U",
			"-s", c.service, "-a", c.account, "-w", string(b)).Run()
	}
}

// claudeCLIVersion is the user agent version, without the build hash.
func claudeCLIVersion() string {
	if i := strings.LastIndex(claudeVersion, "."); i > 0 {
		return claudeVersion[:i]
	}
	return claudeVersion
}

// billingSystem is the first system block Claude Code sends. Without it
// api.anthropic.com answers a subscription token with a bare 429.
func billingSystem() map[string]any {
	return map[string]any{
		"type": "text",
		"text": "x-anthropic-billing-header: cc_version=" + claudeVersion +
			"; cc_entrypoint=sdk-cli;",
	}
}

// injectBillingHeader puts the billing block in front of the system
// prompt. The API rejects the block anywhere but the start.
func injectBillingHeader(body []byte) []byte {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}
	switch sys := req["system"].(type) {
	case nil:
		req["system"] = []any{billingSystem()}
	case string:
		req["system"] = []any{billingSystem(), map[string]any{"type": "text", "text": sys}}
	case []any:
		req["system"] = append([]any{billingSystem()}, sys...)
	default:
		return body
	}
	out, err := json.Marshal(req)
	if err != nil {
		return body
	}
	return out
}

// newSessionID is the id Claude Code sends with each request.
func newSessionID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
