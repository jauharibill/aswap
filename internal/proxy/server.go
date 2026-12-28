package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jauharibill/aswap/internal/claudeoauth"
	"github.com/jauharibill/aswap/internal/config"
)

// Server is the local proxy HTTP server.
type Server struct {
	Resolver *Resolver
	Client   *http.Client
	// Token, when set, must be presented by clients as a bearer token or
	// x-api-key. Upstream credentials are never taken from the client.
	Token string
	// Web, when set, is the local setup UI served on "/": it gets every
	// path the proxy does not claim, so the API routes keep precedence.
	Web http.Handler
	// Verbose logs every proxied request.
	Verbose bool
	Logf    func(format string, args ...any)

	counters      map[string]*atomic.Uint64
	aliasCounters sync.Map // alias name -> *atomic.Uint64

	// cooling holds keys that hit a rate or quota limit, until their
	// limit resets, so a limited account is not asked again on every
	// request before the fallback tier is reached. A quota/billing
	// exhaustion (402) is remembered as hard: the key is not used even
	// as a last resort until its cooldown passes.
	coolMu  sync.Mutex
	cooling map[string]cooldown
	now     func() time.Time
	claude  *claudeoauth.Store
}

// cooldown is how long a key stays out of rotation and whether its
// limit is a hard quota/billing exhaustion.
type cooldown struct {
	until time.Time
	hard  bool
}

// limitKind classifies an upstream limit response.
type limitKind int

const (
	noLimit limitKind = iota
	// rateLimit is a brief 429: skip it while another key or target can
	// answer, but still allow it as the last resort.
	rateLimit
	// quotaExhausted is a 402 or a quota/budget message: the key is
	// done for a while, even as the last target.
	quotaExhausted
)

const (
	rateLimitCooldown = time.Minute
	quotaCooldown     = time.Hour
	maxCooldown       = 6 * time.Hour
)

// NewServer builds a server for the given provider configuration.
func NewServer(custom []config.Provider, logf func(string, ...any)) *Server {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	s := &Server{
		Resolver: NewResolver(custom),
		Client: &http.Client{
			Transport: &http.Transport{
				Proxy:               http.ProxyFromEnvironment,
				MaxIdleConns:        32,
				IdleConnTimeout:     90 * time.Second,
				TLSHandshakeTimeout: 15 * time.Second,
			},
		},
		Logf:     logf,
		counters: map[string]*atomic.Uint64{},
		cooling:  map[string]cooldown{},
		now:      time.Now,
		claude:   claudeoauth.NewStore(),
	}
	s.Resolver.TrackClaudeLogins(s.claude)
	for _, p := range s.Resolver.Providers() {
		s.counters[p.Name] = &atomic.Uint64{}
	}
	return s
}

// SetClaudeDirs tells the server where Claude Code keeps its logins:
// the main config dir plus every aswap profile directory.
func (s *Server) SetClaudeDirs(dirs []string) {
	s.claude.SetDirs(dirs)
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// The header tells `aswap serve --daemon` that this port is
		// answered by aswap and not by whatever else was already there.
		w.Header().Set("X-Aswap", "1")
		fmt.Fprintf(w, `{"ok":true,"pid":%d}`, os.Getpid())
	})
	mux.HandleFunc("GET /v1/models", s.handleModels)
	mux.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) {
		s.handle(w, r, config.APIAnthropic, "/v1/messages")
	})
	mux.HandleFunc("POST /v1/messages/count_tokens", s.handleCountTokens)
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		s.handle(w, r, config.APIOpenAI, "/v1/chat/completions")
	})
	mux.HandleFunc("POST /v1/responses", func(w http.ResponseWriter, r *http.Request) {
		s.handle(w, r, config.APIOpenAI, "/v1/responses")
	})
	if s.Web != nil {
		mux.Handle("/", s.Web)
	}
	return mux
}

// Serve listens on addr until ctx is cancelled.
func (s *Server) Serve(ctx context.Context, addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return s.ServeListener(ctx, ln)
}

