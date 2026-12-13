package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKindDefaultsToClaudeSoOldConfigsKeepWorking(t *testing.T) {
	p := Profile{Name: "main"} // written before aswap knew other tools
	if p.Kind() != Claude {
		t.Errorf("Kind() = %q, want claude", p.Kind())
	}
	if p.StateKey() != "main" {
		t.Errorf("StateKey() = %q: a claude profile must keep its bare name, or limits recorded by older versions are lost", p.StateKey())
	}
	if p.Label() != "main" {
		t.Errorf("Label() = %q", p.Label())
	}
}

func TestStateKeysDoNotCollideAcrossTools(t *testing.T) {
	claude := Profile{Name: "work"}
	codex := Profile{Name: "work", Provider: Codex}
	if claude.StateKey() == codex.StateKey() {
		t.Fatalf("two tools share the state key %q, so one limit would block both", claude.StateKey())
	}
	if codex.Label() != "codex/work" {
		t.Errorf("Label() = %q", codex.Label())
	}
}

func TestEnvSetsTheRightVariablePerTool(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "/old/claude")
	t.Setenv("CODEX_HOME", "/old/codex")

	env := Profile{Name: "a", Dir: "/new/claude"}.Env()
	if !has(env, "CLAUDE_CONFIG_DIR=/new/claude") || has(env, "CLAUDE_CONFIG_DIR=/old/claude") {
		t.Errorf("claude env = %v", pick(env, "CLAUDE_CONFIG_DIR"))
	}
	if !has(env, "CODEX_HOME=/old/codex") {
		t.Error("a claude profile must not change CODEX_HOME")
	}

	env = Profile{Name: "a", Provider: Codex, Dir: "/new/codex"}.Env()
	if !has(env, "CODEX_HOME=/new/codex") || has(env, "CODEX_HOME=/old/codex") {
		t.Errorf("codex env = %v", pick(env, "CODEX_HOME"))
	}

	// The default profile removes the variable, so the tool uses its own
	// default directory.
	env = Profile{Name: "main", Provider: Codex}.Env()
	if has(env, "CODEX_HOME=/old/codex") {
		t.Error("the default codex profile should unset CODEX_HOME, not inherit it")
	}

	// OpenCode has no directory variable at all.
	env = Profile{Name: "a", Provider: Opencode, Integration: "opencode", Credential: "Work"}.Env()
	if len(env) != len(os.Environ()) {
		t.Error("an opencode profile should not change the environment")
	}
}

func TestFindByLabelAndWithinATool(t *testing.T) {
	c := &Config{Profiles: []Profile{
		{Name: "main"},
		{Name: "main", Provider: Codex},
	}}
	if p, ok := c.Find("codex/main"); !ok || p.Kind() != Codex {
		t.Errorf("Find(codex/main) = %+v, %v", p, ok)
	}
	if p, ok := c.Find("main"); !ok || p.Kind() != Claude {
		t.Errorf("a bare name should still find the claude profile, got %+v", p)
	}
	if p, ok := c.FindIn(Codex, "main"); !ok || p.Kind() != Codex {
		t.Errorf("FindIn(codex, main) = %+v, %v", p, ok)
	}
	if _, ok := c.FindIn(Opencode, "main"); ok {
		t.Error("FindIn must not cross tools")
	}
	if got := c.ProfilesOf(Codex); len(got) != 1 {
		t.Errorf("ProfilesOf(codex) = %+v", got)
	}
}

func TestFallbackWait(t *testing.T) {
	if got := (&Config{}).FallbackWait(); got.Hours() != 1 {
		t.Errorf("default = %v, want 1h", got)
	}
	if got := (&Config{QuotaFallback: "45m"}).FallbackWait(); got.Minutes() != 45 {
		t.Errorf("got %v", got)
	}
	if got := (&Config{QuotaFallback: "nonsense"}).FallbackWait(); got.Hours() != 1 {
		t.Errorf("a bad value should fall back to 1h, got %v", got)
	}
}

