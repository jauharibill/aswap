// Command aswap runs Claude Code on several of your own Claude accounts
// and moves a session to the next account when one hits its usage limit.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/jauharibill/aswap/internal/agentset"
	"github.com/jauharibill/aswap/internal/claudeoauth"
	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/profile"
	"github.com/jauharibill/aswap/internal/provider"
	"github.com/jauharibill/aswap/internal/proxy"
	"github.com/jauharibill/aswap/internal/run"
	"github.com/jauharibill/aswap/internal/telemetry"
	"github.com/jauharibill/aswap/internal/update"
	"github.com/jauharibill/aswap/internal/webui"

	// The adapters register themselves with the provider package.
	_ "github.com/jauharibill/aswap/internal/provider/claude"
	_ "github.com/jauharibill/aswap/internal/provider/codex"
	_ "github.com/jauharibill/aswap/internal/provider/opencode"
)

// version is set at release build time (-ldflags "-X main.version=vX.Y.Z").
// Without it, the version from `go install …@vX.Y.Z` is used, or "dev".
var version string

const usage = `aswap — run Claude Code, Codex CLI or OpenCode across your own accounts

  aswap init                 set up ~/.aswap with your current login as profile "main"
  aswap add <name> [--provider claude|codex|opencode]
                             add an account and sign in
  aswap login <name>         sign in (again) on a profile
  aswap status [--offline|--refresh]
                             accounts, who is signed in, whether each
                             Claude Code token still works, known limits
  aswap run [--profile P] [claude args…]
                             start claude on the first account with usage left;
                             on a usage limit, resume the session on the next one
  aswap codex    [--profile P] [codex args…]     the same for the Codex CLI
  aswap opencode [--profile P] [opencode args…]  the same for OpenCode
  aswap serve [--addr 127.0.0.1:8787] [--verbose] [--daemon|--restart]
                             local proxy for OpenAI- and Anthropic-style
                             API clients, routed to your providers; a
                             setup page is served on the same port
  aswap serve --status       is the proxy up, its pid, url, health, autostart
  aswap serve --autostart on|off
                             start the proxy at every login (macOS)
  aswap set <agent> [--addr URL] [--token TOKEN] [--model NAME]
                             point claude, codex, opencode or pi at the proxy
  aswap unset <agent> [--all] remove aswap's provider from that agent, so it
                             goes back to its own default model
  aswap provider connect [provider]
                             pick a provider from the catalog OpenCode uses,
                             paste the key, choose the default model
  aswap provider add <name> --url URL --key KEY [--models LIST]
                             keep an API key for aswap serve in aswap's config
  aswap provider models <name>  model names that provider serves
  aswap provider list        upstreams the proxy would call, and their keys
  aswap provider remove <name>
                             drop a provider you added
  aswap sync                 re-link shared files and copy settings into every profile
  aswap reset [name]         forget recorded limits (all, or one profile)
  aswap env <name>           print the export line to use a profile by hand
  aswap remove <name>        drop a profile from the list (its folder is kept)
  aswap version              print the version and check for a newer release
  aswap update [--check]     install the newest release the way aswap was installed
                             (Homebrew, go install or release binary); --check only checks
  aswap telemetry on|off|status
                             anonymous usage pings (on by default): version,
                             platform and a random install id, nothing else

A profile of another tool is written "codex/work" where a name is ambiguous.
For OpenCode, add an account that "opencode auth list" already shows:
  aswap add work --provider opencode --integration opencode --credential "Work"

Every run checks GitHub for a newer release without delaying the tool.
Turn it off with ASWAP_NO_UPDATE_CHECK=1.

Tip: alias claude='aswap run'
`

