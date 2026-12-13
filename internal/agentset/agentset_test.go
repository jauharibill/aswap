package agentset

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("%s: %v\n%s", path, err, b)
	}
	return v
}

func TestSetClaudeMergesSettingsEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ASWAP_MAIN_CLAUDE_DIR", dir)
	path := filepath.Join(dir, "settings.json")
	existing := `{"model":"opus","env":{"KEEP":"1","ANTHROPIC_API_KEY":"sk-real"}}`
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := Set("claude", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Path != path {
		t.Fatalf("path = %q", res.Path)
	}
	m := readJSONFile(t, path)
	if m["model"] != "opus" {
		t.Fatalf("model was clobbered: %v", m["model"])
	}
	env, _ := m["env"].(map[string]any)
	if env["KEEP"] != "1" {
		t.Fatalf("unrelated env key lost: %v", env)
	}
	if env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:8787" {
		t.Fatalf("base url = %v", env["ANTHROPIC_BASE_URL"])
	}
	if env["ANTHROPIC_AUTH_TOKEN"] != "tok" || env["ANTHROPIC_MODEL"] != "round-robin" {
		t.Fatalf("env = %v", env)
	}
	if env["ANTHROPIC_DEFAULT_OPUS_MODEL"] != "round-robin" {
		t.Fatalf("default opus model = %v", env["ANTHROPIC_DEFAULT_OPUS_MODEL"])
	}
	if _, ok := env["ANTHROPIC_API_KEY"]; ok {
		t.Fatal("ANTHROPIC_API_KEY should be removed so the proxy token wins")
	}
}

