package claude

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/jauharibill/aswap/internal/claudeoauth"
	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/provider"
)

// ProbeQuota asks the API whether the account's usage is in a limit
// window, without waiting for Claude Code to hit it. It is the answer
// of /usage, which is also how Claude Code shows a "hit your limit"
// banner before any request is made.
func (Provider) ProbeQuota(ctx context.Context, p config.Profile) (provider.Limit, bool, error) {
	return probeDir(ctx, p.ConfigDir())
}

func probeDir(ctx context.Context, dir string) (provider.Limit, bool, error) {
	store := claudeoauth.NewStore(dir)
	// A refresh rotates the refresh token, which signs out a Claude
	// Code session that is already running on this account. The probe
	// only looks: with an expired token it answers nothing, and the
	// limits recorded from the transcripts still stand.
	store.ReadOnly = true
	u, err := store.Usage(ctx, dir)
	if err != nil {
		return provider.Limit{}, false, err
	}
	kind, resets, limited := u.Limited()
	if !limited {
		return provider.Limit{}, false, nil
	}
	return provider.Limit{
		At:       time.Now(),
		ResetsAt: resets,
		Type:     kind,
		Text:     "usage limit (queried from the API)",
	}, true, nil
}

// probe asks the usage API at most once every interval while a run
// goes on. It reports nothing when the profile has no stored Claude
// Code login, so runs with API keys or without a subscription are
// untouched.
type probe struct {
	dir      string
	interval time.Duration

	mu       sync.Mutex
	inflight bool
	last     time.Time
	lim      provider.Limit
	reported bool
}

func newProbe(dir string) *probe {
	interval := 45 * time.Second
	if v := os.Getenv("ASWAP_QUOTA_PROBE_EVERY"); v != "" {
		// Tests shorten the interval; the same knob is fine in a pinch.
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			interval = d
		}
	}
	return &probe{dir: dir, interval: interval}
}

// poll runs due probes and hands back a limit found by one, if any.
// The session id is filled in by the caller: the transcript this run
// writes, when one is known.
func (p *probe) poll(sessionID string) provider.Limit {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reported {
		p.reported = false
		lim := p.lim
		lim.SessionID = sessionID
		return lim
	}
	now := time.Now()
	if p.inflight || now.Sub(p.last) < p.interval {
		return provider.Limit{}
	}
	p.inflight = true
	p.last = now
	go func() {
		lim, limited, _ := probeDir(context.Background(), p.dir)
		p.mu.Lock()
		p.inflight = false
		if limited {
			p.lim = lim
			p.reported = true
		}
		p.mu.Unlock()
	}()
	return provider.Limit{}
}