func main() {
	update.SetLDVersion(version)
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(2)
	}

	code, err := dispatch(os.Args[1], os.Args[2:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "aswap:", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func dispatch(cmd string, args []string) (int, error) {
	switch cmd {
	case "init":
		return 0, cmdInit()
	case "version", "--version", "-v":
		return 0, cmdVersion()
	case "help", "-h", "--help":
		fmt.Print(usage)
		return 0, nil
	}
	cfg, err := config.Load()
	if err != nil {
		switch cmd {
		case "serve", "proxy", "set", "connect", "unset", "disconnect", "provider", "providers", "telemetry", "update", "upgrade", "self-update":
			cfg = defaultConfig()
		default:
			return 1, err
		}
	}
	switch cmd {
	case "add":
		return 0, cmdAdd(cfg, args)
	case "login":
		return 0, cmdLogin(cfg, args)
	case "status", "list", "ls":
		return 0, cmdStatus(cfg, args)
	case "run", "claude", "codex", "opencode":
		opts, rest, err := runFlags(args)
		if err != nil {
			return 2, err
		}
		if cmd == "run" {
			cmd = config.Claude
		}
		opts.Kind = cmd
		telemetry.Ping(cfg, "run")
		upd := update.Start(printNotice)
		code, err := run.Run(cfg, opts, rest)
		upd.Finish(printNotice, 2*time.Second)
		return code, err
	case "sync":
		return 0, cmdSync(cfg)
	case "serve", "proxy":
		return cmdServe(cfg, args)
	case "set", "connect":
		return cmdSet(cfg, args)
	case "unset", "disconnect":
		return cmdUnset(cfg, args)
	case "provider", "providers":
		return cmdProvider(cfg, args)
	case "telemetry":
		return cmdTelemetry(cfg, args)
	case "update", "upgrade", "self-update":
		return cmdUpdate(cfg, args)
	case "reset":
		return 0, cmdReset(cfg, args)
	case "env":
		return 0, cmdEnv(cfg, args)
	case "remove", "rm":
		return 0, cmdRemove(cfg, args)
	}
	fmt.Fprint(os.Stderr, usage)
	return 2, fmt.Errorf("unknown command %q", cmd)
}

func printNotice(s string) { fmt.Fprintln(os.Stderr, s) }

// versionOrDev names the running build for the setup UI: the release
// version when one was linked in, "dev" for a local build.
func versionOrDev() string {
	if version == "" {
		return "dev"
	}
	return version
}

func cmdVersion() error {
	cur := update.Current()
	fmt.Println("aswap", cur)
	if os.Getenv("ASWAP_NO_UPDATE_CHECK") != "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := update.Check(ctx)
	switch {
	case err != nil:
		fmt.Println("could not check for a newer release:", err)
	case update.Newer(cur, s.Latest):
		fmt.Println(update.Notice(s.Latest))
	case cur == "dev":
		fmt.Println("latest release:", s.Latest, "(this is a local build; aswap update installs the release)")
	default:
		fmt.Println("up to date (latest release:", s.Latest+")")
	}
	return nil
}

func cmdUpdate(cfg *config.Config, args []string) (int, error) {
	checkOnly := false
	for _, a := range args {
		switch a {
		case "--check", "-n":
			checkOnly = true
		default:
			return 2, fmt.Errorf("usage: aswap update [--check]")
		}
	}
	telemetry.Ping(cfg, "update")
	cur := update.Current()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	s, err := update.Check(ctx)
	if err != nil {
		return 1, fmt.Errorf("could not check for a newer release: %w", err)
	}
	// A "dev" build has no version to compare; asked to update, it is
	// replaced by the latest release.
	if cur != "dev" && !update.Newer(cur, s.Latest) {
		fmt.Printf("aswap %s is up to date (latest release: %s).\n", cur, s.Latest)
		return 0, nil
	}
	plan := update.Detect()
	if plan.Method == update.Unknown {
		fmt.Printf("aswap %s is available (you have %s).\n", s.Latest, cur)
		return 1, errors.New(plan.Reason)
	}
	how := "Installed with " + plan.Method.String()
	if plan.Local {
		how = "Local build, replaced by the release binary"
	}
	fmt.Printf("aswap %s is available (you have %s).\n%s: %s\n", s.Latest, cur, how, plan.Command(s.Latest))
	if checkOnly || plan.Method == update.Apt {
		if plan.Method == update.Apt {
			fmt.Println("apt owns this file; the command above upgrades it.")
			return 0, nil
		}
		fmt.Println("Run `aswap update` to install it.")
		return 0, nil
	}
	res, err := update.Install(ctx, plan, s.Latest)
	if err != nil {
		return 1, err
	}
	fmt.Printf("Updated to %s (%s).\n", res.Version, res.Exe)
	return 0, nil
}

const serveUsage = `usage: aswap serve [--addr 127.0.0.1:8787] [--verbose] [--no-token]
       aswap serve --daemon | --stop | --status | --restart | --show-key
       aswap serve --autostart on|off|status [--addr host:port]

Serves the OpenAI (/v1/chat/completions) and Anthropic (/v1/messages)
APIs locally and forwards each request to the provider that owns the
model. Keys come from the environment or from "providers" in aswap's
config.json; keys sent by the client are never forwarded upstream.

Run it in the background with --daemon: it writes ~/.aswap/serve.pid,
logs to ~/.aswap/serve.log and keeps running when the terminal closes.
--status says whether it is up, --stop shuts it down, --restart does both
so a changed config or a new provider is picked up.

--autostart on (macOS) installs a LaunchAgent that runs "aswap serve
--daemon" at every login, so the proxy is up after a restart; --addr,
--verbose and --no-token given with it are passed on. --autostart off
removes it, --autostart status (or --status) says whether it is set.

A client token is generated at first run and kept in
~/.aswap/proxy_token. --show-key prints it on stdout (creating it if
needed) and exits, so scripts can use $(aswap serve --show-key). Override
it with ASWAP_PROXY_TOKEN, or disable the check with --no-token (only
sensible on a machine only you use). The same token is the password of
the setup web UI served on the same port:
open http://127.0.0.1:8787/ in a browser while serve is running to list
and edit providers, aliases and settings.

Point an agent at this proxy without exporting anything:
  aswap set claude | codex | opencode | pi

Subscriptions work too: the built-in "claude" provider reuses the Claude
Code login already on this machine, refreshing it as needed, and rotates
across every Claude Code profile under ~/.aswap/profiles when one is rate
limited. API keys still work and are used for the other providers.

The model name "round-robin" is built in and works in two tiers:
  1. subscription  Claude Code logins, rotated per request
  2. api key       providers with a key, rotated per request
Every request starts on the subscription tier and only falls back to an
API key when the logins fail or are rate limited. A limited login is
skipped until the reset it announced, so the fallback costs no extra
round trip. Move a provider with --priority on "aswap provider add"
(lower is tried first). A request without a model also uses
"round-robin". Add your own lists with "proxy_aliases" in config.json.

  Claude Code:   ANTHROPIC_BASE_URL=http://127.0.0.1:8787
                 ANTHROPIC_AUTH_TOKEN=<token>
                 ANTHROPIC_MODEL=round-robin
  OpenAI SDK:    OPENAI_BASE_URL=http://127.0.0.1:8787/v1
                 OPENAI_API_KEY=<token>
  Codex CLI:     [model_providers.aswap] base_url=…/v1, env_key=ASWAP_PROXY_TOKEN`

// showServeKey prints the client token the proxy accepts, creating it on
// first use like serve does. Only the token goes to stdout so scripts can
// capture it with $(aswap serve --show-key).
func showServeKey() (int, error) {
	if token := os.Getenv("ASWAP_PROXY_TOKEN"); token != "" {
		fmt.Println(token)
		return 0, nil
	}
	token, err := proxy.LoadOrCreateToken(config.Home())
	if err != nil {
		return 1, err
	}
	fmt.Println(token)
	return 0, nil
}

func cmdServe(cfg *config.Config, args []string) (int, error) {
	addr := cfg.ProxyAddr
	if addr == "" {
		addr = "127.0.0.1:8787"
	}
	verbose := false
	noToken := false
	daemon := false
	restart := false
	addrGiven := false
	autostart, autostartAction := false, ""
	var childArgs []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--autostart":
			autostart = true
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				autostartAction = args[i+1]
				i++
			}
		case strings.HasPrefix(a, "--autostart="):
			autostart, autostartAction = true, strings.TrimPrefix(a, "--autostart=")
		case a == "--addr":
			if i+1 >= len(args) {
				return 2, errors.New("--addr needs host:port")
			}
			addr = args[i+1]
			i++
			addrGiven = true
			childArgs = append(childArgs, "--addr", addr)
		case strings.HasPrefix(a, "--addr="):
			addr = strings.TrimPrefix(a, "--addr=")
			addrGiven = true
			childArgs = append(childArgs, "--addr", addr)
		case a == "--verbose", a == "-v":
			verbose = true
			childArgs = append(childArgs, "--verbose")
		case a == "--no-token":
			noToken = true
			childArgs = append(childArgs, "--no-token")
		case a == "--daemon", a == "-d":
			daemon = true
		case a == "--restart":
			restart = true
		case a == "--stop":
			return 0, stopDaemonFn()
		case a == "--status":
			daemonStatus()
			return 0, nil
		case a == "--show-key":
			return showServeKey()
		case a == "--help", a == "-h":
			fmt.Println(serveUsage)
			return 0, nil
		default:
			return 2, fmt.Errorf("unknown option %q\n%s", a, serveUsage)
		}
	}
	if autostart {
		return cmdAutostart(autostartAction, childArgs)
	}
	label := "serve --daemon"
	if restart {
		daemon, label = true, "serve --restart"
		// Come back where the running one was, unless told otherwise.
		if d, ok := readDaemon(); ok && !addrGiven && d.Addr != "" {
			addr = d.Addr
			childArgs = append([]string{"--addr", addr}, childArgs...)
		}
		if err := stopDaemonFn(); err != nil {
			return 1, fmt.Errorf("%s: %w", label, err)
		}
	}
	if daemon {
		pid, err := startDaemonFn(addr, childArgs)
		if err != nil {
			return 1, fmt.Errorf("%s: %w", label, err)
		}
		fmt.Printf("aswap serve: started in the background\n  pid    %d\n  url    http://%s\n  log    %s\n  stop    aswap serve --stop\n  restart aswap serve --restart\n  status  aswap serve --status\n",
			pid, addr, shortenHomePath(logPath()))
		return 0, nil
	}
	defer removeDaemonOnExit()
	srv := proxy.NewServer(cfg.Providers, func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "aswap serve: "+format+"\n", a...)
	})
	srv.Verbose = verbose
	srv.Resolver.SetAliases(cfg.ProxyAliases)
	srv.SetClaudeDirs(claudeDirs(cfg))

	token := os.Getenv("ASWAP_PROXY_TOKEN")
	tokenSource := "ASWAP_PROXY_TOKEN"
	if token == "" && !noToken {
		t, err := proxy.LoadOrCreateToken(config.Home())
		if err != nil {
			return 1, err
		}
		token = t
		tokenSource = proxy.TokenPath(config.Home())
	}
	srv.Token = token

	// The setup UI lives on the same port. Its password is the same
	// generated token clients use, so there is one secret to know.
	ui := webui.New(token, addr, versionOrDev())
	ui.ClaudeDirs = claudeDirs(cfg)
	if os.Getenv(daemonEnv) == "1" {
		ui.Restart = restartServeFromWeb
	}
	srv.Web = ui

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	// Listen and serve before the banner: building it checks every Claude
	// login over the network, which can take longer than `serve --daemon`
	// waits for /healthz.
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return 1, err
	}
	served := make(chan error, 1)
	go func() { served <- srv.ServeListener(ctx, ln) }()

	tokenLine := "disabled (--no-token): any client on this machine can use the proxy"
	if token != "" {
		tokenLine = token + "   (stored in " + tokenSource + ")"
	}
	uiLine := "http://" + addr + "/   (password: the client token above)"
	if token == "" {
		uiLine = "http://" + addr + "/   (no password: --no-token)"
	}
	fmt.Printf(`aswap proxy on http://%s
client token: %s
web setup UI: %s

Claude Code (Anthropic API):
  export ANTHROPIC_BASE_URL=http://%s
  export ANTHROPIC_AUTH_TOKEN=%s
  export ANTHROPIC_MODEL=round-robin        # or qwen/qwen3-max, claude-…

OpenAI-compatible clients (SDK, OpenCode, Aider, Cline):
  OPENAI_BASE_URL=http://%s/v1
  OPENAI_API_KEY=%s

Codex CLI (~/.codex/config.toml, Responses API only):
  [model_providers.aswap]
  name = "aswap"
  base_url = "http://%s/v1"
  env_key = "ASWAP_PROXY_TOKEN"
  wire_api = "responses"

Providers (name, dialect, base URL, keys):
%s
Only configured credentials are used: API keys from the environment and
the Claude Code login on this machine ("claude" provider). Credentials
sent by a client are never forwarded upstream. Point an agent at it with:
aswap set claude|codex|opencode|pi

The web setup UI lists the providers and Claude logins this proxy uses,
and adds, edits or removes providers, aliases and settings in the same
config.json the CLI edits. Restart from the UI (or with "aswap serve
--restart") for a change to take effect.
`, addr, tokenLine, uiLine, addr, token, addr, token, addr, srv.Summary(ctx))
	return 0, <-served
}