// ServeListener serves on a listener the caller opened, so a caller can
// fail fast on a taken port and be answering /healthz before it does
// anything slow.
func (s *Server) ServeListener(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *Server) authorized(r *http.Request) bool {
	if s.Token == "" {
		return true
	}
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if got == "" {
		got = r.Header.Get("x-api-key")
	}
	return got == s.Token
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
	}
	out := struct {
		Object string  `json:"object"`
		Data   []model `json:"data"`
	}{Object: "list"}
	for _, id := range s.Resolver.Models() {
		out.Data = append(out.Data, model{ID: id, Object: "model", Created: 0, OwnedBy: "aswap"})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// handleCountTokens answers Anthropic's count_tokens endpoint. Anthropic
// upstreams answer it themselves; OpenAI-dialect ones get an estimate.
func (s *Server) handleCountTokens(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	var head struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(body, &head)
	p, model, err := s.resolveFirst(head.Model)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	req, err := ParseAnthropicRequest(body)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if p.Dialect() == config.APIAnthropic {
		keys, _, kerr := s.credentials(p)
		if kerr != nil {
			writeAnthropicError(w, http.StatusServiceUnavailable, "api_error", kerr.Error())
			return
		}
		body = rewriteModel(body, model)
		resp, err := s.do(r.Context(), p, keys[0], p.Endpoint("/v1/messages/count_tokens"), body, false, r)
		if err != nil {
			writeAnthropicError(w, http.StatusBadGateway, "api_error", err.Error())
			return
		}
		defer resp.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, io.LimitReader(resp.Body, 1<<20))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]int{"input_tokens": EstimateAnthropicTokens(req)})
}