func TestSetClaudeKeepDefaultLeavesModelMapping(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ASWAP_MAIN_CLAUDE_DIR", dir)
	path := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte(`{"env":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Set("claude", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok", KeepDefault: true}); err != nil {
		t.Fatal(err)
	}
	env := readJSONFile(t, path)["env"].(map[string]any)
	if _, ok := env["ANTHROPIC_DEFAULT_OPUS_MODEL"]; ok {
		t.Fatal("--no-default must not set the per-model variables")
	}
	if env["ANTHROPIC_MODEL"] != "round-robin" {
		t.Fatalf("ANTHROPIC_MODEL = %v", env["ANTHROPIC_MODEL"])
	}
}

func TestSetCodexReplacesProviderBlockAndKeepsOtherTables(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ASWAP_MAIN_CODEX_DIR", dir)
	path := filepath.Join(dir, "config.toml")
	existing := `model = "gpt-5"
model_provider = "openai"

[model_providers.aswap]
name = "old"
base_url = "http://old"

[profiles.work]
model = "keep-me"
`
	if err := os.WriteFile(path, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Set("codex", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if strings.Count(text, "[model_providers.aswap]") != 1 {
		t.Fatalf("aswap provider block written %d times:\n%s", strings.Count(text, "[model_providers.aswap]"), text)
	}
	if strings.Contains(text, "http://old") {
		t.Fatalf("old provider block survived:\n%s", text)
	}
	if !strings.Contains(text, `model = "round-robin"`) {
		t.Fatalf("model not set:\n%s", text)
	}
	if !strings.Contains(text, `model_provider = "aswap"`) {
		t.Fatalf("model_provider not set:\n%s", text)
	}
	if !strings.Contains(text, "[profiles.work]") || !strings.Contains(text, `model = "keep-me"`) {
		t.Fatalf("unrelated table lost:\n%s", text)
	}
	if !strings.Contains(text, `base_url = "http://127.0.0.1:8787/v1"`) {
		t.Fatalf("base_url missing:\n%s", text)
	}
}

func TestSetCodexCreatesConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ASWAP_MAIN_CODEX_DIR", dir)
	if _, err := Set("codex", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), "model = \"round-robin\"\nmodel_provider = \"aswap\"") {
		t.Fatalf("unexpected file:\n%s", b)
	}
}

func TestSetOpencodeRegistersProvider(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ASWAP_OPENCODE_CONFIG_DIR", dir)
	path := filepath.Join(dir, "opencode.json")
	existing := `{"model":"9router/frontier","provider":{"9router":{"npm":"x"}}}`
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Set("opencode", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	m := readJSONFile(t, path)
	providers := m["provider"].(map[string]any)
	if _, ok := providers["9router"]; !ok {
		t.Fatal("existing provider lost")
	}
	aswap, ok := providers["aswap"].(map[string]any)
	if !ok {
		t.Fatal("aswap provider missing")
	}
	opts := aswap["options"].(map[string]any)
	if opts["baseURL"] != "http://127.0.0.1:8787/v1" || opts["apiKey"] != "tok" {
		t.Fatalf("options = %v", opts)
	}
	if models, ok := aswap["models"].(map[string]any); !ok || models["round-robin"] == nil {
		t.Fatalf("models = %v", aswap["models"])
	}
	if m["model"] != "aswap/round-robin" {
		t.Fatalf("model = %v", m["model"])
	}
}

func TestSetPiWritesModelsAndDefault(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ASWAP_PI_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"defaultProvider":"anthropic","defaultModel":"claude-opus-4-8","theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Set("pi", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	models := readJSONFile(t, filepath.Join(dir, "models.json"))
	aswap := models["providers"].(map[string]any)["aswap"].(map[string]any)
	if aswap["baseUrl"] != "http://127.0.0.1:8787/v1" || aswap["apiKey"] != "tok" || aswap["api"] != "openai-completions" {
		t.Fatalf("provider = %v", aswap)
	}
	list, ok := aswap["models"].([]any)
	if !ok || len(list) != 1 || list[0].(map[string]any)["id"] != "round-robin" {
		t.Fatalf("models = %v", aswap["models"])
	}
	settings := readJSONFile(t, filepath.Join(dir, "settings.json"))
	if settings["defaultProvider"] != "aswap" || settings["defaultModel"] != "round-robin" {
		t.Fatalf("settings = %v", settings)
	}
	if settings["theme"] != "dark" {
		t.Fatal("unrelated setting lost")
	}
	if res.Agent != "pi" {
		t.Fatalf("agent = %q", res.Agent)
	}
}

func TestSetPiKeepDefault(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ASWAP_PI_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"defaultProvider":"anthropic"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Set("pi", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok", Model: "qwen/qwen3-max", KeepDefault: true}); err != nil {
		t.Fatal(err)
	}
	settings := readJSONFile(t, filepath.Join(dir, "settings.json"))
	if settings["defaultProvider"] != "anthropic" {
		t.Fatalf("default provider changed: %v", settings["defaultProvider"])
	}
	models := readJSONFile(t, filepath.Join(dir, "models.json"))
	list := models["providers"].(map[string]any)["aswap"].(map[string]any)["models"].([]any)
	if list[0].(map[string]any)["id"] != "qwen/qwen3-max" {
		t.Fatalf("model = %v", list[0])
	}
}

func TestSetUnknownAgent(t *testing.T) {
	if _, err := Set("nope", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err == nil {
		t.Fatal("unknown agent should error")
	}
}

func unsetEnv(t *testing.T) {
	t.Helper()
	t.Setenv("ASWAP_HOME", t.TempDir())
}

func TestUnsetClaudeRemovesOnlyTheProxyEnv(t *testing.T) {
	unsetEnv(t)
	dir := t.TempDir()
	t.Setenv("ASWAP_MAIN_CLAUDE_DIR", dir)
	path := filepath.Join(dir, "settings.json")
	body := `{"model":"opus","env":{"KEEP":"1","ANTHROPIC_BASE_URL":"http://127.0.0.1:8787",
		"ANTHROPIC_AUTH_TOKEN":"tok","ANTHROPIC_MODEL":"round-robin",
		"ANTHROPIC_DEFAULT_OPUS_MODEL":"round-robin"}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Unset("claude", UnsetOptions{BaseURL: "http://127.0.0.1:8787/"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Path != path || !strings.Contains(res.Note, "own login") {
		t.Fatalf("result = %+v", res)
	}
	m := readJSONFile(t, path)
	if m["model"] != "opus" {
		t.Fatalf("model was touched: %v", m["model"])
	}
	env, _ := m["env"].(map[string]any)
	if len(env) != 1 || env["KEEP"] != "1" {
		t.Fatalf("env = %v, want only KEEP", env)
	}
}

func TestUnsetClaudeLeavesAnUnrelatedProxyAlone(t *testing.T) {
	unsetEnv(t)
	dir := t.TempDir()
	t.Setenv("ASWAP_MAIN_CLAUDE_DIR", dir)
	path := filepath.Join(dir, "settings.json")
	body := `{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:20128","ANTHROPIC_AUTH_TOKEN":"other","ANTHROPIC_MODEL":"cc/claude-fable-5"}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Unset("claude", UnsetOptions{BaseURL: "http://127.0.0.1:8787"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Note, "does not point at aswap") {
		t.Fatalf("note = %q", res.Note)
	}
	env := readJSONFile(t, path)["env"].(map[string]any)
	if env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:20128" {
		t.Fatalf("env was rewritten: %v", env)
	}
}

func TestUnsetClaudeRemovesAnEmptyEnvBlock(t *testing.T) {
	unsetEnv(t)
	dir := t.TempDir()
	t.Setenv("ASWAP_MAIN_CLAUDE_DIR", dir)
	path := filepath.Join(dir, "settings.json")
	body := `{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:8787","ANTHROPIC_AUTH_TOKEN":"tok"}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Unset("claude", UnsetOptions{BaseURL: "http://127.0.0.1:8787"}); err != nil {
		t.Fatal(err)
	}
	if m := readJSONFile(t, path); len(m) != 0 {
		t.Fatalf("settings = %v, want an empty object", m)
	}
}

func TestUnsetCodexDropsTheProviderAndKeepsOtherTables(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ASWAP_HOME", t.TempDir())
	t.Setenv("ASWAP_MAIN_CODEX_DIR", dir)
	path := filepath.Join(dir, "config.toml")
	body := "model = \"round-robin\"\nmodel_provider = \"aswap\"\n\n" +
		"[model_providers.aswap]\nname = \"aswap\"\nbase_url = \"http://127.0.0.1:8787/v1\"\n\n" +
		"[mcp_servers.docs]\ncommand = \"docs\"\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Unset("codex", UnsetOptions{}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(got)
	for _, gone := range []string{"model_provider", "model_providers.aswap", "round-robin"} {
		if strings.Contains(text, gone) {
			t.Fatalf("%q survived:\n%s", gone, text)
		}
	}
	if !strings.Contains(text, "[mcp_servers.docs]") || !strings.Contains(text, `command = "docs"`) {
		t.Fatalf("unrelated table was lost:\n%s", text)
	}
}

func TestUnsetCodexRemovesAConfigThatHeldOnlyAswap(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ASWAP_HOME", t.TempDir())
	t.Setenv("ASWAP_MAIN_CODEX_DIR", dir)
	path := filepath.Join(dir, "config.toml")
	if _, err := Set("codex", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Unset("codex", UnsetOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("config still there: %v", err)
	}
}

func TestUnsetOpencodeKeepsOtherProviders(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ASWAP_HOME", t.TempDir())
	t.Setenv("ASWAP_OPENCODE_CONFIG_DIR", dir)
	path := filepath.Join(dir, "opencode.json")
	body := `{"model":"aswap/round-robin","provider":{"aswap":{"npm":"x"},"other":{"npm":"y"}}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Unset("opencode", UnsetOptions{}); err != nil {
		t.Fatal(err)
	}
	m := readJSONFile(t, path)
	if _, ok := m["model"]; ok {
		t.Fatalf("model = %v, want it removed", m["model"])
	}
	providers := m["provider"].(map[string]any)
	if _, ok := providers["aswap"]; ok {
		t.Fatal("aswap provider survived")
	}
	if _, ok := providers["other"]; !ok {
		t.Fatal("unrelated provider was lost")
	}
}

func TestUnsetPiRestoresItsOwnDefault(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ASWAP_HOME", t.TempDir())
	t.Setenv("ASWAP_PI_DIR", dir)
	if _, err := Set("pi", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Unset("pi", UnsetOptions{}); err != nil {
		t.Fatal(err)
	}
	models := readJSONFile(t, filepath.Join(dir, "models.json"))
	if _, ok := models["providers"]; ok {
		t.Fatalf("providers = %v, want it removed", models["providers"])
	}
	settings := readJSONFile(t, filepath.Join(dir, "settings.json"))
	if _, ok := settings["defaultProvider"]; ok {
		t.Fatalf("defaultProvider = %v, want it removed", settings["defaultProvider"])
	}
	if _, ok := settings["defaultModel"]; ok {
		t.Fatalf("defaultModel = %v, want it removed", settings["defaultModel"])
	}
}

func TestUnsetTwiceSaysNothingToRemove(t *testing.T) {
	unsetEnv(t)
	dir := t.TempDir()
	t.Setenv("ASWAP_MAIN_CLAUDE_DIR", dir)
	if _, err := Unset("claude", UnsetOptions{BaseURL: "http://127.0.0.1:8787"}); err != nil {
		t.Fatal(err)
	}
	res, err := Unset("claude", UnsetOptions{BaseURL: "http://127.0.0.1:8787"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Note, "nothing to remove") {
		t.Fatalf("note = %q", res.Note)
	}
}

func TestUnsetUnknownAgent(t *testing.T) {
	if _, err := Unset("nope", UnsetOptions{}); err == nil {
		t.Fatal("want an error for an unknown agent")
	}
}
