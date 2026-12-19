package webui

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jauharibill/aswap/internal/config"
)

// testUI builds a UI with a known password and an aswap home of its own.
func testUI(t *testing.T) (*UI, *httptest.Server) {
	t.Helper()
	t.Setenv("ASWAP_HOME", t.TempDir())
	ui := New("tok123", "127.0.0.1:8787", "test")
	ui.ClaudeDirs = []string{"/no/such/dir"}
	srv := httptest.NewServer(ui)
	t.Cleanup(srv.Close)
	return ui, srv
}

func writeConfig(t *testing.T, cfg *config.Config) {
	t.Helper()
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(config.Home(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config.Home(), "config.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func loginCookie(t *testing.T, srv *httptest.Server) *http.Cookie {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	res, err := client.PostForm(srv.URL+"/login", url.Values{"password": {"tok123"}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("login: got %d, want 303", res.StatusCode)
	}
	for _, c := range res.Cookies() {
		if c.Name == sessionCookie {
			return c
		}
	}
	t.Fatal("login set no session cookie")
	return nil
}

func call(srv *httptest.Server, method, path, body string, cookie *http.Cookie, csrf bool) *http.Response {
	t := &testing.T{}
	req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf {
		req.Header.Set(csrfHeader, "aswap-ui")
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestLoginFlow(t *testing.T) {
	_, srv := testUI(t)

	res := call(srv, "GET", "/", "", nil, false)
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("open page without a session: got %d, want 303 to /login", res.StatusCode)
	}

	res = call(srv, "POST", "/login", "password=wrong", nil, false)
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password: got %d, want 401", res.StatusCode)
	}

	cookie := loginCookie(t, srv)
	res = call(srv, "GET", "/", "", cookie, false)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("open page with a session: got %d, want 200", res.StatusCode)
	}

	res = call(srv, "GET", "/api/state", "", cookie, false)
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		t.Fatalf("state with a session: got %d, want 200", res.StatusCode)
	}
	var st state
	if err := json.NewDecoder(res.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if st.Version != "test" {
		t.Fatalf("state version wrong: %+v", st)
	}

	// The same token also opens the API, the way a client uses it.
	req, _ := http.NewRequest("GET", srv.URL+"/api/state", nil)
	req.Header.Set("Authorization", "Bearer tok123")
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("state with the bearer token: got %d, want 200", res.StatusCode)
	}
}

func TestStateWithoutPassword(t *testing.T) {
	t.Setenv("ASWAP_HOME", t.TempDir())
	ui := New("", "127.0.0.1:8787", "test") // --no-token
	srv := httptest.NewServer(ui)
	defer srv.Close()

	res := call(srv, "GET", "/", "", nil, false)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("no password: open page: got %d, want 200", res.StatusCode)
	}
	res = call(srv, "GET", "/api/state", "", nil, false)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("no password: state: got %d, want 200", res.StatusCode)
	}
}

func TestMutationsNeedCSRFHeader(t *testing.T) {
	_, srv := testUI(t)
	cookie := loginCookie(t, srv)

	res := call(srv, "POST", "/api/providers", `{"name":"x"}`, cookie, false)
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("mutation without the header: got %d, want 403", res.StatusCode)
	}
}

func TestProviderCRUD(t *testing.T) {
	_, srv := testUI(t)
	writeConfig(t, &config.Config{})
	cookie := loginCookie(t, srv)

	// A new provider needs a URL and a key.
	res := call(srv, "POST", "/api/providers", `{"name":"sumopod"}`, cookie, true)
	if res.StatusCode != http.StatusBadRequest {
		res.Body.Close()
		t.Fatalf("new provider without url/key: got %d, want 400", res.StatusCode)
	}
	res.Body.Close()

	res = call(srv, "POST", "/api/providers",
		`{"name":"sumopod","base_url":"https://ai.sumopod.com/v1","api_key":"sk-1234567890abcdef","models":["gemini-*"],"default_model":"gemini-3-pro"}`,
		cookie, true)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("add provider: got %d: %s", res.StatusCode, body(t, res))
	}
	res.Body.Close()

	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Providers) != 1 || cfg.Providers[0].Name != "sumopod" || cfg.Providers[0].APIKey == "" {
		t.Fatalf("provider not saved: %+v", cfg.Providers)
	}
	// Saved config must stay private.
	info, err := os.Stat(filepath.Join(config.Home(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("config.json mode %o, want 600", perm)
	}

	// Saving again with only a key keeps the URL and replaces the key.
	res = call(srv, "POST", "/api/providers", `{"name":"sumopod","api_key":"sk-ffff0000ffff0000"}`, cookie, true)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("update provider: got %d", res.StatusCode)
	}
	cfg, _ = config.Load()
	p := cfg.Providers[0]
	if p.BaseURL != "https://ai.sumopod.com/v1" || p.APIKey != "sk-ffff0000ffff0000" {
		t.Fatalf("update lost fields: %+v", p)
	}

	res = call(srv, "GET", "/api/state", "", cookie, false)
	var st state
	_ = json.NewDecoder(res.Body).Decode(&st)
	res.Body.Close()
	var saved *providerView
	for i := range st.Providers {
		if st.Providers[i].Name == "sumopod" {
			saved = &st.Providers[i]
		}
	}
	if saved == nil {
		t.Fatalf("sumopod missing from state: %+v", st.Providers)
	}
	got := saved.APIKey
	if !strings.HasPrefix(got, "sk-f") || !strings.HasSuffix(got, "0000") || strings.Contains(got, "ffff0000ffff0000") {
		t.Fatalf("state leaks the key or masks it wrong: %q", got)
	}

	// Removing a built-in name refuses, removing our own works.
	res = call(srv, "POST", "/api/providers/delete", `{"name":"deepseek"}`, cookie, true)
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("remove built-in: got %d, want 400", res.StatusCode)
	}
	res = call(srv, "POST", "/api/providers/delete", `{"name":"sumopod"}`, cookie, true)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("remove provider: got %d", res.StatusCode)
	}
	cfg, _ = config.Load()
	if len(cfg.Providers) != 0 {
		t.Fatalf("provider not removed: %+v", cfg.Providers)
	}
}

