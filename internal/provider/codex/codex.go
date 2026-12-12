package codex

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/profile"
	"github.com/jauharibill/aswap/internal/provider"
	"github.com/jauharibill/aswap/internal/tail"
)

// Shared lists the entries of the main ~/.codex linked into every other
// Codex profile. sessions/ is the important one: it holds the rollout
// files, so a thread started on one account can be resumed on another.
// Codex looks a thread up in its state database first and falls back to
// searching the session files, which is what makes this work.
//
// auth.json is deliberately not shared: that is the login. Codex keys
// its keyring entry by the CODEX_HOME path, so each profile signs in
// separately.
var Shared = []string{
	"config.toml", "AGENTS.md", "instructions.md",
	"prompts", "plugins", "skills",
	"sessions", "archived_sessions", "history.jsonl",
}

// alwaysShared entries are created in the main dir when missing, so the
// link exists before codex writes the first file there.
var alwaysShared = map[string]bool{"sessions": true}

// Provider is the Codex CLI adapter.
type Provider struct{}

func init() { provider.Register(Provider{}) }

func (Provider) Kind() string                  { return config.Codex }
func (Provider) Bin(cfg *config.Config) string { return cfg.CodexBin }
func (Provider) LoginArgs() []string           { return []string{"login"} }
func (Provider) NewProfileDir(name string) string {
	return filepath.Join(config.Home(), "codex", name)
}
func (Provider) Passthrough(args []string) bool { return Parse(args).Subcommand }

// Prepare links the shared parts of the main Codex home into the
// profile.
func (Provider) Prepare(_ *config.Config, p config.Profile) error {
	if p.Dir == "" {
		return nil
	}
	_, err := profile.LinkInto(p.Dir, config.MainCodexDir(), Shared, alwaysShared)
	return err
}

// Start runs codex as asked. Codex names a thread itself, so unless the
// user resumes a known id the watcher finds the thread this run created.
func (Provider) Start(_ *config.Config, p config.Profile, args []string, cwd string) (provider.Launch, error) {
	parsed := Parse(args)
	l := provider.Launch{Args: args, Watch: true, Switch: true}
	if parsed.Worktree {
		l.Watch, l.Switch = false, false
		l.Note = "--worktree: codex runs in another folder, so aswap cannot watch for limits in this run"
		return l, nil
	}
	switch {
	case parsed.ResumeID != "":
		l.SessionID = parsed.ResumeID
	case parsed.Resume && parsed.ResumeLast:
		// `codex resume --last` continues the newest thread of this
		// folder; resolve it now so the run can be watched.
		if id := newestThread(filepath.Join(p.ConfigDir(), "sessions"), cwd); id != "" {
			l.SessionID = id
		} else {
			l.Note = "could not tell which thread `resume --last` will continue; usage limits are not watched in this run"
			l.Watch, l.Switch = false, false
		}
	case parsed.Resume || parsed.Fork:
		// The picker, or a fork whose new id codex chooses: aswap
		// cannot know which thread this run writes.
		l.Note = "a resume picker or fork chooses the thread itself; usage limits are not watched in this run"
		l.Watch, l.Switch = false, false
	}
	// A fresh run is discovered while it goes: see watcher.
	return l, nil
}

func (Provider) Resume(args []string, sessionID, prompt string) []string {
	return Parse(args).ResumeArgs(sessionID, prompt)
}

func (Provider) Watch(cfg *config.Config, p config.Profile, cwd, sessionID string, since time.Time) provider.Watcher {
	return &watcher{
		root:     filepath.Join(p.ConfigDir(), "sessions"),
		cwd:      cwd,
		want:     sessionID,
		since:    since,
		fallback: cfg.FallbackWait(),
		files:    map[string]*tail.File{},
		skip:     map[string]bool{},
	}
}

// AuthStatus asks codex who is signed in. `codex login status` prints a
// line of text and exits non-zero when signed out; aswap never reads
// auth.json or the keyring itself.
func (Provider) AuthStatus(cfg *config.Config, p config.Profile) (provider.Auth, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cfg.CodexBin, "login", "status")
	cmd.Env = p.Env()
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	a := provider.Auth{}
	low := strings.ToLower(text)
	switch {
	case strings.Contains(low, "not logged in"):
		a.LoggedIn = false
	case strings.Contains(low, "logged in"):
		a.LoggedIn = true
	default:
		return a, err
	}
	if a.LoggedIn {
		a.Method = "chatgpt"
		if strings.Contains(low, "api key") {
			a.Method = "api key"
		}
		for _, f := range strings.Fields(text) {
			if strings.Contains(f, "@") {
				a.Email = strings.Trim(f, "()<>,")
			}
		}
	}
	return a, nil
}