// handle proxies one request. clientDialect is the format the caller
// used; path is the upstream path when no translation is needed.
func (s *Server) handle(w http.ResponseWriter, r *http.Request, clientDialect, path string) {
	start := time.Now()
	if !s.authorized(r) {
		writeError(w, clientDialect, http.StatusUnauthorized, "authentication_error", "invalid aswap proxy token")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	if err != nil {
		writeError(w, clientDialect, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	var head struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if err := json.Unmarshal(body, &head); err != nil {
		writeError(w, clientDialect, http.StatusBadRequest, "invalid_request_error", "body is not JSON: "+err.Error())
		return
	}
	targets, alias, err := s.plan(head.Model)
	if err != nil {
		writeError(w, clientDialect, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}

	var resp *http.Response
	var p config.Provider
	var lastErr error
	for ti, t := range targets {
		if path == "/v1/responses" && t.Provider.Dialect() != config.APIOpenAI {
			lastErr = fmt.Errorf("/v1/responses needs an OpenAI-dialect provider (got %s)", t.Provider.Name)
			continue
		}
		upstreamBody, terr := translateRequest(clientDialect, t.Provider, t.Model, body)
		if terr != nil {
			if alias == "" {
				writeError(w, clientDialect, http.StatusBadRequest, "invalid_request_error", terr.Error())
				return
			}
			lastErr = terr
			continue
		}
		if _, _, kerr := s.credentials(t.Provider); kerr != nil {
			lastErr = kerr
			continue
		}
		url := t.Provider.Endpoint(upstreamPathFor(clientDialect, t.Provider, path))
		resp, err = s.attempt(r.Context(), t.Provider, url, upstreamBody, head.Stream, r, ti < len(targets)-1)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode < 400 {
			p = t.Provider
			break
		}
		retryable, _ := classifyError(resp)
		if !retryable || ti == len(targets)-1 {
			p = t.Provider
			break
		}
		msg := upstreamMessage(resp.Body)
		resp.Body.Close()
		resp = nil
		lastErr = fmt.Errorf("%s: %s", t.Target, msg)
		if s.Verbose {
			s.Logf("%s %s -> %s retryable, trying next target", r.Method, head.Model, t.Target)
		}
	}
	if resp == nil {
		if lastErr == nil {
			lastErr = errors.New("no target could serve model " + head.Model)
		}
		writeError(w, clientDialect, http.StatusBadGateway, "api_error", lastErr.Error())
		return
	}
	defer resp.Body.Close()

	if s.Verbose {
		mode := "json"
		if head.Stream {
			mode = "stream"
		}
		s.Logf("%s %s (%s) -> %s %d in %s", r.Method, head.Model, mode, p.Name, resp.StatusCode, time.Since(start).Round(time.Millisecond))
	}

	if resp.StatusCode >= 400 {
		msg := upstreamMessage(resp.Body)
		writeError(w, clientDialect, resp.StatusCode, "", msg)
		return
	}

	contentType := resp.Header.Get("Content-Type")
	streaming := head.Stream && strings.Contains(contentType, "text/event-stream")

	if head.Stream && !streaming {
		// The upstream ignored stream=true (or answered with JSON). Read
		// the whole body and answer as a non-stream response.
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			writeError(w, clientDialect, http.StatusBadGateway, "api_error", err.Error())
			return
		}
		if err := respondNonStream(w, clientDialect, p, head.Model, resp.StatusCode, data); err != nil {
			writeError(w, clientDialect, http.StatusBadGateway, "api_error", err.Error())
		}
		return
	}
	if streaming {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(http.StatusOK)
		if clientDialect == config.APIAnthropic && p.Dialect() == config.APIOpenAI {
			err = StreamOpenAIToAnthropic(resp.Body, w, head.Model)
		} else if clientDialect == config.APIOpenAI && p.Dialect() == config.APIAnthropic {
			err = StreamAnthropicToOpenAI(resp.Body, w, head.Model)
		} else {
			err = copyFlush(w, resp.Body)
		}
		if err != nil && s.Verbose {
			s.Logf("stream from %s ended: %v", p.Name, err)
		}
		return
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		writeError(w, clientDialect, http.StatusBadGateway, "api_error", err.Error())
		return
	}
	if err := respondNonStream(w, clientDialect, p, head.Model, resp.StatusCode, data); err != nil {
		writeError(w, clientDialect, http.StatusBadGateway, "api_error", err.Error())
	}
}

// plan expands a model name into the targets to try, in order. For an
// alias the order rotates per request; a plain model has one target.
func (s *Server) plan(name string) ([]Target, string, error) {
	if name == "" {
		name = DefaultAlias
	}
	if _, ok := s.Resolver.AliasTargets(name); !ok && isDefaultAlias(name) {
		return nil, name, errors.New(s.Resolver.NoKeyMessage())
	}
	if _, ok := s.Resolver.AliasTargets(name); ok {
		targets, err := s.Resolver.ResolveAlias(name)
		if err != nil {
			return nil, name, err
		}
		return s.rotateTiers(name, targets), name, nil
	}
	p, model, err := s.Resolver.Resolve(name)
	if err != nil {
		return nil, "", err
	}
	return []Target{{Provider: p, Model: model, Target: name}}, "", nil
}

// rotateTiers rotates the targets inside each priority tier, then joins
// the tiers in order: the next subscription login first, then the next
// API key, then any further priority. A tier with one target always
// starts there; a tier with many spreads requests across them.
func (s *Server) rotateTiers(alias string, targets []Target) []Target {
	var tiers []int
	seen := map[int]bool{}
	for _, t := range targets {
		if tier := t.Provider.Tier(); !seen[tier] {
			seen[tier] = true
			tiers = append(tiers, tier)
		}
	}
	sort.Ints(tiers)
	out := make([]Target, 0, len(targets))
	for _, tier := range tiers {
		var group []Target
		for _, u := range targets {
			if u.Provider.Tier() == tier {
				group = append(group, u)
			}
		}
		start := int(s.aliasCounter(fmt.Sprintf("%s#%d", alias, tier)).Add(1) - 1)
		for i := range group {
			out = append(out, group[(start+i)%len(group)])
		}
	}
	return out
}

// resolveFirst resolves a name without advancing any rotation; the first
// target of an alias wins.
func (s *Server) resolveFirst(name string) (config.Provider, string, error) {
	if name == "" {
		name = DefaultAlias
	}
	if _, ok := s.Resolver.AliasTargets(name); !ok && isDefaultAlias(name) {
		return config.Provider{}, "", errors.New(s.Resolver.NoKeyMessage())
	}
	if _, ok := s.Resolver.AliasTargets(name); ok {
		targets, err := s.Resolver.ResolveAlias(name)
		if err != nil {
			return config.Provider{}, "", err
		}
		return targets[0].Provider, targets[0].Model, nil
	}
	return s.Resolver.Resolve(name)
}

// credentials returns the tokens to try for a provider: API keys, or
// live Claude Code subscription tokens.
func (s *Server) credentials(p config.Provider) ([]string, bool, error) {
	if p.Auth == config.AuthClaudeOAuth {
		tokens, err := s.claude.Tokens()
		return tokens, true, err
	}
	keys := p.Keys()
	if len(keys) == 0 {
		return nil, false, fmt.Errorf("provider %s has no key: set %s", p.Name, keyHint(p))
	}
	return keys, false, nil
}

func isDefaultAlias(name string) bool {
	return name == DefaultAlias || name == "auto" || name == "default"
}

func (s *Server) aliasCounter(name string) *atomic.Uint64 {
	v, _ := s.aliasCounters.LoadOrStore(name, &atomic.Uint64{})
	return v.(*atomic.Uint64)
}

// attempt sends the request to one provider, trying each of its keys in
// rotation. Keys still cooling down from a rate or quota limit are
// skipped; when every key is cooling and another target follows, the
// provider is passed over without a request so the next tier answers at
// once. A quota-exhausted key is skipped even on the last target; a
// briefly rate-limited key may still be tried as the last resort.
func (s *Server) attempt(ctx context.Context, p config.Provider, url string, body []byte, stream bool, orig *http.Request, more bool) (*http.Response, error) {
	all, oauth, err := s.credentials(p)
	if err != nil {
		return nil, err
	}
	startAt := 0
	if c := s.counters[p.Name]; c != nil {
		startAt = int(c.Add(1) - 1)
	}
	rotated := make([]string, 0, len(all))
	for i := range all {
		rotated = append(rotated, all[(startAt+i)%len(all)])
	}
	keys, soft, until := s.notCooling(rotated)
	if len(keys) == 0 {
		if more || len(soft) == 0 {
			reason := "rate limited"
			if len(soft) == 0 {
				reason = "quota exhausted"
			}
			return nil, fmt.Errorf("%s: %s until %s", p.Name, reason, until.Local().Format("15:04"))
		}
		keys = soft
	}
	var lastErr error
	for i := 0; i < len(keys); i++ {
		key := keys[i]
		attemptStart := time.Now()
		resp, err := s.do(ctx, p, key, url, body, stream, orig)
		if err == nil && oauth && resp.StatusCode == http.StatusUnauthorized {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
			resp.Body.Close()
			if fresh, rerr := s.claude.Refresh(key); rerr == nil {
				key = fresh
				resp, err = s.do(ctx, p, key, url, body, stream, orig)
			}
		}
		if err != nil {
			lastErr = err
			if s.Verbose {
				s.Logf("%s -> %s error after %s: %v", p.Name, keyName(i), time.Since(attemptStart).Round(time.Millisecond), err)
			}
			continue
		}
		retryable, limit := classifyError(resp)
		if limit != noLimit {
			s.coolKind(key, resp.Header, limit)
		}
		if !retryable || i == len(keys)-1 {
			return resp, nil
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if s.Verbose {
			s.Logf("%s status %d on key %d/%d, trying next key", p.Name, resp.StatusCode, i+1, len(keys))
		}
	}
	return nil, lastErr
}

// cool marks key as briefly rate limited (one minute without an
// announced reset). It is kept for tests and callers that only have a
// 429.
func (s *Server) cool(key string, h http.Header) {
	s.coolKind(key, h, rateLimit)
}

// coolKind remembers that key hit limit until the reset the upstream
// announced: Retry-After (seconds or a date), or Anthropic's
// anthropic-ratelimit-unified-reset (unix seconds). Without either a
// rate limit lasts one minute and a quota/billing exhaustion lasts an
// hour, so a used-up provider is not asked again right away.
func (s *Server) coolKind(key string, h http.Header, kind limitKind) {
	now := s.now()
	until := now.Add(rateLimitCooldown)
	hard := kind == quotaExhausted
	if hard {
		until = now.Add(quotaCooldown)
	}
	if v := h.Get("anthropic-ratelimit-unified-reset"); v != "" {
		if sec, err := strconv.ParseInt(v, 10, 64); err == nil && sec > now.Unix() {
			until = time.Unix(sec, 0)
		}
	} else if v := h.Get("Retry-After"); v != "" {
		if sec, err := strconv.Atoi(v); err == nil && sec > 0 {
			until = now.Add(time.Duration(sec) * time.Second)
		} else if t, err := http.ParseTime(v); err == nil && t.After(now) {
			until = t
		}
	}
	// A wrong reset must not shelve a key for days.
	if max := now.Add(maxCooldown); until.After(max) {
		until = max
	}
	s.coolMu.Lock()
	s.cooling[key] = cooldown{until: until, hard: hard}
	s.coolMu.Unlock()
}

// notCooling returns the keys that are not cooling down, in order, the
// rate-limited keys that may still be tried as a last resort, and the
// earliest reset among the cooling keys.
func (s *Server) notCooling(keys []string) (ready, soft []string, until time.Time) {
	now := s.now()
	s.coolMu.Lock()
	defer s.coolMu.Unlock()
	for _, k := range keys {
		c, ok := s.cooling[k]
		if ok && now.Before(c.until) {
			if until.IsZero() || c.until.Before(until) {
				until = c.until
			}
			if !c.hard {
				soft = append(soft, k)
			}
			continue
		}
		delete(s.cooling, k)
		ready = append(ready, k)
	}
	return ready, soft, until
}

// keyName numbers keys in logs without revealing them.
func keyName(i int) string { return fmt.Sprintf("key #%d", i+1) }

func upstreamPathFor(clientDialect string, p config.Provider, path string) string {
	pth := path
	switch {
	case clientDialect == config.APIAnthropic && p.Dialect() == config.APIAnthropic:
		pth = "/v1/messages"
	case clientDialect == config.APIAnthropic:
		pth = "/v1/chat/completions"
	case p.Dialect() == config.APIAnthropic:
		pth = "/v1/messages"
	}
	if p.Auth == config.AuthClaudeOAuth && strings.HasPrefix(pth, "/v1/messages") && !strings.Contains(pth, "?") {
		pth += "?beta=true"
	}
	return pth
}

// translateRequest rewrites the model, or converts between dialects.
func translateRequest(clientDialect string, p config.Provider, model string, body []byte) ([]byte, error) {
	same := (clientDialect == config.APIAnthropic) == (p.Dialect() == config.APIAnthropic)
	if same {
		out := rewriteModel(body, model)
		return out, nil
	}
	if clientDialect == config.APIAnthropic {
		req, err := ParseAnthropicRequest(body)
		if err != nil {
			return nil, err
		}
		conv, err := AnthropicToOpenAI(req, model)
		if err != nil {
			return nil, err
		}
		return json.Marshal(conv)
	}
	req, err := ParseOpenAIRequest(body)
	if err != nil {
		return nil, err
	}
	conv, err := OpenAIToAnthropic(req, model)
	if err != nil {
		return nil, err
	}
	return json.Marshal(conv)
}

// respondNonStream writes a complete upstream response in the client's
// dialect.
func respondNonStream(w http.ResponseWriter, clientDialect string, p config.Provider, clientModel string, status int, body []byte) error {
	same := (clientDialect == config.APIAnthropic) == (p.Dialect() == config.APIAnthropic)
	if same {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, err := w.Write(body)
		return err
	}
	var out any
	if clientDialect == config.APIAnthropic {
		var resp OpenAIResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return err
		}
		converted := OpenAIToAnthropicResponse(&resp)
		converted.Model = clientModel
		out = converted
	} else {
		var resp AnthropicResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return err
		}
		converted := AnthropicToOpenAIResponse(&resp)
		converted.Model = clientModel
		out = converted
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(out)
}

// do sends one upstream request with aswap's own credentials.
func (s *Server) do(ctx context.Context, p config.Provider, key, url string, body []byte, stream bool, orig *http.Request) (*http.Response, error) {
	if p.Auth == config.AuthClaudeOAuth && !strings.Contains(url, "/count_tokens") {
		body = injectBillingHeader(body)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	switch {
	case p.Auth == config.AuthClaudeOAuth:
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("anthropic-version", firstNonEmpty(orig.Header.Get("anthropic-version"), "2023-06-01"))
		req.Header.Set("anthropic-beta", claudeoauth.Beta)
		req.Header.Set("anthropic-dangerous-direct-browser-access", "true")
		req.Header.Set("x-app", "cli")
		req.Header.Set("X-Claude-Code-Session-Id", newSessionID())
	case p.Dialect() == config.APIAnthropic:
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", firstNonEmpty(orig.Header.Get("anthropic-version"), "2023-06-01"))
		if beta := orig.Header.Get("anthropic-beta"); beta != "" {
			req.Header.Set("anthropic-beta", beta)
		}
	default:
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for k, v := range p.Headers {
		req.Header.Set(k, v)
	}
	if p.Auth == config.AuthClaudeOAuth {
		req.Header.Set("User-Agent", claudeoauth.UserAgent())
	} else {
		req.Header.Set("User-Agent", "aswap-proxy")
	}
	return s.Client.Do(req)
}

func retryableStatus(code int) bool {
	switch code {
	case 401, 402, 403, 408, 409, 425, 429, 500, 502, 503, 504, 529:
		return true
	}
	return false
}

// classifyError reports whether an upstream error should be retried
// elsewhere (another key or provider), and what kind of limit the key
// hit, if any. A 402 means the provider's balance, pass allowance or
// budget is used up; some providers report the same on a 400/422 with a
// quota, budget or credit message, so read that message without
// consuming the body.
func classifyError(resp *http.Response) (retryable bool, limit limitKind) {
	code := resp.StatusCode
	switch code {
	case http.StatusPaymentRequired:
		return true, quotaExhausted
	case http.StatusTooManyRequests:
		return true, rateLimit
	}
	if retryableStatus(code) {
		return true, noLimit
	}
	if code == http.StatusBadRequest || code == http.StatusUnprocessableEntity {
		if quotaMessage(peekUpstreamMessage(resp)) {
			return true, quotaExhausted
		}
	}
	return false, noLimit
}

// quotaMessage recognizes a quota, budget or credit exhaustion message
// that an upstream sent with a 400 or 422 status instead of 402 or 429.
func quotaMessage(msg string) bool {
	m := strings.ToLower(msg)
	for _, kw := range []string{
		"quota", "rate limit", "rate_limit", "too many requests",
		"budget", "allowance", "usage limit", "credit balance",
		"credits", "insufficient", "used up", "payment required",
	} {
		if strings.Contains(m, kw) {
			return true
		}
	}
	return false
}

// peekUpstreamMessage reads the error message of a response and puts
// the body back, so a non-retryable error is still forwarded intact.
func peekUpstreamMessage(resp *http.Response) string {
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return ""
	}
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return messageFromBytes(data)
}

// copyFlush streams a response as-is, flushing after every read so SSE
// chunks arrive immediately.
func copyFlush(w http.ResponseWriter, r io.Reader) error {
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// rewriteModel replaces only the top-level "model" field.
func rewriteModel(body []byte, model string) []byte {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	m["model"] = rawJSON(model)
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

// upstreamMessage extracts a readable message from an error body.
func upstreamMessage(r io.Reader) string {
	b, _ := io.ReadAll(io.LimitReader(r, 64<<10))
	return messageFromBytes(b)
}

// messageFromBytes extracts a readable message from an error body.
func messageFromBytes(b []byte) string {
	var openai OpenAIError
	if json.Unmarshal(b, &openai) == nil && openai.Error.Message != "" {
		return openai.Error.Message
	}
	var anth AnthropicError
	if json.Unmarshal(b, &anth) == nil && anth.Error.Message != "" {
		return anth.Error.Message
	}
	s := strings.TrimSpace(string(b))
	if len(s) > 500 {
		s = s[:500] + "…"
	}
	if s == "" {
		s = "upstream request failed"
	}
	return s
}

// writeError writes an error in the caller's dialect.
func writeError(w http.ResponseWriter, dialect string, status int, kind, message string) {
	switch dialect {
	case config.APIAnthropic:
		writeAnthropicError(w, status, AnthropicErrorType(status, kind), message)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(OpenAIErrorBody(OpenAIErrorType(status, kind), message))
	}
}

func writeAnthropicError(w http.ResponseWriter, status int, kind, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(AnthropicErrorBody(kind, message))
}

func keyHint(p config.Provider) string {
	if len(p.APIKeyEnvs) > 0 {
		return p.APIKeyEnvs[0]
	}
	if p.APIKeyEnv != "" {
		return p.APIKeyEnv
	}
	return "an API key in config.json"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// Summary describes the routes for the startup message.
func (s *Server) Summary(ctx context.Context) string {
	var b strings.Builder
	states := s.claude.States(ctx)
	valid := 0
	for _, st := range states {
		if st.Valid {
			valid++
		}
	}
	for _, p := range s.Resolver.Providers() {
		keys := len(p.Keys())
		status := "no key"
		switch {
		case p.Auth == config.AuthClaudeOAuth:
			switch {
			case len(states) == 0:
				status = "no Claude login"
			case valid == len(states):
				status = fmt.Sprintf("%d Claude login(s), valid", valid)
			default:
				status = fmt.Sprintf("%d/%d Claude login(s) valid", valid, len(states))
			}
		case keys > 0:
			status = fmt.Sprintf("%d key(s)", keys)
		}
		fmt.Fprintf(&b, "  %-10s %-9s %-55s %s\n", p.Name, p.Dialect(), p.BaseURL, status)
	}
	if len(states) > 0 {
		b.WriteString("\nClaude logins (\"claude\" provider):\n")
		for _, st := range states {
			fmt.Fprintf(&b, "  %-50s %s\n", shortenHome(st.Dir), st.Describe())
		}
		for _, dir := range s.claude.Dirs() {
			if !hasState(states, dir) {
				fmt.Fprintf(&b, "  %-50s not signed in\n", shortenHome(dir))
			}
		}
	}
	names := s.Resolver.Aliases()
	if len(names) == 0 {
		fmt.Fprintf(&b, "\nWarning: %s\n", s.Resolver.NoKeyMessage())
	}
	if len(names) > 0 {
		b.WriteString("\nAliases (rotate inside a tier; the next tier only when the one above fails or is limited):\n")
		for _, name := range names {
			groups, err := s.Resolver.AliasTargetsByTier(name)
			if err != nil || len(groups) == 0 {
				targets, _ := s.Resolver.AliasTargets(name)
				fmt.Fprintf(&b, "  %-12s -> %s\n", name, strings.Join(targets, ", "))
				continue
			}
			for i, g := range groups {
				label := name
				if i > 0 {
					label = ""
				}
				fmt.Fprintf(&b, "  %-12s %d. %-13s %s\n", label, i+1, config.TierLabel(g.Tier), strings.Join(g.Targets, ", "))
			}
		}
	}
	return b.String()
}

// shortenHome keeps a config path readable in the banner.
func shortenHome(dir string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rest, ok := strings.CutPrefix(dir, home); ok {
			return "~" + rest
		}
	}
	return dir
}

func hasState(states []claudeoauth.State, dir string) bool {
	for _, st := range states {
		if st.Dir == dir {
			return true
		}
	}
	return false
}
