// Package run starts a coding agent on the first account that has usage
// left and, when that account hits its limit, continues the same
// session on the next account of the same tool.
package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/provider"
)

const (
	pollEvery = 500 * time.Millisecond
	// slowPoll is used for providers whose limits are read from a
	// database rather than a file being appended to.
	slowPoll = 2 * time.Second
	// showFor lets the limit message stay on screen briefly before the
	// switch, so it is clear why the tool restarts.
	showFor  = 1500 * time.Millisecond
	termWait = 5 * time.Second
)

// Options are aswap's own flags for a run.
type Options struct {
	Profile string // start on this profile, even if it is marked limited
	Kind    string // which tool to run; empty means Claude Code
}

// Run runs the tool with args and returns the exit code to use.
func Run(cfg *config.Config, opts Options, args []string) (int, error) {
	kind := opts.Kind
	if kind == "" {
		kind = config.Claude
	}
	pr, ok := provider.ByKind(kind)
	if !ok {
		return 1, fmt.Errorf("unknown tool %q", kind)
	}
	profiles := cfg.ProfilesOf(kind)
	if len(profiles) == 0 {
		return 1, fmt.Errorf("no %s accounts yet: run `aswap add <name> --provider %s`", kind, kind)
	}
	bin := pr.Bin(cfg)

	// Probing asks the account's API how much usage it has left, so
	// aswap does not trust limits that may be out of date. Only some
	// providers can do it (Claude Code's /usage endpoint).
	var prober provider.QuotaProber
	if p, ok := pr.(provider.QuotaProber); ok {
		prober = p
	}

	cur, err := startProfile(cfg, profiles, opts, prober)
	if err != nil && opts.Profile == "" {
		// Every account of the requested tool is at its limit. Start
		// on another tool that still has usage instead of giving up.
		if fb, ok := fallbackStart(cfg, kind, opts); ok {
			note("%s: every account is at its usage limit; continuing on %s instead", kind, fb.cur.Label())
			kind, pr, profiles, bin, prober, cur = fb.kind, fb.pr, fb.profiles, fb.bin, fb.prober, fb.cur
			err = nil
		}
	}
	if err != nil {
		return 1, err
	}
	if pr.Passthrough(args) {
		if err := pr.Prepare(cfg, cur); err != nil {
			note("could not prepare profile %s: %v", cur.Label(), err)
		}
		return passthrough(bin, cur, args)
	}

	cwd, err := os.Getwd()
	if err != nil {
		return 1, err
	}
	if err := pr.Prepare(cfg, cur); err != nil {
		return 1, err
	}
	launch, err := pr.Start(cfg, cur, args, cwd)
	if err != nil {
		return 1, err
	}
	if launch.Note != "" {
		note("%s", launch.Note)
	}
	canSwitch := cfg.AutoSwitch && launch.Watch && launch.Switch
	// userArgs is what the user typed: a resume is built from that, not
	// from the arguments aswap added for this run (--session-id,
	// --standalone and the like).
	userArgs := args
	args, sessionID := launch.Args, launch.SessionID

	tty := saveTTY()
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)

	used := map[string]bool{}
	for {
		used[cur.Name] = true
		_, _ = config.UpdateState(func(s *config.State) { s.LastUse[cur.StateKey()] = time.Now() })

		var w provider.Watcher = noWatch{}
		if launch.Watch {
			w = pr.Watch(cfg, cur, cwd, sessionID, time.Now().Add(-time.Second))
		}

		cmd := exec.Command(bin, args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.Env = cur.Env()
		if err := cmd.Start(); err != nil {
			return 1, err
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()

		next, lim, switching := waitChild(cfg, profiles, pr, cmd, done, w, sigs, cur, used, canSwitch, prober)
		if !switching {
			return exitCode(cmd), nil
		}
		restoreTTY(tty)
		fmt.Fprintf(os.Stderr, "\n[aswap] %s: %s\n[aswap] continuing session %s on %s…\n\n",
			cur.Label(), describe(lim), lim.SessionID, next.Label())
		cur = next
		if err := pr.Prepare(cfg, cur); err != nil {
			note("could not prepare profile %s: %v", cur.Label(), err)
		}
		sessionID = lim.SessionID
		args = pr.Resume(userArgs, sessionID, cfg.ResumePrompt)
	}
}

// noWatch is used for a run whose limits cannot be followed.
type noWatch struct{}

func (noWatch) Poll() []provider.Limit { return nil }

// waitChild waits for the tool to exit or for a usage limit. It returns
// the profile to continue on when it stopped the tool for a switch.
func waitChild(cfg *config.Config, profiles []config.Profile, pr provider.Provider,
	cmd *exec.Cmd, done chan error, w provider.Watcher, sigs chan os.Signal,
	cur config.Profile, used map[string]bool, canSwitch bool, prober provider.QuotaProber,
) (config.Profile, provider.Limit, bool) {
	every := pollEvery
	if cur.Kind() == config.Opencode {
		every = slowPoll // a SQLite query, not a file read
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-done:
			// The tool may have written the limit just before exiting.
			for _, l := range w.Poll() {
				record(cur, l)
			}
			return config.Profile{}, provider.Limit{}, false
		case s := <-sigs:
			// Ctrl-C and Ctrl-\ already reach the child through the terminal.
			if s == syscall.SIGTERM || s == syscall.SIGHUP {
				_ = cmd.Process.Signal(s)
			}
		case <-tick.C:
			for _, l := range w.Poll() {
				record(cur, l)
				if !canSwitch {
					if !cfg.AutoSwitch {
						note("%s: %s (auto_switch is off)", cur.Label(), describe(l))
					}
					continue
				}
				if l.SessionID == "" {
					note("%s: %s — aswap could not tell which session to continue, so it stays here", cur.Label(), describe(l))
					continue
				}
				next, ok := nextProfile(cfg, profiles, pr, used, prober)
				if !ok {
					note("%s: %s — no other account has usage left; staying here. %s",
						cur.Label(), describe(l), soonest(cfg, profiles))
					continue
				}
				time.Sleep(showFor)
				stop(cmd, done)
				return next, l, true
			}
		}
	}
}