func body(t *testing.T, res *http.Response) string {
	t.Helper()
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAliasesAndSettings(t *testing.T) {
	_, srv := testUI(t)
	writeConfig(t, &config.Config{})
	cookie := loginCookie(t, srv)

	res := call(srv, "POST", "/api/aliases", `{"name":"fast","targets":["deepseek/deepseek-chat","claude/claude-sonnet-4-5"]}`, cookie, true)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("save alias: got %d", res.StatusCode)
	}

	res = call(srv, "POST", "/api/settings",
		`{"proxy_addr":"127.0.0.1:9000","quota_fallback":"90m","resume_prompt":"continue","telemetry":false}`,
		cookie, true)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("save settings: got %d", res.StatusCode)
	}

	cfg, _ := config.Load()
	if cfg.ProxyAddr != "127.0.0.1:9000" || cfg.QuotaFallback != "90m" || cfg.ResumePrompt != "continue" {
		t.Fatalf("settings not saved: %+v", cfg)
	}
	if cfg.Telemetry == nil || *cfg.Telemetry {
		t.Fatalf("telemetry off not saved: %+v", cfg.Telemetry)
	}
	if got := cfg.ProxyAliases["fast"]; len(got) != 2 {
		t.Fatalf("alias not saved: %+v", cfg.ProxyAliases)
	}

	// A bad listen address is refused.
	res = call(srv, "POST", "/api/settings", `{"proxy_addr":"nope"}`, cookie, true)
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad addr: got %d, want 400", res.StatusCode)
	}

	res = call(srv, "POST", "/api/aliases/delete", `{"name":"fast"}`, cookie, true)
	res.Body.Close()
	cfg, _ = config.Load()
	if _, found := cfg.ProxyAliases["fast"]; found {
		t.Fatal("alias not removed")
	}
}

func TestLoginPageAssetsAreOpen(t *testing.T) {
	_, srv := testUI(t)
	// The login page cannot sign in yet, so its CSS and fonts must not
	// be behind the session check.
	for _, path := range []string{"/app.css", "/app.js", "/fonts/ibm-plex-sans-latin-400-normal.woff2"} {
		res := call(srv, "GET", path, "", nil, false)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s before sign-in: got %d, want 200", path, res.StatusCode)
		}
	}
	res := call(srv, "GET", "/", "", nil, false)
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("GET / before sign-in: got %d, want 303", res.StatusCode)
	}
}

func TestStaticAssets(t *testing.T) {
	_, srv := testUI(t)
	cookie := loginCookie(t, srv)
	for _, path := range []string{"/app.css", "/app.js", "/fonts/ibm-plex-sans-latin-400-normal.woff2", "/nope"} {
		res := call(srv, "GET", path, "", cookie, false)
		res.Body.Close()
		want := http.StatusOK
		if path == "/nope" {
			want = http.StatusNotFound
		}
		if res.StatusCode != want {
			t.Fatalf("GET %s: got %d, want %d", path, res.StatusCode, want)
		}
	}
	page := call(srv, "GET", "/", "", cookie, false)
	got := body(t, page)
	if strings.Contains(got, "\u2014") {
		t.Fatalf("page contains an em dash")
	}
	if call(srv, "GET", "/app.css", "", cookie, false).Header.Get("Content-Type") != "text/css; charset=utf-8" {
		t.Fatal("css served with the wrong type")
	}
}
