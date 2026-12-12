package config

import (
	"os"
	"strings"
	"testing"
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
