package update

import (
	"context"
	"net/http"
	"net/http/httptest"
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

func TestHowToUpdate(t *testing.T) {
	for _, c := range []struct {
		exe  string
		goi  bool
		want string
	}{
		{"/opt/homebrew/Cellar/aswap/0.2.0/bin/aswap", false, "brew upgrade jauharibill/tap/aswap"},
		{"/usr/local/Cellar/aswap/0.2.0/bin/aswap", true, "brew upgrade"},
		{"/home/me/go/bin/aswap", true, "go install github.com/jauharibill/aswap/cmd/aswap@v0.3.0"},
		{"/usr/local/bin/aswap", false, "releases/latest"},
	} {
		if got := howToUpdate(c.exe, c.goi, "v0.3.0"); !strings.Contains(got, c.want) {
			t.Errorf("howToUpdate(%q, %v) = %q", c.exe, c.goi, got)
		}
	}
}
