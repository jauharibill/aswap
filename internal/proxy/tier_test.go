package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jauharibill/aswap/internal/config"
)

// subAndKey is one round-robin with a subscription login and two API-key
// providers: the tier order must be subscription first, API keys after.
func subAndKey(t *testing.T) *Server {
	t.Helper()
	t.Setenv("TIER_KEY_A", "sk-a")
	t.Setenv("TIER_KEY_B", "sk-b")
	claude := config.Provider{
		Name: "claude", Type: config.APIAnthropic, Auth: config.AuthClaudeOAuth,
		DefaultModel: "claude-opus-5-5",
	}
	a := config.Provider{Name: "a", BaseURL: "https://a.test/v1", APIKeyEnv: "TIER_KEY_A", DefaultModel: "a-1"}
	b := config.Provider{Name: "b", BaseURL: "https://b.test/v1", APIKeyEnv: "TIER_KEY_B", DefaultModel: "b-1"}
	s := NewServer([]config.Provider{claude, a, b}, nil)
	s.Resolver.TrackClaudeLogins(stubLogins(true))
	return s
}

func TestRoundRobinTriesTheSubscriptionBeforeAnyAPIKey(t *testing.T) {
	s := subAndKey(t)
	for i := 0; i < 6; i++ {
		targets, _, err := s.plan(DefaultAlias)
		if err != nil {
			t.Fatal(err)
		}
		if len(targets) != 3 {
			t.Fatalf("targets = %+v", targets)
		}
		if targets[0].Provider.Auth != config.AuthClaudeOAuth {
			t.Fatalf("request %d starts at %s, want the subscription login", i+1, targets[0].Target)
		}
		for _, u := range targets[1:] {
			if u.Provider.Auth == config.AuthClaudeOAuth {
				t.Fatalf("targets = %+v", targets)
			}
		}
	}
}

func TestRoundRobinSpreadsAPIKeysAfterTheSingleSubscription(t *testing.T) {
	s := subAndKey(t)
	var firsts []string
	for i := 0; i < 4; i++ {
		targets, _, err := s.plan(DefaultAlias)
		if err != nil {
			t.Fatal(err)
		}
		firsts = append(firsts, targets[1].Target)
	}
	// The API-key tier has two providers, so the second target alternates.
	if firsts[0] == firsts[1] || firsts[0] != firsts[2] {
		t.Fatalf("api key rotation = %v, want a,b,a,b", firsts)
	}
}

func TestRoundRobinRotatesInsideEveryTier(t *testing.T) {
	for _, name := range []string{"SUB_ONE", "SUB_TWO"} {
		t.Setenv(name, "sk-"+strings.ToLower(name))
	}
	s := NewServer([]config.Provider{
		{Name: "sub1", Type: config.APIAnthropic, Auth: config.AuthClaudeOAuth, DefaultModel: "m1"},
		{Name: "sub2", Type: config.APIAnthropic, Auth: config.AuthClaudeOAuth, DefaultModel: "m2"},
		{Name: "k", BaseURL: "https://k.test/v1", APIKeyEnv: "SUB_ONE", DefaultModel: "k-1"},
	}, nil)
	s.Resolver.TrackClaudeLogins(stubLogins(true))
	var firsts []string
	for i := 0; i < 4; i++ {
		targets, _, err := s.plan(DefaultAlias)
		if err != nil {
			t.Fatal(err)
		}
		if targets[len(targets)-1].Provider.Name != "k" {
			t.Fatalf("targets = %+v, want the API key last", targets)
		}
		firsts = append(firsts, targets[0].Target)
	}
	// The built-in claude login joins sub1 and sub2: three subscription
	// targets, each request starting on the next one.
	if firsts[0] == firsts[1] || firsts[1] == firsts[2] || firsts[0] != firsts[3] {
		t.Fatalf("subscription rotation = %v, want three in turn", firsts)
	}
}

