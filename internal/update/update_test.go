package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		cur, latest string
		want        bool
	}{
		{"v0.1.0", "v0.2.0", true},
		{"v0.1.9", "v0.1.10", true},
		{"v1.0.0", "v0.9.9", false},
		{"v0.2.0", "v0.2.0", false},
		{"v0.2.0-0.20261212105721-304203cf6216", "v0.2.0", true},
		{"v0.2.1-0.20261212105721-304203cf6216+dirty", "v0.2.0", false},
		{"v0.2.0+dirty", "v0.2.0", false},
		{"dev", "v9.0.0", false},
		{"v0.1.0", "", false},
		{"v0.1.0", "latest", false},
	} {
		if got := Newer(c.cur, c.latest); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.cur, c.latest, got)
		}
	}
}

// fakeGitHub answers like github.com/<repo>/releases/latest.
func fakeGitHub(t *testing.T, tag string) *int {
	t.Helper()
	hits := new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*hits++
		if r.Method != http.MethodHead || !strings.HasPrefix(r.Header.Get("User-Agent"), "aswap/") {
			t.Errorf("request %s %q", r.Method, r.Header.Get("User-Agent"))
		}
		http.Redirect(w, r, "https://github.com/"+Repo+"/releases/tag/"+tag, http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	old := LatestURL
	LatestURL = srv.URL + "/releases/latest"
	t.Cleanup(func() { LatestURL = old })
	t.Setenv("ASWAP_HOME", t.TempDir())
	t.Setenv("ASWAP_NO_UPDATE_CHECK", "")
	return hits
}

func setVersion(t *testing.T, v string) {
	t.Helper()
	old := ldVersion
	ldVersion = v
	t.Cleanup(func() { ldVersion = old })
}

func TestCheckCaches(t *testing.T) {
	fakeGitHub(t, "v0.3.0")
	s, err := Check(context.Background())
	if err != nil || s.Latest != "v0.3.0" {
		t.Fatalf("%+v %v", s, err)
	}
	if Load().Latest != "v0.3.0" {
		t.Fatal("not cached")
	}
}

func TestCheckRejectsOddRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://github.com/login", http.StatusFound)
	}))
	defer srv.Close()
	old := LatestURL
	LatestURL = srv.URL
	defer func() { LatestURL = old }()
	t.Setenv("ASWAP_HOME", t.TempDir())
	if _, err := Check(context.Background()); err == nil {
		t.Fatal("expected an error")
	}
}

func TestBackground(t *testing.T) {
	hits := fakeGitHub(t, "v0.3.0")
	setVersion(t, "v0.2.0")
	var got []string
	print := func(s string) { got = append(got, s) }

	// First run: nothing cached, so nothing before claude; the check finds v0.3.0.
	b := Start(print)
	if len(got) != 0 {
		t.Fatalf("printed before any check: %q", got)
	}
	b.Finish(print, 5*time.Second)
	if len(got) != 1 || !strings.Contains(got[0], "v0.2.0 → v0.3.0") {
		t.Fatalf("after first check: %q", got)
	}

	// Next run: shown at the start from the cache, not again at the end.
	got = nil
	b = Start(print)
	b.Finish(print, 5*time.Second)
	if len(got) != 1 {
		t.Fatalf("second run printed %q", got)
	}
	if *hits != 2 {
		t.Fatalf("want one check per run, got %d", *hits)
	}
}

func TestBackgroundOff(t *testing.T) {
	hits := fakeGitHub(t, "v0.3.0")
	setVersion(t, "v0.2.0")
	t.Setenv("ASWAP_NO_UPDATE_CHECK", "1")
	var got []string
	Start(func(s string) { got = append(got, s) }).Finish(func(s string) { got = append(got, s) }, time.Second)
	if len(got) != 0 || *hits != 0 {
		t.Fatalf("check ran while turned off: %q, %d hits", got, *hits)
	}
	setVersion(t, "")
	t.Setenv("ASWAP_NO_UPDATE_CHECK", "")
	if Current() == "dev" && Enabled() {
		t.Fatal("dev builds must not check")
	}
}

func TestUpToDateIsQuiet(t *testing.T) {
	fakeGitHub(t, "v0.3.0")
	setVersion(t, "v0.3.0")
	var got []string
	Start(func(s string) { got = append(got, s) }).Finish(func(s string) { got = append(got, s) }, 5*time.Second)
	if len(got) != 0 {
		t.Fatalf("printed %q", got)
	}
}

