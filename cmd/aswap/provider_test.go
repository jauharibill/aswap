package main

import (
	"net/http"
	"net/http/httptest"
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

func TestParsePicks(t *testing.T) {
	cases := []struct {
		in   string
		want []int
	}{
		{"3", []int{3}},
		{"3, 1", []int{3, 1}},
		{"3,3", []int{3}},
		{"2-4", []int{2, 3, 4}},
		{"1,3-4,2", []int{1, 3, 4, 2}},
		{"", nil},
		{"*", []int{1, 2, 3, 4}},
	}
	for _, c := range cases {
		got, err := parsePicks(c.in, 4)
		if err != nil {
			t.Fatalf("%q: %v", c.in, err)
		}
		if len(got) != len(c.want) {
			t.Fatalf("%q = %v, want %v", c.in, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("%q = %v, want %v", c.in, got, c.want)
			}
		}
	}
	for _, bad := range []string{"0", "5", "4-2", "x", "1-", "1,,x"} {
		if _, err := parsePicks(bad, 4); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}

func TestPickModelsFillsDefaultAndModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"alpha-1"},{"id":"beta-2"},{"id":"gamma-3"}]}`))
	}))
	defer srv.Close()

	p := config.Provider{Name: "mine", BaseURL: srv.URL, APIKey: "sk"}
	var out strings.Builder
	if err := pickModels(&p, strings.NewReader("2\n1,3\n"), &out); err != nil {
		t.Fatal(err)
	}
	if p.DefaultModel != "beta-2" {
		t.Fatalf("default = %q", p.DefaultModel)
	}
	if strings.Join(p.Models, ",") != "alpha-1,gamma-3" {
		t.Fatalf("models = %v", p.Models)
	}
	if !strings.Contains(out.String(), "3 model(s)") {
		t.Fatalf("output:\n%s", out.String())
	}

	// An empty answer to the second question keeps only the default.
	p = config.Provider{Name: "mine", BaseURL: srv.URL, APIKey: "sk"}
	if err := pickModels(&p, strings.NewReader("1\n"), &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(p.Models, ",") != "alpha-1" {
		t.Fatalf("models = %v", p.Models)
	}
}

func TestPickModelsRefusesWhatItCannotUse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"a"},{"id":"b"}]}`))
	}))
	defer srv.Close()

	p := config.Provider{Name: "mine", BaseURL: srv.URL, APIKey: "sk"}
	if err := pickModels(&p, strings.NewReader("9\n"), &strings.Builder{}); err == nil {
		t.Fatal("an out-of-range choice should fail")
	}
	if err := pickModels(&p, strings.NewReader("1,2\n"), &strings.Builder{}); err == nil {
		t.Fatal("the default model must be one number")
	}
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer empty.Close()
	if err := pickModels(&config.Provider{Name: "e", BaseURL: empty.URL, APIKey: "k"}, strings.NewReader(""), &strings.Builder{}); err == nil {
		t.Fatal("an empty model list should fail instead of asking")
	}
}

func TestProviderAddPickChoosesFromTheUpstream(t *testing.T) {
	providerTestHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"one-1"},{"id":"two-2"}]}`))
	}))
	defer srv.Close()

	// `--pick` reads answers from stdin, like a person typing them.
	old := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdin = r
	if _, err := w.WriteString("2\n*\n"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	defer func() { os.Stdin = old; r.Close() }()

	cfg := &config.Config{}
	captureStdout(t, func() {
		if rc, err := cmdProvider(cfg, []string{"add", "picked",
			"--url", srv.URL, "--key", "sk-pick", "--pick"}); rc != 0 || err != nil {
			t.Fatalf("rc=%d err=%v", rc, err)
		}
	})
	got := reloadConfig(t)
	if len(got.Providers) != 1 {
		t.Fatalf("providers = %+v", got.Providers)
	}
	p := got.Providers[0]
	if p.DefaultModel != "two-2" || strings.Join(p.Models, ",") != "one-1,two-2" {
		t.Fatalf("provider = %+v", p)
	}
}

func TestProviderModelsPrintsTheList(t *testing.T) {
	providerTestHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"beta"},{"id":"alpha"}]}`))
	}))
	defer srv.Close()

	cfg := &config.Config{Providers: []config.Provider{{
		Name: "mine", BaseURL: srv.URL, APIKey: "sk-mine",
	}}}
	out := captureStdout(t, func() {
		if rc, err := cmdProvider(cfg, []string{"models", "mine"}); rc != 0 || err != nil {
			t.Fatalf("rc=%d err=%v", rc, err)
		}
	})
	if strings.Fields(out)[0] != "alpha" || !strings.Contains(out, "beta") {
		t.Fatalf("output:\n%s", out)
	}

	if rc, err := cmdProvider(cfg, []string{"models"}); err == nil || rc == 0 {
		t.Fatalf("rc=%d err=%v, want a refusal", rc, err)
	}
	if rc, err := cmdProvider(cfg, []string{"models", "missing"}); err == nil || rc == 0 {
		t.Fatalf("rc=%d err=%v, want a refusal", rc, err)
	}
}

func TestProviderAddPriorityMovesTierAndResets(t *testing.T) {
	providerTestHome(t)
	cfg := &config.Config{}
	add := func(args ...string) {
		t.Helper()
		captureStdout(t, func() {
			if rc, err := cmdProvider(cfg, append([]string{"add"}, args...)); rc != 0 || err != nil {
				t.Fatalf("rc=%d err=%v", rc, err)
			}
		})
	}
	add("mine", "--url", "https://m.test/v1", "--key", "sk-m", "--priority", "3")
	if got := reloadConfig(t).Providers[0]; got.Priority != 3 || got.Tier() != 3 {
		t.Fatalf("provider = %+v", got)
	}
	add("mine", "--default-model", "m-1")
	if got := reloadConfig(t).Providers[0]; got.Priority != 3 {
		t.Fatalf("an update without --priority dropped it: %+v", got)
	}
	add("mine", "--priority", "0")
	if got := reloadConfig(t).Providers[0]; got.Priority != 0 || got.Tier() != config.TierAPIKey {
		t.Fatalf("--priority 0 should reset to the API-key tier: %+v", got)
	}
	if rc, err := cmdProvider(cfg, []string{"add", "mine", "--priority", "-1"}); err == nil || rc == 0 {
		t.Fatalf("rc=%d err=%v, want a negative priority refused", rc, err)
	}
}

func TestShortList(t *testing.T) {
	if got := shortList(nil, 3); got != "-" {
		t.Fatalf("empty = %q", got)
	}
	if got := shortList([]string{"a", "b"}, 3); got != "a, b" {
		t.Fatalf("short = %q", got)
	}
	if got := shortList([]string{"a", "b", "c", "d", "e"}, 2); got != "a, b, +3 more" {
		t.Fatalf("long = %q", got)
	}
}
