package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jauharibill/aswap/internal/config"
)

func serve(t *testing.T, providers ...config.Provider) *httptest.Server {
	t.Helper()
	s := NewServer(providers, nil)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func post(t *testing.T, url, body string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestAnthropicPassthroughUsesConfigKeyNotClientKey(t *testing.T) {
	var gotKey, gotModel string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("upstream path = %q", r.URL.Path)
		}
		gotKey = r.Header.Get("x-api-key")
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotModel = body.Model
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":2}}`)
	}))
	defer upstream.Close()
	t.Setenv("ANT_KEY", "sk-ant-real")

	ts := serve(t, config.Provider{Name: "anthropic", Type: "anthropic", BaseURL: upstream.URL, APIKeyEnv: "ANT_KEY"})
	resp, body := post(t, ts.URL+"/v1/messages",
		`{"model":"anthropic/claude-x","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{"x-api-key": "sk-ant-oat-client", "anthropic-version": "2023-06-01"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if gotKey != "sk-ant-real" {
		t.Fatalf("upstream saw client key %q", gotKey)
	}
	if gotModel != "claude-x" {
		t.Fatalf("upstream model = %q, want the prefix stripped", gotModel)
	}
	if !strings.Contains(body, `"text":"ok"`) {
		t.Fatalf("body: %s", body)
	}
}

func TestOpenAIClientToAnthropicUpstream(t *testing.T) {
	var gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_2","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":4}}`)
	}))
	defer upstream.Close()
	t.Setenv("ANT_KEY", "k")
	ts := serve(t, config.Provider{Name: "anthropic", Type: "anthropic", BaseURL: upstream.URL, APIKeyEnv: "ANT_KEY"})

	resp, body := post(t, ts.URL+"/v1/chat/completions",
		`{"model":"claude-x","messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("upstream path = %q", gotPath)
	}
	var got struct {
		Object  string `json:"object"`
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err, body)
	}
	if got.Model != "claude-x" {
		t.Fatalf("response should echo the requested model, got %q", got.Model)
	}
	if got.Object != "chat.completion" || got.Choices[0].Message.Content != "hello" || got.Choices[0].FinishReason != "stop" {
		t.Fatalf("response: %s", body)
	}
}

func TestAnthropicClientToOpenAIUpstream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			t.Errorf("missing bearer auth")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-9","model":"qwen3-max","choices":[{"index":0,"message":{"role":"assistant","content":"dari qwen"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":3}}`)
	}))
	defer upstream.Close()
	t.Setenv("QWEN_KEY", "qk")
	ts := serve(t, config.Provider{Name: "qwen", Type: "openai", BaseURL: upstream.URL, APIKeyEnv: "QWEN_KEY", Models: []string{"qwen*"}})

	resp, body := post(t, ts.URL+"/v1/messages",
		`{"model":"qwen/qwen3-max","max_tokens":32,"messages":[{"role":"user","content":"hai"}]}`, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	var got AnthropicResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err, body)
	}
	if got.Type != "message" || len(got.Content) != 1 || got.Content[0].Text != "dari qwen" {
		t.Fatalf("response: %s", body)
	}
	if got.StopReason == nil || *got.StopReason != "end_turn" {
		t.Fatalf("stop_reason: %s", body)
	}
}

