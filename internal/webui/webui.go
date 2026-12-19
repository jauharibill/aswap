// Package webui serves aswap's local setup UI from `aswap serve`.
//
// The UI lives on the same port as the proxy: "/" opens it, and the
// generated client token is its password. Everything it changes is
// written to ~/.aswap/config.json, so the CLI and this UI always edit
// the same file.
package webui

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jauharibill/aswap/internal/claudeoauth"
	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/proxy"
)

//go:embed static
var static embed.FS

// UI is the setup UI. One instance lives for the whole serve process;
// the session id it holds dies with the process, so a restart signs the
// browser out once.
type UI struct {
	// Token is the password: aswap's generated client token. Empty
	// means no password, which only makes sense with `serve --no-token`
	// on a machine only you use.
	Token string
	// Addr is what serve listens on, shown in the pages.
	Addr string
	// Version is the running aswap version.
	Version string
	// ClaudeDirs are the Claude Code config dirs whose logins are shown.
	ClaudeDirs []string
	// Restart hands the port over to a fresh serve; nil hides the
	// restart button.
	Restart func() error

	session string
	started time.Time
}

// New builds the UI for one serve process.
func New(token, addr, version string) *UI {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		panic("webui: cannot make a session id: " + err.Error())
	}
	return &UI{
		Token:   token,
		Addr:    addr,
		Version: version,
		session: hex.EncodeToString(buf),
		started: time.Now(),
	}
}

// SessionCookie is the browser's proof that it typed the password once.
const sessionCookie = "aswap_ui"

// csrfHeader must accompany every state-changing call from the app, so a
// page on another origin cannot make the browser act for it.
const csrfHeader = "X-Requested-With"

func (ui *UI) authed(r *http.Request) bool {
	if ui.Token == "" {
		return true
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(ui.session)) == 1
}

// bearer accepts the client token in a request header, so a script can
// read or change the same config without a browser session. A page on
// another origin cannot send this header without a CORS preflight, which
// the UI never answers.
func (ui *UI) bearer(r *http.Request) bool {
	if ui.Token == "" {
		return false
	}
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(ui.Token)) == 1
}

func (ui *UI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/login":
		switch r.Method {
		case http.MethodGet:
			ui.page(w, r, "login.html", ui.authed(r))
		case http.MethodPost:
			ui.login(w, r)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
		return
	case "/logout":
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
			HttpOnly: true, SameSite: http.SameSiteStrictMode})
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	if strings.HasPrefix(r.URL.Path, "/api/") {
		if !ui.authed(r) && !ui.bearer(r) {
			securityHeaders(w)
			jsonError(w, http.StatusUnauthorized, "sign in first")
			return
		}
		ui.api(w, r)
		return
	}

	// Static assets hold no secrets and the login page needs them.
	if isAsset(r.URL.Path) {
		ui.static(w, r.URL.Path)
		return
	}
	if !ui.authed(r) {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if r.URL.Path == "/" || r.URL.Path == "/index.html" {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		ui.page(w, r, "index.html", true)
		return
	}
	http.NotFound(w, r)
}

// isAsset reports whether path is a stylesheet, script or font the login
// page loads before it has a session.
func isAsset(path string) bool {
	return path == "/app.css" || path == "/app.js" || strings.HasPrefix(path, "/fonts/")
}

