package claudeoauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Window is one usage-limit window as the API reports it.
type Window struct {
	Utilization float64
	ResetsAt    time.Time
}

// Usage is how much quota a login has left, straight from the API's
// /api/oauth/usage endpoint — the same answer Claude Code's /usage
// command shows.
type Usage struct {
	FiveHour Window
	SevenDay Window
}

// Limited reports the window that is in force, when one is. A full
// reading without a reset time says nothing aswap can act on.
func (u Usage) Limited() (kind string, resets time.Time, ok bool) {
	if limitedWindow(u.FiveHour) {
		return "five_hour", u.FiveHour.ResetsAt, true
	}
	if limitedWindow(u.SevenDay) {
		return "seven_day", u.SevenDay.ResetsAt, true
	}
	return "", time.Time{}, false
}

func limitedWindow(w Window) bool {
	return w.Utilization >= 100 && !w.ResetsAt.IsZero()
}

// Usage asks the API whether the login stored in dir still has usage
// left. The token is refreshed first when it is about to expire, and
// the refresh is kept where Claude Code's own would be.
func (s *Store) Usage(ctx context.Context, dir string) (Usage, error) {
	s.mu.Lock()
	s.ensureLocked()
	var found *credential
	for _, c := range s.creds {
		if c.dir == dir {
			found = c
			break
		}
	}
	api := s.API
	if api == "" {
		api = defaultAPI
	}
	s.mu.Unlock()
	if found == nil {
		return Usage{}, errors.New("no Claude Code login in " + dir)
	}
	token, err := s.liveToken(found)
	if err != nil {
		return Usage{}, err
	}
	return s.usageWithToken(ctx, api, token)
}

func (s *Store) usageWithToken(ctx context.Context, api, token string) (Usage, error) {
	endpoint := api + "/api/oauth/usage?skip_spend=1"
	if override := os.Getenv("ASWAP_USAGE_URL"); override != "" {
		// Tests point the endpoint at a local server.
		endpoint = override + "?skip_spend=1"
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Usage{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", UserAgent())
	resp, err := s.client.Do(req)
	if err != nil {
		return Usage{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Usage{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return Usage{}, &unauthorized{status: resp.StatusCode}
	}
	if resp.StatusCode != http.StatusOK {
		return Usage{}, fmt.Errorf("usage endpoint answered %s: %s",
			resp.Status, strings.TrimSpace(string(body)))
	}
	var out struct {
		Err struct {
			Type string `json:"type"`
		} `json:"error"`
		FiveHour usageWindow `json:"five_hour"`
		SevenDay usageWindow `json:"seven_day"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return Usage{}, err
	}
	if out.Err.Type != "" {
		return Usage{}, errors.New("usage endpoint: " + out.Err.Type)
	}
	return Usage{FiveHour: out.FiveHour.window(), SevenDay: out.SevenDay.window()}, nil
}

// usageWindow is the API's shape for one limit window.
type usageWindow struct {
	Utilization        float64 `json:"utilization"`
	UtilizationPrecise float64 `json:"utilization_precise"`
	ResetsAt           string  `json:"resets_at"`
}

func (w usageWindow) window() Window {
	out := Window{}
	out.Utilization = w.Utilization
	if w.UtilizationPrecise > 0 {
		out.Utilization = w.UtilizationPrecise
	}
	if w.ResetsAt != "" {
		out.ResetsAt, _ = time.Parse(time.RFC3339, w.ResetsAt)
	}
	return out
}
