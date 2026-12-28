// Package agentset writes a coding agent's own configuration so it talks
// to the local aswap proxy instead of a provider directly.
package agentset

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jauharibill/aswap/internal/config"
)

// Options describe the proxy a client should use.
type Options struct {
	// BaseURL is the proxy root without /v1, for example
	// http://127.0.0.1:8787.
	BaseURL string
	// Token is the client token the proxy checks.
	Token string
	// Model is the model name the agent asks for by default.
	Model string
	// KeepDefault leaves the agent's current default model alone and
	// only registers the proxy.
	KeepDefault bool
}

// UnsetOptions describe the proxy that Set once wrote, so Unset removes
// what aswap added and leaves the agent's other settings alone.
type UnsetOptions struct {
	// BaseURL is the proxy URL Set used, for example
	// http://127.0.0.1:8787.
	BaseURL string
}

// Agent is one supported client.
type Agent struct {
	Name   string
	Use    string
	Config string
}

// Agents lists what `aswap set` understands, with the file it rewrites.
func Agents() []Agent {
	return []Agent{
		{"claude", "Claude Code", filepath.Join(config.MainClaudeDir(), "settings.json")},
		{"codex", "Codex CLI", filepath.Join(config.MainCodexDir(), "config.toml")},
		{"opencode", "OpenCode", filepath.Join(config.OpencodeConfigDir(), "opencode.json")},
		{"pi", "pi", filepath.Join(config.PiConfigDir(), "models.json")},
		{"hermes", "Hermes Agent", filepath.Join(config.HermesConfigDir(), "config.yaml")},
		{"hx", "Helix", filepath.Join(config.HxConfigDir(), "config.toml")},
	}
}

// Result is what Set changed.
type Result struct {
	Agent string
	Path  string
	Note  string
}

// Set points one agent at the proxy.
func Set(name string, o Options) (Result, error) {
	if o.BaseURL == "" || o.Token == "" {
		return Result{}, errors.New("proxy URL and token are required")
	}
	o.BaseURL = strings.TrimSuffix(o.BaseURL, "/")
	if o.Model == "" {
		o.Model = "round-robin"
	}
	switch name {
	case "claude":
		return setClaude(o)
	case "codex":
		return setCodex(o)
	case "opencode":
		return setOpencode(o)
	case "pi":
		return setPi(o)
	case "hermes":
		return setHermes(o)
	case "hx", "helix":
		return setHx(o)
	}
	return Result{}, fmt.Errorf("unknown agent %q; try one of %s", name, names())
}

// Unset removes the aswap provider from one agent, so it goes back to
// its own default model and provider.
func Unset(name string, o UnsetOptions) (Result, error) {
	o.BaseURL = strings.TrimSuffix(o.BaseURL, "/")
	switch name {
	case "claude":
		return unsetClaude(o)
	case "codex":
		return unsetCodex()
	case "opencode":
		return unsetOpencode()
	case "pi":
		return unsetPi()
	case "hermes":
		return unsetHermes(o)
	case "hx", "helix":
		return unsetHx(o)
	}
	return Result{}, fmt.Errorf("unknown agent %q; try one of %s", name, names())
}

func names() string {
	var out []string
	for _, a := range Agents() {
		out = append(out, a.Name)
	}
	return strings.Join(out, ", ")
}

func setClaude(o Options) (Result, error) {
	path := filepath.Join(config.MainClaudeDir(), "settings.json")
	m, mode, err := readObject(path)
	if err != nil {
		return Result{}, err
	}
	env := object(m, "env")
	env["ANTHROPIC_BASE_URL"] = o.BaseURL
	env["ANTHROPIC_AUTH_TOKEN"] = o.Token
	env["ANTHROPIC_MODEL"] = o.Model
	note := "Claude Code talks to the proxy; the token is in " + path
	if !o.KeepDefault {
		for _, k := range []string{
			"ANTHROPIC_DEFAULT_OPUS_MODEL",
			"ANTHROPIC_DEFAULT_SONNET_MODEL",
			"ANTHROPIC_DEFAULT_HAIKU_MODEL",
		} {
			env[k] = o.Model
		}
	}
	if _, ok := env["ANTHROPIC_API_KEY"]; ok {
		delete(env, "ANTHROPIC_API_KEY")
		note += "; removed ANTHROPIC_API_KEY from settings env so the proxy token wins"
	}
	if err := writeObject(path, m, mode); err != nil {
		return Result{}, err
	}
	return Result{Agent: "claude", Path: path, Note: note}, nil
}

