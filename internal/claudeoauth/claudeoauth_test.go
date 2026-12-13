package claudeoauth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeCred(t *testing.T, dir, access, refresh string, expires time.Time) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := map[string]any{"claudeAiOauth": map[string]any{
		"accessToken":  access,
		"refreshToken": refresh,
		"expiresAt":    expires.UnixMilli(),
	}}
	b, _ := json.Marshal(raw)
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func probeServer(t *testing.T, status int) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("probe path = %q", r.URL.Path)
		}
		seen = append(seen, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(ts.Close)
	return ts, &seen
}

func TestStatesAcceptsValidToken(t *testing.T) {
	dir := t.TempDir()
	writeCred(t, dir, "oat-1", "refresh-1", time.Now().Add(2*time.Hour))
	api, _ := probeServer(t, 0)

	store := NewStore(dir)
	store.API = api.URL
	states := store.States(context.Background())
	if len(states) != 1 {
		t.Fatalf("states = %v", states)
	}
	st := states[0]
	if !st.SignedIn || !st.Valid || !st.Checked {
		t.Fatalf("state = %+v, want valid", st)
	}
	if got := st.Describe(); !strings.HasPrefix(got, "valid until ") {
		t.Fatalf("describe = %q", got)
	}
}

func TestStatesRefreshesRejectedToken(t *testing.T) {
	dir := t.TempDir()
	writeCred(t, dir, "oat-old", "refresh-1", time.Now().Add(2*time.Hour))
	api, seen := probeServer(t, http.StatusUnauthorized)
	// The second probe must pass, as if the refreshed token is accepted.
	token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "oat-new", "refresh_token": "refresh-2", "expires_in": 3600,
		})
	}))
	defer token.Close()
	api.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if strings.HasSuffix(r.Header.Get("Authorization"), "oat-new") {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	})

	store := NewStore(dir)
	store.API = api.URL
	store.TokenURL = token.URL
	states := store.States(context.Background())
	if len(states) != 1 || !states[0].Valid {
		t.Fatalf("states = %+v, want a valid login after refresh", states)
	}
	if len(*seen) < 2 || (*seen)[0] != "oat-old" || (*seen)[len(*seen)-1] != "oat-new" {
		t.Fatalf("probes = %v, want oat-old then oat-new", *seen)
	}
	// The refresh is written back for Claude Code.
	b, err := os.ReadFile(filepath.Join(dir, ".credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "oat-new") || !strings.Contains(string(b), "refresh-2") {
		t.Fatalf("credentials = %s, want the refreshed pair", b)
	}
}

