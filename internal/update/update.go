// Package update checks GitHub for a newer aswap release.
//
// It follows the redirect of github.com/<repo>/releases/latest instead of
// calling the GitHub API, so checks do not use up the API's hourly quota.
// The last answer is kept in ~/.aswap/update.json.
package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/jauharibill/aswap/internal/config"
)

// Repo is the GitHub repository releases come from.
const Repo = "jauharibill/aswap"

// LatestURL answers with a redirect to the newest release's tag page.
// Tests point it at a local server.
var LatestURL = "https://github.com/" + Repo + "/releases/latest"

// ldVersion is filled from main by SetLDVersion (release builds set it
// with -ldflags).
var ldVersion string

// SetLDVersion records the version a release build was stamped with.
func SetLDVersion(v string) { ldVersion = v }

// Current is the running version, e.g. "v0.2.0", or "dev" for a local build.
func Current() string {
	if ldVersion != "" {
		return ldVersion
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

// viaGoInstall reports whether this binary came from `go install …@version`.
func viaGoInstall() bool {
	if ldVersion != "" {
		return false
	}
	bi, ok := debug.ReadBuildInfo()
	return ok && bi.Main.Version != "" && bi.Main.Version != "(devel)"
}

// State is the cached result of the last check.
type State struct {
	Latest    string    `json:"latest"`
	CheckedAt time.Time `json:"checked_at"`
}

func statePath() string { return filepath.Join(config.Home(), "update.json") }

// Load returns the cached result (zero if there is none).
func Load() State {
	var s State
	if b, err := os.ReadFile(statePath()); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

func save(s State) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(statePath(), append(b, '\n'), 0o600)
}

// Check asks GitHub for the newest release tag and caches it.
func Check(ctx context.Context) (State, error) {
	tag, err := fetchLatest(ctx)
	if err != nil {
		return Load(), err
	}
	s := State{Latest: tag, CheckedAt: time.Now()}
	return s, save(s)
}

func fetchLatest(ctx context.Context) (string, error) {
	client := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, LatestURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "aswap/"+Current())
	// Without an Accept header GitHub served a redirect to the previous
	// release for several minutes after a new one; curl's */* got the new one.
	req.Header.Set("Accept", "*/*")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if resp.StatusCode < 300 || resp.StatusCode > 399 || loc == "" {
		return "", fmt.Errorf("unexpected answer from %s: %s", LatestURL, resp.Status)
	}
	dir, tag := path.Split(strings.TrimRight(loc, "/"))
	if !strings.HasSuffix(dir, "/tag/") || parse(tag) == nil {
		return "", errors.New("no release tag in " + loc)
	}
	return tag, nil
}

// Newer reports whether latest is a higher version than current.
// A "dev" build or an unreadable version is never told to update.
func Newer(current, latest string) bool {
	c, l := parse(current), parse(latest)
	if c == nil || l == nil {
		return false
	}
	for i := range 3 {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	// Same numbers: a release beats a pre-release or a pseudo-version
	// (v0.2.0-0.2026…-abcdef is a build from before v0.2.0).
	return c[3] == 1 && l[3] == 0
}

// parse reads "v1.2.3" into [1 2 3 pre], where pre is 1 when a "-…"
// pre-release suffix follows ("+build" metadata is ignored).
func parse(v string) []int {
	v, ok := strings.CutPrefix(v, "v")
	if !ok {
		return nil
	}
	if i := strings.IndexByte(v, '+'); i >= 0 {
		v = v[:i]
	}
	pre := 0
	if i := strings.IndexByte(v, '-'); i >= 0 {
		v, pre = v[:i], 1
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return nil
	}
	out := make([]int, 4)
	out[3] = pre
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil
		}
		out[i] = n
	}
	return out
}

// TapFormula is the Homebrew formula: brew install jauharibill/tap/aswap.
const TapFormula = "jauharibill/tap/aswap"

// Notice is the message shown when latest is newer than the running build.
func Notice(latest string) string {
	exe, _ := os.Executable()
	return fmt.Sprintf("[aswap] update available: %s → %s (%s)", Current(), latest, howToUpdate(exe, viaGoInstall(), latest))
}

// howToUpdate says how to get latest, given how this binary was installed.
func howToUpdate(exe string, goInstall bool, latest string) string {
	switch {
	case strings.Contains(filepath.ToSlash(exe), "/Cellar/aswap/"):
		return "run: brew upgrade " + TapFormula
	case goInstall:
		return "run: go install github.com/" + Repo + "/cmd/aswap@" + latest
	}
	return "download it from https://github.com/" + Repo + "/releases/latest"
}

// Enabled reports whether update checks are on: they are unless
// ASWAP_NO_UPDATE_CHECK is set or the build is a local "dev" build.
func Enabled() bool {
	return os.Getenv("ASWAP_NO_UPDATE_CHECK") == "" && Current() != "dev"
}

// Background runs one check per `aswap run`: it shows what the previous
// check found right away, checks again without delaying the caller, and
// Finish shows a newer version the new check found, if not shown already.
type Background struct {
	shown string
	done  chan State
}

// Start prints the cached notice (if any) and starts a fresh check.
func Start(print func(string)) *Background {
	b := &Background{done: make(chan State, 1)}
	if !Enabled() {
		close(b.done)
		return b
	}
	if s := Load(); Newer(Current(), s.Latest) {
		print(Notice(s.Latest))
		b.shown = s.Latest
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		s, err := Check(ctx)
		if err == nil {
			b.done <- s
		}
		close(b.done)
	}()
	return b
}

// Finish prints a notice for a newer version found by this run's check.
// It waits at most wait for the check to finish.
func (b *Background) Finish(print func(string), wait time.Duration) {
	select {
	case s, ok := <-b.done:
		if ok && s.Latest != b.shown && Newer(Current(), s.Latest) {
			print(Notice(s.Latest))
		}
	case <-time.After(wait):
	}
}