func setCodex(o Options) (Result, error) {
	path := filepath.Join(config.MainCodexDir(), "config.toml")
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Result{}, err
	}
	text := strings.TrimSpace(removeTable(string(b), "model_providers.aswap"))
	text = setTopLevel(text, "model", o.Model)
	text = setTopLevel(text, "model_provider", "aswap")
	block := "[model_providers.aswap]\n" +
		"name = \"aswap\"\n" +
		"base_url = \"" + o.BaseURL + "/v1\"\n" +
		"env_key = \"ASWAP_PROXY_TOKEN\"\n" +
		"wire_api = \"responses\"\n"
	text = strings.TrimRight(text, "\n")
	if text != "" {
		text += "\n\n"
	}
	text += block
	if err := writeFile(path, []byte(text), 0o600); err != nil {
		return Result{}, err
	}
	return Result{
		Agent: "codex",
		Path:  path,
		Note:  "Codex only speaks the Responses API, so it works only while the model routes to an OpenAI-dialect provider; export ASWAP_PROXY_TOKEN with the token from ~/.aswap/proxy_token",
	}, nil
}

func setOpencode(o Options) (Result, error) {
	path := filepath.Join(config.OpencodeConfigDir(), "opencode.json")
	m, mode, err := readObject(path)
	if err != nil {
		return Result{}, err
	}
	providers := object(m, "provider")
	providers["aswap"] = map[string]any{
		"npm":  "@ai-sdk/openai-compatible",
		"name": "aswap",
		"options": map[string]any{
			"baseURL": o.BaseURL + "/v1",
			"apiKey":  o.Token,
		},
		"models": map[string]any{
			o.Model: map[string]any{"name": o.Model},
		},
	}
	if !o.KeepDefault {
		m["model"] = "aswap/" + o.Model
	}
	if err := writeObject(path, m, mode); err != nil {
		return Result{}, err
	}
	return Result{Agent: "opencode", Path: path, Note: "provider aswap registered; pick aswap/" + o.Model + " or any provider/model id"}, nil
}

func setPi(o Options) (Result, error) {
	dir := config.PiConfigDir()
	modelsPath := filepath.Join(dir, "models.json")
	m, mode, err := readObject(modelsPath)
	if err != nil {
		return Result{}, err
	}
	providers := object(m, "providers")
	providers["aswap"] = map[string]any{
		"baseUrl": o.BaseURL + "/v1",
		"apiKey":  o.Token,
		"api":     "openai-completions",
		"models": []any{
			map[string]any{
				"id":            o.Model,
				"name":          o.Model,
				"contextWindow": 200000,
				"maxTokens":     64000,
			},
		},
	}
	if err := writeObject(modelsPath, m, mode); err != nil {
		return Result{}, err
	}
	note := "provider aswap registered in " + modelsPath
	if !o.KeepDefault {
		settingsPath := filepath.Join(dir, "settings.json")
		sm, smode, err := readObject(settingsPath)
		if err != nil {
			return Result{}, err
		}
		sm["defaultProvider"] = "aswap"
		sm["defaultModel"] = o.Model
		if err := writeObject(settingsPath, sm, smode); err != nil {
			return Result{}, err
		}
		note += "; default model set to aswap/" + o.Model
	}
	return Result{Agent: "pi", Path: modelsPath, Note: note}, nil
}

func readObject(path string) (map[string]any, os.FileMode, error) {
	mode := os.FileMode(0o600)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{}, mode, nil
	}
	if err != nil {
		return nil, mode, err
	}
	if st, statErr := os.Stat(path); statErr == nil {
		mode = st.Mode().Perm()
	}
	if strings.TrimSpace(string(b)) == "" {
		return map[string]any{}, mode, nil
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, mode, fmt.Errorf("%s: %w", path, err)
	}
	if v == nil {
		v = map[string]any{}
	}
	return v, mode, nil
}

