package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/profile"
)

// testHome points every aswap and tool directory at a temp tree, so a
// test never reads or writes the real ~/.aswap or ~/.claude.
func testHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("ASWAP_HOME", home)
	t.Setenv("ASWAP_MAIN_CLAUDE_DIR", filepath.Join(home, "claude"))
	t.Setenv("ASWAP_MAIN_CLAUDE_JSON", filepath.Join(home, ".claude.json"))
	t.Setenv("ASWAP_MAIN_CODEX_DIR", filepath.Join(home, "codex"))
	t.Setenv("ASWAP_OPENCODE_DATA_DIR", filepath.Join(home, "opencode"))
	// Claude Code keeps .claude.json next to ~/.claude; a profile setup
	// reads it, so the temp tree needs one.
	if err := os.MkdirAll(filepath.Join(home, "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestRunFlagsTakesTheProfileAndLeavesTheRestAlone(t *testing.T) {
	o, rest, err := runFlags([]string{"--model", "opus", "hi"})
	if err != nil || o.Profile != "" || strings.Join(rest, " ") != "--model opus hi" {
		t.Fatalf("o=%+v rest=%v err=%v", o, rest, err)
	}
	o, rest, err = runFlags([]string{"--profile", "work", "--", "hi"})
	if err != nil || o.Profile != "work" || strings.Join(rest, " ") != "hi" {
		t.Fatalf("o=%+v rest=%v err=%v", o, rest, err)
	}
	o, rest, err = runFlags([]string{"--profile=work", "hi"})
	if err != nil || o.Profile != "work" || strings.Join(rest, " ") != "hi" {
		t.Fatalf("o=%+v rest=%v err=%v", o, rest, err)
	}
	if _, _, err := runFlags([]string{"--profile"}); err == nil {
		t.Fatal("--profile without a name should fail")
	}
}

func TestDefaultConfigIsUsableBeforeAnyLogin(t *testing.T) {
	c := defaultConfig()
	if !c.AutoSwitch || c.ClaudeBin == "" || c.CodexBin == "" || c.OpencodeBin == "" || c.ProxyAddr == "" {
		t.Fatalf("defaults = %+v", c)
	}
	if len(c.Profiles) != 0 {
		t.Fatalf("a fresh config has no profiles until init: %+v", c.Profiles)
	}
}

func TestInitAddsMainAndKeepsWhatIsAlreadyThere(t *testing.T) {
	testHome(t)
	if err := cmdInit(); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Profiles) != 1 || c.Profiles[0].Name != "main" {
		t.Fatalf("profiles = %+v", c.Profiles)
	}
	if _, err := config.UpdateState(func(s *config.State) {
		s.Limits["main"] = config.Limit{Type: "five_hour", LimitedUntil: time.Now().Add(time.Hour)}
	}); err != nil {
		t.Fatal(err)
	}

	// A provider added alongside the login must survive a second init.
	c.Providers = []config.Provider{{Name: "mine", BaseURL: "https://mine.test/v1", APIKey: "sk-mine"}}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := cmdInit(); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "already set up") {
		t.Fatalf("second init should say it is set up, got:\n%s", out)
	}
	again, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Providers) != 1 || again.Providers[0].Name != "mine" {
		t.Fatalf("providers lost: %+v", again.Providers)
	}
	if len(again.Profiles) != 1 {
		t.Fatalf("a second init must not add another profile: %+v", again.Profiles)
	}
	if st, _ := config.UpdateState(nil); len(st.Limits) != 1 {
		t.Fatalf("init must not clear recorded limits: %+v", st.Limits)
	}
}

func TestAddStoresAProfileWithoutSigningIn(t *testing.T) {
	testHome(t)
	cfg := defaultConfig()
	if err := cmdAdd(cfg, []string{"work", "--no-login"}); err != nil {
		t.Fatal(err)
	}
	got, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Profiles) != 1 {
		t.Fatalf("profiles = %+v", got.Profiles)
	}
	p := got.Profiles[0]
	if p.Name != "work" || p.Kind() != config.Claude {
		t.Fatalf("profile = %+v", p)
	}
	if p.Dir != filepath.Join(config.Home(), "profiles", "work") {
		t.Fatalf("dir = %q, want a new folder under aswap home", p.Dir)
	}
	if err := cmdAdd(got, []string{"work", "--no-login"}); err == nil {
		t.Fatal("a duplicate profile should be refused")
	}
}