func TestExplicitPriorityMovesAProviderAhead(t *testing.T) {
	t.Setenv("TIER_KEY_A", "sk-a")
	s := NewServer([]config.Provider{
		{Name: "claude", Type: config.APIAnthropic, Auth: config.AuthClaudeOAuth, DefaultModel: "m"},
		{Name: "a", BaseURL: "https://a.test/v1", APIKeyEnv: "TIER_KEY_A", DefaultModel: "a-1", Priority: 0},
	}, nil)
	s.Resolver.TrackClaudeLogins(stubLogins(true))
	targets, _, err := s.plan(DefaultAlias)
	if err != nil {
		t.Fatal(err)
	}
	if targets[0].Provider.Name != "claude" {
		t.Fatalf("targets = %+v", targets)
	}

	// Priority 0 is the default, so an API key that must go first names 1
	// and the subscription is pushed to 2.
	s = NewServer([]config.Provider{
		{Name: "claude", Type: config.APIAnthropic, Auth: config.AuthClaudeOAuth, DefaultModel: "m", Priority: 2},
		{Name: "a", BaseURL: "https://a.test/v1", APIKeyEnv: "TIER_KEY_A", DefaultModel: "a-1", Priority: 1},
	}, nil)
	s.Resolver.TrackClaudeLogins(stubLogins(true))
	targets, _, err = s.plan(DefaultAlias)
	if err != nil {
		t.Fatal(err)
	}
	if targets[0].Provider.Name != "a" {
		t.Fatalf("targets = %+v, want the explicit priority 1 first", targets)
	}
}

