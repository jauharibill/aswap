package agentset

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func hxHome(t *testing.T, config string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("ASWAP_HX_DIR", dir)
	t.Setenv("HX_HOME", "")
	t.Setenv("ASWAP_HOME", t.TempDir())
	path := filepath.Join(dir, "config.toml")
	if config != "" {
		if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

const hxExisting = `# my helix config
[shell]
path = "/bin/zsh"

[[custom_providers]]
name = "ollama"
base_url = "http://127.0.0.1:11434/v1"
models = ["nemotron-3-super"]

[model]
provider = "anthropic"
model = "claude-opus-5-5"
api_key_env = "ANTHROPIC_API_KEY"
`

const hxMiddle = `[[custom_providers]]
name = "first"
base_url = "http://127.0.0.1:11434/v1"

[[custom_providers]]
name = "aswap"
base_url = "http://127.0.0.1:8787/v1"
api_key = "stale"
note = "mine"

[[custom_providers]]
name = "last"
base_url = "http://127.0.0.1:9/v1"

[lsp]
command = "rust-analyzer"
`

func TestSetHx(t *testing.T) {
	cases := []struct {
		name   string
		config string
		sets   []Options
		want   []string
		keep   []string
		gone   []string
		once   []string
		backup []string
	}{
		{
			name: "fresh config",
			want: []string{
				"[[custom_providers]]\nname = \"aswap\"\ndialect = \"openai_compat\"\nbase_url = \"http://127.0.0.1:8787/v1\"\napi_key = \"tok\"\nmodels = [\"round-robin\"]",
				"[model]\nprovider = \"aswap\"\nmodel = \"round-robin\"\nbase_url = \"\"\napi_key = \"\"",
			},
			backup: []string{`"base_url": "http://127.0.0.1:8787/v1"`},
		},
		{
			name:   "keeps other sections, entries and comments",
			config: hxExisting,
			want: []string{
				"[[custom_providers]]\nname = \"aswap\"\ndialect = \"openai_compat\"",
				"[model]\nprovider = \"aswap\"\nmodel = \"round-robin\"\nbase_url = \"\"\napi_key = \"\"",
			},
			keep: []string{
				"# my helix config",
				"[shell]\npath = \"/bin/zsh\"",
				"[[custom_providers]]\nname = \"ollama\"\nbase_url = \"http://127.0.0.1:11434/v1\"\nmodels = [\"nemotron-3-super\"]",
			},
			gone: []string{"api_key_env"},
			backup: []string{
				`"provider": "\"anthropic\""`,
				`"model": "\"claude-opus-5-5\""`,
				`"api_key_env": "\"ANTHROPIC_API_KEY\""`,
				`"base_url": null`,
			},
		},
		{
			name:   "replaces its own entry wherever it sits",
			config: hxMiddle,
			want: []string{
				"[[custom_providers]]\nname = \"aswap\"\ndialect = \"openai_compat\"\nbase_url = \"http://127.0.0.1:8787/v1\"\napi_key = \"tok\"\nmodels = [\"round-robin\"]\n\n[[custom_providers]]\nname = \"last\"",
				"[model]\nprovider = \"aswap\"",
			},
			keep: []string{
				"[[custom_providers]]\nname = \"first\"\nbase_url = \"http://127.0.0.1:11434/v1\"",
				"[lsp]\ncommand = \"rust-analyzer\"",
			},
			gone: []string{"api_key = \"stale\"", "note = \"mine\""},
			backup: []string{
				`"base_url": "http://127.0.0.1:8787/v1"`,
				`"provider": null`,
			},
		},
		{
			name:   "headers with trailing comments",
			config: "[[custom_providers]] # endpoints\nname = \"ollama\"\nbase_url = \"http://127.0.0.1:11434/v1\"\n\n[model] # active\nprovider = \"anthropic\"\n",
			want: []string{
				"[[custom_providers]]\nname = \"aswap\"\ndialect = \"openai_compat\"",
				"[model] # active\nprovider = \"aswap\"",
			},
			keep:   []string{"[[custom_providers]] # endpoints"},
			once:   []string{"[model]"},
			backup: []string{`"provider": "\"anthropic\""`},
		},
		{
			name:   "re-setting replaces its own entry",
			config: hxExisting,
			sets: []Options{
				{BaseURL: "http://127.0.0.1:8787", Token: "tok-1"},
				{BaseURL: "http://127.0.0.1:8787", Token: "tok-2", Model: "fast"},
			},
			want: []string{
				"[[custom_providers]]\nname = \"aswap\"\ndialect = \"openai_compat\"\nbase_url = \"http://127.0.0.1:8787/v1\"\napi_key = \"tok-2\"\nmodels = [\"fast\"]",
				"model = \"fast\"",
			},
			keep: []string{"name = \"ollama\""},
			gone: []string{"api_key = \"tok-1\"", `model = "round-robin"`},
			// The backup is what the first Set found, not what the second did.
			backup: []string{`"provider": "\"anthropic\""`},
		},
		{
			name:   "--no-default only registers the provider",
			config: hxExisting,
			sets:   []Options{{BaseURL: "http://127.0.0.1:8787", Token: "tok", KeepDefault: true}},
			want:   []string{"[[custom_providers]]\nname = \"aswap\""},
			keep:   []string{"[model]\nprovider = \"anthropic\"\nmodel = \"claude-opus-5-5\"\napi_key_env = \"ANTHROPIC_API_KEY\""},
			gone:   []string{"provider = \"aswap\""},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := hxHome(t, tc.config)
			var note string
			sets := tc.sets
			if len(sets) == 0 {
				sets = []Options{{}}
			}
			for _, o := range sets {
				if o.BaseURL == "" {
					o.BaseURL = "http://127.0.0.1:8787"
					o.Token = "tok"
				}
				res, err := Set("hx", o)
				if err != nil {
					t.Fatal(err)
				}
				if res.Agent != "hx" || res.Path != path {
					t.Fatalf("result = %+v", res)
				}
				note = res.Note
			}
			got := readTextFile(t, path)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Fatalf("missing %q in:\n%s", want, got)
				}
			}
			for _, keep := range tc.keep {
				if !strings.Contains(got, keep) {
					t.Fatalf("lost %q in:\n%s", keep, got)
				}
			}
			for _, gone := range tc.gone {
				if strings.Contains(got, gone) {
					t.Fatalf("%q should be gone:\n%s", gone, got)
				}
			}
			if n := strings.Count(got, "name = \"aswap\""); n != 1 {
				t.Fatalf("aswap entry written %d times:\n%s", n, got)
			}
			for _, once := range tc.once {
				if n := strings.Count(got, once); n != 1 {
					t.Fatalf("%q appears %d times:\n%s", once, n, got)
				}
			}
			if st, err := os.Stat(path); err != nil {
				t.Fatal(err)
			} else if st.Mode().Perm() != 0o600 {
				t.Fatalf("mode = %v, want 0600", st.Mode().Perm())
			}
			b, err := os.ReadFile(filepath.Join(os.Getenv("ASWAP_HOME"), "hx-model.json"))
			if len(tc.backup) == 0 {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("backup written without touching the model: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.backup {
				if !strings.Contains(string(b), want) {
					t.Fatalf("backup missing %q:\n%s", want, b)
				}
			}
			if !strings.Contains(note, "hx-model.json") {
				t.Fatalf("note = %q", note)
			}
		})
	}
}