func runFlags(args []string) (run.Options, []string, error) {
	var o run.Options
	for len(args) > 0 {
		switch a := args[0]; {
		case a == "--":
			return o, args[1:], nil
		case a == "--profile":
			if len(args) < 2 {
				return o, nil, errors.New("--profile needs a name")
			}
			o.Profile, args = args[1], args[2:]
		case strings.HasPrefix(a, "--profile="):
			o.Profile, args = strings.TrimPrefix(a, "--profile="), args[1:]
		default:
			return o, args, nil
		}
	}
	return o, args, nil
}

// defaultConfig is what aswap writes when it creates config.json: the
// logins are added later, the rest is ready to use.
func defaultConfig() *config.Config {
	return &config.Config{
		AutoSwitch:  true,
		ClaudeBin:   "claude",
		CodexBin:    "codex",
		OpencodeBin: "opencode",
		ProxyAddr:   "127.0.0.1:8787",
	}
}

func cmdInit() error {
	cfg := defaultConfig()
	if existing, err := config.Load(); err == nil {
		// Something already wrote config.json (a provider, say) but no
		// account yet: keep what is there and add the login.
		if len(existing.Profiles) > 0 {
			fmt.Printf("aswap is already set up in %s (%d profiles).\n", config.Home(), len(existing.Profiles))
			return nil
		}
		cfg = existing
	}
	cfg.Profiles = append(cfg.Profiles, config.Profile{Name: "main"})
	if err := cfg.Save(); err != nil {
		return err
	}
	fmt.Printf(`Set up %s. Profile "main" is your current Claude Code login (%s).

Add another account with:  aswap add <name>

Local model proxy (optional):  aswap serve
  http://127.0.0.1:8787, model "round-robin" uses your Claude Code logins
  first and falls back to the providers whose API keys you added.

Note: use only accounts that are yours. Anthropic's terms do not allow
sharing accounts, and switching accounts to get around usage limits can
get accounts flagged. Set "auto_switch": false in %s
to only record limits and switch by hand.
`, config.Home(), config.MainClaudeDir(), filepath.Join(config.Home(), "config.json"))
	return nil
}

