package update

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"
)

// Module is the package `go install` builds.
const Module = "github.com/" + Repo + "/cmd/aswap"

// DownloadBase is where release assets live; tests point it elsewhere.
var DownloadBase = "https://github.com/" + Repo + "/releases/download/"

// Method is how this aswap was installed, and so how it is updated.
type Method int

const (
	Unknown Method = iota
	Homebrew
	GoInstall
	Binary
	Apt
)

func (m Method) String() string {
	switch m {
	case Homebrew:
		return "Homebrew"
	case GoInstall:
		return "go install"
	case Binary:
		return "release binary"
	case Apt:
		return "apt"
	}
	return "unknown"
}

// Plan says how an update would be installed.
type Plan struct {
	Method Method
	Exe    string // the running executable, symlinks resolved
	Tool   string // brew or go binary, when needed
	Reason string // why Method is Unknown
	Local  bool   // a build from source, replaced by the release binary
}

// Command describes the install for display.
func (p Plan) Command(tag string) string {
	switch p.Method {
	case Homebrew:
		return "brew upgrade " + TapFormula
	case GoInstall:
		return "go install " + Module + "@" + tag
	case Apt:
		return "sudo apt update && sudo apt install --only-upgrade aswap"
	case Binary:
		what := p.Exe
		if p.Local {
			what = "the local build " + p.Exe
		}
		return "download " + AssetName(tag) + ", verify SHA-256, replace " + what
	}
	return ""
}

// AssetName is the release archive for this platform.
func AssetName(tag string) string {
	return fmt.Sprintf("aswap_%s_%s_%s.tar.gz", strings.TrimPrefix(tag, "v"), runtime.GOOS, runtime.GOARCH)
}