func TestKeyRotationOnRateLimit(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") == "Bearer key-one" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"message":"rate limited","type":"rate_limit_error"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-1","model":"rot-a","choices":[{"index":0,"message":{"role":"assistant","content":"second key"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer upstream.Close()
	t.Setenv("ROT1", "key-one")
	t.Setenv("ROT2", "key-two")
	ts := serve(t, config.Provider{Name: "rot", Type: "openai", BaseURL: upstream.URL, APIKeyEnvs: []string{"ROT1", "ROT2"}, Models: []string{"rot-*"}})

	resp, body := post(t, ts.URL+"/v1/chat/completions", `{"model":"rot-a","messages":[{"role":"user","content":"x"}]}`, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if calls.Load() != 2 {
		t.Fatalf("upstream calls = %d, want 2 (one per key)", calls.Load())
	}
	if !strings.Contains(body, "second key") {
		t.Fatalf("body: %s", body)
	}
}

func TestStreamingAnthropicClientThroughOpenAIUpstream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		for _, line := range []string{
			`data: {"id":"chatcmpl-1","model":"qwen3-max","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}` + "\n\n",
			`data: {"id":"chatcmpl-1","model":"qwen3-max","choices":[{"index":0,"delta":{"content":"halo"},"finish_reason":null}]}` + "\n\n",
			`data: {"id":"chatcmpl-1","model":"qwen3-max","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n",
			`data: {"id":"chatcmpl-1","model":"qwen3-max","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}` + "\n\n",
			"data: [DONE]\n\n",
		} {
			_, _ = io.WriteString(w, line)
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	defer upstream.Close()
	t.Setenv("QWEN_KEY", "qk")
	ts := serve(t, config.Provider{Name: "qwen", Type: "openai", BaseURL: upstream.URL, APIKeyEnv: "QWEN_KEY", Models: []string{"qwen*"}})

	resp, body := post(t, ts.URL+"/v1/messages",
		`{"model":"qwen/qwen3-max","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	for _, want := range []string{`event: message_start`, `"model":"qwen/qwen3-max"`, `"text":"halo"`, `"stop_reason":"end_turn"`, `event: message_stop`} {
		if !strings.Contains(body, want) {
			t.Fatalf("stream missing %q:\n%s", want, body)
		}
	}
}

func TestModelsAndAuthToken(t *testing.T) {
	t.Setenv("ANT_KEY", "k")
	s := NewServer([]config.Provider{{Name: "anthropic", APIKeyEnv: "ANT_KEY"}}, nil)
	s.Token = "secret"
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, _ := http.Get(ts.URL + "/v1/models")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("models without token = %d", resp.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, m := range list.Data {
		if m.ID == "anthropic/claude-sonnet-4-5" {
			found = true
		}
	}
	if !found {
		t.Fatalf("models: %+v", list.Data)
	}
}

func TestCountTokensEstimatesForOpenAIDialect(t *testing.T) {
	t.Setenv("QWEN_KEY", "qk")
	ts := serve(t, config.Provider{Name: "qwen", Type: "openai", BaseURL: "https://example.test/v1", APIKeyEnv: "QWEN_KEY", Models: []string{"qwen*"}})
	resp, body := post(t, ts.URL+"/v1/messages/count_tokens",
		`{"model":"qwen/qwen3-max","max_tokens":8,"system":"12345678","messages":[{"role":"user","content":"abcdefgh"}]}`, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if !bytes.Contains([]byte(body), []byte(`"input_tokens":4`)) {
		t.Fatalf("body: %s", body)
	}
}

func TestAliasRotatesAcrossProviders(t *testing.T) {
	var callsA, callsB atomic.Int32
	upstream := func(name string, calls *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"chatcmpl-`+name+`","model":"`+name+`","choices":[{"index":0,"message":{"role":"assistant","content":"`+name+`"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
		}))
	}
	a := upstream("a", &callsA)
	defer a.Close()
	b := upstream("b", &callsB)
	defer b.Close()
	t.Setenv("AK", "k1")
	t.Setenv("BK", "k2")

	s := NewServer([]config.Provider{
		{Name: "a", Type: "openai", BaseURL: a.URL, APIKeyEnv: "AK", Models: []string{"a-*"}},
		{Name: "b", Type: "openai", BaseURL: b.URL, APIKeyEnv: "BK", Models: []string{"b-*"}},
	}, nil)
	s.Resolver.SetAliases(map[string][]string{"round-robin": {"a/a-1", "b/b-1"}})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	var got []string
	for i := 0; i < 4; i++ {
		resp, body := post(t, ts.URL+"/v1/chat/completions", `{"model":"round-robin","messages":[{"role":"user","content":"x"}]}`, nil)
		if resp.StatusCode != 200 {
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		var parsed OpenAIResponse
		if err := json.Unmarshal([]byte(body), &parsed); err != nil {
			t.Fatal(err)
		}
		got = append(got, parsed.Choices[0].Message.Content)
	}
	if strings.Join(got, ",") != "a,b,a,b" {
		t.Fatalf("rotation = %v, want a,b,a,b", got)
	}
	if callsA.Load() != 2 || callsB.Load() != 2 {
		t.Fatalf("calls = %d/%d", callsA.Load(), callsB.Load())
	}
}

func TestAliasFallsThroughOnRetryableStatus(t *testing.T) {
	var callsA, callsB atomic.Int32
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callsA.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"boom","type":"server_error"}}`)
	}))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callsB.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-b","model":"b","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer b.Close()
	t.Setenv("AK", "k1")
	t.Setenv("BK", "k2")
	s := NewServer([]config.Provider{
		{Name: "a", Type: "openai", BaseURL: a.URL, APIKeyEnv: "AK", Models: []string{"a-*"}},
		{Name: "b", Type: "openai", BaseURL: b.URL, APIKeyEnv: "BK", Models: []string{"b-*"}},
	}, nil)
	s.Resolver.SetAliases(map[string][]string{"round-robin": {"a/a-1", "b/b-1"}})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, body := post(t, ts.URL+"/v1/chat/completions", `{"model":"round-robin","messages":[{"role":"user","content":"x"}]}`, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"content":"ok"`) {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if callsA.Load() != 1 || callsB.Load() != 1 {
		t.Fatalf("calls = %d/%d", callsA.Load(), callsB.Load())
	}
}

func TestAliasDoesNotRetryBadRequest(t *testing.T) {
	var callsB atomic.Int32
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"bad input","type":"invalid_request_error"}}`)
	}))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callsB.Add(1)
		_, _ = io.WriteString(w, `{}`)
	}))
	defer b.Close()
	t.Setenv("AK", "k1")
	t.Setenv("BK", "k2")
	s := NewServer([]config.Provider{
		{Name: "a", Type: "openai", BaseURL: a.URL, APIKeyEnv: "AK", Models: []string{"a-*"}},
		{Name: "b", Type: "openai", BaseURL: b.URL, APIKeyEnv: "BK", Models: []string{"b-*"}},
	}, nil)
	s.Resolver.SetAliases(map[string][]string{"round-robin": {"a/a-1", "b/b-1"}})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, body := post(t, ts.URL+"/v1/chat/completions", `{"model":"round-robin","messages":[{"role":"user","content":"x"}]}`, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "bad input") {
		t.Fatalf("400 body was lost: %s", body)
	}
	if callsB.Load() != 0 {
		t.Fatal("a 400 must not fall through to another target")
	}
}

