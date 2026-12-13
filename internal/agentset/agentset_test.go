package agentset

import (
	"encoding/json"
	"errors"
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

func hermesHome(t *testing.T, config string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("ASWAP_HERMES_DIR", dir)
	t.Setenv("ASWAP_HOME", t.TempDir())
	path := filepath.Join(dir, "config.yaml")
	if config != "" {
		if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func readTextFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSetHermesAddsProviderAndModel(t *testing.T) {
	existing := `model:
  default: "claude-opus-5-5"
  provider: "anthropic"
providers:
  ollama-launch:
    api: http://127.0.0.1:11434/v1
    default_model: nemotron-3-super:cloud
    name: Ollama

custom_providers:
  - name: 9router
    base_url: http://localhost:20128/v1
    api_key: ''
    api_mode: chat_completions
    models:
      round-robin: {}

agent:
  max_turns: 150
`
	path := hermesHome(t, existing)
	res, err := Set("hermes", Options{BaseURL: "http://127.0.0.1:8787/", Token: "tok-1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Agent != "hermes" || res.Path != path {
		t.Fatalf("result = %+v", res)
	}
	got := readTextFile(t, path)
	for _, want := range []string{
		`  provider: custom`,
		`  base_url: "http://127.0.0.1:8787/v1"`,
		`  api_key: "tok-1"`,
		`  api_mode: chat_completions`,
		`  default: "round-robin"`,
		"  - name: aswap\n    base_url: \"http://127.0.0.1:8787/v1\"\n    api_key: \"tok-1\"\n    model: \"round-robin\"\n    api_mode: chat_completions",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	// The rest of the file is untouched: other providers, their models, keys.
	for _, keep := range []string{
		"  - name: 9router\n    base_url: http://localhost:20128/v1",
		"      round-robin: {}",
		"agent:\n  max_turns: 150",
		"    default_model: nemotron-3-super:cloud",
	} {
		if !strings.Contains(got, keep) {
			t.Fatalf("lost %q in:\n%s", keep, got)
		}
	}
	if strings.Count(got, "name: aswap") != 1 {
		t.Fatalf("aswap entry written twice:\n%s", got)
	}
	// Hermes' own flow keeps the model on the entry so the picker pre-selects it.
	if !strings.Contains(got, `model: "round-robin"`) {
		t.Fatalf("entry has no model:\n%s", got)
	}
}

func TestSetHermesTwiceKeepsOneEntryAndTheFirstBackup(t *testing.T) {
	path := hermesHome(t, "model:\n  default: \"claude-opus-5-5\"\n  provider: \"anthropic\"\n")
	if _, err := Set("hermes", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Set("hermes", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok-2", Model: "fast"}); err != nil {
		t.Fatal(err)
	}
	got := readTextFile(t, path)
	if strings.Count(got, "- name: aswap") != 1 {
		t.Fatalf("entry duplicated:\n%s", got)
	}
	if !strings.Contains(got, `api_key: "tok-2"`) || !strings.Contains(got, `default: "fast"`) {
		t.Fatalf("second set did not update:\n%s", got)
	}
	b, err := os.ReadFile(filepath.Join(os.Getenv("ASWAP_HOME"), "hermes-model.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"provider": "\"anthropic\""`) {
		t.Fatalf("backup should still hold the original provider:\n%s", b)
	}
}

func TestSetHermesNoDefaultLeavesModelAlone(t *testing.T) {
	path := hermesHome(t, "model:\n  default: \"claude-opus-5-5\"\n  provider: \"anthropic\"\n")
	if _, err := Set("hermes", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok", KeepDefault: true}); err != nil {
		t.Fatal(err)
	}
	got := readTextFile(t, path)
	if !strings.Contains(got, `provider: "anthropic"`) || strings.Contains(got, "provider: \"custom\"") {
		t.Fatalf("--no-default touched the model block:\n%s", got)
	}
	if !strings.Contains(got, "- name: aswap") {
		t.Fatalf("provider missing:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("ASWAP_HOME"), "hermes-model.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup written without touching the model: %v", err)
	}
}

func TestUnsetHermesRestoresThePreviousModel(t *testing.T) {
	existing := "# my hermes\nmodel:\n  default: \"claude-opus-5-5\"\n  provider: \"anthropic\"\n\ncustom_providers:\n  - name: 9router\n    base_url: http://localhost:20128/v1\n"
	path := hermesHome(t, existing)
	if _, err := Set("hermes", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	res, err := Unset("hermes", UnsetOptions{BaseURL: "http://127.0.0.1:8787"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Note, "previous model settings back") {
		t.Fatalf("note = %q", res.Note)
	}
	got := readTextFile(t, path)
	for _, want := range []string{"# my hermes", `default: "claude-opus-5-5"`, `provider: "anthropic"`, "  - name: 9router"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	for _, gone := range []string{"name: aswap", "base_url: \"http://127.0.0.1:8787/v1\"", "api_mode: chat_completions", "api_key: \"tok\""} {
		if strings.Contains(got, gone) {
			t.Fatalf("%q should be gone:\n%s", gone, got)
		}
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("ASWAP_HOME"), "hermes-model.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup left behind: %v", err)
	}
	if res, err := Unset("hermes", UnsetOptions{BaseURL: "http://127.0.0.1:8787"}); err != nil || !strings.Contains(res.Note, "nothing to remove") {
		t.Fatalf("second unset = %+v, %v", res, err)
	}
}

func TestSetHermesCreatesAConfigAndUsesAnEmptyList(t *testing.T) {
	path := hermesHome(t, "")
	if _, err := Set("hermes", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	got := readTextFile(t, path)
	if !strings.HasPrefix(got, "custom_providers:\n") || !strings.Contains(got, "\nmodel:\n  provider: custom") {
		t.Fatalf("new config = \n%s", got)
	}

	path = hermesHome(t, "custom_providers: []\nmodel: {}\n")
	if _, err := Set("hermes", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	got = readTextFile(t, path)
	if strings.Contains(got, "custom_providers: []") || !strings.Contains(got, "custom_providers:\n  - name: aswap") {
		t.Fatalf("empty list not replaced = \n%s", got)
	}
	if !strings.Contains(got, "model:\n  provider: custom") {
		t.Fatalf("empty mapping not filled = \n%s", got)
	}

	// Hermes writes lists without indenting the dash; accept that layout.
	path = hermesHome(t, "custom_providers:\n- name: other\n  base_url: http://example.test/v1\n")
	if _, err := Set("hermes", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	got = readTextFile(t, path)
	if !strings.Contains(got, "- name: other\n  base_url: http://example.test/v1\n- name: aswap\n  base_url: \"http://127.0.0.1:8787/v1\"") {
		t.Fatalf("flush list not handled = \n%s", got)
	}
}

func TestSetHermesRefusesAnOddCustomProvidersValue(t *testing.T) {
	path := hermesHome(t, "custom_providers: nope\n")
	before := readTextFile(t, path)
	if _, err := Set("hermes", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err == nil || !strings.Contains(err.Error(), "not a YAML list") {
		t.Fatalf("err = %v", err)
	}
	if after := readTextFile(t, path); after != before {
		t.Fatalf("file changed despite the error:\n%s", after)
	}
}

func TestSetHermesClearsAKeyEnvThatWouldOutrankTheToken(t *testing.T) {
	path := hermesHome(t, "model:\n  default: \"gpt-5\"\n  provider: \"openai\"\n  api_key_env: \"OPENAI_API_KEY\"\n")
	if _, err := Set("hermes", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	got := readTextFile(t, path)
	if strings.Contains(got, "api_key_env") {
		t.Fatalf("model kept an env pointer next to the token:\n%s", got)
	}
	if !strings.Contains(got, `api_key: "tok"`) {
		t.Fatalf("token missing:\n%s", got)
	}
	if _, err := Unset("hermes", UnsetOptions{BaseURL: "http://127.0.0.1:8787"}); err != nil {
		t.Fatal(err)
	}
	got = readTextFile(t, path)
	if !strings.Contains(got, `api_key_env: "OPENAI_API_KEY"`) || !strings.Contains(got, `default: "gpt-5"`) {
		t.Fatalf("unset did not put the env pointer back:\n%s", got)
	}
}
