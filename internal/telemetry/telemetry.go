// Package telemetry sends an anonymous ping so the project can count
// how many people use aswap. It is on by default; `aswap telemetry off`
// stops it. The payload carries only the running version, the platform,
// a random install id and the event name. API keys, model names and
// request contents never leave the machine.
package telemetry

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"time"

	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/update"
)

// Endpoint receives the pings. Tests point it at a local server;
// ASWAP_PING_URL overrides it for the same purpose.
var endpoint = "https://aswap.bill.web.id/ping"

// hourly is how often one event may ping again.
const hourly = time.Hour

// On reports whether telemetry is on: the default (no preference in
// the config) counts, and only an explicit off does not.
func On(cfg *config.Config) bool {
	return cfg != nil && (cfg.Telemetry == nil || *cfg.Telemetry)
}

// SetTelemetry stores an explicit on or off in the config.
func SetTelemetry(cfg *config.Config, on bool) {
	v := on
	cfg.Telemetry = &v
}

// NewID is the random install id `aswap telemetry on` stores.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// Ping reports one use of aswap, at most hourly per event, and never
// says anything when it fails. It is meant to be called on `aswap run`
// and `aswap update`; when cfg is nil, or telemetry is off, it does
// nothing.
func Ping(cfg *config.Config, event string) {
	if !On(cfg) {
		return
	}
	// Counting needs an install id; make one up on the first ping and
	// keep it with the config.
	if cfg.InstallID == "" {
		cfg.InstallID = NewID()
		_ = cfg.Save()
	}
	// An hourly cap keeps one long session from flooding the log; a
	// missed ping because aswap exited first loses nothing that matters.
	due := false
	_, _ = config.UpdateState(func(s *config.State) {
		if s.LastPing == nil {
			s.LastPing = map[string]time.Time{}
		}
		if now := time.Now(); now.Sub(s.LastPing[event]) >= hourly {
			s.LastPing[event] = now
			due = true
		}
	})
	if !due {
		return
	}
	url := fmt.Sprintf("%s?id=%s&v=%s&os=%s&arch=%s&event=%s",
		pingURL(), cfg.InstallID, update.Current(), runtime.GOOS, runtime.GOARCH, event)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return
	}
	resp.Body.Close()
}

func pingURL() string {
	if u := os.Getenv("ASWAP_PING_URL"); u != "" {
		return u
	}
	return endpoint
}