func (ui *UI) static(w http.ResponseWriter, path string) {
	name := strings.TrimPrefix(path, "/")
	b, err := static.ReadFile("static/" + name)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	ctype := "application/octet-stream"
	switch {
	case strings.HasSuffix(name, ".css"):
		ctype = "text/css; charset=utf-8"
	case strings.HasSuffix(name, ".js"):
		ctype = "text/javascript; charset=utf-8"
	case strings.HasSuffix(name, ".woff2"):
		ctype = "font/woff2"
	case strings.HasSuffix(name, ".txt"):
		ctype = "text/plain; charset=utf-8"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

// securityHeaders keeps the pages from reaching out or being framed.
func securityHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy",
		"default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; "+
			"img-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
}

// page serves an HTML page. toApp redirects to "/" when the browser is
// already signed in, so the login page never shows twice.
func (ui *UI) page(w http.ResponseWriter, r *http.Request, name string, toApp bool) {
	if toApp && name == "login.html" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	securityHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	b, err := static.ReadFile("static/" + name)
	if err != nil {
		http.Error(w, "missing page", http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(b)
}

func (ui *UI) login(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	got := r.PostFormValue("password")
	if subtle.ConstantTimeCompare([]byte(got), []byte(ui.Token)) != 1 {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		b, _ := static.ReadFile("static/login.html")
		page := strings.Replace(string(b),
			"<!--error-->", `<p class="form-error">Wrong password. It is the client token aswap serve printed when it started.</p>`, 1)
		_, _ = w.Write([]byte(page))
		return
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: ui.session, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// api routes everything under /api/. Mutations need the CSRF header,
// which a browser cannot be tricked into sending cross-origin.
func (ui *UI) api(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.Method == http.MethodPost && !ui.bearer(r) {
		if h := r.Header.Get(csrfHeader); h != "aswap-ui" {
			jsonError(w, http.StatusForbidden, "missing "+csrfHeader+" header")
			return
		}
	}
	securityHeaders(w)
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/api/state":
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		ui.writeState(w, r)
	case "/api/providers":
		ui.saveProvider(w, r)
	case "/api/providers/delete":
		ui.deleteProvider(w, r)
	case "/api/aliases":
		ui.saveAlias(w, r)
	case "/api/aliases/delete":
		ui.deleteAlias(w, r)
	case "/api/settings":
		ui.saveSettings(w, r)
	case "/api/restart":
		ui.restart(w)
	default:
		jsonError(w, http.StatusNotFound, "unknown endpoint "+r.URL.Path)
	}
}

// state is what GET /api/state answers with. Keys are never sent whole:
// the UI only needs to see that one exists.
type state struct {
	Version    string              `json:"version"`
	Addr       string              `json:"addr"`
	Started    string              `json:"started"`
	Uptime     string              `json:"uptime"`
	HasConfig  bool                `json:"has_config"`
	CanRestart bool                `json:"can_restart"`
	Logins     []loginState        `json:"logins"`
	Providers  []providerView      `json:"providers"`
	Aliases    map[string][]string `json:"aliases"`
	Settings   settingsView        `json:"settings"`
}

type loginState struct {
	Dir       string `json:"dir"`
	Label     string `json:"label"`
	SignedIn  bool   `json:"signed_in"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

type providerView struct {
	Name         string   `json:"name"`
	Auth         string   `json:"auth,omitempty"`
	Type         string   `json:"type"`
	BaseURL      string   `json:"base_url"`
	Tier         string   `json:"tier"`
	Priority     int      `json:"priority"`
	APIKey       string   `json:"api_key"`
	APIKeyEnvs   []string `json:"api_key_envs"`
	Models       []string `json:"models"`
	DefaultModel string   `json:"default_model"`
	Origin       string   `json:"origin"`
}

type settingsView struct {
	ProxyAddr     string `json:"proxy_addr"`
	QuotaFallback string `json:"quota_fallback"`
	ResumePrompt  string `json:"resume_prompt"`
	Telemetry     *bool  `json:"telemetry"`
}

func (ui *UI) loadConfig(w http.ResponseWriter) (*config.Config, bool) {
	cfg, err := config.Load()
	if errors.Is(err, config.ErrNoConfig) {
		return &config.Config{}, false
	}
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return nil, false
	}
	return cfg, true
}

func (ui *UI) writeState(w http.ResponseWriter, r *http.Request) {
	cfg, hasConfig := ui.loadConfig(w)
	if cfg == nil {
		return
	}
	out := state{
		Version:    ui.Version,
		Addr:       ui.Addr,
		Started:    ui.started.Format(time.RFC3339),
		Uptime:     time.Since(ui.started).Round(time.Second).String(),
		HasConfig:  hasConfig,
		CanRestart: ui.Restart != nil,
		Aliases:    cfg.ProxyAliases,
		Settings: settingsView{
			ProxyAddr:     cfg.ProxyAddr,
			QuotaFallback: cfg.QuotaFallback,
			ResumePrompt:  cfg.ResumePrompt,
			Telemetry:     cfg.Telemetry,
		},
	}

	store := claudeoauth.NewStore()
	store.ReadOnly = true
	store.SetDirs(ui.ClaudeDirs)
	for _, dir := range ui.ClaudeDirs {
		st := store.SignedIn(dir)
		ls := loginState{Dir: shortenHome(dir), Label: st.Label, SignedIn: st.SignedIn}
		if st.SignedIn && !st.ExpiresAt.IsZero() {
			ls.ExpiresAt = st.ExpiresAt.Local().Format("Mon 15:04")
		}
		out.Logins = append(out.Logins, ls)
	}

	configured := map[string]bool{}
	for _, p := range cfg.Providers {
		configured[p.Name] = true
	}
	builtin := map[string]bool{}
	for _, p := range proxy.DefaultProviders() {
		builtin[p.Name] = true
	}
	for _, p := range proxy.MergeProviders(cfg.Providers) {
		origin := "built-in"
		switch {
		case configured[p.Name] && builtin[p.Name]:
			origin = "overrides built-in"
		case configured[p.Name]:
			origin = "config"
		}
		masked := ""
		if p.APIKey != "" {
			masked = maskKey(p.APIKey)
		}
		envs := append([]string{}, p.APIKeyEnvs...)
		if p.APIKeyEnv != "" {
			envs = append(envs, p.APIKeyEnv)
		}
		out.Providers = append(out.Providers, providerView{
			Name:         p.Name,
			Auth:         p.Auth,
			Type:         p.Dialect(),
			BaseURL:      p.BaseURL,
			Tier:         config.TierLabel(p.Tier()),
			Priority:     p.Priority,
			APIKey:       masked,
			APIKeyEnvs:   envs,
			Models:       p.Models,
			DefaultModel: p.DefaultModel,
			Origin:       origin,
		})
	}
	_ = json.NewEncoder(w).Encode(out)
}

// providerIn is the body of POST /api/providers. An empty APIKey keeps
// the stored key; RemoveKey clears it.
type providerIn struct {
	Name         string   `json:"name"`
	Type         string   `json:"type"`
	BaseURL      string   `json:"base_url"`
	APIKey       string   `json:"api_key"`
	RemoveKey    bool     `json:"remove_key"`
	APIKeyEnvs   []string `json:"api_key_envs"`
	Models       []string `json:"models"`
	DefaultModel string   `json:"default_model"`
	Priority     int      `json:"priority"`
}

func (ui *UI) saveProvider(w http.ResponseWriter, r *http.Request) {
	cfg, _ := ui.loadConfig(w)
	if cfg == nil {
		return
	}
	var in providerIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		jsonError(w, http.StatusBadRequest, "body is not JSON: "+err.Error())
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		jsonError(w, http.StatusBadRequest, "which provider? give it a name")
		return
	}
	if strings.ContainsAny(in.Name, " \t/\\") {
		jsonError(w, http.StatusBadRequest, "provider names cannot contain spaces or slashes")
		return
	}
	in.Type = strings.ToLower(strings.TrimSpace(in.Type))
	if in.Type != "" && in.Type != config.APIOpenAI && in.Type != config.APIAnthropic {
		jsonError(w, http.StatusBadRequest, "type must be openai or anthropic")
		return
	}
	in.BaseURL = strings.TrimSpace(in.BaseURL)
	if in.BaseURL != "" && !strings.HasPrefix(in.BaseURL, "http://") && !strings.HasPrefix(in.BaseURL, "https://") {
		jsonError(w, http.StatusBadRequest, "base URL must start with http:// or https://")
		return
	}
	if in.Priority < 0 || in.Priority > 99 {
		jsonError(w, http.StatusBadRequest, "priority is 0 (default) or 1 or more; lower is tried first")
		return
	}

	// An entry already in config keeps the fields this call did not
	// change, so saving only a key leaves the URL alone.
	at := -1
	existed := false
	p := config.Provider{
		Name:         in.Name,
		Type:         in.Type,
		BaseURL:      in.BaseURL,
		APIKey:       in.APIKey,
		APIKeyEnvs:   trimAll(in.APIKeyEnvs),
		Models:       trimAll(in.Models),
		DefaultModel: strings.TrimSpace(in.DefaultModel),
		Priority:     in.Priority,
	}
	for i, existing := range cfg.Providers {
		if existing.Name != in.Name {
			continue
		}
		merged := existing
		if p.BaseURL != "" {
			merged.BaseURL = p.BaseURL
		}
		if p.APIKey != "" {
			merged.APIKey = p.APIKey
		}
		if in.RemoveKey {
			merged.APIKey = ""
		}
		if len(p.APIKeyEnvs) > 0 {
			merged.APIKeyEnvs = p.APIKeyEnvs
		}
		if p.Type != "" {
			merged.Type = p.Type
		}
		if len(p.Models) > 0 {
			merged.Models = p.Models
		}
		if p.DefaultModel != "" {
			merged.DefaultModel = p.DefaultModel
		}
		merged.Priority = p.Priority
		p, existed, at = merged, true, i
		break
	}
	if !existed {
		isBuiltin := builtinProvider(in.Name)
		if !isBuiltin {
			if p.BaseURL == "" {
				jsonError(w, http.StatusBadRequest, "a new provider needs a base URL, e.g. https://host/v1")
				return
			}
			if p.APIKey == "" && len(p.APIKeyEnvs) == 0 {
				jsonError(w, http.StatusBadRequest, "a new provider needs an API key (or an env var name)")
				return
			}
		}
		cfg.Providers = append(cfg.Providers, p)
	} else {
		cfg.Providers[at] = p
	}
	if err := cfg.Save(); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeOK(w, "provider "+in.Name+" saved to "+configFile())
}

func (ui *UI) deleteProvider(w http.ResponseWriter, r *http.Request) {
	cfg, hasConfig := ui.loadConfig(w)
	if cfg == nil {
		return
	}
	if !hasConfig {
		jsonError(w, http.StatusBadRequest, "there is no config yet")
		return
	}
	name, ok := nameOnly(w, r)
	if !ok {
		return
	}
	out := cfg.Providers[:0]
	found := false
	for _, p := range cfg.Providers {
		if p.Name == name {
			found = true
			continue
		}
		out = append(out, p)
	}
	cfg.Providers = out
	if !found {
		if isBuiltin := builtinProvider(name); isBuiltin {
			jsonError(w, http.StatusBadRequest, name+" is built in and has nothing of yours to remove")
			return
		}
		jsonError(w, http.StatusNotFound, "no provider named "+name)
		return
	}
	if err := cfg.Save(); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	msg := "provider " + name + " removed"
	if isBuiltin := builtinProvider(name); isBuiltin {
		msg += "; the built-in one is used again"
	}
	writeOK(w, msg)
}

func (ui *UI) saveAlias(w http.ResponseWriter, r *http.Request) {
	cfg, ok := ui.requireConfig(w)
	if !ok {
		return
	}
	var in struct {
		Name    string   `json:"name"`
		Targets []string `json:"targets"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		jsonError(w, http.StatusBadRequest, "body is not JSON: "+err.Error())
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		jsonError(w, http.StatusBadRequest, "the alias needs a name, e.g. fast")
		return
	}
	if strings.ContainsAny(in.Name, " \t/\\") {
		jsonError(w, http.StatusBadRequest, "alias names cannot contain spaces or slashes")
		return
	}
	targets := trimAll(in.Targets)
	if len(targets) == 0 {
		jsonError(w, http.StatusBadRequest, "the alias needs at least one target, e.g. deepseek/deepseek-chat")
		return
	}
	if cfg.ProxyAliases == nil {
		cfg.ProxyAliases = map[string][]string{}
	}
	cfg.ProxyAliases[in.Name] = targets
	if err := cfg.Save(); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeOK(w, "alias "+in.Name+" saved")
}

func (ui *UI) deleteAlias(w http.ResponseWriter, r *http.Request) {
	cfg, ok := ui.requireConfig(w)
	if !ok {
		return
	}
	name, ok := nameOnly(w, r)
	if !ok {
		return
	}
	if _, found := cfg.ProxyAliases[name]; !found {
		jsonError(w, http.StatusNotFound, "no alias named "+name)
		return
	}
	delete(cfg.ProxyAliases, name)
	if err := cfg.Save(); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeOK(w, "alias "+name+" removed")
}

// settingsIn is the body of POST /api/settings. A nil pointer means
// "leave as it is".
type settingsIn struct {
	ProxyAddr     *string `json:"proxy_addr"`
	QuotaFallback *string `json:"quota_fallback"`
	ResumePrompt  *string `json:"resume_prompt"`
	Telemetry     *bool   `json:"telemetry"`
}

func (ui *UI) saveSettings(w http.ResponseWriter, r *http.Request) {
	cfg, ok := ui.requireConfig(w)
	if !ok {
		return
	}
	var in settingsIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		jsonError(w, http.StatusBadRequest, "body is not JSON: "+err.Error())
		return
	}
	if in.ProxyAddr != nil {
		addr := strings.TrimSpace(*in.ProxyAddr)
		if addr != "" && !isHostPort(addr) {
			jsonError(w, http.StatusBadRequest, "listen address wants host:port, e.g. 127.0.0.1:8787")
			return
		}
		cfg.ProxyAddr = addr
	}
	if in.QuotaFallback != nil {
		v := strings.TrimSpace(*in.QuotaFallback)
		if v != "" && !isDuration(v) {
			jsonError(w, http.StatusBadRequest, "quota fallback wants a duration like 90m or 2h")
			return
		}
		cfg.QuotaFallback = v
	}
	if in.ResumePrompt != nil {
		cfg.ResumePrompt = strings.TrimSpace(*in.ResumePrompt)
	}
	if in.Telemetry != nil {
		cfg.Telemetry = in.Telemetry
	}
	if err := cfg.Save(); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeOK(w, "settings saved")
}

func (ui *UI) restart(w http.ResponseWriter) {
	if ui.Restart == nil {
		jsonError(w, http.StatusNotImplemented, "restart is not available here")
		return
	}
	if err := ui.Restart(); err != nil {
		jsonError(w, http.StatusConflict, err.Error())
		return
	}
	_, _ = w.Write([]byte(`{"ok":true,"message":"restarting: this serve hands the port to a fresh one"}`))
}

func (ui *UI) requireConfig(w http.ResponseWriter) (*config.Config, bool) {
	cfg, hasConfig := ui.loadConfig(w)
	if cfg == nil {
		return nil, false
	}
	if !hasConfig {
		jsonError(w, http.StatusBadRequest, "aswap is not set up yet: run `aswap init` first")
		return nil, false
	}
	return cfg, true
}

func nameOnly(w http.ResponseWriter, r *http.Request) (string, bool) {
	var in struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		jsonError(w, http.StatusBadRequest, "body is not JSON: "+err.Error())
		return "", false
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		jsonError(w, http.StatusBadRequest, "which one? pass a name")
		return "", false
	}
	return name, true
}

func writeOK(w http.ResponseWriter, message string) {
	_ = json.NewEncoder(w).Encode(map[string]string{"ok": "true", "message": message})
}

func jsonError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func builtinProvider(name string) bool {
	for _, p := range proxy.DefaultProviders() {
		if p.Name == name {
			return true
		}
	}
	return false
}

func trimAll(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func maskKey(k string) string {
	if len(k) <= 8 {
		return "…"
	}
	return k[:4] + "…" + k[len(k)-4:]
}

func isHostPort(s string) bool {
	host, port, err := net.SplitHostPort(s)
	return err == nil && host != "" && port != ""
}

func isDuration(s string) bool {
	_, err := time.ParseDuration(s)
	return err == nil
}

func shortenHome(dir string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rest, ok := strings.CutPrefix(dir, home); ok {
			return "~" + rest
		}
	}
	return dir
}

func configFile() string {
	return shortenHome(filepath.Join(config.Home(), "config.json"))
}
