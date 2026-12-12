// Command aswap runs Claude Code on several of your own Claude accounts
// and moves a session to the next account when one hits its usage limit.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/profile"
	"github.com/jauharibill/aswap/internal/run"
	"github.com/jauharibill/aswap/internal/update"
)

// version is set at release build time (-ldflags "-X main.version=vX.Y.Z").
// Without it, the version from `go install …@vX.Y.Z` is used, or "dev".
var version string

const usage = `aswap — run Claude Code across your own Claude accounts

  aswap init                 set up ~/.aswap with your current login as profile "main"
  aswap add <name>           add an account: new config dir, shared settings, then sign in
  aswap login <name>         sign in (again) on a profile
  aswap status               accounts, who is signed in, known limits
  aswap run [--profile P] [claude args…]
                             start claude on the first account with usage left;
                             on a usage limit, resume the session on the next one
  aswap sync                 re-link shared files and copy MCP servers into every profile
  aswap reset [name]         forget recorded limits (all, or one profile)
  aswap env <name>           print the export line to use a profile by hand
  aswap remove <name>        drop a profile from the list (its folder is kept)
  aswap version              print the version and check for a newer release

Every "aswap run" checks GitHub for a newer release without delaying claude.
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
		return 1, err
	}
	switch cmd {
	case "add":
		return 0, cmdAdd(cfg, args)
	case "login":
		return 0, cmdLogin(cfg, args)
	case "status", "list", "ls":
		return 0, cmdStatus(cfg)
	case "run":
		opts, rest, err := runFlags(args)
		if err != nil {
			return 2, err
		}
		upd := update.Start(printNotice)
		code, err := run.Run(cfg, opts, rest)
		upd.Finish(printNotice, 2*time.Second)
		return code, err
	case "sync":
		return 0, cmdSync(cfg)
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
		fmt.Println("latest release:", s.Latest, "(this is a local build)")
	default:
		fmt.Println("up to date (latest release:", s.Latest+")")
	}
	return nil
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

func cmdInit() error {
	if cfg, err := config.Load(); err == nil {
		fmt.Printf("aswap is already set up in %s (%d profiles).\n", config.Home(), len(cfg.Profiles))
		return nil
	}
	cfg := &config.Config{
		Profiles:   []config.Profile{{Name: "main"}},
		AutoSwitch: true,
		ClaudeBin:  "claude",
	}
	if err := cfg.Save(); err != nil {
		return err
	}
	fmt.Printf(`Set up %s. Profile "main" is your current Claude Code login (%s).

Add another account with:  aswap add <name>

Note: use only accounts that are yours. Anthropic's terms do not allow
sharing accounts, and switching accounts to get around usage limits can
get accounts flagged. Set "auto_switch": false in %s
to only record limits and switch by hand.
`, config.Home(), config.MainClaudeDir(), filepath.Join(config.Home(), "config.json"))
	return nil
}

var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func cmdAdd(cfg *config.Config, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: aswap add <name> [--no-login]")
	}
	name := args[0]
	noLogin := len(args) > 1 && args[1] == "--no-login"
	if !validName.MatchString(name) {
		return fmt.Errorf("profile name %q: use lowercase letters, digits, - or _", name)
	}
	if _, ok := cfg.Find(name); ok {
		return fmt.Errorf("profile %q already exists", name)
	}
	p := config.Profile{Name: name, Dir: filepath.Join(config.ProfilesDir(), name)}
	if err := setupProfile(p); err != nil {
		return err
	}
	cfg.Profiles = append(cfg.Profiles, p)
	if err := cfg.Save(); err != nil {
		return err
	}
	fmt.Printf("Added profile %s (%s).\n", name, p.Dir)
	if noLogin {
		fmt.Printf("Sign in later with: aswap login %s\n", name)
		return nil
	}
	return login(cfg, p)
}

func setupProfile(p config.Profile) error {
	res, err := profile.Link(p.Dir)
	for _, r := range res {
		if r.Action == "backed-up" {
			fmt.Printf("  %s: moved the profile's own copy to %s and linked the shared one\n", r.Name, r.Backup)
		}
	}
	if err != nil {
		return err
	}
	_, err = profile.SyncClaudeJSON(p)
	return err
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

func login(cfg *config.Config, p config.Profile) error {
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

func cmdStatus(cfg *config.Config) error {
	auths := make([]profile.Auth, len(cfg.Profiles))
	errs := make([]error, len(cfg.Profiles))
	var wg sync.WaitGroup
	for i, p := range cfg.Profiles {
		wg.Add(1)
		go func() {
			defer wg.Done()
			auths[i], errs[i] = profile.AuthStatus(cfg.ClaudeBin, p)
		}()
	}
	wg.Wait()
	s, err := config.UpdateState(nil)
	if err != nil {
		return err
	}
	now := time.Now()
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PROFILE\tACCOUNT\tPLAN\tLIMIT\tCONFIG DIR")
	for i, p := range cfg.Profiles {
		acct, plan := "not signed in", "-"
		if errs[i] != nil {
			acct = "error: " + errs[i].Error()
		} else if auths[i].LoggedIn {
			acct, plan = auths[i].Email, auths[i].SubscriptionType
		}
		lim := "ok"
		if l, limited := s.Limited(p.Name, now); limited {
			lim = fmt.Sprintf("%s until %s", orDefault(l.Type, "limited"), l.LimitedUntil.Local().Format("Mon 15:04"))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", p.Name, acct, plan, lim, p.ConfigDir())
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if !cfg.AutoSwitch {
		fmt.Println("\nauto_switch is off: aswap records limits but does not switch.")
	}
	return nil
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func cmdSync(cfg *config.Config) error {
	for _, p := range cfg.Profiles {
		if p.Dir == "" {
			continue
		}
		if err := setupProfile(p); err != nil {
			return fmt.Errorf("profile %s: %w", p.Name, err)
		}
		fmt.Printf("%s: shared files linked, MCP servers copied\n", p.Name)
	}
	return nil
}

func cmdReset(cfg *config.Config, args []string) error {
	if len(args) > 0 {
		if _, ok := cfg.Find(args[0]); !ok {
			return fmt.Errorf("no profile named %q", args[0])
		}
	}
	_, err := config.UpdateState(func(s *config.State) {
		if len(args) == 0 {
			s.Limits = map[string]config.Limit{}
			return
		}
		delete(s.Limits, args[0])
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
	if p.Dir == "" {
		fmt.Println("unset CLAUDE_CONFIG_DIR")
	} else {
		fmt.Printf("export CLAUDE_CONFIG_DIR=%q\n", p.Dir)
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
		if p.Name == args[0] {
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
	fmt.Printf("Removed %s from the list.", gone.Name)
	if gone.Dir != "" {
		fmt.Printf(" Its folder %s is kept; its login stays in the macOS Keychain until you run `CLAUDE_CONFIG_DIR=%s claude auth logout`.", gone.Dir, gone.Dir)
	}
	fmt.Println()
	return nil
}
