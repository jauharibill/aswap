package claudeoauth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUsageLimited(t *testing.T) {
	future := time.Now().Add(5 * time.Hour)
	cases := []struct {
		name string
		u    Usage
		kind string
		ok   bool
	}{
		{"full five hour", Usage{FiveHour: Window{Utilization: 100, ResetsAt: future}}, "five_hour", true},
		{"full five hour precise", Usage{FiveHour: Window{Utilization: 100, ResetsAt: future}, SevenDay: Window{Utilization: 99}}, "five_hour", true},
		{"full week", Usage{SevenDay: Window{Utilization: 100, ResetsAt: future}}, "seven_day", true},
		{"nearly full", Usage{FiveHour: Window{Utilization: 99, ResetsAt: future}, SevenDay: Window{Utilization: 80, ResetsAt: future}}, "", false},
		{"full but no reset time", Usage{FiveHour: Window{Utilization: 100}}, "", false},
		{"open", Usage{}, "", false},
	}
	for _, c := range cases {
		kind, _, ok := c.u.Limited()
		if ok != c.ok || (ok && kind != c.kind) {
			t.Errorf("%s: got %q %v, want %q %v", c.name, kind, ok, c.kind, c.ok)
		}
	}
}

// storedLogin puts a Claude Code login into dir whose token the API
// server will accept.
func storedLogin(t *testing.T, dir, token string) {
	t.Helper()
	cred := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"%s","refreshToken":"","expiresAt":%d}}`,
		token, time.Now().Add(24*time.Hour).UnixMilli())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(cred), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStoreUsageFetchesAndParses(t *testing.T) {
	dir := t.TempDir()
	storedLogin(t, dir, "tok")
	var gotQuery, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		gotAuth = r.Header.Get("Authorization")
		fmt.Fprint(w, `{"five_hour":{"utilization":97,"utilization_precise":96.4,"resets_at":"2026-12-19T13:30:00Z"},
			"seven_day":{"utilization":97,"utilization_precise":96.4,"resets_at":"2026-12-26T08:00:00Z"}}`)
	}))
	defer srv.Close()
	t.Setenv("ASWAP_USAGE_URL", srv.URL)
	u, err := NewStore(dir).Usage(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if gotQuery != "skip_spend=1" || gotAuth != "Bearer tok" {
		t.Errorf("query %q auth %q", gotQuery, gotAuth)
	}
	if u.FiveHour.Utilization != 96.4 || u.FiveHour.ResetsAt.Year() != 2026 {
		t.Errorf("five hour parsed %+v", u.FiveHour)
	}
	if _, _, ok := u.Limited(); ok {
		t.Error("96% is not a limit")
	}
}

func TestStoreUsageReportsALimit(t *testing.T) {
	dir := t.TempDir()
	storedLogin(t, dir, "tok")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"five_hour":{"utilization_precise":100,"resets_at":"2026-12-19T13:30:00Z"}}`)
	}))
	defer srv.Close()
	t.Setenv("ASWAP_USAGE_URL", srv.URL)
	u, err := NewStore(dir).Usage(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	kind, resets, ok := u.Limited()
	if !ok || kind != "five_hour" || resets.IsZero() {
		t.Errorf("want the five_hour limit, got %q %v %v", kind, resets, ok)
	}
}

func TestUsageWithoutALogin(t *testing.T) {
	dir := t.TempDir()
	if _, err := NewStore(dir).Usage(context.Background(), dir); err == nil {
		t.Error("no login, no answer: an error is expected")
	}
}
