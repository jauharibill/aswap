package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jauharibill/aswap/internal/config"
)

func providerTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("ASWAP_HOME", home)
	return home
}

func reloadConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestProviderAddStoresKeyAndModels(t *testing.T) {
	home := providerTestHome(t)
	cfg := &config.Config{}
	if rc, err := cmdProvider(cfg, []string{"add", "aihubmix",
		"--url", "https://aihubmix.com/v1",
		"--key", "sk-secret-value-1234",
		"--models", "gemini-*, claude-*",
		"--default-model", "gemini-3-pro",
		"--header", "X-Org: team",
	}); err != nil || rc != 0 {
		t.Fatalf("rc=%d err=%v", rc, err)
	}

	got := reloadConfig(t)
	if len(got.Providers) != 1 {
		t.Fatalf("providers = %+v", got.Providers)
	}
	p := got.Providers[0]
	if p.Name != "aihubmix" || p.BaseURL != "https://aihubmix.com/v1" || p.APIKey != "sk-secret-value-1234" {
		t.Fatalf("provider = %+v", p)
	}
	if strings.Join(p.Models, ",") != "gemini-*,claude-*" || p.DefaultModel != "gemini-3-pro" {
		t.Fatalf("models = %v, default = %q", p.Models, p.DefaultModel)
	}
	if p.Headers["X-Org"] != "team" {
		t.Fatalf("headers = %v", p.Headers)
	}
	if p.Type != "" {
		t.Fatalf("type = %q, want the default left to the resolver", p.Type)
	}
	info, err := os.Stat(filepath.Join(home, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("config.json mode = %v, want 0600 so the key is not world readable", perm)
	}
}

func TestProviderAddUpdatesABuiltinKeyOnly(t *testing.T) {
	providerTestHome(t)
	cfg := &config.Config{}
	if _, err := cmdProvider(cfg, []string{"add", "openai", "--key", "sk-openai-key-9999"}); err != nil {
		t.Fatal(err)
	}
	got := reloadConfig(t)
	if len(got.Providers) != 1 {
		t.Fatalf("providers = %+v", got.Providers)
	}
	p := got.Providers[0]
	if p.Name != "openai" || p.APIKey != "sk-openai-key-9999" {
		t.Fatalf("provider = %+v", p)
	}
	if p.BaseURL != "" || len(p.Models) != 0 {
		t.Fatalf("only the key should be stored, got %+v", p)
	}
}

func TestProviderAddKeepsFieldsItWasNotGiven(t *testing.T) {
	providerTestHome(t)
	cfg := &config.Config{Providers: []config.Provider{{
		Name:         "aihubmix",
		Type:         config.APIOpenAI,
		BaseURL:      "https://aihubmix.com/v1",
		APIKey:       "sk-old",
		Models:       []string{"gemini-*"},
		DefaultModel: "gemini-3-pro",
	}}}
	if _, err := cmdProvider(cfg, []string{"add", "aihubmix", "--key", "sk-new"}); err != nil {
		t.Fatal(err)
	}
	p := reloadConfig(t).Providers[0]
	if p.APIKey != "sk-new" || p.BaseURL != "https://aihubmix.com/v1" || p.DefaultModel != "gemini-3-pro" {
		t.Fatalf("unrelated fields changed: %+v", p)
	}
}

func TestProviderAddRejectsIncompleteEntries(t *testing.T) {
	providerTestHome(t)
	cases := map[string][]string{
		"no url":     {"add", "new", "--key", "k"},
		"no key":     {"add", "new", "--url", "https://x.test/v1"},
		"bad type":   {"add", "new", "--url", "https://x.test", "--key", "k", "--type", "grpc"},
		"bad url":    {"add", "new", "--url", "x.test", "--key", "k"},
		"bad header": {"add", "new", "--url", "https://x.test", "--key", "k", "--header", "nope"},
		"no name":    {"add", "--url", "https://x.test", "--key", "k"},
		"two names":  {"add", "a", "b"},
	}
	for name, args := range cases {
		cfg := &config.Config{}
		if rc, err := cmdProvider(cfg, args); err == nil || rc == 0 {
			t.Errorf("%s: rc=%d err=%v, want a refusal", name, rc, err)
		}
	}
}

func TestProviderRemoveDropsOnlyItsEntry(t *testing.T) {
	providerTestHome(t)
	cfg := &config.Config{Providers: []config.Provider{
		{Name: "one", BaseURL: "https://one.test", APIKey: "k1"},
		{Name: "two", BaseURL: "https://two.test", APIKey: "k2"},
	}}
	if _, err := cmdProvider(cfg, []string{"remove", "one"}); err != nil {
		t.Fatal(err)
	}
	got := reloadConfig(t)
	if len(got.Providers) != 1 || got.Providers[0].Name != "two" {
		t.Fatalf("providers = %+v", got.Providers)
	}
	if _, err := cmdProvider(got, []string{"remove", "missing"}); err == nil {
		t.Fatal("removing an unknown provider should fail")
	}
}

func TestProviderRemoveOfABuiltinIsHarmless(t *testing.T) {
	providerTestHome(t)
	cfg := &config.Config{}
	if rc, err := cmdProvider(cfg, []string{"remove", "openai"}); err != nil || rc != 0 {
		t.Fatalf("rc=%d err=%v", rc, err)
	}
}

func TestKeyStateMasksStoredKeys(t *testing.T) {
	t.Setenv("ASWAP_SECRET_ENV", "")
	const key = "sk-very-secret-value-1234"
	state := keyState(config.Provider{APIKey: key, APIKeyEnv: "ASWAP_SECRET_ENV"})
	if strings.Contains(state, key) {
		t.Fatalf("key printed in full: %q", state)
	}
	if !strings.Contains(state, "stored") || !strings.Contains(state, "(unset)") {
		t.Fatalf("state = %q", state)
	}
	if got := keyState(config.Provider{Auth: config.AuthClaudeOAuth}); got != "Claude Code login" {
		t.Fatalf("state = %q", got)
	}
	if got := keyState(config.Provider{}); got != "none" {
		t.Fatalf("state = %q", got)
	}
}

func TestProviderListMentionsConfiguredAndBuiltins(t *testing.T) {
	providerTestHome(t)
	t.Setenv("ASWAP_SECRET_ENV", "")
	cfg := &config.Config{Providers: []config.Provider{
		{Name: "mine", BaseURL: "https://mine.test/v1", APIKey: "sk-mine-1234", Models: []string{"mine-*"}},
	}}
	out := captureStdout(t, func() { providerList(cfg) })
	for _, want := range []string{"mine", "config", "openai", "built-in", "aswap provider add"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "sk-mine-1234") {
		t.Fatalf("stored key printed in full:\n%s", out)
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string, 1)
	go func() {
		var b strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		done <- b.String()
	}()
	fn()
	w.Close()
	os.Stdout = old
	return <-done
}
