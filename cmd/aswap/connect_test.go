package main

import (
	"bufio"
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/jauharibill/aswap/internal/catalog"
	"github.com/jauharibill/aswap/internal/config"
)

func fakeCatalog(t *testing.T, live []string, liveErr error) *[]config.Provider {
	t.Helper()
	ps := []catalog.Provider{
		{ID: "zai", Name: "Z.AI", Type: config.APIOpenAI, BaseURL: "https://api.z.ai/api/paas/v4", KeyEnv: "ZHIPU_API_KEY",
			Models: []catalog.Model{{ID: "glm-5", ToolCall: true}, {ID: "glm-5-flash", ToolCall: true}}},
		{ID: "zai-coding", Name: "Z.AI Coding", Type: config.APIOpenAI, BaseURL: "https://api.z.ai/api/coding/paas/v4"},
		{ID: "openai", Name: "OpenAI", Type: config.APIOpenAI, BaseURL: "https://api.openai.com/v1",
			Models: []catalog.Model{{ID: "gpt-5"}}},
	}
	var called []config.Provider
	oldLoad, oldLive, oldSecret := loadCatalog, liveModels, readSecretFn
	loadCatalog = func(bool) ([]catalog.Provider, error) { return ps, nil }
	liveModels = func(p config.Provider) ([]string, error) {
		called = append(called, p)
		return live, liveErr
	}
	readSecretFn = readAnswer
	t.Cleanup(func() { loadCatalog, liveModels, readSecretFn = oldLoad, oldLive, oldSecret })
	return &called
}

func runConnect(t *testing.T, o connectOpts, input string) (*config.Config, string, error) {
	t.Helper()
	providerTestHome(t)
	cfg := &config.Config{}
	if o.vars == nil {
		o.vars = map[string]string{}
	}
	var out bytes.Buffer
	_, err := connect(cfg, o, bufio.NewReader(strings.NewReader(input)), &out)
	return cfg, out.String(), err
}

func TestConnectSearchKeyAndModel(t *testing.T) {
	called := fakeCatalog(t, []string{"glm-5", "glm-5-flash", "glm-6"}, nil)
	// search "z.ai" → two hits, pick 1; key; model 3.
	_, out, err := runConnect(t, connectOpts{}, "z.ai\n1\nsk-zai-secret-1234\n3\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := reloadConfig(t)
	if len(got.Providers) != 1 {
		t.Fatalf("providers = %+v", got.Providers)
	}
	p := got.Providers[0]
	if p.Name != "zai" || p.BaseURL != "https://api.z.ai/api/paas/v4" || !p.ExactURL || p.APIKey != "sk-zai-secret-1234" {
		t.Fatalf("provider = %+v", p)
	}
	if p.DefaultModel != "glm-6" || len(p.Models) != 3 {
		t.Fatalf("models = %v default %q", p.Models, p.DefaultModel)
	}
	if len(*called) != 1 || (*called)[0].Endpoint("/v1/models") != "https://api.z.ai/api/paas/v4/models" {
		t.Fatalf("verify call = %+v", *called)
	}
	if strings.Contains(out, "sk-zai-secret-1234") {
		t.Fatal("the key was printed")
	}
}

func TestConnectFlagsSkipPrompts(t *testing.T) {
	fakeCatalog(t, nil, errors.New("zai /v1/models: 404 Not Found"))
	_, out, err := runConnect(t, connectOpts{query: "zai", key: "sk-k", model: "glm-5-flash", name: "zai2"}, "")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	p := reloadConfig(t).Providers[0]
	if p.Name != "zai2" || p.DefaultModel != "glm-5-flash" || strings.Join(p.Models, ",") != "glm-5,glm-5-flash" {
		t.Fatalf("provider = %+v (catalog models expected when the list call fails)", p)
	}
}

func TestConnectRejectedKeyAsksAgain(t *testing.T) {
	calls := 0
	fakeCatalog(t, nil, nil)
	liveModels = func(p config.Provider) ([]string, error) {
		calls++
		if p.APIKey == "bad" {
			return nil, errors.New("zai /v1/models: 401 Unauthorized: invalid key")
		}
		return []string{"glm-5"}, nil
	}
	_, out, err := runConnect(t, connectOpts{query: "zai"}, "bad\ngood\n1\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if calls != 2 || reloadConfig(t).Providers[0].APIKey != "good" {
		t.Fatalf("calls=%d providers=%+v", calls, reloadConfig(t).Providers)
	}
}

func TestConnectRejectedFlagKeySavesNothing(t *testing.T) {
	fakeCatalog(t, nil, errors.New("401 Unauthorized"))
	cfg, _, err := runConnect(t, connectOpts{query: "zai", key: "bad"}, "")
	if err == nil || len(cfg.Providers) != 0 {
		t.Fatalf("err=%v providers=%+v", err, cfg.Providers)
	}
}

func TestConnectStopsWhenInputEnds(t *testing.T) {
	fakeCatalog(t, nil, errors.New("401 Unauthorized"))
	cfg, _, err := runConnect(t, connectOpts{query: "zai"}, "bad\n")
	if err == nil || len(cfg.Providers) != 0 {
		t.Fatalf("err=%v providers=%+v", err, cfg.Providers)
	}
}

func TestConnectEnvKeyAndFilter(t *testing.T) {
	fakeCatalog(t, []string{"glm-5", "glm-5-flash", "glm-6"}, nil)
	t.Setenv("ZHIPU_API_KEY", "sk-env")
	// Enter = env key; "flash" narrows to one model.
	_, out, err := runConnect(t, connectOpts{query: "zai"}, "\nflash\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	p := reloadConfig(t).Providers[0]
	if p.APIKey != "" || len(p.APIKeyEnvs) != 1 || p.APIKeyEnvs[0] != "ZHIPU_API_KEY" || p.DefaultModel != "glm-5-flash" {
		t.Fatalf("provider = %+v", p)
	}
}

func TestConnectUpdateKeepsPriority(t *testing.T) {
	fakeCatalog(t, []string{"glm-5"}, nil)
	providerTestHome(t)
	cfg := &config.Config{Providers: []config.Provider{{Name: "zai", BaseURL: "x", Priority: 1, DefaultModel: "glm-5"}}}
	var out bytes.Buffer
	// Enter at the model prompt keeps the current default.
	if _, err := connect(cfg, connectOpts{query: "zai", key: "k", vars: map[string]string{}},
		bufio.NewReader(strings.NewReader("\n")), &out); err != nil {
		t.Fatal(err)
	}
	p := reloadConfig(t).Providers[0]
	if len(reloadConfig(t).Providers) != 1 || p.Priority != 1 || p.DefaultModel != "glm-5" || p.BaseURL != "https://api.z.ai/api/paas/v4" {
		t.Fatalf("provider = %+v", p)
	}
}

func TestEndpointExactURL(t *testing.T) {
	p := config.Provider{BaseURL: "https://api.z.ai/api/paas/v4", ExactURL: true}
	if got := p.Endpoint("/v1/chat/completions"); got != "https://api.z.ai/api/paas/v4/chat/completions" {
		t.Fatalf("endpoint = %q", got)
	}
}