var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

const addUsage = `usage: aswap add <name> [--provider claude|codex|opencode] [--no-login]
                  [--dir <path>]                             (an existing config dir)
                  [--integration <id> --credential <label>]  (OpenCode)`

func cmdAdd(cfg *config.Config, args []string) error {
	if len(args) < 1 {
		return errors.New(addUsage)
	}
	name := args[0]
	kind := config.Claude
	noLogin := false
	integration, credential, dir := "", "", ""
	for i := 1; i < len(args); i++ {
		next := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s needs a value", args[i])
			}
			i++
			return args[i], nil
		}
		var err error
		switch args[i] {
		case "--no-login":
			noLogin = true
		case "--provider", "-P":
			kind, err = next()
		case "--integration":
			integration, err = next()
		case "--credential":
			credential, err = next()
		case "--dir":
			dir, err = next()
		default:
			return fmt.Errorf("unknown option %q\n%s", args[i], addUsage)
		}
		if err != nil {
			return err
		}
	}
	pr, ok := provider.ByKind(kind)
	if !ok {
		return fmt.Errorf("unknown tool %q: use claude, codex or opencode", kind)
	}
	if !validName.MatchString(name) {
		return fmt.Errorf("profile name %q: use lowercase letters, digits, - or _", name)
	}
	if _, ok := cfg.FindIn(kind, name); ok {
		return fmt.Errorf("%s profile %q already exists", kind, name)
	}
	p := config.Profile{Name: name, Provider: kind, Dir: pr.NewProfileDir(name),
		Integration: integration, Credential: credential}
	if dir != "" {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return err
		}
		p.Dir = abs
		// A directory that is already signed in needs no login.
		if _, err := os.Stat(abs); err == nil {
			noLogin = true
			fmt.Printf("Using the existing %s directory %s.\n", kind, abs)
		}
	}
	if kind == config.Opencode {
		if integration == "" || credential == "" {
			return errors.New("an OpenCode profile needs --integration and --credential: see `opencode auth list` for the names")
		}
		noLogin = true // the account is already in OpenCode
	}
	if err := setupProfile(cfg, p); err != nil {
		return err
	}
	cfg.Profiles = append(cfg.Profiles, p)
	if err := cfg.Save(); err != nil {
		return err
	}
	if p.Dir != "" {
		fmt.Printf("Added profile %s (%s).\n", p.Label(), p.Dir)
	} else {
		fmt.Printf("Added profile %s (OpenCode account %s/%s).\n", p.Label(), integration, credential)
	}
	if noLogin {
		if kind != config.Opencode {
			fmt.Printf("Sign in later with: aswap login %s\n", p.Label())
		}
		return nil
	}
	return login(cfg, p)
}