func record(p config.Profile, l provider.Limit) {
	_, err := config.UpdateState(func(s *config.State) {
		s.Limits[p.StateKey()] = config.Limit{LimitedUntil: l.ResetsAt, Type: l.Type, SeenAt: l.At}
	})
	if err != nil {
		note("could not save limit state: %v", err)
	}
}

// startPlan is the tool and account a run will start on.
type startPlan struct {
	kind     string
	pr       provider.Provider
	profiles []config.Profile
	bin      string
	prober   provider.QuotaProber
	cur      config.Profile
}

// fallbackStart picks an account on another tool when every account of
// the requested kind is at its usage limit. It tries the other tools in
// provider order and returns the first one it can start.
func fallbackStart(cfg *config.Config, kind string, opts Options) (startPlan, bool) {
	for _, k := range provider.Kinds() {
		if k == kind {
			continue
		}
		pr, ok := provider.ByKind(k)
		if !ok {
			continue
		}
		profiles := cfg.ProfilesOf(k)
		if len(profiles) == 0 {
			continue
		}
		var prober provider.QuotaProber
		if p, ok := pr.(provider.QuotaProber); ok {
			prober = p
		}
		cur, err := startProfile(cfg, profiles, opts, prober)
		if err != nil {
			continue
		}
		return startPlan{k, pr, profiles, pr.Bin(cfg), prober, cur}, true
	}
	return startPlan{}, false
}

// startProfile is opts.Profile, or the first profile with usage left.
// A provider that can probe the API decides with live data; otherwise
// the limits recorded from earlier runs decide.
func startProfile(cfg *config.Config, profiles []config.Profile, opts Options, prober provider.QuotaProber) (config.Profile, error) {
	if opts.Profile != "" {
		kind := opts.Kind
		if kind == "" {
			kind = config.Claude
		}
		p, ok := cfg.FindIn(kind, opts.Profile)
		if !ok {
			return p, fmt.Errorf("no %s profile named %q", kind, opts.Profile)
		}
		return p, nil
	}
	s, err := config.UpdateState(nil)
	if err != nil {
		return config.Profile{}, err
	}
	now := time.Now()
	for _, p := range profiles {
		if prober != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			lim, limited, err := prober.ProbeQuota(ctx, p)
			cancel()
			if err == nil {
				if limited {
					record(p, lim)
					continue
				}
				return p, nil
			}
		}
		if _, limited := s.Limited(p.StateKey(), now); limited {
			continue
		}
		return p, nil
	}
	return config.Profile{}, fmt.Errorf("every account is at its usage limit. %s\nUse `--profile <name>` to start one anyway, or `aswap reset` if a limit is out of date", soonest(cfg, profiles))
}