func TestBinPerTool(t *testing.T) {
	c := &Config{}
	if got := c.Bin(Profile{Provider: Codex}); got != "codex" {
		t.Errorf("got %q", got)
	}
	if got := c.Bin(Profile{}); got != "claude" {
		t.Errorf("got %q", got)
	}
	c.OpencodeBin = "/opt/opencode"
	if got := c.Bin(Profile{Provider: Opencode}); got != "/opt/opencode" {
		t.Errorf("got %q", got)
	}
}

func has(env []string, kv string) bool {
	for _, e := range env {
		if e == kv {
			return true
		}
	}
	return false
}

func pick(env []string, key string) []string {
	var out []string
	for _, e := range env {
		if strings.HasPrefix(e, key+"=") {
			out = append(out, e)
		}
	}
	return out
}

func tempHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("ASWAP_HOME", home)
	return home
}

func TestLoadSaysWhenAsWapIsNotSetUp(t *testing.T) {
	tempHome(t)
	if _, err := Load(); err != ErrNoConfig {
		t.Fatalf("Load = %v, want ErrNoConfig", err)
	}
}

func TestLoadFillsDefaultsAndSaveKeepsThemOnDisk(t *testing.T) {
	home := tempHome(t)
	if err := WriteFileAtomic(configPath(), []byte(`{"profiles":[{"name":"main"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.ProxyAddr != "127.0.0.1:8787" || c.ClaudeBin != "claude" || c.CodexBin != "codex" || c.OpencodeBin != "opencode" {
		t.Fatalf("defaults not filled: %+v", c)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	again, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Profiles) != 1 || again.Profiles[0].Name != "main" {
		t.Fatalf("profiles = %+v", again.Profiles)
	}
	info, err := os.Stat(filepath.Join(home, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("config.json mode = %v, want 0600", perm)
	}
}

func TestLoadNamesTheFileWhenTheJSONIsBroken(t *testing.T) {
	tempHome(t)
	if err := WriteFileAtomic(configPath(), []byte(`{"profiles":`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "config.json") {
		t.Fatalf("err = %v, want the path in the message", err)
	}
}

func TestConfigDirFollowsTheToolsOwnDefault(t *testing.T) {
	t.Setenv("ASWAP_MAIN_CLAUDE_DIR", "/elsewhere/claude")
	t.Setenv("ASWAP_MAIN_CLAUDE_JSON", "/elsewhere/.claude.json")
	t.Setenv("ASWAP_MAIN_CODEX_DIR", "/elsewhere/codex")
	t.Setenv("ASWAP_OPENCODE_DATA_DIR", "/elsewhere/opencode")

	if got := (Profile{Name: "main"}).ConfigDir(); got != "/elsewhere/claude" {
		t.Errorf("claude main = %q", got)
	}
	if got := (Profile{Name: "work", Dir: "/d/work"}).ConfigDir(); got != "/d/work" {
		t.Errorf("named profile = %q", got)
	}
	if got := (Profile{Provider: Codex}).ConfigDir(); got != "/elsewhere/codex" {
		t.Errorf("codex = %q", got)
	}
	if got := (Profile{Provider: Opencode}).ConfigDir(); got != "/elsewhere/opencode" {
		t.Errorf("opencode = %q", got)
	}
	if got := (Profile{Name: "main"}).ClaudeJSON(); got != "/elsewhere/.claude.json" {
		t.Errorf("main .claude.json = %q", got)
	}
	if got := (Profile{Name: "work", Dir: "/d/work"}).ClaudeJSON(); got != "/d/work/.claude.json" {
		t.Errorf("profile .claude.json = %q", got)
	}
}

func TestDirEnvNamesTheVariablePerTool(t *testing.T) {
	if got := (Profile{}).DirEnv(); got != "CLAUDE_CONFIG_DIR" {
		t.Errorf("claude = %q", got)
	}
	if got := (Profile{Provider: Codex}).DirEnv(); got != "CODEX_HOME" {
		t.Errorf("codex = %q", got)
	}
	if got := (Profile{Provider: Opencode}).DirEnv(); got != "" {
		t.Errorf("opencode = %q, want none", got)
	}
}

func TestUpdateStateRecordsAndExpiresLimits(t *testing.T) {
	tempHome(t)
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.Local)
	if _, err := UpdateState(func(s *State) {
		s.Limits["main"] = Limit{LimitedUntil: now.Add(5 * time.Hour), Type: "five_hour", SeenAt: now}
		s.LastUse["main"] = now
	}); err != nil {
		t.Fatal(err)
	}
	s, err := UpdateState(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, limited := s.Limited("main", now); !limited {
		t.Fatalf("main should be limited at %v: %+v", now, s.Limits)
	}
	if _, limited := s.Limited("main", now.Add(6*time.Hour)); limited {
		t.Fatal("a limit must expire once its reset time passes")
	}
	if _, limited := s.Limited("work", now); limited {
		t.Fatal("an unrecorded profile is not limited")
	}
	if !s.LastUse["main"].Equal(now) {
		t.Fatalf("last_use = %v", s.LastUse["main"])
	}
}

func TestUpdateStateStartsOverOnABrokenFile(t *testing.T) {
	tempHome(t)
	if err := WriteFileAtomic(statePath(), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := UpdateState(func(st *State) { st.Limits["main"] = Limit{SeenAt: time.Now()} })
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Limits) != 1 {
		t.Fatalf("limits = %+v", s.Limits)
	}
}

func TestProviderKeysReadsEnvAndDedupes(t *testing.T) {
	t.Setenv("ASWAP_K1", "one")
	t.Setenv("ASWAP_K2", "two")
	p := Provider{
		APIKeyEnvs: []string{"ASWAP_K1", "ASWAP_K2", "ASWAP_K_MISSING"},
		APIKeyEnv:  "ASWAP_K1",
		APIKey:     "two",
	}
	got := p.Keys()
	if len(got) != 2 || got[0] != "one" || got[1] != "two" {
		t.Fatalf("keys = %v, want one then two without duplicates", got)
	}
	if envs := p.KeyEnvNames(); len(envs) != 4 || envs[3] != "ASWAP_K1" {
		t.Fatalf("KeyEnvNames = %v", envs)
	}
}

func TestProviderDialectAndEndpoint(t *testing.T) {
	if got := (Provider{Type: "Anthropic"}).Dialect(); got != APIAnthropic {
		t.Errorf("dialect = %q", got)
	}
	if got := (Provider{Type: "openai"}).Dialect(); got != APIOpenAI {
		t.Errorf("dialect = %q", got)
	}
	if got := (Provider{}).Dialect(); got != APIOpenAI {
		t.Errorf("dialect = %q", got)
	}
	base := Provider{BaseURL: "https://api.openai.com/v1/"}
	if got := base.Endpoint("/v1/chat/completions"); got != "https://api.openai.com/v1/chat/completions" {
		t.Errorf("endpoint = %q", got)
	}
	plain := Provider{BaseURL: "https://api.anthropic.com"}
	if got := plain.Endpoint("/v1/messages"); got != "https://api.anthropic.com/v1/messages" {
		t.Errorf("endpoint = %q", got)
	}
	if got := (Provider{}).Endpoint("/v1/models"); got != "/v1/models" {
		t.Errorf("endpoint = %q", got)
	}
}

func TestProviderTier(t *testing.T) {
	if got := (Provider{Auth: AuthClaudeOAuth}).Tier(); got != TierSubscription {
		t.Fatalf("subscription tier = %d", got)
	}
	if got := (Provider{APIKey: "k"}).Tier(); got != TierAPIKey {
		t.Fatalf("api key tier = %d", got)
	}
	if got := (Provider{Auth: AuthClaudeOAuth, Priority: 5}).Tier(); got != 5 {
		t.Fatalf("explicit tier = %d", got)
	}
	for tier, want := range map[int]string{TierSubscription: "subscription", TierAPIKey: "api key", 7: "priority 7"} {
		if got := TierLabel(tier); got != want {
			t.Fatalf("TierLabel(%d) = %q", tier, got)
		}
	}
}