func TestDetect(t *testing.T) {
	dir := t.TempDir()
	look := func(name string) (string, error) { return "/usr/bin/" + name, nil }
	none := func(string) (string, error) { return "", errors.New("not found") }

	p := detect("/no/such/prefix/Cellar/aswap/0.2.0/bin/aswap", "v0.2.0", "", look)
	if p.Method != Homebrew || p.Tool != "/usr/bin/brew" {
		t.Errorf("homebrew: %+v", p)
	}
	if p := detect("/no/such/prefix/Cellar/aswap/0.2.0/bin/aswap", "", "", none); p.Method != Unknown {
		t.Errorf("homebrew without brew: %+v", p)
	}
	if p := detect(filepath.Join(dir, "aswap"), "v0.2.0", "", look); p.Method != Binary {
		t.Errorf("release binary: %+v", p)
	}
	if p := detect("/no/such/dir/aswap", "v0.2.0", "", look); p.Method != Unknown || !strings.Contains(p.Reason, "cannot write") {
		t.Errorf("unwritable: %+v", p)
	}
	if p := detect(filepath.Join(dir, "aswap"), "", "v0.2.0", look); p.Method != GoInstall || p.Tool != "/usr/bin/go" {
		t.Errorf("go install: %+v", p)
	}
	if p := detect(filepath.Join(dir, "aswap"), "", "v0.2.1-0.20261212-abc+dirty", look); p.Method != Binary || !p.Local {
		t.Errorf("dirty build: %+v", p)
	}
	if p := detect(filepath.Join(dir, "aswap"), "", "(devel)", look); p.Method != Binary || !p.Local {
		t.Errorf("devel: %+v", p)
	}
	if p := detect("/no/such/dir/aswap", "", "(devel)", look); p.Method != Unknown || !strings.Contains(p.Reason, "local build") {
		t.Errorf("unwritable local build: %+v", p)
	}
}

func TestDetectApt(t *testing.T) {
	dir := t.TempDir()
	receipt := filepath.Join(dir, "aswap.list")
	old := dpkgList
	dpkgList = receipt
	t.Cleanup(func() { dpkgList = old })
	look := func(name string) (string, error) { return "/usr/bin/" + name, nil }

	// No receipt yet: a binary in /usr/bin is still just a binary.
	if p := detect("/usr/bin/aswap", "v0.2.0", "", look); p.Method == Apt {
		t.Fatalf("apt without dpkg receipt: %+v", p)
	}
	if err := os.WriteFile(receipt, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	p := detect("/usr/bin/aswap", "v0.2.0", "", look)
	if p.Method != Apt {
		t.Fatalf("apt install: %+v", p)
	}
	if cmd := p.Command("v0.3.0"); !strings.Contains(cmd, "apt install --only-upgrade aswap") {
		t.Fatalf("command = %q", cmd)
	}
	// A go install into ~/go/bin is not dpkg's, receipt or not.
	if p := detect(filepath.Join(dir, "aswap"), "", "v0.2.0", look); p.Method != GoInstall {
		t.Fatalf("go install under an apt receipt: %+v", p)
	}
}

// fakeRelease serves checksums.txt and an archive holding script as "aswap".
func fakeRelease(t *testing.T, tag, script string, corrupt bool) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	dirName := strings.TrimSuffix(AssetName(tag), ".tar.gz")
	tw.WriteHeader(&tar.Header{Name: dirName + "/LICENSE", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg})
	tw.Write([]byte("MIT"))
	tw.WriteHeader(&tar.Header{Name: dirName + "/aswap", Mode: 0o755, Size: int64(len(script)), Typeflag: tar.TypeReg})
	tw.Write([]byte(script))
	tw.Close()
	gz.Close()
	arch := buf.Bytes()
	sum := sha256.Sum256(arch)
	if corrupt {
		sum[0] ^= 0xff
	}
	sums := hex.EncodeToString(sum[:]) + "  " + AssetName(tag) + "\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + tag + "/checksums.txt":
			w.Write([]byte(sums))
		case "/" + tag + "/" + AssetName(tag):
			w.Write(arch)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	old := DownloadBase
	DownloadBase = srv.URL + "/"
	t.Cleanup(func() { DownloadBase = old })
}

func TestInstallBinary(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "aswap")
	os.WriteFile(exe, []byte("old"), 0o755)
	fakeRelease(t, "v0.3.0", "#!/bin/sh\necho aswap v0.3.0\n", false)
	res, err := Install(context.Background(), Plan{Method: Binary, Exe: exe}, "v0.3.0")
	if err != nil {
		t.Fatal(err)
	}
	if res.Version != "v0.3.0" {
		t.Fatalf("version %q", res.Version)
	}
	if fi, _ := os.Stat(exe); fi.Mode().Perm() != 0o755 {
		t.Errorf("mode %v", fi.Mode())
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), ".aswap-new-*")); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
}

func TestInstallBinaryBadChecksum(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "aswap")
	os.WriteFile(exe, []byte("old"), 0o755)
	fakeRelease(t, "v0.3.0", "#!/bin/sh\necho aswap v0.3.0\n", true)
	_, err := Install(context.Background(), Plan{Method: Binary, Exe: exe}, "v0.3.0")
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("want checksum error, got %v", err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "old" {
		t.Error("binary replaced despite a bad checksum")
	}
}

func TestInstallBinaryWrongVersion(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "aswap")
	fakeRelease(t, "v0.3.0", "#!/bin/sh\necho aswap v0.2.0\n", false)
	if _, err := Install(context.Background(), Plan{Method: Binary, Exe: exe}, "v0.3.0"); err == nil {
		t.Fatal("want an error when the new binary reports an older version")
	}
}

func TestInstallUnknown(t *testing.T) {
	_, err := Install(context.Background(), Plan{Reason: "this is a local build"}, "v0.3.0")
	if err == nil || err.Error() != "this is a local build" {
		t.Fatal(err)
	}
}