func writeObject(path string, v map[string]any, mode os.FileMode) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, append(b, '\n'), mode)
}

func writeFile(path string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".aswap-set-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func object(m map[string]any, key string) map[string]any {
	if v, ok := m[key].(map[string]any); ok {
		return v
	}
	v := map[string]any{}
	m[key] = v
	return v
}

// removeTable drops a TOML table and its keys, stopping at the next
// table header.
func removeTable(text, table string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	skipping := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			skipping = trimmed == "["+table+"]"
			if skipping {
				continue
			}
		}
		if skipping {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// setTopLevel replaces a key in the part of a TOML document before the
// first table, adding it when missing.
func setTopLevel(text, key, value string) string {
	if strings.TrimSpace(text) == "" {
		return key + " = " + quote(value)
	}
	lines := strings.Split(text, "\n")
	insertAt := len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			insertAt = i
			break
		}
		if k, _, ok := splitKey(line); ok && k == key {
			lines[i] = key + " = " + quote(value)
			return strings.Join(lines, "\n")
		}
	}
	newLine := key + " = " + quote(value)
	lines = append(lines[:insertAt], append([]string{newLine}, lines[insertAt:]...)...)
	return strings.Join(lines, "\n")
}

func splitKey(line string) (key, value string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", "", false
	}
	parts := strings.SplitN(trimmed, "=", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), true
}

func quote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

// claudeEnvKeys are the variables Set writes into settings.json.
var claudeEnvKeys = []string{
	"ANTHROPIC_BASE_URL",
	"ANTHROPIC_AUTH_TOKEN",
	"ANTHROPIC_MODEL",
	"ANTHROPIC_DEFAULT_OPUS_MODEL",
	"ANTHROPIC_DEFAULT_SONNET_MODEL",
	"ANTHROPIC_DEFAULT_HAIKU_MODEL",
}

func unsetClaude(o UnsetOptions) (Result, error) {
	path := filepath.Join(config.MainClaudeDir(), "settings.json")
	m, mode, err := readObject(path)
	if err != nil {
		return Result{}, err
	}
	env, ok := m["env"].(map[string]any)
	if !ok {
		return Result{Agent: "claude", Path: path, Note: "nothing to remove: no aswap env in " + path}, nil
	}
	base, _ := env["ANTHROPIC_BASE_URL"].(string)
	token, _ := env["ANTHROPIC_AUTH_TOKEN"].(string)
	if !isAswapProxy(base, token, o.BaseURL) {
		return Result{Agent: "claude", Path: path, Note: "nothing to remove: " + path + " does not point at aswap"}, nil
	}
	for _, k := range claudeEnvKeys {
		delete(env, k)
	}
	if len(env) == 0 {
		delete(m, "env")
	}
	if err := writeObject(path, m, mode); err != nil {
		return Result{}, err
	}
	return Result{
		Agent: "claude",
		Path:  path,
		Note:  "Claude Code uses its own login again; if you used ANTHROPIC_API_KEY in that env block, add it back",
	}, nil
}

// isAswapProxy reports whether a client config points at this aswap.
func isAswapProxy(base, token, want string) bool {
	if want != "" && base == want {
		return true
	}
	if base == "" && token == "" {
		return false
	}
	if stored := storedProxyToken(); stored != "" && token == stored {
		return true
	}
	return false
}