// setupProfile links the shared files of a profile's tool and copies
// the settings it shares between accounts.
func setupProfile(cfg *config.Config, p config.Profile) error {
	pr, ok := provider.For(p)
	if !ok {
		return fmt.Errorf("unknown tool %q", p.Kind())
	}
	if p.Kind() == config.Claude {
		res, err := profile.Link(p.Dir)
		for _, r := range res {
			if r.Action == "backed-up" {
				fmt.Printf("  %s: moved the profile's own copy to %s and linked the shared one\n", r.Name, r.Backup)
			}
		}
		if err != nil {
			return err
		}
	}
	return pr.Prepare(cfg, p)
}

func cmdLogin(cfg *config.Config, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: aswap login <name>")
	}
	p, ok := cfg.Find(args[0])
	if !ok {
		return fmt.Errorf("no profile named %q", args[0])
	}
	return login(cfg, p)
}

// login signs a profile in with its own tool. Claude Code gets the
// extra Keychain check below; the other tools are run as they are.
func login(cfg *config.Config, p config.Profile) error {
	if p.Kind() != config.Claude {
		return loginOther(cfg, p)
	}
	return loginClaude(cfg, p)
}

func loginOther(cfg *config.Config, p config.Profile) error {
	pr, ok := provider.For(p)
	if !ok {
		return fmt.Errorf("unknown tool %q", p.Kind())
	}
	if p.Kind() == config.Opencode {
		fmt.Printf(`OpenCode keeps its own accounts. Add or re-authorise one with:

  opencode auth login

then point this profile at it with --integration and --credential
(see `+"`opencode auth list`"+`). Profile %s uses %s/%s.
`, p.Label(), p.Integration, p.Credential)
		return nil
	}
	fmt.Printf("Signing in on profile %s (%s=%s). Choose the account for this profile.\n",
		p.Label(), p.DirEnv(), p.ConfigDir())
	cmd := exec.Command(pr.Bin(cfg), pr.LoginArgs()...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = p.Env()
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s login: %w", p.Kind(), err)
	}
	a, err := pr.AuthStatus(cfg, p)
	if err != nil || !a.LoggedIn {
		return fmt.Errorf("profile %s is still not signed in", p.Label())
	}
	fmt.Printf("Profile %s is signed in%s.\n", p.Label(), withEmail(a.Email))
	return nil
}

func withEmail(email string) string {
	if email == "" {
		return ""
	}
	return " as " + email
}

func loginClaude(cfg *config.Config, p config.Profile) error {
	fmt.Printf("Signing in on profile %s. Choose the Claude account for this profile in the browser.\n", p.Name)
	wasIn := false
	if a, err := profile.AuthStatus(cfg.ClaudeBin, p); err == nil {
		wasIn = a.LoggedIn
	}
	before, haveBefore := keychainServices()
	cmd := exec.Command(cfg.ClaudeBin, "auth", "login", "--claudeai")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = p.Env()
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("claude auth login: %w", err)
	}
	a, err := profile.AuthStatus(cfg.ClaudeBin, p)
	if err != nil || !a.LoggedIn {
		return fmt.Errorf("profile %s is still not signed in", p.Name)
	}
	fmt.Printf("Profile %s is signed in as %s (%s).\n", p.Name, a.Email, a.SubscriptionType)
	if after, ok := keychainServices(); ok && haveBefore && !wasIn && p.Dir != "" {
		added := false
		for name := range after {
			if !before[name] {
				added = true
			}
		}
		if !added {
			fmt.Println(`Warning: Claude Code added no new Keychain item for this profile, so this login may
have replaced the one used by "main". Check with: aswap status (and run claude to see
which account main really uses). If main changed, sign in again there with: aswap login main`)
		}
	}
	warnSameAccount(cfg, p, a)
	return nil
}

