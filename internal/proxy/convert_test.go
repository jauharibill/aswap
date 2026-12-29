package proxy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jauharibill/aswap/internal/config"
)

func TestResolveNamedPrefixBeatsGlobs(t *testing.T) {
	r := NewResolver([]config.Provider{
		{Name: "deepseek", Type: "openai", BaseURL: "https://api.deepseek.com/v1", Models: []string{"deepseek-*"}},
		{Name: "ds-reasoner", Type: "openai", BaseURL: "https://example.test/v1", Models: []string{"deepseek-reasoner"}},
	})
	p, model, err := r.Resolve("deepseek-reasoner")
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "deepseek" {
		t.Fatalf("bare model resolved to %q, want the first glob match", p.Name)
	}
	p, model, err = r.Resolve("ds-reasoner/deepseek-reasoner")
	if err != nil || p.Name != "ds-reasoner" || model != "deepseek-reasoner" {
		t.Fatalf("provider prefix: %q %q %v", p.Name, model, err)
	}
}

func TestResolveOneProviderWithKeyTakesAnyModel(t *testing.T) {
	t.Setenv("ONLY_KEY", "k")
	r := NewResolver([]config.Provider{
		{Name: "custom", Type: "openai", BaseURL: "https://example.test/v1", APIKeyEnv: "ONLY_KEY", Models: []string{"special-*"}},
	})
	p, model, err := r.Resolve("whatever-model")
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "custom" || model != "whatever-model" {
		t.Fatalf("got %q %q", p.Name, model)
	}
}

func TestUnknownModelWhenSeveralProviders(t *testing.T) {
	t.Setenv("K1", "a")
	t.Setenv("K2", "b")
	r := NewResolver([]config.Provider{
		{Name: "one", Type: "openai", APIKeyEnv: "K1", Models: []string{"one-*"}},
		{Name: "two", Type: "openai", APIKeyEnv: "K2", Models: []string{"two-*"}},
	})
	if _, _, err := r.Resolve("mystery"); err == nil {
		t.Fatal("expected an unknown-model error")
	}
	if _, _, err := r.Resolve(""); err == nil {
		t.Fatal("empty model should be rejected")
	}
}

func TestMergeKeepsBuiltinAnthropicDialect(t *testing.T) {
	merged := MergeProviders([]config.Provider{{Name: "anthropic", BaseURL: "https://proxy.example"}})
	for _, p := range merged {
		if p.Name == "anthropic" {
			if p.Dialect() != config.APIAnthropic {
				t.Fatalf("anthropic became %q", p.Dialect())
			}
			if p.APIKeyEnv != "ANTHROPIC_API_KEY" {
				t.Fatalf("key env lost: %q", p.APIKeyEnv)
			}
			if p.BaseURL != "https://proxy.example" {
				t.Fatalf("base URL override lost: %q", p.BaseURL)
			}
		}
	}
}

func TestEndpointDoesNotDoubleV1(t *testing.T) {
	p := config.Provider{BaseURL: "https://api.deepseek.com/v1"}
	if got := p.Endpoint("/v1/chat/completions"); got != "https://api.deepseek.com/v1/chat/completions" {
		t.Fatalf("got %q", got)
	}
	p = config.Provider{BaseURL: "https://api.anthropic.com"}
	if got := p.Endpoint("/v1/messages"); got != "https://api.anthropic.com/v1/messages" {
		t.Fatalf("got %q", got)
	}
}

func TestKeysRotateInConfigOrder(t *testing.T) {
	t.Setenv("A", "key-a")
	t.Setenv("B", "key-b")
	p := config.Provider{APIKeyEnvs: []string{"A", "B", "MISSING"}, APIKey: "literal"}
	got := p.Keys()
	want := []string{"key-a", "key-b", "literal"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("keys = %v, want %v", got, want)
	}
}