func TestStatesReportsDeadRefreshToken(t *testing.T) {
	dir := t.TempDir()
	writeCred(t, dir, "oat-old", "refresh-dead", time.Now().Add(-time.Hour))
	api, _ := probeServer(t, http.StatusUnauthorized)
	token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"Refresh token expired"}`))
	}))
	defer token.Close()

	store := NewStore(dir)
	store.API = api.URL
	store.TokenURL = token.URL
	states := store.States(context.Background())
	if len(states) != 1 {
		t.Fatalf("states = %v", states)
	}
	if states[0].Valid || !strings.Contains(states[0].Describe(), "Refresh token expired") {
		t.Fatalf("describe = %q, want the refresh failure named", states[0].Describe())
	}
}

func TestSignedInNeedsNoNetwork(t *testing.T) {
	dir := t.TempDir()
	writeCred(t, dir, "oat-1", "refresh-1", time.Now().Add(2*time.Hour))
	store := NewStore(dir)
	store.API = "http://127.0.0.1:1"
	st := store.SignedIn(dir)
	if !st.SignedIn || st.Checked {
		t.Fatalf("state = %+v, want signed in and unchecked", st)
	}
	if got := st.Describe(); got != "expires "+st.ExpiresAt.Local().Format("15:04")+", not checked" {
		t.Fatalf("describe = %q", got)
	}
}

func TestStatesSkipsADirWithoutLogin(t *testing.T) {
	empty := t.TempDir()
	store := NewStore(empty)
	store.API = "http://127.0.0.1:1"
	if states := store.States(context.Background()); len(states) != 0 {
		t.Fatalf("states = %v, want none", states)
	}
	if got := store.SignedIn(empty).Describe(); got != "not signed in" {
		t.Fatalf("describe = %q", got)
	}
}

func TestNewestPicksTheCurrentLogin(t *testing.T) {
	stale := &credential{access: "old", expiresAt: time.Date(2026, 11, 14, 22, 20, 0, 0, time.UTC).UnixMilli()}
	current := &credential{access: "new", expiresAt: time.Date(2026, 12, 13, 16, 8, 0, 0, time.UTC).UnixMilli()}
	if got := newest(stale, current); got.access != "new" {
		t.Fatalf("newest = %s, want the login that expires last", got.access)
	}
	if got := newest(current, stale); got.access != "new" {
		t.Fatalf("newest = %s, want the login that expires last", got.access)
	}
	if got := newest(nil, current); got != current {
		t.Fatalf("newest(nil) = %v", got)
	}
	if got := newest(stale, nil); got != stale {
		t.Fatalf("newest(x, nil) = %v", got)
	}
}

// A read-only store (aswap status, aswap set) never refreshes: that would
// rotate the refresh token out from under a running Claude Code session.
func TestReadOnlyStoreNeverRefreshes(t *testing.T) {
	expired := t.TempDir()
	writeCred(t, expired, "oat-expired", "refresh-1", time.Now().Add(-time.Hour))
	rejected := t.TempDir()
	writeCred(t, rejected, "oat-rejected", "refresh-2", time.Now().Add(time.Hour))
	api, seen := probeServer(t, http.StatusUnauthorized)
	refreshes := 0
	token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshes++
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "oat-new", "refresh_token": "refresh-new", "expires_in": 3600,
		})
	}))
	defer token.Close()

	store := NewStore(expired, rejected)
	store.API = api.URL
	store.TokenURL = token.URL
	store.ReadOnly = true
	states := store.States(context.Background())
	if refreshes != 0 {
		t.Fatalf("read-only store refreshed %d time(s)", refreshes)
	}
	byDir := map[string]State{}
	for _, st := range states {
		byDir[st.Dir] = st
	}
	if st := byDir[expired]; st.Checked || !strings.HasPrefix(st.Describe(), "expired ") {
		t.Fatalf("expired login = %+v (%q), want an unchecked expired login", st, st.Describe())
	}
	if st := byDir[rejected]; st.Valid || !strings.Contains(st.Describe(), "rejected") {
		t.Fatalf("rejected login = %q", st.Describe())
	}
	for _, tok := range *seen {
		if tok == "oat-expired" {
			t.Fatal("an expired token was probed")
		}
	}
	if !store.Available() {
		t.Fatal("an expired login with a refresh token must still count as available")
	}
	if refreshes != 0 {
		t.Fatalf("Available refreshed %d time(s)", refreshes)
	}
	for _, dir := range []string{expired, rejected} {
		b, _ := os.ReadFile(filepath.Join(dir, ".credentials.json"))
		if strings.Contains(string(b), "oat-new") {
			t.Fatalf("read-only store rewrote %s", dir)
		}
	}
}

// After a rejected token is replaced, the state shows the new login's
// expiry, not the old one's.
func TestStatesReportsTheRefreshedExpiry(t *testing.T) {
	dir := t.TempDir()
	writeCred(t, dir, "oat-old", "refresh-1", time.Now().Add(-30*time.Second).Add(2*time.Minute))
	api, _ := probeServer(t, 0)
	api.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.Header.Get("Authorization"), "oat-new") {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "oat-new", "refresh_token": "refresh-2", "expires_in": 8 * 3600,
		})
	}))
	defer token.Close()
	store := NewStore(dir)
	store.API = api.URL
	store.TokenURL = token.URL
	states := store.States(context.Background())
	if len(states) != 1 || !states[0].Valid {
		t.Fatalf("states = %+v", states)
	}
	if until := time.Until(states[0].ExpiresAt); until < 7*time.Hour {
		t.Fatalf("expiry = %v from now, want the refreshed token's (~8h)", until)
	}
}