// nextProfile is the first profile of the same tool not used in this
// run, with usage left now, and signed in.
func nextProfile(cfg *config.Config, profiles []config.Profile, pr provider.Provider,
	used map[string]bool, prober provider.QuotaProber,
) (config.Profile, bool) {
	s, err := config.UpdateState(nil)
	if err != nil {
		return config.Profile{}, false
	}
	now := time.Now()
	for _, p := range profiles {
		if used[p.Name] {
			continue
		}
		if prober != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			lim, limited, err := prober.ProbeQuota(ctx, p)
			cancel()
			if err == nil {
				if limited {
					record(p, lim)
					continue
				}
			} else if _, limited := s.Limited(p.StateKey(), now); limited {
				continue
			}
		} else if _, limited := s.Limited(p.StateKey(), now); limited {
			continue
		}
		a, err := pr.AuthStatus(cfg, p)
		if err != nil || !a.LoggedIn {
			note("skipping profile %s: not signed in (run `aswap login %s`)", p.Label(), p.Label())
			continue
		}
		return p, true
	}
	return config.Profile{}, false
}

func soonest(cfg *config.Config, profiles []config.Profile) string {
	s, err := config.UpdateState(nil)
	if err != nil {
		return ""
	}
	var best time.Time
	var name string
	for _, p := range profiles {
		if l, ok := s.Limited(p.StateKey(), time.Now()); ok && (best.IsZero() || l.LimitedUntil.Before(best)) {
			best, name = l.LimitedUntil, p.Label()
		}
	}
	if name == "" {
		return ""
	}
	return fmt.Sprintf("First reset: %s at %s.", name, best.Local().Format("Mon 15:04"))
}

func describe(l provider.Limit) string {
	kind := map[string]string{
		"five_hour": "5-hour limit", "seven_day": "weekly limit",
		"weekly": "weekly limit", "provider.quota": "quota limit",
		"usage_limit_exceeded": "usage limit", "rate_limit_reached": "usage limit",
	}[l.Type]
	if kind == "" {
		kind = "usage limit"
		if l.Type != "" {
			kind += " (" + l.Type + ")"
		}
	}
	return fmt.Sprintf("hit its %s, resets %s", kind, l.ResetsAt.Local().Format("Mon 15:04"))
}

// stop ends the tool: SIGTERM, then SIGKILL if it has not exited in time.
func stop(cmd *exec.Cmd, done chan error) {
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(termWait):
		_ = cmd.Process.Kill()
		<-done
	}
}

func passthrough(bin string, p config.Profile, args []string) (int, error) {
	cmd := exec.Command(bin, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = p.Env()
	signal.Ignore(syscall.SIGINT, syscall.SIGQUIT)
	defer signal.Reset(syscall.SIGINT, syscall.SIGQUIT)
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return 1, err
		}
	}
	return exitCode(cmd), nil
}

func exitCode(cmd *exec.Cmd) int {
	st := cmd.ProcessState
	if st == nil {
		return 1
	}
	if ws, ok := st.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return st.ExitCode()
}

func note(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "\r\n[aswap] "+format+"\r\n", a...)
}

// saveTTY remembers the terminal mode, if stdin is a terminal.
func saveTTY() string {
	if fi, err := os.Stdin.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return ""
	}
	cmd := exec.Command("stty", "-g")
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// restoreTTY undoes what a killed full-screen program may leave behind:
// alternate screen, hidden cursor, mouse and paste modes, raw input.
func restoreTTY(saved string) {
	if saved == "" {
		return
	}
	_, _ = io.WriteString(os.Stdout,
		"\x1b[?1049l\x1b[?25h\x1b[?2004l\x1b[?1004l\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[<u\x1b[0m")
	cmd := exec.Command("stty", saved)
	cmd.Stdin = os.Stdin
	_ = cmd.Run()
}