// The next translation assertions are broad on purpose: they catch the
// shapes Claude Code and OpenAI SDKs depend on (tool calls, tool results,
// system prompts, images), not every byte of the payload.
func TestAnthropicRequestToOpenAI(t *testing.T) {
	body := []byte(`{
	  "model":"claude-x","max_tokens":1024,"system":"be nice","temperature":0.3,
	  "messages":[
	    {"role":"user","content":[{"type":"text","text":"hi"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]},
	    {"role":"assistant","content":[{"type":"text","text":"ok"},{"type":"tool_use","id":"tu1","name":"get","input":{"a":1}}]},
	    {"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"42"},{"type":"text","text":"next"}]}
	  ],
	  "tools":[{"name":"get","description":"d","input_schema":{"type":"object","properties":{"a":{"type":"number"}}}}],
	  "tool_choice":{"type":"any"}
	}`)
	req, err := ParseAnthropicRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	out, err := AnthropicToOpenAI(req, "claude-x")
	if err != nil {
		t.Fatal(err)
	}
	if out.Model != "claude-x" || *out.MaxTokens != 1024 {
		t.Fatalf("model/max_tokens: %+v", out)
	}
	if out.Messages[0].Role != "system" || string(out.Messages[0].Content) != `"be nice"` {
		t.Fatalf("system message: %s", out.Messages[0].Content)
	}
	var parts []map[string]any
	if err := json.Unmarshal(out.Messages[1].Content, &parts); err != nil {
		t.Fatalf("user content is not parts: %s", out.Messages[1].Content)
	}
	if parts[1]["type"] != "image_url" {
		t.Fatalf("image part: %v", parts[1])
	}
	asst := out.Messages[2]
	if len(asst.ToolCalls) != 1 || asst.ToolCalls[0].Function.Name != "get" || asst.ToolCalls[0].Function.Arguments != `{"a":1}` {
		t.Fatalf("assistant tool calls: %+v", asst.ToolCalls)
	}
	if out.Messages[3].Role != "tool" || out.Messages[3].ToolCallID != "tu1" || string(out.Messages[3].Content) != `"42"` {
		t.Fatalf("tool message: %+v", out.Messages[3])
	}
	if out.Messages[4].Role != "user" || string(out.Messages[4].Content) != `"next"` {
		t.Fatalf("trailing user message: %+v", out.Messages[4])
	}
	if string(out.ToolChoice) != `"required"` {
		t.Fatalf("tool_choice = %s", out.ToolChoice)
	}
}

func TestOpenAIRequestToAnthropic(t *testing.T) {
	body := []byte(`{
	  "model":"claude-x",
	  "max_tokens":800,
	  "messages":[
	    {"role":"system","content":"be brief"},
	    {"role":"user","content":[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"data:image/jpeg;base64,QUJD"}}]},
	    {"role":"assistant","content":"calling","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get","arguments":"{\"a\":2}"}}]},
	    {"role":"tool","tool_call_id":"call_1","content":"done"},
	    {"role":"user","content":"thanks"}
	  ],
	  "tools":[{"type":"function","function":{"name":"get","parameters":{"type":"object"}}}],
	  "tool_choice":"required",
	  "stop":"END"
	}`)
	req, err := ParseOpenAIRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	out, err := OpenAIToAnthropic(req, "claude-x")
	if err != nil {
		t.Fatal(err)
	}
	if sys, _ := decodeAnthropicSystem(out.System); out.MaxTokens != 800 || sys != "be brief" {
		t.Fatalf("max/system: %+v", out)
	}
	if len(out.StopSequences) != 1 || out.StopSequences[0] != "END" {
		t.Fatalf("stop: %v", out.StopSequences)
	}
	first, _ := decodeAnthropicContent(out.Messages[0].Content)
	if len(first) != 2 || first[1].Source == nil || first[1].Source.MediaType != "image/jpeg" {
		t.Fatalf("user blocks: %+v", first)
	}
	asst, _ := decodeAnthropicContent(out.Messages[1].Content)
	if len(asst) != 2 || asst[1].Type != "tool_use" || string(asst[1].Input) != `{"a":2}` {
		t.Fatalf("assistant blocks: %+v", asst)
	}
	// tool result and the following user text share one user turn
	last, _ := decodeAnthropicContent(out.Messages[2].Content)
	if len(last) != 2 || last[0].Type != "tool_result" || last[1].Text != "thanks" {
		t.Fatalf("tool_result turn: %+v", last)
	}
	var tc struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(out.ToolChoice, &tc) != nil || tc.Type != "any" {
		t.Fatalf("tool_choice: %s", out.ToolChoice)
	}
}

func TestResponseTranslations(t *testing.T) {
	openaiBody := []byte(`{"id":"chatcmpl-abc","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi","tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":4}}`)
	var oa OpenAIResponse
	if err := json.Unmarshal(openaiBody, &oa); err != nil {
		t.Fatal(err)
	}
	anth := OpenAIToAnthropicResponse(&oa)
	if anth.ID != "msg_abc" || *anth.StopReason != "tool_use" {
		t.Fatalf("id/stop: %+v", anth)
	}
	if len(anth.Content) != 2 || anth.Content[1].Type != "tool_use" || string(anth.Content[1].Input) != `{"x":1}` {
		t.Fatalf("content: %+v", anth.Content)
	}
	if anth.Usage.InputTokens != 10 || anth.Usage.OutputTokens != 4 {
		t.Fatalf("usage: %+v", anth.Usage)
	}

	back := AnthropicToOpenAIResponse(anth)
	if *back.Choices[0].FinishReason != "tool_calls" || back.Choices[0].Message.ToolCalls[0].Function.Arguments != `{"x":1}` {
		t.Fatalf("round trip: %+v", back.Choices[0])
	}
	if back.Usage.TotalTokens != 14 {
		t.Fatalf("usage: %+v", back.Usage)
	}
}