// storedProxyToken is the client token aswap generated locally.
func storedProxyToken() string {
	if t := os.Getenv("ASWAP_PROXY_TOKEN"); t != "" {
		return t
	}
	b, err := os.ReadFile(filepath.Join(config.Home(), "proxy_token"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func unsetCodex() (Result, error) {
	path := filepath.Join(config.MainCodexDir(), "config.toml")
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Result{Agent: "codex", Path: path, Note: "nothing to remove: no " + path}, nil
	}
	if err != nil {
		return Result{}, err
	}
	text := string(b)
	hadBlock := strings.Contains(text, "[model_providers.aswap]")
	provider, _ := topLevelValue(text, "model_provider")
	mine := provider == "aswap"
	if !hadBlock && !mine {
		return Result{Agent: "codex", Path: path, Note: "nothing to remove: " + path + " does not use aswap"}, nil
	}
	text = removeTable(text, "model_providers.aswap")
	if mine {
		text = removeTopLevel(text, "model_provider")
		if model, ok := topLevelValue(text, "model"); ok && isAswapModel(model) {
			text = removeTopLevel(text, "model")
		}
	}
	text = strings.TrimSpace(text)
	if text == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Result{}, err
		}
		return Result{Agent: "codex", Path: path, Note: "removed " + path + " (it held nothing but the aswap provider)"}, nil
	}
	if err := writeFile(path, []byte(text+"\n"), 0o600); err != nil {
		return Result{}, err
	}
	return Result{Agent: "codex", Path: path, Note: "removed the aswap provider; Codex picks its own model again"}, nil
}

func unsetOpencode() (Result, error) {
	path := filepath.Join(config.OpencodeConfigDir(), "opencode.json")
	m, mode, err := readObject(path)
	if err != nil {
		return Result{}, err
	}
	providers, _ := m["provider"].(map[string]any)
	if _, ok := providers["aswap"]; !ok {
		return Result{Agent: "opencode", Path: path, Note: "nothing to remove: " + path + " has no aswap provider"}, nil
	}
	delete(providers, "aswap")
	if len(providers) == 0 {
		delete(m, "provider")
	}
	if model, _ := m["model"].(string); strings.HasPrefix(model, "aswap/") {
		delete(m, "model")
	}
	if err := writeObject(path, m, mode); err != nil {
		return Result{}, err
	}
	return Result{Agent: "opencode", Path: path, Note: "removed provider aswap; OpenCode uses its own model choice again"}, nil
}

func unsetPi() (Result, error) {
	dir := config.PiConfigDir()
	modelsPath := filepath.Join(dir, "models.json")
	models, mode, err := readObject(modelsPath)
	if err != nil {
		return Result{}, err
	}
	providers, _ := models["providers"].(map[string]any)
	_, hadProvider := providers["aswap"]
	if hadProvider {
		delete(providers, "aswap")
		if len(providers) == 0 {
			delete(models, "providers")
		}
		if err := writeObject(modelsPath, models, mode); err != nil {
			return Result{}, err
		}
	}
	settingsPath := filepath.Join(dir, "settings.json")
	settings, smode, err := readObject(settingsPath)
	if err != nil {
		return Result{}, err
	}
	hadDefault := false
	if v, _ := settings["defaultProvider"].(string); v == "aswap" {
		delete(settings, "defaultProvider")
		delete(settings, "defaultModel")
		hadDefault = true
		if err := writeObject(settingsPath, settings, smode); err != nil {
			return Result{}, err
		}
	}
	switch {
	case hadProvider && hadDefault:
		return Result{Agent: "pi", Path: modelsPath, Note: "removed provider aswap and the aswap default model"}, nil
	case hadProvider:
		return Result{Agent: "pi", Path: modelsPath, Note: "removed provider aswap; the pi default model was left alone"}, nil
	case hadDefault:
		return Result{Agent: "pi", Path: modelsPath, Note: "cleared the aswap default model; no aswap provider was registered"}, nil
	}
	return Result{Agent: "pi", Path: modelsPath, Note: "nothing to remove: " + modelsPath + " has no aswap provider"}, nil
}

// isAswapModel reports whether a model name is one aswap writes.
func isAswapModel(model string) bool {
	switch strings.Trim(model, `"`) {
	case "round-robin", "auto", "default":
		return true
	}
	return false
}

// topLevelValue reads a key from the part of a TOML document before the
// first table.
func topLevelValue(text, key string) (string, bool) {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			break
		}
		if k, v, ok := splitKey(line); ok && k == key {
			return strings.Trim(v, `"`), true
		}
	}
	return "", false
}

// removeTopLevel drops a key from the part of a TOML document before the
// first table.
func removeTopLevel(text, key string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if i > 0 && strings.HasPrefix(trimmed, "[") {
			out = append(out, lines[i:]...)
			break
		}
		if k, _, ok := splitKey(line); ok && k == key {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