// keychainServices lists the service NAMES of Claude Code's login items in
// the macOS Keychain. It reads attributes only, never the secrets, and is
// used to check that a profile's login got an item of its own.
func keychainServices() (map[string]bool, bool) {
	if runtime.GOOS != "darwin" {
		return nil, false
	}
	out, err := exec.Command("security", "dump-keychain").Output()
	if err != nil {
		return nil, false
	}
	names := map[string]bool{}
	for _, m := range svceRe.FindAllSubmatch(out, -1) {
		names[string(m[1])] = true
	}
	return names, true
}

var svceRe = regexp.MustCompile(`"svce"<blob>="(Claude Code-credentials[^"]*)"`)

// warnSameAccount flags two profiles on one account: switching between
// them would gain nothing.
func warnSameAccount(cfg *config.Config, p config.Profile, a profile.Auth) {
	for _, o := range cfg.Profiles {
		if o.Name == p.Name {
			continue
		}
		if oa, err := profile.AuthStatus(cfg.ClaudeBin, o); err == nil && oa.LoggedIn && strings.EqualFold(oa.Email, a.Email) {
			fmt.Printf("Warning: profile %s is the same account as %s; switching between them will not help.\n", p.Name, o.Name)
		}
	}
}

func cmdStatus(cfg *config.Config, args []string) error {
	offline := false
	refresh := false
	for _, a := range args {
		switch a {
		case "--offline", "--no-token-check":
			offline = true
		case "--refresh":
			refresh = true
		case "-h", "--help":
			fmt.Println(statusHelp)
			return nil
		default:
			return fmt.Errorf("unknown flag %q", a)
		}
	}
	auths := make([]provider.Auth, len(cfg.Profiles))
	errs := make([]error, len(cfg.Profiles))
	var wg sync.WaitGroup
	for i, p := range cfg.Profiles {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pr, ok := provider.For(p)
			if !ok {
				errs[i] = fmt.Errorf("unknown tool %q", p.Kind())
				return
			}
			auths[i], errs[i] = pr.AuthStatus(cfg, p)
		}()
	}
	wg.Wait()
	s, err := config.UpdateState(nil)
	if err != nil {
		return err
	}
	tokens, expired := tokenStates(cfg, offline, refresh)
	now := time.Now()
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PROFILE\tTOOL\tACCOUNT\tPLAN\tTOKEN\tLIMIT\tCONFIG DIR")
	for i, p := range cfg.Profiles {
		acct, plan := "not signed in", "-"
		if errs[i] != nil {
			acct = "error: " + errs[i].Error()
		} else if auths[i].LoggedIn {
			acct, plan = orDefault(auths[i].Email, "signed in"), orDefault(auths[i].Plan, "-")
		}
		lim := "ok"
		if l, limited := s.Limited(p.StateKey(), now); limited {
			lim = fmt.Sprintf("%s until %s", orDefault(l.Type, "limited"), l.LimitedUntil.Local().Format("Mon 15:04"))
		}
		where := p.ConfigDir()
		if p.Kind() == config.Opencode {
			where = p.Integration + "/" + p.Credential
		}
		tok := "-"
		if p.Kind() == config.Claude {
			tok = tokens[p.ConfigDir()]
			if tok == "" {
				tok = "not signed in"
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", p.Name, p.Kind(), acct, plan, tok, lim, where)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if !cfg.AutoSwitch {
		fmt.Println("\nauto_switch is off: aswap records limits but does not switch.")
	}
	if expired && !offline {
		fmt.Println("\nAn expired token was not refreshed: Claude Code or aswap serve refreshes it on\nnext use. `aswap status --refresh` refreshes it now, which rotates the refresh\ntoken and can sign out a Claude Code session that is already running.")
	}
	if offline {
		fmt.Println("\ntoken check skipped (--offline): TOKEN only shows the stored expiry.")
	}
	return nil
}

// tokenStates reads the Claude Code login of every profile and, unless
// offline, asks the API whether it is still accepted. Expired tokens are
// only refreshed when refresh is set; expired reports whether one was
// left alone.
func tokenStates(cfg *config.Config, offline, refresh bool) (states map[string]string, expired bool) {
	var dirs []string
	for _, p := range cfg.Profiles {
		if p.Kind() == config.Claude {
			dirs = append(dirs, p.ConfigDir())
		}
	}
	out := map[string]string{}
	if len(dirs) == 0 {
		return out, false
	}
	store := claudeoauth.NewStore(dirs...)
	store.ReadOnly = !refresh
	if offline {
		for _, dir := range dirs {
			out[dir] = store.SignedIn(dir).Describe()
		}
		return out, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	for _, st := range store.States(ctx) {
		out[st.Dir] = st.Describe()
		if st.SignedIn && !st.Checked {
			expired = true
		}
	}
	return out, expired
}

const statusHelp = `aswap status [--offline | --refresh]

  PROFILE     name from ~/.aswap/config.json
  TOOL        claude, codex or opencode
  ACCOUNT     who is signed in
  PLAN        subscription the account is on
  TOKEN       whether the Claude Code login still works: "valid until
              15:04" means api.anthropic.com accepted the token, "not
              valid" names why (expired refresh token, rejected token,
              no network) and "not signed in" means no login is stored
  LIMIT       account-wide limit aswap has recorded
  CONFIG DIR  config directory the tool uses for this profile

--offline skips the API call and only shows the stored expiry.

An expired token is not refreshed: refreshing rotates the refresh token,
and a Claude Code session that is already running still holds the old
one. Claude Code and aswap serve refresh it on next use. --refresh does
it now and reports a refresh token that no longer works.`

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func cmdSync(cfg *config.Config) error {
	for _, p := range cfg.Profiles {
		if p.Dir == "" || p.Kind() == config.Opencode {
			continue // nothing of its own to link
		}
		if err := setupProfile(cfg, p); err != nil {
			return fmt.Errorf("profile %s: %w", p.Label(), err)
		}
		fmt.Printf("%s: shared files linked and settings copied\n", p.Label())
	}
	return nil
}

func cmdReset(cfg *config.Config, args []string) error {
	var key string
	if len(args) > 0 {
		p, ok := cfg.Find(args[0])
		if !ok {
			return fmt.Errorf("no profile named %q", args[0])
		}
		key = p.StateKey()
	}
	_, err := config.UpdateState(func(s *config.State) {
		if key == "" {
			s.Limits = map[string]config.Limit{}
			return
		}
		delete(s.Limits, key)
	})
	if err == nil {
		fmt.Println("Recorded limits cleared.")
	}
	return err
}

func cmdEnv(cfg *config.Config, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: aswap env <name>")
	}
	p, ok := cfg.Find(args[0])
	if !ok {
		return fmt.Errorf("no profile named %q", args[0])
	}
	key := p.DirEnv()
	switch {
	case key == "":
		fmt.Printf("# OpenCode keeps its accounts itself; use: opencode auth switch %s %q\n",
			p.Integration, p.Credential)
	case p.Dir == "":
		fmt.Println("unset " + key)
	default:
		fmt.Printf("export %s=%q\n", key, p.Dir)
	}
	return nil
}

func cmdRemove(cfg *config.Config, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: aswap remove <name>")
	}
	var kept []config.Profile
	var gone *config.Profile
	for _, p := range cfg.Profiles {
		if p.Name == args[0] || p.Label() == args[0] {
			gone = &p
			continue
		}
		kept = append(kept, p)
	}
	if gone == nil {
		return fmt.Errorf("no profile named %q", args[0])
	}
	cfg.Profiles = kept
	if err := cfg.Save(); err != nil {
		return err
	}
	fmt.Printf("Removed %s from the list.", gone.Label())
	if gone.Dir != "" && gone.Kind() == config.Claude {
		fmt.Printf(" Its folder %s is kept; its login stays in the macOS Keychain until you run `CLAUDE_CONFIG_DIR=%s claude auth logout`.", gone.Dir, gone.Dir)
	} else if gone.Dir != "" {
		fmt.Printf(" Its folder %s is kept; sign it out with `%s=%s %s logout`.", gone.Dir, gone.DirEnv(), gone.Dir, gone.Kind())
	}
	fmt.Println()
	return nil
}