func TestEstimateAnthropicTokens(t *testing.T) {
	req, err := ParseAnthropicRequest([]byte(`{"model":"x","max_tokens":10,"system":"12345678","messages":[{"role":"user","content":"abcdefgh"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := EstimateAnthropicTokens(req); got != 4 {
		t.Fatalf("estimate = %d, want 4", got)
	}
}

func TestResolveAliasSkipsUnusableTargets(t *testing.T) {
	t.Setenv("ALIAS_KEY", "k")
	r := NewResolver([]config.Provider{
		{Name: "a", Type: "openai", BaseURL: "https://a.test/v1", APIKeyEnv: "ALIAS_KEY", Models: []string{"a-*"}},
		{Name: "b", Type: "openai", BaseURL: "https://b.test/v1", APIKeyEnv: "ALIAS_KEY", Models: []string{"b-*"}},
	})
	r.SetAliases(map[string][]string{
		"round-robin": {"a/a-1", "missing/x", "b/b-1"},
	})
	targets, err := r.ResolveAlias("round-robin")
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 2 || targets[0].Provider.Name != "a" || targets[1].Provider.Name != "b" {
		t.Fatalf("targets = %+v", targets)
	}
	if targets[0].Model != "a-1" || targets[1].Model != "b-1" {
		t.Fatalf("models = %q %q", targets[0].Model, targets[1].Model)
	}
	if _, err := r.ResolveAlias("nope"); err == nil {
		t.Fatal("unknown alias should error")
	}
}

func TestAliasCannotPointAtAlias(t *testing.T) {
	r := NewResolver(nil)
	r.SetAliases(map[string][]string{
		"a": {"b"},
		"b": {"deepseek-chat"},
	})
	// Resolving "b" directly is fine; nesting is refused only when the
	// alias itself is the target of another alias.
	if _, err := r.ResolveAlias("a"); err == nil {
		t.Fatal("alias-to-alias should be rejected")
	}
}

func TestModelsListsAliases(t *testing.T) {
	r := NewResolver(nil)
	r.SetAliases(map[string][]string{"round-robin": {"deepseek-chat"}})
	found := false
	for _, id := range r.Models() {
		if id == "round-robin" {
			found = true
		}
	}
	if !found {
		t.Fatalf("models = %v", r.Models())
	}
}

func TestImplicitRoundRobinUsesProvidersWithKeys(t *testing.T) {
	t.Setenv("RR_A", "ka")
	t.Setenv("RR_B", "")
	r := NewResolver([]config.Provider{
		{Name: "a", Type: "openai", BaseURL: "https://a.test/v1", APIKeyEnv: "RR_A", Models: []string{"a-*"}, DefaultModel: "a-fast"},
		{Name: "b", Type: "openai", BaseURL: "https://b.test/v1", APIKeyEnv: "RR_B", Models: []string{"b-*"}, DefaultModel: "b-fast"},
	})
	targets, err := r.ResolveAlias(DefaultAlias)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].Provider.Name != "a" || targets[0].Model != "a-fast" {
		t.Fatalf("targets = %+v", targets)
	}
	for _, name := range []string{"auto", "default"} {
		if _, err := r.ResolveAlias(name); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestImplicitRoundRobinQualifiesVendorPrefixedModels(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "")
	t.Setenv("RR_CC", "kc")
	r := NewResolver([]config.Provider{
		{
			Name: "commandcode", Type: "openai", BaseURL: "https://cc.test/v1", APIKeyEnv: "RR_CC",
			Models: []string{"deepseek/deepseek-v4.1-flash", "Qwen/Qwen3.8-Flash"}, DefaultModel: "deepseek/deepseek-v4.1-flash",
		},
	})
	targets, err := r.ResolveAlias(DefaultAlias)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 {
		t.Fatalf("targets = %+v", targets)
	}
	if got := targets[0]; got.Provider.Name != "commandcode" || got.Model != "deepseek/deepseek-v4.1-flash" ||
		got.Target != "commandcode/deepseek/deepseek-v4.1-flash" {
		t.Fatalf("target = %+v, want commandcode's literal slash model", got)
	}
}

func TestResolveSlashModelUsesUsableLiteralProvider(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "")
	t.Setenv("CC_KEY", "kc")
	r := NewResolver([]config.Provider{
		{
			Name: "commandcode", Type: "openai", BaseURL: "https://cc.test/v1", APIKeyEnv: "CC_KEY",
			Models: []string{"deepseek/deepseek-v4.1-flash", "Qwen/Qwen3.8-Flash"},
		},
	})
	p, model, err := r.Resolve("deepseek/deepseek-v4.1-flash")
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "commandcode" || model != "deepseek/deepseek-v4.1-flash" {
		t.Fatalf("resolved to %s %q, want commandcode's literal slash model", p.Name, model)
	}

	// With no literal match elsewhere, a known prefix still names its
	// provider so the error explains which credential is missing.
	p, model, err = r.Resolve("deepseek/deepseek-chat")
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "deepseek" || model != "deepseek-chat" {
		t.Fatalf("resolved to %s %q, want the explicit deepseek prefix", p.Name, model)
	}
}

func TestExplicitAliasBeatsImplicitRoundRobin(t *testing.T) {
	t.Setenv("RR_A", "ka")
	r := NewResolver([]config.Provider{
		{Name: "a", Type: "openai", BaseURL: "https://a.test/v1", APIKeyEnv: "RR_A", Models: []string{"a-*"}, DefaultModel: "a-fast"},
	})
	r.SetAliases(map[string][]string{DefaultAlias: {"a/a-slow"}})
	targets, err := r.ResolveAlias(DefaultAlias)
	if err != nil {
		t.Fatal(err)
	}
	if targets[0].Model != "a-slow" {
		t.Fatalf("model = %q, want a-slow", targets[0].Model)
	}
}

func TestEmptyModelRotatesRoundRobin(t *testing.T) {
	t.Setenv("RR_A", "ka")
	s := NewServer([]config.Provider{
		{Name: "a", Type: "openai", BaseURL: "https://a.test/v1", APIKeyEnv: "RR_A", Models: []string{"a-*"}, DefaultModel: "a-fast"},
	}, nil)
	targets, alias, err := s.plan("")
	if err != nil {
		t.Fatal(err)
	}
	if alias != DefaultAlias || len(targets) != 1 || targets[0].Model != "a-fast" {
		t.Fatalf("alias=%q targets=%+v", alias, targets)
	}
}

func TestDefaultModelFallsBackToFirstLiteralPattern(t *testing.T) {
	t.Setenv("RR_A", "ka")
	r := NewResolver([]config.Provider{
		{Name: "a", Type: "openai", BaseURL: "https://a.test/v1", APIKeyEnv: "RR_A", Models: []string{"a-*", "a-literal"}},
	})
	targets, err := r.ResolveAlias(DefaultAlias)
	if err != nil {
		t.Fatal(err)
	}
	if targets[0].Model != "a-literal" {
		t.Fatalf("model = %q", targets[0].Model)
	}
}

func TestNoKeyMessageNamesEnvironmentVariables(t *testing.T) {
	r := NewResolver(nil)
	msg := r.NoKeyMessage()
	for _, want := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "DASHSCOPE_API_KEY", "DEEPSEEK_API_KEY", "Claude Code", "restart aswap serve"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message %q missing %q", msg, want)
		}
	}
}

type stubLogins bool

func (s stubLogins) Available() bool { return bool(s) }

// A Claude Code login is a credential: a resolver that knows about one
// must not claim round-robin is empty.
func TestNoKeyMessageQuietsDownForAClaudeLogin(t *testing.T) {
	r := NewResolver(nil)
	r.TrackClaudeLogins(stubLogins(true))
	if msg := r.NoKeyMessage(); msg != "" {
		t.Fatalf("message = %q, want none", msg)
	}
	hasDefault := false
	for _, name := range r.Aliases() {
		if name == DefaultAlias {
			hasDefault = true
		}
	}
	if !hasDefault {
		t.Fatalf("aliases = %v, want round-robin", r.Aliases())
	}
	p, model, err := r.Resolve("claude-opus-5-5")
	if err != nil || p.Auth != config.AuthClaudeOAuth || model != "claude-opus-5-5" {
		t.Fatalf("resolve = %v %q %v", p.Name, model, err)
	}

	r.TrackClaudeLogins(stubLogins(false))
	if msg := r.NoKeyMessage(); msg == "" {
		t.Fatal("a signed-out resolver must still warn")
	}
}

func TestRoundRobinWithoutKeysSaysSo(t *testing.T) {
	t.Setenv("EMPTY_KEY", "")
	s := NewServer([]config.Provider{
		{Name: "a", Type: "openai", BaseURL: "https://a.test/v1", APIKeyEnv: "EMPTY_KEY", DefaultModel: "a-1"},
	}, nil)
	_, _, err := s.plan(DefaultAlias)
	if err == nil || !strings.Contains(err.Error(), "nothing to call") {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := s.plan(""); err == nil || !strings.Contains(err.Error(), "nothing to call") {
		t.Fatalf("empty model err = %v", err)
	}
	if _, _, err := s.plan("typo-model"); err == nil || !strings.Contains(err.Error(), "no provider is configured") {
		t.Fatalf("unknown model err = %v", err)
	}
}

// A provider with a key but only model patterns gives round-robin no
// target; the message must say why instead of being empty.
func TestNoKeyMessageNamesProvidersWithoutADefaultModel(t *testing.T) {
	t.Setenv("PATTERN_KEY", "sk-test")
	r := NewResolver([]config.Provider{
		{Name: "pat", Type: "openai", BaseURL: "https://pat.test/v1", APIKeyEnv: "PATTERN_KEY", Models: []string{"gpt-*"}},
	})
	r.TrackClaudeLogins(stubLogins(false))
	if len(r.Aliases()) != 0 {
		t.Skipf("round-robin has targets here: %v", r.Aliases())
	}
	msg := r.NoKeyMessage()
	if msg == "" || !strings.Contains(msg, "pat") || !strings.Contains(msg, "default_model") {
		t.Fatalf("message = %q, want it to name pat and default_model", msg)
	}
}

func TestOpenAIRequestToAnthropicMarksCacheBreakpoints(t *testing.T) {
	body := []byte(`{
	  "model":"claude-x",
	  "messages":[
	    {"role":"system","content":"sys"},
	    {"role":"user","content":"one"},
	    {"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"get","arguments":"{}"}}]},
	    {"role":"tool","tool_call_id":"c1","content":"res"},
	    {"role":"assistant","content":"two"}
	  ],
	  "tools":[{"type":"function","function":{"name":"a"}},{"type":"function","function":{"name":"b"}}]
	}`)
	req, err := ParseOpenAIRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	out, err := OpenAIToAnthropic(req, "claude-x")
	if err != nil {
		t.Fatal(err)
	}
	enc, _ := json.Marshal(out)
	if n := strings.Count(string(enc), `"cache_control"`); n != 4 {
		t.Fatalf("want 4 breakpoints (API max), got %d: %s", n, enc)
	}
	if out.Tools[0].CacheControl != nil || out.Tools[1].CacheControl == nil {
		t.Fatalf("only the last tool is marked: %+v", out.Tools)
	}
	var sys []AnthropicBlock
	if json.Unmarshal(out.System, &sys) != nil || len(sys) != 1 || sys[0].CacheControl == nil {
		t.Fatalf("system: %s", out.System)
	}
	last, _ := decodeAnthropicContent(out.Messages[len(out.Messages)-1].Content)
	if last[len(last)-1].CacheControl == nil {
		t.Fatalf("last message unmarked: %+v", last)
	}
	// the user turn before it (tool_result) carries the second marker,
	// the assistant tool_use turn between them does not
	prev, _ := decodeAnthropicContent(out.Messages[2].Content)
	mid, _ := decodeAnthropicContent(out.Messages[1].Content)
	if prev[0].CacheControl == nil || mid[0].CacheControl != nil {
		t.Fatalf("user marker: prev=%+v mid=%+v", prev, mid)
	}
	// billing header still goes first and keeps the system marker
	inj := string(injectBillingHeader(enc))
	if !strings.Contains(inj, `x-anthropic-billing-header`) || strings.Count(inj, `"cache_control"`) != 4 {
		t.Fatalf("billing injection: %s", inj)
	}
}

func TestCacheUsageTranslations(t *testing.T) {
	anth := &AnthropicResponse{ID: "msg_1", Usage: AnthropicUsage{InputTokens: 10, OutputTokens: 5, CacheReadInputTokens: 900, CacheCreationInputTokens: 90}}
	oa := AnthropicToOpenAIResponse(anth)
	if oa.Usage.PromptTokens != 1000 || oa.Usage.TotalTokens != 1005 || oa.Usage.PromptTokensDetails == nil || oa.Usage.PromptTokensDetails.CachedTokens != 900 {
		t.Fatalf("anthropic->openai usage: %+v", oa.Usage)
	}
	back := OpenAIToAnthropicResponse(oa)
	if back.Usage.InputTokens != 100 || back.Usage.CacheReadInputTokens != 900 {
		t.Fatalf("openai->anthropic usage: %+v", back.Usage)
	}
}
