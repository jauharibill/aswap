package telemetry

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/update"
)

func testHome(t *testing.T) {
	t.Helper()
	t.Setenv("ASWAP_HOME", t.TempDir())
}

func TestPingIsOffByDefault(t *testing.T) {
	testHome(t)
	hits := 0
	t.Setenv("ASWAP_PING_URL", pingServer(t, &hits))
	Ping(&config.Config{}, "run")
	Ping(nil, "run")
	if hits != 0 {
		t.Fatalf("off (or nil config) must not ping, got %d", hits)
	}
}

func TestPingSendsVersionPlatformAndID(t *testing.T) {
	testHome(t)
	var got atomic.Value
	t.Setenv("ASWAP_PING_URL", pingServer(t, nil, func(r *http.Request) { got.Store(r.URL.RawQuery) }))
	cfg := &config.Config{Telemetry: true, InstallID: "11111111-2222-4333-8444-555555555555"}
	Ping(cfg, "run")
	q := got.Load()
	if q == nil {
		t.Fatal("no ping arrived")
	}
	for _, want := range []string{
		"id=11111111-2222-4333-8444-555555555555",
		"v=" + regexp.QuoteMeta(update.Current()),
		"os=" + regexp.QuoteMeta(runtime.GOOS), "arch=", "event=run",
	} {
		re := regexp.MustCompile(want)
		if !re.MatchString(q.(string)) {
			t.Fatalf("query %q misses %s", q, want)
		}
	}
}

func TestPingCapsAtOnePerHour(t *testing.T) {
	testHome(t)
	hits := 0
	t.Setenv("ASWAP_PING_URL", pingServer(t, &hits))
	cfg := &config.Config{Telemetry: true, InstallID: "x"}
	Ping(cfg, "run")
	Ping(cfg, "run")
	Ping(cfg, "codex") // another event may ping at once
	if hits != 2 {
		t.Fatalf("hits = %d, want one per event", hits)
	}
}

func TestNewIDIsUUIDShaped(t *testing.T) {
	id := NewID()
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id) {
		t.Fatalf("id = %q", id)
	}
	if NewID() == id {
		t.Fatal("ids must differ")
	}
}

// pingServer starts a counting /ping; when record is given it is called
// with every request.
func pingServer(t *testing.T, hits *int, record ...func(*http.Request)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			*hits++
		}
		for _, f := range record {
			f(r)
		}
		w.WriteHeader(204)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}