func TestAddUsesAnExistingDirectoryWithoutSigningIn(t *testing.T) {
	home := testHome(t)
	dir := filepath.Join(home, "existing-claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig()
	out := captureStdout(t, func() {
		if err := cmdAdd(cfg, []string{"old", "--dir", dir}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "Using the existing claude directory") || !strings.Contains(out, "Sign in later with: aswap login old") {
		t.Fatalf("output:\n%s", out)
	}
	got, _ := config.Load()
	if got.Profiles[0].Dir != dir {
		t.Fatalf("dir = %q, want %q", got.Profiles[0].Dir, dir)
	}
}

func TestAddRefusesWhatItCannotUse(t *testing.T) {
	testHome(t)
	cases := map[string][]string{
		"no name":         {},
		"bad name":        {"Work!", "--no-login"},
		"unknown tool":    {"x", "--provider", "pi", "--no-login"},
		"unknown option":  {"x", "--nope"},
		"option no value": {"x", "--dir"},
		"opencode alone":  {"x", "--provider", "opencode"},
	}
	for name, args := range cases {
		cfg := defaultConfig()
		if err := cmdAdd(cfg, args); err == nil {
			t.Errorf("%s: accepted %v", name, args)
		}
	}
}

func TestAddAnOpencodeAccountIsStoredAsItsNames(t *testing.T) {
	home := testHome(t)
	// `aswap add` makes the account active, which shells out to opencode.
	fakeBin := filepath.Join(home, "fake-opencode")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig()
	cfg.OpencodeBin = fakeBin
	if err := cmdAdd(cfg, []string{"work", "--provider", "opencode",
		"--integration", "opencode", "--credential", "Work"}); err != nil {
		t.Fatal(err)
	}
	got, _ := config.Load()
	p := got.Profiles[0]
	if p.Kind() != config.Opencode || p.Dir != "" || p.Integration != "opencode" || p.Credential != "Work" {
		t.Fatalf("profile = %+v", p)
	}
	if p.StateKey() != "opencode:work" {
		t.Fatalf("state key = %q", p.StateKey())
	}
}

func TestResetClearsOneProfileOrAll(t *testing.T) {
	testHome(t)
	cfg := &config.Config{Profiles: []config.Profile{{Name: "main"}, {Name: "work", Dir: "/w"}}}
	seed := func() {
		if _, err := config.UpdateState(func(s *config.State) {
			s.Limits["main"] = config.Limit{LimitedUntil: time.Now().Add(time.Hour)}
			s.Limits["work"] = config.Limit{LimitedUntil: time.Now().Add(time.Hour)}
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed()
	if err := cmdReset(cfg, []string{"main"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := config.UpdateState(nil); len(st.Limits) != 1 || st.Limits["work"].LimitedUntil.IsZero() {
		t.Fatalf("limits = %+v, want only work left", st.Limits)
	}
	if err := cmdReset(cfg, nil); err != nil {
		t.Fatal(err)
	}
	if st, _ := config.UpdateState(nil); len(st.Limits) != 0 {
		t.Fatalf("limits = %+v, want all cleared", st.Limits)
	}
	if err := cmdReset(cfg, []string{"missing"}); err == nil {
		t.Fatal("an unknown profile should fail")
	}
}

func TestEnvPrintsTheRightExportLine(t *testing.T) {
	testHome(t)
	cfg := &config.Config{Profiles: []config.Profile{
		{Name: "main"},
		{Name: "work", Dir: "/p/work"},
		{Name: "oc", Provider: config.Opencode, Integration: "opencode", Credential: "Work"},
	}}
	out := captureStdout(t, func() {
		if err := cmdEnv(cfg, []string{"work"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, `export CLAUDE_CONFIG_DIR="/p/work"`) {
		t.Fatalf("work: %s", out)
	}
	out = captureStdout(t, func() {
		if err := cmdEnv(cfg, []string{"main"}); err != nil {
			t.Fatal(err)
		}
	})
	if strings.TrimSpace(out) != "unset CLAUDE_CONFIG_DIR" {
		t.Fatalf("main: %s", out)
	}
	out = captureStdout(t, func() {
		if err := cmdEnv(cfg, []string{"oc"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "opencode auth switch") {
		t.Fatalf("opencode: %s", out)
	}
	if err := cmdEnv(cfg, nil); err == nil {
		t.Fatal("no name should fail")
	}
	if err := cmdEnv(cfg, []string{"missing"}); err == nil {
		t.Fatal("an unknown profile should fail")
	}
}

func TestRemoveDropsTheProfileAndKeepsItsFolder(t *testing.T) {
	testHome(t)
	cfg := &config.Config{Profiles: []config.Profile{
		{Name: "main"},
		{Name: "work", Dir: "/p/work"},
	}}
	out := captureStdout(t, func() {
		if err := cmdRemove(cfg, []string{"work"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "Removed work") || !strings.Contains(out, "folder /p/work is kept") {
		t.Fatalf("output: %s", out)
	}
	if len(cfg.Profiles) != 1 || cfg.Profiles[0].Name != "main" {
		t.Fatalf("profiles = %+v", cfg.Profiles)
	}
	if err := cmdRemove(cfg, []string{"work"}); err == nil {
		t.Fatal("a second remove should fail")
	}
	if err := cmdRemove(cfg, nil); err == nil {
		t.Fatal("no name should fail")
	}
}

func TestStatusOfflineListsEveryProfileWithoutNetwork(t *testing.T) {
	testHome(t)
	cfg := &config.Config{Profiles: []config.Profile{
		{Name: "work", Provider: config.Opencode, Integration: "opencode", Credential: "Work"},
	}}
	if _, err := config.UpdateState(func(s *config.State) {
		s.Limits[cfg.Profiles[0].StateKey()] = config.Limit{Type: "five_hour", LimitedUntil: time.Now().Add(time.Hour)}
	}); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := cmdStatus(cfg, []string{"--offline"}); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{"PROFILE", "work", "opencode", "five_hour until", "token check skipped"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status output missing %q:\n%s", want, out)
		}
	}
	if err := cmdStatus(cfg, []string{"--bogus"}); err == nil {
		t.Fatal("an unknown flag should fail")
	}
	out = captureStdout(t, func() {
		if err := cmdStatus(cfg, []string{"--help"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "aswap status") {
		t.Fatalf("help: %s", out)
	}
}

func TestStatusSaysWhenAutoSwitchIsOff(t *testing.T) {
	testHome(t)
	cfg := &config.Config{Profiles: []config.Profile{{Name: "x", Provider: config.Opencode,
		Integration: "i", Credential: "c"}}}
	out := captureStdout(t, func() {
		if err := cmdStatus(cfg, []string{"--offline"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "auto_switch is off") {
		t.Fatalf("output:\n%s", out)
	}
}

func TestTokenStatesWithoutAClaudeProfileNeedsNoLogin(t *testing.T) {
	testHome(t)
	states, expired := tokenStates(&config.Config{Profiles: []config.Profile{
		{Name: "oc", Provider: config.Opencode},
	}}, true, false)
	if len(states) != 0 || expired {
		t.Fatalf("states = %v expired = %v", states, expired)
	}
}

func TestOrDefault(t *testing.T) {
	if orDefault("", "-") != "-" || orDefault("pro", "-") != "pro" {
		t.Fatal("orDefault")
	}
}

func TestProxyURL(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:8787":  "http://127.0.0.1:8787",
		"0.0.0.0:8787":    "http://127.0.0.1:8787",
		":8787":           "http://127.0.0.1:8787",
		"[::]:8787":       "http://127.0.0.1:8787",
		"http://x/y/":     "http://x/y",
		"https://x:9000/": "https://x:9000",
		"nonsense":        "http://nonsense",
	}
	for in, want := range cases {
		if got := proxyURL(in); got != want {
			t.Errorf("proxyURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClaudeDirsIncludesTheDefaultAndEveryClaudeProfile(t *testing.T) {
	home := testHome(t)
	cfg := &config.Config{Profiles: []config.Profile{
		{Name: "main"},
		{Name: "work", Dir: "/p/work"},
		{Name: "oc", Provider: config.Opencode},
	}}
	got := claudeDirs(cfg)
	if len(got) != 2 || got[0] != filepath.Join(home, "claude") || got[1] != "/p/work" {
		t.Fatalf("dirs = %v", got)
	}
}

func TestSetWithoutAnAgentPrintsTheList(t *testing.T) {
	testHome(t)
	cfg := defaultConfig()
	out := captureStdout(t, func() {
		rc, err := cmdSet(cfg, nil)
		if rc != 0 || err != nil {
			t.Fatalf("rc=%d err=%v", rc, err)
		}
	})
	for _, want := range []string{"usage: aswap set", "Current files:", "claude", "codex", "opencode", "pi", "hermes", "hx"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
}

func TestSetAndUnsetHelixThroughTheAlias(t *testing.T) {
	home := testHome(t)
	hxDir := t.TempDir()
	t.Setenv("ASWAP_HX_DIR", hxDir)
	t.Setenv("HX_HOME", "")
	t.Setenv("ASWAP_PROXY_TOKEN", "cli-token")
	cfg := defaultConfig()
	path := filepath.Join(hxDir, "config.toml")
	out := captureStdout(t, func() {
		if rc, err := cmdSet(cfg, []string{"helix", "--model", "fast"}); rc != 0 || err != nil {
			t.Fatalf("set helix: rc=%d err=%v", rc, err)
		}
	})
	if !strings.Contains(out, path) {
		t.Fatalf("set output: %s", out)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{
		"[[custom_providers]]\nname = \"aswap\"",
		`api_key = "cli-token"`,
		"models = [\"fast\"]",
		"[model]\nprovider = \"aswap\"\nmodel = \"fast\"",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("config missing %q:\n%s", want, got)
		}
	}
	out = captureStdout(t, func() {
		if rc, err := cmdUnset(cfg, []string{"helix"}); rc != 0 || err != nil {
			t.Fatalf("unset helix: rc=%d err=%v", rc, err)
		}
	})
	if !strings.Contains(out, "aswap unset hx") {
		t.Fatalf("unset output: %s", out)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("config still exists after unset: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(home, "hx-model.json")); !os.IsNotExist(err) {
		t.Fatalf("backup still exists (%s): %v", b, err)
	}
}

func TestUnsetWithNoAgentExplainsItself(t *testing.T) {
	testHome(t)
	cfg := defaultConfig()
	out := captureStdout(t, func() {
		rc, err := cmdUnset(cfg, nil)
		if rc != 0 || err != nil {
			t.Fatalf("rc=%d err=%v", rc, err)
		}
	})
	if !strings.Contains(out, "usage: aswap unset") {
		t.Fatalf("output: %s", out)
	}
	if rc, err := cmdUnset(cfg, []string{"--nope"}); err == nil || rc == 0 {
		t.Fatalf("rc=%d err=%v, want a refusal", rc, err)
	}
	out = captureStdout(t, func() {
		if rc, err := cmdUnset(cfg, []string{"--help"}); rc != 0 || err != nil {
			t.Fatalf("rc=%d err=%v", rc, err)
		}
	})
	if !strings.Contains(out, "usage: aswap unset") {
		t.Fatalf("help: %s", out)
	}
}

func TestDispatchHandlesLocalCommandsWithoutAConfig(t *testing.T) {
	testHome(t)
	t.Setenv("ASWAP_NO_UPDATE_CHECK", "1")
	out := captureStdout(t, func() {
		if rc, err := dispatch("help", nil); rc != 0 || err != nil {
			t.Fatalf("help: rc=%d err=%v", rc, err)
		}
	})
	if !strings.Contains(out, "aswap") {
		t.Fatalf("help output: %s", out)
	}
	out = captureStdout(t, func() {
		if rc, err := dispatch("version", nil); rc != 0 || err != nil {
			t.Fatalf("version: rc=%d err=%v", rc, err)
		}
	})
	if !strings.Contains(out, "aswap") {
		t.Fatalf("version output: %s", out)
	}
	if rc, err := dispatch("nonsense", nil); err == nil || rc == 0 {
		t.Fatalf("rc=%d err=%v, want an unknown-command failure", rc, err)
	}
	// A command that needs a profile says so instead of panicking.
	if rc, err := dispatch("status", nil); err == nil || rc == 0 {
		t.Fatalf("status without config: rc=%d err=%v", rc, err)
	}
}

func TestDispatchProviderWorksWithoutASetUp(t *testing.T) {
	testHome(t)
	out := captureStdout(t, func() {
		if rc, err := dispatch("provider", []string{"add", "mine",
			"--url", "https://mine.test/v1", "--key", "sk-mine-1234", "--models", "mine-*"}); rc != 0 || err != nil {
			t.Fatalf("rc=%d err=%v", rc, err)
		}
	})
	if !strings.Contains(out, "provider added: mine") {
		t.Fatalf("output: %s", out)
	}
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Providers) != 1 || c.Providers[0].APIKey != "sk-mine-1234" {
		t.Fatalf("providers = %+v", c.Providers)
	}
	if !c.AutoSwitch {
		t.Fatal("the config written for a provider should have usable defaults")
	}
}

func TestSyncWithoutProfilesDoesNothing(t *testing.T) {
	testHome(t)
	out := captureStdout(t, func() {
		if err := cmdSync(defaultConfig()); err != nil {
			t.Fatal(err)
		}
	})
	if strings.TrimSpace(out) != "" {
		t.Fatalf("output: %s", out)
	}
}

func TestServeRejectsBadFlagsAndReportsWhatIsRunning(t *testing.T) {
	testHome(t)
	cfg := defaultConfig()
	if rc, err := cmdServe(cfg, []string{"--addr"}); err == nil || rc == 0 {
		t.Fatalf("rc=%d err=%v, want --addr to need a value", rc, err)
	}
	if rc, err := cmdServe(cfg, []string{"--bogus"}); err == nil || rc == 0 {
		t.Fatalf("rc=%d err=%v, want an unknown option to fail", rc, err)
	}
	out := captureStdout(t, func() {
		if rc, err := cmdServe(cfg, []string{"--help"}); rc != 0 || err != nil {
			t.Fatalf("rc=%d err=%v", rc, err)
		}
	})
	if !strings.Contains(out, "--daemon") {
		t.Fatalf("help: %s", out)
	}
	out = captureStdout(t, func() {
		if rc, err := cmdServe(cfg, []string{"--status"}); rc != 0 || err != nil {
			t.Fatalf("status: rc=%d err=%v", rc, err)
		}
	})
	if !strings.Contains(out, "not running") {
		t.Fatalf("status: %s", out)
	}
	out = captureStdout(t, func() {
		if rc, err := cmdServe(cfg, []string{"--stop"}); rc != 0 || err != nil {
			t.Fatalf("stop: rc=%d err=%v", rc, err)
		}
	})
	if !strings.Contains(out, "not running") {
		t.Fatalf("stop: %s", out)
	}
}

func TestServeShowKeyCreatesAndPrintsTheClientToken(t *testing.T) {
	home := testHome(t)
	t.Setenv("ASWAP_PROXY_TOKEN", "")
	cfg := defaultConfig()
	show := func() string {
		t.Helper()
		var out string
		out = captureStdout(t, func() {
			if rc, err := cmdServe(cfg, []string{"--show-key"}); rc != 0 || err != nil {
				t.Fatalf("show-key: rc=%d err=%v", rc, err)
			}
		})
		return strings.TrimSpace(out)
	}
	token := show()
	if token == "" || strings.Contains(token, "\n") {
		t.Fatalf("token = %q, want a single line", token)
	}
	b, err := os.ReadFile(filepath.Join(home, "proxy_token"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(b)); got != token {
		t.Fatalf("stored token = %q, printed %q", got, token)
	}
	if again := show(); again != token {
		t.Fatalf("second show-key = %q, want %q", again, token)
	}

	// The env override is the key the server actually accepts.
	t.Setenv("ASWAP_PROXY_TOKEN", "env-client-key")
	if got := show(); got != "env-client-key" {
		t.Fatalf("show-key with env = %q", got)
	}
}

func TestDaemonStatusRemovesAStalePIDFile(t *testing.T) {
	testHome(t)
	if err := writeDaemon(daemonInfo{PID: 1 << 22, Addr: "127.0.0.1:1", Started: time.Now().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, daemonStatus)
	if !strings.Contains(out, "stale pid file") {
		t.Fatalf("output: %s", out)
	}
	if _, ok := readDaemon(); ok {
		t.Fatal("the stale pid file should be gone")
	}
}

func TestTailLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serve.log")
	if got := tailLines(path, 3); got != "" {
		t.Fatalf("missing file = %q", got)
	}
	if err := os.WriteFile(path, []byte("one\ntwo\nthree\nfour\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := tailLines(path, 2); got != "three\nfour" {
		t.Fatalf("tail = %q", got)
	}
	if got := tailLines(path, 10); got != "one\ntwo\nthree\nfour" {
		t.Fatalf("tail = %q", got)
	}
}

func TestUpdateRejectsAnUnknownFlagBeforeTouchingTheNetwork(t *testing.T) {
	if rc, err := cmdUpdate(&config.Config{}, []string{"--bogus"}); err == nil || rc == 0 {
		t.Fatalf("rc=%d err=%v", rc, err)
	}
}

func TestLoginRefusesAnUnknownProfile(t *testing.T) {
	testHome(t)
	if err := cmdLogin(&config.Config{}, nil); err == nil {
		t.Fatal("no name should fail")
	}
	if err := cmdLogin(&config.Config{}, []string{"missing"}); err == nil {
		t.Fatal("an unknown profile should fail")
	}
}

func fakeTool(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-tool")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoginForCodexRunsTheToolsOwnLogin(t *testing.T) {
	testHome(t)
	bin := fakeTool(t, `if [ "$2" = "status" ]; then echo "Logged in as bill@example.com"; else echo "signing in"; fi
exit 0`)
	cfg := &config.Config{CodexBin: bin, Profiles: []config.Profile{
		{Name: "work", Provider: config.Codex, Dir: t.TempDir()},
	}}
	out := captureStdout(t, func() {
		if err := cmdLogin(cfg, []string{"codex/work"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "Signing in on profile codex/work") {
		t.Fatalf("output: %s", out)
	}
}

func TestWarnSameAccountFlagsTwoProfilesOnOneLogin(t *testing.T) {
	testHome(t)
	bin := fakeTool(t, `echo '{"loggedIn":true,"email":"same@example.com","authMethod":"claude.ai","subscriptionType":"pro"}'`)
	cfg := &config.Config{ClaudeBin: bin, Profiles: []config.Profile{
		{Name: "main"},
		{Name: "work", Dir: t.TempDir()},
	}}
	a, err := profile.AuthStatus(cfg.ClaudeBin, cfg.Profiles[1])
	if err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() { warnSameAccount(cfg, cfg.Profiles[1], a) })
	if !strings.Contains(out, "same account as main") {
		t.Fatalf("output: %s", out)
	}
}

func TestWithEmail(t *testing.T) {
	if got := withEmail(""); got != "" {
		t.Fatalf("withEmail(\"\") = %q", got)
	}
	if got := withEmail("a@b"); got != " as a@b" {
		t.Fatalf("withEmail = %q", got)
	}
}

func TestResolverForCountsAStoredProviderKey(t *testing.T) {
	testHome(t)
	cfg := &config.Config{Providers: []config.Provider{{
		Name: "mine", Type: config.APIOpenAI, BaseURL: "https://mine.test/v1",
		APIKey: "sk-mine", Models: []string{"mine-*"}, DefaultModel: "mine-1",
	}}}
	r := resolverFor(cfg)
	if len(r.Aliases()) == 0 {
		t.Fatalf("a provider with a stored key should give the alias a target: %s", r.NoKeyMessage())
	}
	targets, ok := r.AliasTargets("round-robin")
	if !ok || !strings.Contains(strings.Join(targets, " "), "mine/mine-1") {
		t.Fatalf("round-robin targets = %v, %v", targets, ok)
	}
	if msg := r.NoKeyMessage(); msg != "" {
		t.Fatalf("the alias has targets, so there is nothing to explain: %s", msg)
	}
}

func TestPrintNoticeGoesToStderr(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	printNotice("hello")
	w.Close()
	os.Stderr = old
	var b strings.Builder
	buf := make([]byte, 64)
	n, _ := r.Read(buf)
	b.Write(buf[:n])
	if strings.TrimSpace(b.String()) != "hello" {
		t.Fatalf("stderr = %q", b.String())
	}
}