func TestSetHxUsesTheHelixAlias(t *testing.T) {
	path := hxHome(t, hxExisting)
	res, err := Set("helix", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Path != path || !strings.Contains(readTextFile(t, path), "name = \"aswap\"") {
		t.Fatalf("result = %+v", res)
	}
	if _, err := Unset("helix", UnsetOptions{BaseURL: "http://127.0.0.1:8787"}); err != nil {
		t.Fatal(err)
	}
}

func TestSetHxRefusesAnOddCustomProviders(t *testing.T) {
	for _, config := range []string{"custom_providers = []\n", "[custom_providers]\nname = \"x\"\n"} {
		path := hxHome(t, config)
		if _, err := Set("hx", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err == nil ||
			!strings.Contains(err.Error(), "not a [[list of tables]]") {
			t.Fatalf("config %q: err = %v", config, err)
		}
		if got := readTextFile(t, path); got != config {
			t.Fatalf("file changed despite the error:\n%s", got)
		}
	}
}

func TestSetHxRefusesAnOddModelTable(t *testing.T) {
	path := hxHome(t, "[[model]]\nprovider = \"anthropic\"\n")
	if _, err := Set("hx", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err == nil ||
		!strings.Contains(err.Error(), "not a [table]") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(readTextFile(t, path), "provider = \"anthropic\"") {
		t.Fatal("model table was rewritten despite the error")
	}
}

func TestUnsetHxRestoresThePreviousModel(t *testing.T) {
	path := hxHome(t, hxExisting)
	if _, err := Set("hx", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	res, err := Unset("hx", UnsetOptions{BaseURL: "http://127.0.0.1:8787"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Note, "previous model settings back") {
		t.Fatalf("note = %q", res.Note)
	}
	got := readTextFile(t, path)
	if got != hxExisting {
		t.Fatalf("unset did not restore the file byte for byte:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("ASWAP_HOME"), "hx-model.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup left behind: %v", err)
	}
	if res, err := Unset("hx", UnsetOptions{BaseURL: "http://127.0.0.1:8787"}); err != nil ||
		!strings.Contains(res.Note, "nothing to remove") {
		t.Fatalf("second unset = %+v, %v", res, err)
	}
}

func TestUnsetHxRestoresAnInlineKeyItCleared(t *testing.T) {
	config := "# Helix (hx) — written by `hx connect` (keep this file private; contains API key)\n[model]\nprovider = \"openai_compat\"\nmodel = \"round-robin\"\nbase_url = \"http://127.0.0.1:8787/v1\"\napi_key = \"sk-real\"\n"
	path := hxHome(t, config)
	if _, err := Set("hx", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	if got := readTextFile(t, path); strings.Contains(got, "sk-real") || !strings.Contains(got, `api_key = ""`) {
		t.Fatalf("the inline key was left in the file:\n%s", got)
	}
	res, err := Unset("hx", UnsetOptions{BaseURL: "http://127.0.0.1:8787"})
	if err != nil {
		t.Fatal(err)
	}
	if got := readTextFile(t, path); got != config {
		t.Fatalf("unset did not restore the file byte for byte:\n%s", got)
	}
	if !strings.Contains(res.Note, "previous model settings back") {
		t.Fatalf("note = %q", res.Note)
	}
}

func TestUnsetHxRemovesAConfigThatHeldOnlyAswap(t *testing.T) {
	path := hxHome(t, "")
	if _, err := Set("hx", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	res, err := Unset("hx", UnsetOptions{BaseURL: "http://127.0.0.1:8787"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Note, "removed "+path) {
		t.Fatalf("note = %q", res.Note)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("config still there: %v", err)
	}
}

func TestUnsetHxLeavesAnUnrelatedConfigAlone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config string
	}{
		{name: "no config at all"},
		{name: "an unrelated proxy", config: "[[custom_providers]]\nname = \"9router\"\nbase_url = \"http://127.0.0.1:20128/v1\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := hxHome(t, tc.config)
			res, err := Unset("hx", UnsetOptions{BaseURL: "http://127.0.0.1:8787"})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(res.Note, "does not use aswap") {
				t.Fatalf("note = %q", res.Note)
			}
			if tc.config == "" {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unset created a config: %v", err)
				}
				return
			}
			if got := readTextFile(t, path); got != tc.config {
				t.Fatalf("file was rewritten:\n%s", got)
			}
		})
	}
}

func TestUnsetHxDropsTheEntryWhenSomeoneElseTookTheModel(t *testing.T) {
	config := "# helix\n[model]\nprovider = \"openai\"\nmodel = \"gpt-5\"\n\n[[custom_providers]]\nname = \"aswap\"\nbase_url = \"http://127.0.0.1:8787/v1\"\n"
	path := hxHome(t, config)
	// A stale backup from an earlier Set must not come back once the model
	// belongs to somebody else.
	backup := filepath.Join(os.Getenv("ASWAP_HOME"), "hx-model.json")
	if err := os.WriteFile(backup, []byte(`{"base_url":"http://127.0.0.1:8787/v1","keys":{"provider":"\"x\""}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Unset("hx", UnsetOptions{BaseURL: "http://127.0.0.1:8787"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Note, "removed provider aswap; Helix keeps the model") {
		t.Fatalf("note = %q", res.Note)
	}
	got := readTextFile(t, path)
	if strings.Contains(got, "aswap") || !strings.Contains(got, "# helix") || !strings.Contains(got, "provider = \"openai\"") {
		t.Fatalf("unexpected file:\n%s", got)
	}
	if _, err := os.Stat(backup); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup left behind: %v", err)
	}
}

func TestUnsetHxAfterNoDefaultOnlyRemovesTheEntry(t *testing.T) {
	path := hxHome(t, hxExisting)
	if _, err := Set("hx", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok", KeepDefault: true}); err != nil {
		t.Fatal(err)
	}
	res, err := Unset("hx", UnsetOptions{BaseURL: "http://127.0.0.1:8787"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Note, "removed provider aswap") {
		t.Fatalf("note = %q", res.Note)
	}
	got := readTextFile(t, path)
	if strings.Contains(got, "name = \"aswap\"") {
		t.Fatalf("aswap entry survived:\n%s", got)
	}
	if !strings.Contains(got, "provider = \"anthropic\"") || !strings.Contains(got, "api_key_env = \"ANTHROPIC_API_KEY\"") {
		t.Fatalf("the model block was changed by --no-default:\n%s", got)
	}
}

func TestAgentsListsHx(t *testing.T) {
	t.Setenv("ASWAP_HX_DIR", filepath.Join("t", "hx"))
	for _, a := range Agents() {
		if a.Name != "hx" {
			continue
		}
		if want := filepath.Join("t", "hx", "config.toml"); a.Config != want {
			t.Fatalf("hx config = %q, want %q", a.Config, want)
		}
		return
	}
	t.Fatal("Agents() does not list hx")
}

func TestSetUnknownAgentMentionsHx(t *testing.T) {
	if _, err := Set("nope", Options{BaseURL: "http://127.0.0.1:8787", Token: "tok"}); err == nil ||
		!strings.Contains(err.Error(), "hx") {
		t.Fatalf("err = %v", err)
	}
}