// A limited subscription must not be asked again on the next request: the
// API-key tier answers immediately, and the subscription is used again
// once its cooldown passes.
func TestRateLimitedTierIsSkippedUntilItResets(t *testing.T) {
	var subHits, keyHits int32
	sub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&subHits, 1)
		w.Header().Set("anthropic-ratelimit-unified-reset", "1300") // 5 min after the fake now
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	defer sub.Close()
	key := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&keyHits, 1)
		_, _ = w.Write([]byte(`{"id":"x","choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer key.Close()

	dir := t.TempDir()
	writeCred(t, dir, "sk-ant-oat01-tier", time.Now().Add(time.Hour))

	s := NewServer([]config.Provider{
		{Name: "claude", Type: config.APIAnthropic, BaseURL: sub.URL, Auth: config.AuthClaudeOAuth, DefaultModel: "m", Priority: 1},
		{Name: "k", BaseURL: key.URL, APIKey: "sk-k", DefaultModel: "k-1", Priority: 9},
	}, nil)
	s.SetClaudeDirs([]string{dir})
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	ask := func() string {
		resp, body := post(t, ts.URL+"/v1/chat/completions",
			`{"model":"","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`, nil)
		return fmt.Sprintf("%d %s", resp.StatusCode, body)
	}
	if got := ask(); !strings.Contains(got, "ok") {
		t.Fatalf("first request = %s, want the API key to answer", got)
	}
	if got := atomic.LoadInt32(&subHits); got != 1 {
		t.Fatalf("subscription hits = %d, want 1", got)
	}
	// Until the announced reset the limited login is passed over without
	// a request, so the API key answers straight away.
	if got := ask(); !strings.Contains(got, "ok") {
		t.Fatalf("second request = %s", got)
	}
	if got := atomic.LoadInt32(&subHits); got != 1 {
		t.Fatalf("subscription hits = %d, want it skipped while limited", got)
	}
	// After the reset the subscription is first again.
	now = time.Unix(1301, 0)
	ask()
	if got := atomic.LoadInt32(&subHits); got != 2 {
		t.Fatalf("subscription hits = %d, want it back after the reset", got)
	}
	if got := atomic.LoadInt32(&keyHits); got != 3 {
		t.Fatalf("api key hits = %d, want 3", got)
	}
}

func TestCoolSkipsAKeyUntilItsRetryAfter(t *testing.T) {
	now := time.Unix(2_000_000, 0)
	s := NewServer(nil, nil)
	s.now = func() time.Time { return now }

	h := http.Header{}
	h.Set("Retry-After", "120")
	s.cool("sk-a", h)

	keys, _, until := s.notCooling([]string{"sk-a", "sk-b"})
	if len(keys) != 1 || keys[0] != "sk-b" {
		t.Fatalf("keys = %v", keys)
	}
	if !until.Equal(now.Add(120 * time.Second)) {
		t.Fatalf("until = %v", until)
	}

	// Once the reset has passed the key is back.
	now = now.Add(121 * time.Second)
	keys, _, _ = s.notCooling([]string{"sk-a", "sk-b"})
	if len(keys) != 2 {
		t.Fatalf("keys = %v, want both back", keys)
	}

	// A reset far in the future is capped, so a bad header cannot shelve
	// a key for days.
	h.Set("Retry-After", "999999")
	s.cool("sk-c", h)
	if _, _, until := s.notCooling([]string{"sk-c"}); until.After(now.Add(7 * time.Hour)) {
		t.Fatalf("until = %v, want a capped cooldown", until)
	}
}

func TestAttemptPassesOverACoolingProviderWhenAnotherFollows(t *testing.T) {
	p := config.Provider{Name: "k", BaseURL: "unused", APIKey: "sk-only"}
	s := NewServer([]config.Provider{p}, nil)
	s.now = func() time.Time { return time.Unix(1000, 0) }
	s.cool("sk-only", http.Header{})
	orig := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	var hits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	if _, err := s.attempt(t.Context(), p, upstream.URL, []byte(`{}`), false, orig, true); err == nil ||
		!strings.Contains(err.Error(), "rate limited until") {
		t.Fatalf("err = %v, want it to name the cooldown", err)
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("upstream hits = %d, want 0 while cooling with a fallback", got)
	}
	// The last target is tried anyway: a 429 beats no answer at all.
	if _, err := s.attempt(t.Context(), p, upstream.URL, []byte(`{}`), false, orig, false); err != nil {
		t.Fatalf("err = %v", err)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 on the last target", got)
	}
}

func TestQuotaCooldownIsHardAndLastsLonger(t *testing.T) {
	now := time.Unix(2_000_000, 0)
	s := NewServer(nil, nil)
	s.now = func() time.Time { return now }

	s.coolKind("sk-quota", http.Header{}, quotaExhausted)
	ready, soft, until := s.notCooling([]string{"sk-quota"})
	if len(ready) != 0 || len(soft) != 0 {
		t.Fatalf("ready = %v, soft = %v, want the quota key skipped", ready, soft)
	}
	if !until.Equal(now.Add(quotaCooldown)) {
		t.Fatalf("until = %v, want %v", until, now.Add(quotaCooldown))
	}

	// A 402/quota key is not even tried as the last target: it would
	// only fail again, so the proxy reports the wait instead.
	p := config.Provider{Name: "q", BaseURL: "unused", APIKey: "sk-quota"}
	s2 := NewServer([]config.Provider{p}, nil)
	s2.now = func() time.Time { return now }
	s2.coolKind("sk-quota", http.Header{}, quotaExhausted)
	orig := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	var hits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusPaymentRequired)
	}))
	defer upstream.Close()
	if _, err := s2.attempt(t.Context(), p, upstream.URL, []byte(`{}`), false, orig, false); err == nil ||
		!strings.Contains(err.Error(), "quota exhausted until") {
		t.Fatalf("err = %v, want quota exhausted", err)
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("upstream hits = %d, want 0 for a quota-exhausted key", got)
	}

	// After the quota cooldown passes it is tried again.
	now = now.Add(quotaCooldown + time.Second)
	ready, _, _ = s.notCooling([]string{"sk-quota"})
	if len(ready) != 1 {
		t.Fatalf("ready after cooldown = %v", ready)
	}
}