const unsetUsage = `usage: aswap unset <agent> [--all]

Removes what "aswap set" wrote: the provider entry, the proxy env and the
default model, so the agent goes back to its own login and model. Other
settings in the same file are left alone.

  aswap unset claude | codex | opencode | pi | hermes | hx
  aswap unset --all`

const setUsage = `usage: aswap set <agent> [--addr URL] [--token TOKEN] [--model NAME] [--no-default]

Writes the proxy URL and client token into the agent's own config, so
the agent needs no environment variables. The token comes from --token,
ASWAP_PROXY_TOKEN or ~/.aswap/proxy_token (created when missing).

  claude     ~/.claude/settings.json        env: ANTHROPIC_BASE_URL,
                                             ANTHROPIC_AUTH_TOKEN, model
  codex      ~/.codex/config.toml           model_providers.aswap
  opencode   ~/.config/opencode/opencode.json   provider aswap
  pi         ~/.pi/agent/models.json        provider aswap, default model
  hermes     ~/.hermes/config.yaml          custom_providers entry and
                                             model provider/base_url
  hx, helix  ~/.hx/config.toml              [[custom_providers]] entry and
                                             [model] provider/model

Options:
  --addr URL      proxy address (default: the config's proxy_addr)
  --token TOKEN   client token to write (default: the stored token)
  --model NAME    model the agent asks for (default "round-robin")
  --no-default    only register the proxy; keep the agent's current
                  default model (claude: only ANTHROPIC_MODEL is set)

Examples:
  aswap set pi
  aswap set hermes
  aswap set claude --model qwen/qwen3-max
  aswap set opencode --addr 127.0.0.1:9000 --no-default
  aswap unset pi          # back to pi's own model`