// A provider whose pass allowance or balance is used up answers 402.
// The alias must answer from the next provider and cool the limited key
// so the following rotation does not ask it again.
func TestAliasFallsThroughOnPaymentRequired(t *testing.T) {
	var callsA, callsB atomic.Int32
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callsA.Add(1)
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, `{"error":{"message":"Your Pass allowance for this period is used up","type":"invalid_request_error"}}`)
	}))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callsB.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-b","model":"b","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer b.Close()
	t.Setenv("AK", "k1")
	t.Setenv("BK", "k2")
	s := NewServer([]config.Provider{
		{Name: "a", Type: "openai", BaseURL: a.URL, APIKeyEnv: "AK", Models: []string{"a-*"}},
		{Name: "b", Type: "openai", BaseURL: b.URL, APIKeyEnv: "BK", Models: []string{"b-*"}},
	}, nil)
	s.Resolver.SetAliases(map[string][]string{"round-robin": {"a/a-1", "b/b-1"}})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	for i := 0; i < 3; i++ {
		resp, body := post(t, ts.URL+"/v1/chat/completions", `{"model":"round-robin","messages":[{"role":"user","content":"x"}]}`, nil)
		if resp.StatusCode != 200 || !strings.Contains(body, `"content":"ok"`) {
			t.Fatalf("request %d: status %d: %s", i+1, resp.StatusCode, body)
		}
	}
	if callsA.Load() != 1 || callsB.Load() != 3 {
		t.Fatalf("calls = %d/%d, want 1/3 (402 cooled after the first request)", callsA.Load(), callsB.Load())
	}
}