// Detect inspects the running executable.
func Detect() Plan {
	exe, err := os.Executable()
	if err != nil {
		return Plan{Reason: "cannot find the running executable: " + err.Error()}
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	mod := ""
	if bi, ok := debug.ReadBuildInfo(); ok {
		mod = bi.Main.Version
	}
	return detect(exe, ldVersion, mod, exec.LookPath)
}

func detect(exe, ld, modVersion string, lookPath func(string) (string, error)) Plan {
	p := Plan{Exe: exe}
	// <prefix>/Cellar/aswap/<version>/bin/aswap
	if i := strings.Index(filepath.ToSlash(exe), "/Cellar/aswap/"); i >= 0 {
		brew := filepath.Join(exe[:i], "bin", "brew")
		if _, err := os.Stat(brew); err != nil {
			b, err := lookPath("brew")
			if err != nil {
				p.Reason = "installed with Homebrew, but brew was not found"
				return p
			}
			brew = b
		}
		p.Method, p.Tool = Homebrew, brew
		return p
	}
	// apt keeps its receipts here, and replacing the binary behind
	// dpkg's back would leave the package database describing a file it
	// no longer owns.
	if isAptInstall(exe) {
		p.Method = Apt
		return p
	}
	if ld != "" {
		return binaryPlan(p, "the release binary")
	}
	if parse(modVersion) != nil && !strings.Contains(modVersion, "+dirty") {
		goBin, err := lookPath("go")
		if err != nil {
			p.Reason = "installed with go install, but go is not on PATH"
			return p
		}
		p.Method, p.Tool = GoInstall, goBin
		return p
	}
	// A build from a checkout (go build, go install ./cmd/aswap, a dirty
	// tree): replace it with the release binary for this platform.
	p.Local = true
	return binaryPlan(p, "this local build")
}

// binaryPlan replaces p.Exe in place with the release archive's binary,
// if its folder is writable.
func binaryPlan(p Plan, what string) Plan {
	dir := filepath.Dir(p.Exe)
	if err := writableDir(dir); err != nil {
		p.Reason = what + " is in a folder aswap cannot write (" + dir +
			"); download the new release from https://github.com/" + Repo + "/releases/latest"
		return p
	}
	p.Method = Binary
	return p
}

// dpkgList is the receipt apt writes for the aswap package; tests point it
// elsewhere.
var dpkgList = "/var/lib/dpkg/info/aswap.list"

func isAptInstall(exe string) bool {
	if !strings.HasPrefix(exe, "/usr/bin/") && !strings.HasPrefix(exe, "/usr/sbin/") {
		return false
	}
	_, err := os.Stat(dpkgList)
	return err == nil
}

func writableDir(dir string) error {
	f, err := os.CreateTemp(dir, ".aswap-write-test-*")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

// Result is the outcome of Install.
type Result struct {
	Version string // version reported by the new binary
	Exe     string // path of the new binary
	Output  string // tail of the tool's output
}

// Install installs release tag using plan, then runs the new binary to
// confirm its version.
func Install(ctx context.Context, plan Plan, tag string) (Result, error) {
	var res Result
	var out []byte
	var err error
	switch plan.Method {
	case Homebrew:
		// brew upgrade only sees a new formula after the tap is updated.
		env := append(os.Environ(), "HOMEBREW_NO_ENV_HINTS=1", "HOMEBREW_NO_AUTO_UPDATE=1")
		if out, err = run(ctx, env, plan.Tool, "update", "--quiet"); err != nil {
			return res, fmt.Errorf("brew update: %w\n%s", err, tail(out))
		}
		var o2 []byte
		o2, err = run(ctx, env, plan.Tool, "upgrade", TapFormula)
		out = append(out, o2...)
		if err != nil {
			return res, fmt.Errorf("brew upgrade: %w\n%s", err, tail(out))
		}
		// the new keg has a new path; the stable link is <prefix>/bin/aswap
		res.Exe = filepath.Join(filepath.Dir(plan.Tool), "aswap")
	case GoInstall:
		env := append(os.Environ(), "GOBIN="+filepath.Dir(plan.Exe), "GOTOOLCHAIN=auto")
		if out, err = run(ctx, env, plan.Tool, "install", Module+"@"+tag); err != nil {
			return res, fmt.Errorf("go install: %w\n%s", err, tail(out))
		}
		res.Exe = plan.Exe
	case Apt:
		return res, errors.New("aswap is installed by apt: run \"sudo apt update && sudo apt install --only-upgrade aswap\"")
	case Binary:
		if err = replaceBinary(ctx, plan.Exe, tag); err != nil {
			return res, err
		}
		res.Exe = plan.Exe
	default:
		return res, errors.New(plan.Reason)
	}
	res.Output = tail(out)
	v, err := binaryVersion(ctx, res.Exe)
	if err != nil {
		return res, fmt.Errorf("installed, but the new binary did not run: %w", err)
	}
	res.Version = v
	if Newer(v, tag) {
		if plan.Method == Homebrew {
			return res, fmt.Errorf("Homebrew still has %s; the formula for %s is not in the tap yet, try again later", v, tag)
		}
		return res, fmt.Errorf("installed binary reports %s, expected %s", v, tag)
	}
	return res, nil
}

func run(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	return cmd.CombinedOutput()
}

// binaryVersion runs `<exe> version` without its own network check.
func binaryVersion(ctx context.Context, exe string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "version")
	cmd.Env = append(os.Environ(), "ASWAP_NO_UPDATE_CHECK=1")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(out)) // "aswap v0.3.0"
	if len(f) < 2 {
		return "", fmt.Errorf("unexpected output %q", strings.TrimSpace(string(out)))
	}
	return f[1], nil
}

func tail(b []byte) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	return strings.Join(lines, "\n")
}

// replaceBinary downloads the release archive for this platform, checks it
// against checksums.txt, and atomically replaces exe.
func replaceBinary(ctx context.Context, exe, tag string) error {
	name := AssetName(tag)
	base := DownloadBase + tag + "/"
	sums, err := download(ctx, base+"checksums.txt", 1<<20)
	if err != nil {
		return fmt.Errorf("checksums: %w", err)
	}
	want := ""
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) == 2 && f[1] == name {
			want = f[0]
		}
	}
	if want == "" {
		return fmt.Errorf("no release archive for this platform (%s)", name)
	}
	arch, err := download(ctx, base+name, 100<<20)
	if err != nil {
		return fmt.Errorf("download %s: %w", name, err)
	}
	if got := sha256.Sum256(arch); hex.EncodeToString(got[:]) != want {
		return fmt.Errorf("checksum mismatch for %s: refusing to install", name)
	}
	bin, err := extractAswap(arch)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(exe), ".aswap-new-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(bin); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), exe)
}

func download(ctx context.Context, url string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "aswap/"+Current())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

func extractAswap(arch []byte) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(arch))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, errors.New("archive has no aswap binary")
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg && filepath.Base(h.Name) == "aswap" {
			return io.ReadAll(io.LimitReader(tr, 100<<20))
		}
	}
}