// watcher follows the rollout files of one codex run.
//
// Codex has no flag that names a thread up front, so when the run did
// not resume a known id the watcher looks for the rollout file this run
// created in this folder and follows it. A resumed thread keeps writing
// under its own id, which may be a new file, so the match is on the
// thread id in each file's session_meta, not on one path.
type watcher struct {
	root     string
	cwd      string
	want     string // thread id, once known
	since    time.Time
	fallback time.Duration

	files map[string]*tail.File // rollout files we follow
	skip  map[string]bool       // files that belong to someone else
	// lastReset is the newest reset time seen in a usage snapshot; it
	// dates an error that does not carry one.
	lastReset time.Time
}

func (w *watcher) Poll() []provider.Limit {
	w.discover()
	var out []provider.Limit
	for path, f := range w.files {
		for _, b := range f.Lines() {
			h, ok := parseLine(b)
			if !ok {
				continue
			}
			if h.snapshot {
				if h.resetsAt.After(w.lastReset) {
					w.lastReset = h.resetsAt
				}
				continue
			}
			if !h.limit {
				continue
			}
			at := h.at
			if at.IsZero() {
				at = time.Now()
			}
			if at.Before(w.since) {
				continue
			}
			resets := h.resetsAt
			if resets.IsZero() {
				resets = w.lastReset
			}
			if resets.IsZero() || resets.Before(time.Now()) {
				resets = time.Now().Add(w.fallback)
			}
			id := w.want
			if id == "" {
				id = threadOf(path)
			}
			out = append(out, provider.Limit{
				SessionID: id, At: at, ResetsAt: resets,
				Type: h.kind, Text: h.text,
			})
		}
	}
	return out
}

// discover finds the rollout files this run writes. Files are matched
// by the thread id when it is known, and otherwise by the folder codex
// was started in plus a start time inside this run.
func (w *watcher) discover() {
	entries := rolloutFiles(w.root)
	for _, path := range entries {
		if w.skip[path] || w.files[path] != nil {
			continue
		}
		meta, ok := metaOf(path)
		if !ok {
			continue // not written yet; look again next time
		}
		if w.want != "" {
			if !sameID(meta.ID, w.want) && !sameID(meta.SessionID, w.want) {
				w.skip[path] = true
				continue
			}
		} else {
			if !sameDir(meta.CWD, w.cwd) {
				w.skip[path] = true
				continue
			}
			if t := parseTime(meta.Timestamp); !t.IsZero() && t.Before(w.since) {
				w.skip[path] = true // an older thread in the same folder
				continue
			}
			w.want = meta.ID // this run's thread
		}
		// Read the whole file: its first lines may already hold a limit.
		w.files[path] = tail.FromStart(path)
	}
}

// rolloutFiles lists the rollout files under root. Codex lays them out
// as sessions/YYYY/MM/DD/rollout-*.jsonl. The root is resolved first:
// in a profile it is a symlink to the main Codex home's sessions
// folder, and a directory walk does not follow symlinks.
func rolloutFiles(root string) []string {
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	var out []string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // a folder we cannot read is not fatal
		}
		if !d.IsDir() && isRollout(path) {
			out = append(out, path)
		}
		return nil
	})
	return out
}

// newestThread is the thread most recently started in cwd: what
// `codex resume --last` picks up.
func newestThread(root, cwd string) string {
	var best sessionMeta
	var bestAt time.Time
	for _, path := range rolloutFiles(root) {
		m, ok := metaOf(path)
		if !ok || !sameDir(m.CWD, cwd) {
			continue
		}
		at := parseTime(m.Timestamp)
		if best.ID == "" || at.After(bestAt) {
			best, bestAt = m, at
		}
	}
	return best.ID
}

// metaOf reads a rollout file's first record.
func metaOf(path string) (sessionMeta, bool) {
	f, err := os.Open(path)
	if err != nil {
		return sessionMeta{}, false
	}
	defer f.Close()
	buf := make([]byte, 64*1024)
	n, _ := f.Read(buf)
	if n == 0 {
		return sessionMeta{}, false
	}
	first := buf[:n]
	if i := indexByte(first, '\n'); i >= 0 {
		first = first[:i]
	} else {
		return sessionMeta{}, false // the line is still being written
	}
	return readMeta(first)
}

func indexByte(b []byte, c byte) int {
	for i := range b {
		if b[i] == c {
			return i
		}
	}
	return -1
}

func threadOf(path string) string {
	if m, ok := metaOf(path); ok {
		return m.ID
	}
	return ""
}

func sameID(a, b string) bool { return strings.EqualFold(a, b) }

func sameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 == nil && err2 == nil {
		return filepath.Clean(ra) == filepath.Clean(rb)
	}
	return filepath.Clean(a) == filepath.Clean(b)
}