// Some providers report an exhausted budget as a 400 with a quota
// message instead of 402/429. It must still fall through and cool down.
func TestAliasFallsThroughOnQuotaBadRequest(t *testing.T) {
	var callsA, callsB atomic.Int32
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callsA.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"ExceededBudget: User=u over budget. Spend=5.0, Budget=5.0","type":"invalid_request_error"}}`)
	}))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callsB.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-b","model":"b","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer b.Close()
	t.Setenv("AK", "k1")
	t.Setenv("BK", "k2")
	s := NewServer([]config.Provider{
		{Name: "a", Type: "openai", BaseURL: a.URL, APIKeyEnv: "AK", Models: []string{"a-*"}},
		{Name: "b", Type: "openai", BaseURL: b.URL, APIKeyEnv: "BK", Models: []string{"b-*"}},
	}, nil)
	s.Resolver.SetAliases(map[string][]string{"round-robin": {"a/a-1", "b/b-1"}})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	for i := 0; i < 3; i++ {
		resp, body := post(t, ts.URL+"/v1/chat/completions", `{"model":"round-robin","messages":[{"role":"user","content":"x"}]}`, nil)
		if resp.StatusCode != 200 || !strings.Contains(body, `"content":"ok"`) {
			t.Fatalf("request %d: status %d: %s", i+1, resp.StatusCode, body)
		}
	}
	if callsA.Load() != 1 || callsB.Load() != 3 {
		t.Fatalf("calls = %d/%d, want 1/3 (quota 400 cooled after the first request)", callsA.Load(), callsB.Load())
	}
}

// An aggregator's vendor-prefixed model id (deepseek/...) must not be
// mistaken for the keyless built-in deepseek provider when the quota
// limited providers before it fall through to it.
func TestImplicitRoundRobinFallsThroughToSlashModelProvider(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "")
	limited := func(calls *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = io.WriteString(w, `{"error":{"message":"quota exhausted"}}`)
		}))
	}
	var callsA, callsB, callsCC atomic.Int32
	a := limited(&callsA)
	defer a.Close()
	b := limited(&callsB)
	defer b.Close()
	ccModel := make(chan string, 1)
	cc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callsCC.Add(1)
		var req struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		ccModel <- req.Model
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-cc","model":"deepseek/deepseek-v4.1-flash","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer cc.Close()

	s := NewServer([]config.Provider{
		{Name: "a", Type: "openai", BaseURL: a.URL, APIKey: "ka", Models: []string{"a-*"}, DefaultModel: "a-1"},
		{Name: "b", Type: "openai", BaseURL: b.URL, APIKey: "kb", Models: []string{"b-*"}, DefaultModel: "b-1"},
		{Name: "commandcode", Type: "openai", BaseURL: cc.URL, APIKey: "kcc", Models: []string{"deepseek/deepseek-v4.1-flash"}, DefaultModel: "deepseek/deepseek-v4.1-flash"},
	}, nil)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, body := post(t, ts.URL+"/v1/chat/completions",
		`{"model":"round-robin","messages":[{"role":"user","content":"x"}]}`, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"content":"ok"`) {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if got := <-ccModel; got != "deepseek/deepseek-v4.1-flash" {
		t.Fatalf("commandcode received model %q", got)
	}
	if callsA.Load() != 1 || callsB.Load() != 1 || callsCC.Load() != 1 {
		t.Fatalf("calls = %d/%d/%d, want 1/1/1", callsA.Load(), callsB.Load(), callsCC.Load())
	}
}
