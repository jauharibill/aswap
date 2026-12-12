// Package run starts Claude Code on the first account that has usage
// left and, when that account hits its limit, continues the same session
// on the next account.
package run

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jauharibill/aswap/internal/claudeargs"
	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/detect"
	"github.com/jauharibill/aswap/internal/profile"
)

const (
	pollEvery = 500 * time.Millisecond
	// showFor lets the limit message stay on screen briefly before the
	// switch, so it is clear why Claude Code restarts.
	showFor  = 1500 * time.Millisecond
	termWait = 5 * time.Second
)

// Options are aswap's own flags for `aswap run`.
type Options struct {
	Profile string // start on this profile, even if it is marked limited
}

// Run runs claude with args and returns the exit code to use.
func Run(cfg *config.Config, opts Options, args []string) (int, error) {
	if len(cfg.Profiles) == 0 {
		return 1, errors.New("no profiles: run `aswap add <name>`")
	}
	parsed := claudeargs.Parse(args)

	cur, err := startProfile(cfg, opts)
	if err != nil {
		return 1, err
	}
	if parsed.Subcommand {
		return passthrough(cfg, cur, args)
	}
	if _, err := profile.SyncClaudeJSON(cur); err != nil {
		note("could not copy MCP servers into profile %s: %v", cur.Name, err)
	}

	cwd, err := os.Getwd()
	if err != nil {
		return 1, err
	}
	canSwitch := cfg.AutoSwitch && !parsed.Print && !parsed.Worktree
	if parsed.Worktree {
		note("--worktree: Claude Code runs in another folder, so aswap cannot watch for limits in this run")
	}

	sessionID, args := pickSession(parsed, args, filepath.Join(cur.ConfigDir(), "projects", profile.Slug(cwd)))
	if sessionID == "" && !parsed.Print && !parsed.Worktree {
		note("cannot tell which session this run uses (resume picker, --fork-session, or a name instead of an id); usage limits are not watched in this run")
	}

	tty := saveTTY()
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)

	used := map[string]bool{}
	for {
		used[cur.Name] = true
		_, _ = config.UpdateState(func(s *config.State) { s.LastUse[cur.Name] = time.Now() })

		slugDir := filepath.Join(cur.ConfigDir(), "projects", profile.Slug(cwd))
		w := detect.NewWatcher(slugDir, sessionID, time.Now().Add(-time.Second))

		cmd := exec.Command(cfg.ClaudeBin, args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.Env = cur.Env()
		if err := cmd.Start(); err != nil {
			return 1, err
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()

		next, lim, switching := waitChild(cfg, cmd, done, w, sigs, cur, used, canSwitch, parsed.Print)
		if !switching {
			return exitCode(cmd), nil
		}
		restoreTTY(tty)
		fmt.Fprintf(os.Stderr, "\n[aswap] %s: %s\n[aswap] continuing session %s on %s…\n\n",
			cur.Name, describe(lim), lim.SessionID, next.Name)
		cur = next
		if _, err := profile.SyncClaudeJSON(cur); err != nil {
			note("could not copy MCP servers into profile %s: %v", cur.Name, err)
		}
		sessionID = lim.SessionID
		args = parsed.ResumeArgs(sessionID, cfg.ResumePrompt)
	}
}

// pickSession works out which transcript this run writes, so that only
// its limits count. A new conversation gets an id from aswap
// (--session-id). It returns "" when the session cannot be known
// up front; after /clear Claude Code also moves to a new id that aswap
// does not follow, so limits after /clear are not watched.
func pickSession(p claudeargs.Parsed, args []string, slugDir string) (string, []string) {
	exists := func(id string) bool {
		_, err := os.Stat(filepath.Join(slugDir, id+".jsonl"))
		return err == nil
	}
	switch {
	case p.SessionID != "":
		return p.SessionID, args
	case p.Fork:
		return "", args
	case p.Resume:
		if p.ResumeID != "" && exists(p.ResumeID) {
			return p.ResumeID, args
		}
		return "", args
	case p.Continue:
		return newestSession(slugDir), args
	}
	id := newUUID()
	return id, append([]string{"--session-id", id}, args...)
}

func newestSession(dir string) string {
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	var best string
	var bestT time.Time
	for _, f := range files {
		if fi, err := os.Stat(f); err == nil && fi.ModTime().After(bestT) {
			best, bestT = f, fi.ModTime()
		}
	}
	if best == "" {
		return ""
	}
	return strings.TrimSuffix(filepath.Base(best), ".jsonl")
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// waitChild waits for claude to exit or for a usage limit. It returns
// the profile to continue on when it stopped claude for a switch.
func waitChild(cfg *config.Config, cmd *exec.Cmd, done chan error, w *detect.Watcher,
	sigs chan os.Signal, cur config.Profile, used map[string]bool, canSwitch, quiet bool,
) (config.Profile, detect.Limit, bool) {
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	for {
		select {
		case <-done:
			// Claude may have written the limit just before exiting.
			for _, l := range w.Poll() {
				record(cur, l)
			}
			return config.Profile{}, detect.Limit{}, false
		case s := <-sigs:
			// Ctrl-C and Ctrl-\ already reach claude through the terminal.
			if s == syscall.SIGTERM || s == syscall.SIGHUP {
				_ = cmd.Process.Signal(s)
			}
		case <-tick.C:
			for _, l := range w.Poll() {
				record(cur, l)
				if !canSwitch {
					if !quiet && !cfg.AutoSwitch {
						note("%s: %s (auto_switch is off)", cur.Name, describe(l))
					}
					continue
				}
				next, ok := nextProfile(cfg, used)
				if !ok {
					note("%s: %s — no other account has usage left; staying here. %s",
						cur.Name, describe(l), soonest(cfg))
					continue
				}
				time.Sleep(showFor)
				stop(cmd, done)
				return next, l, true
			}
		}
	}
}

func record(p config.Profile, l detect.Limit) {
	_, err := config.UpdateState(func(s *config.State) {
		s.Limits[p.Name] = config.Limit{LimitedUntil: l.ResetsAt, Type: l.Type, SeenAt: l.At}
	})
	if err != nil {
		note("could not save limit state: %v", err)
	}
}

// startProfile is opts.Profile, or the first profile without a limit.
func startProfile(cfg *config.Config, opts Options) (config.Profile, error) {
	if opts.Profile != "" {
		p, ok := cfg.Find(opts.Profile)
		if !ok {
			return p, fmt.Errorf("no profile named %q", opts.Profile)
		}
		return p, nil
	}
	s, err := config.UpdateState(nil)
	if err != nil {
		return config.Profile{}, err
	}
	now := time.Now()
	for _, p := range cfg.Profiles {
		if _, limited := s.Limited(p.Name, now); !limited {
			return p, nil
		}
	}
	return config.Profile{}, fmt.Errorf("every account is at its usage limit. %s\nUse `aswap run --profile <name>` to start one anyway, or `aswap reset` if a limit is out of date", soonest(cfg))
}

// nextProfile is the first profile not used in this run, without a known
// limit, and signed in.
func nextProfile(cfg *config.Config, used map[string]bool) (config.Profile, bool) {
	s, err := config.UpdateState(nil)
	if err != nil {
		return config.Profile{}, false
	}
	now := time.Now()
	for _, p := range cfg.Profiles {
		if used[p.Name] {
			continue
		}
		if _, limited := s.Limited(p.Name, now); limited {
			continue
		}
		a, err := profile.AuthStatus(cfg.ClaudeBin, p)
		if err != nil || !a.LoggedIn {
			note("skipping profile %s: not signed in (run `aswap login %s`)", p.Name, p.Name)
			continue
		}
		return p, true
	}
	return config.Profile{}, false
}

func soonest(cfg *config.Config) string {
	s, err := config.UpdateState(nil)
	if err != nil {
		return ""
	}
	var best time.Time
	var name string
	for _, p := range cfg.Profiles {
		if l, ok := s.Limited(p.Name, time.Now()); ok && (best.IsZero() || l.LimitedUntil.Before(best)) {
			best, name = l.LimitedUntil, p.Name
		}
	}
	if name == "" {
		return ""
	}
	return fmt.Sprintf("First reset: %s at %s.", name, best.Local().Format("Mon 15:04"))
}

func describe(l detect.Limit) string {
	kind := map[string]string{"five_hour": "5-hour limit", "seven_day": "weekly limit"}[l.Type]
	if kind == "" {
		kind = "usage limit"
		if l.Type != "" {
			kind += " (" + l.Type + ")"
		}
	}
	return fmt.Sprintf("hit its %s, resets %s", kind, l.ResetsAt.Local().Format("Mon 15:04"))
}

// stop ends claude: SIGTERM, then SIGKILL if it has not exited in time.
func stop(cmd *exec.Cmd, done chan error) {
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(termWait):
		_ = cmd.Process.Kill()
		<-done
	}
}

func passthrough(cfg *config.Config, p config.Profile, args []string) (int, error) {
	cmd := exec.Command(cfg.ClaudeBin, args...)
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