func cmdSet(cfg *config.Config, args []string) (int, error) {
	if len(args) == 0 || args[0] == "list" || args[0] == "ls" {
		fmt.Print(setUsage)
		fmt.Println("\nCurrent files:")
		for _, a := range agentset.Agents() {
			fmt.Printf("  %-9s %-12s %s\n", a.Name, a.Use, a.Config)
		}
		fmt.Println("\nRemove the proxy from one of them with: aswap unset <agent>")
		return 0, nil
	}
	agent := args[0]
	addr := cfg.ProxyAddr
	if addr == "" {
		addr = "127.0.0.1:8787"
	}
	model := "round-robin"
	token := ""
	keepDefault := false
	for i := 1; i < len(args); i++ {
		a := args[i]
		next := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		var err error
		switch {
		case a == "--addr":
			addr, err = next()
		case strings.HasPrefix(a, "--addr="):
			addr = strings.TrimPrefix(a, "--addr=")
		case a == "--token":
			token, err = next()
		case strings.HasPrefix(a, "--token="):
			token = strings.TrimPrefix(a, "--token=")
		case a == "--model", a == "--model-id":
			model, err = next()
		case strings.HasPrefix(a, "--model="):
			model = strings.TrimPrefix(a, "--model=")
		case a == "--no-default":
			keepDefault = true
		case a == "--help", a == "-h":
			fmt.Println(setUsage)
			return 0, nil
		default:
			return 2, fmt.Errorf("unknown option %q\n%s", a, setUsage)
		}
		if err != nil {
			return 2, err
		}
	}
	base := proxyURL(addr)
	if token == "" {
		token = os.Getenv("ASWAP_PROXY_TOKEN")
	}
	if token == "" {
		t, err := proxy.LoadOrCreateToken(config.Home())
		if err != nil {
			return 1, err
		}
		token = t
	}
	res, err := agentset.Set(agent, agentset.Options{
		BaseURL:     base,
		Token:       token,
		Model:       model,
		KeepDefault: keepDefault,
	})
	if err != nil {
		return 1, err
	}
	fmt.Printf("aswap set %s: %s\n  %s\n", res.Agent, res.Path, res.Note)
	if r := resolverFor(cfg); len(r.Aliases()) == 0 {
		fmt.Fprintf(os.Stderr, "warning: %s\n", r.NoKeyMessage())
	}
	return 0, nil
}

func cmdUnset(cfg *config.Config, args []string) (int, error) {
	var names []string
	all := false
	for _, a := range args {
		switch {
		case a == "--all":
			all = true
		case a == "--help", a == "-h":
			fmt.Println(unsetUsage)
			return 0, nil
		case strings.HasPrefix(a, "-"):
			return 2, fmt.Errorf("unknown option %q\n%s", a, unsetUsage)
		default:
			names = append(names, a)
		}
	}
	if all {
		names = nil
		for _, a := range agentset.Agents() {
			names = append(names, a.Name)
		}
	}
	if len(names) == 0 {
		fmt.Println(unsetUsage)
		return 0, nil
	}
	addr := cfg.ProxyAddr
	if addr == "" {
		addr = "127.0.0.1:8787"
	}
	opts := agentset.UnsetOptions{BaseURL: proxyURL(addr)}
	rc := 0
	for _, name := range names {
		res, err := agentset.Unset(name, opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "aswap unset %s: %v\n", name, err)
			rc = 1
			continue
		}
		fmt.Printf("aswap unset %s: %s\n  %s\n", res.Agent, res.Path, res.Note)
	}
	return rc, nil
}

// claudeDirs lists the config dirs where Claude Code may keep a login:
// the default one plus every aswap profile.
func claudeDirs(cfg *config.Config) []string {
	dirs := []string{config.MainClaudeDir()}
	for _, p := range cfg.Profiles {
		if p.Kind() == config.Claude && p.Dir != "" {
			dirs = append(dirs, p.Dir)
		}
	}
	return dirs
}

// resolverFor builds a resolver that judges providers the way the proxy
// does, so a Claude Code login counts as a credential here too.
func resolverFor(cfg *config.Config) *proxy.Resolver {
	r := proxy.NewResolver(cfg.Providers)
	// Only looking: refreshing here would rotate the refresh token out
	// from under a running Claude Code session.
	store := claudeoauth.NewStore(claudeDirs(cfg)...)
	store.ReadOnly = true
	r.TrackClaudeLogins(store)
	return r
}

// proxyURL turns a listen address into a client-facing base URL.
func proxyURL(addr string) string {
	if strings.Contains(addr, "://") {
		return strings.TrimSuffix(addr, "/")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + strings.TrimSuffix(addr, "/")
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}
