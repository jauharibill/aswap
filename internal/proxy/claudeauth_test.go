package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jauharibill/aswap/internal/config"
)

func writeCred(t *testing.T, dir, access string, expires time.Time) {
	t.Helper()
	raw := map[string]any{"claudeAiOauth": map[string]any{
		"accessToken":  access,
		"refreshToken": "refresh-" + access,
		"expiresAt":    expires.UnixMilli(),
	}}
	b, _ := json.Marshal(raw)
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeSubscriptionRequestLooksLikeClaudeCode(t *testing.T) {
	var gotAuth, gotBeta, gotUA, gotQuery string
	var gotSystem []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotBeta = r.Header.Get("anthropic-beta")
		gotUA = r.Header.Get("User-Agent")
		gotQuery = r.URL.RawQuery
		b, _ := io.ReadAll(r.Body)
		var body struct {
			System []map[string]any `json:"system"`
		}
		_ = json.Unmarshal(b, &body)
		gotSystem = body.System
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":2}}`)
	}))
	defer upstream.Close()

	dir := t.TempDir()
	writeCred(t, dir, "sk-ant-oat01-abc", time.Now().Add(time.Hour))

	p := config.Provider{Name: "claude", Type: config.APIAnthropic, BaseURL: upstream.URL, Auth: config.AuthClaudeOAuth}
	s := NewServer([]config.Provider{p}, nil)
	s.SetClaudeDirs([]string{dir})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, body := post(t, ts.URL+"/v1/messages",
		`{"model":"claude/claude-x","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{"x-api-key": "client-key"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if gotAuth != "Bearer sk-ant-oat01-abc" {
		t.Fatalf("upstream Authorization = %q", gotAuth)
	}
	if !contains(gotBeta, "oauth-2025-04-20") {
		t.Fatalf("upstream beta = %q", gotBeta)
	}
	if gotQuery != "beta=true" {
		t.Fatalf("upstream query = %q", gotQuery)
	}
	if gotUA == "" || gotUA[:11] != "claude-cli/" {
		t.Fatalf("upstream user agent = %q", gotUA)
	}
	if len(gotSystem) == 0 || gotSystem[0]["text"] == "" {
		t.Fatalf("system = %v, want the billing header block first", gotSystem)
	}
	if !contains(gotSystem[0]["text"].(string), "x-anthropic-billing-header: cc_version=") {
		t.Fatalf("system[0] = %v", gotSystem[0])
	}
}

func TestClaudeSubscriptionRotatesLoginsOnRateLimit(t *testing.T) {
	dir := t.TempDir()
	writeCred(t, dir, "sk-ant-oat01-first", time.Now().Add(time.Hour))
	second := t.TempDir()
	writeCred(t, second, "sk-ant-oat01-second", time.Now().Add(time.Hour))

	var seen []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		if len(seen) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"Error"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":2}}`)
	}))
	defer upstream.Close()

	p := config.Provider{Name: "claude", Type: config.APIAnthropic, BaseURL: upstream.URL, Auth: config.AuthClaudeOAuth}
	s := NewServer([]config.Provider{p}, nil)
	s.SetClaudeDirs([]string{dir, second})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, body := post(t, ts.URL+"/v1/messages",
		`{"model":"claude/claude-x","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if len(seen) != 2 || seen[0] == seen[1] {
		t.Fatalf("tokens tried = %v, want two different logins", seen)
	}
}

func TestClaudeSubscriptionWithoutLoginExplains(t *testing.T) {
	ts := serve(t, config.Provider{Name: "claude", Type: config.APIAnthropic, BaseURL: "http://127.0.0.1:1", Auth: config.AuthClaudeOAuth})
	resp, body := post(t, ts.URL+"/v1/messages",
		`{"model":"claude/claude-x","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode == 200 || !contains(body, "claude") {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
