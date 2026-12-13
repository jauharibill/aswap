package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/jauharibill/aswap/internal/config"
)

// ListModels asks an upstream which model ids it serves, so `aswap
// provider add` can offer them instead of making the user type names.
// Only the provider's own configured credentials are used.
func ListModels(ctx context.Context, p config.Provider, client *http.Client) ([]string, error) {
	if p.Auth == config.AuthClaudeOAuth {
		return nil, fmt.Errorf("%s is the Claude Code login, which aswap does not ask for a model list; use the claude-* names", p.Name)
	}
	keys := p.Keys()
	if len(keys) == 0 {
		if envs := p.KeyEnvNames(); len(envs) > 0 {
			return nil, fmt.Errorf("%s has no key yet: export %s, or store one with --key", p.Name, strings.Join(envs, " or "))
		}
		return nil, fmt.Errorf("%s has no key yet: add one with --key", p.Name)
	}
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	key := keys[0]
	var out []string
	seen := map[string]bool{}
	after := ""
	// Anthropic pages its list with has_more/last_id; OpenAI returns it
	// in one go. The loop is harmless for the latter.
	for page := 0; page < 20; page++ {
		u := p.Endpoint("/v1/models")
		if after != "" {
			u += "?after_id=" + url.QueryEscape(after)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		if p.Dialect() == config.APIAnthropic {
			req.Header.Set("x-api-key", key)
			req.Header.Set("anthropic-version", "2023-06-01")
		} else {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		for k, v := range p.Headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", p.Name, u, err)
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if rerr != nil {
			return nil, rerr
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s /v1/models: %s: %s", p.Name, resp.Status, upstreamMessage(bytes.NewReader(body)))
		}
		var list struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		if err := json.Unmarshal(body, &list); err != nil {
			return nil, fmt.Errorf("%s /v1/models did not return a model list: %v", p.Name, err)
		}
		for _, m := range list.Data {
			if m.ID != "" && !seen[m.ID] {
				seen[m.ID] = true
				out = append(out, m.ID)
			}
		}
		if !list.HasMore || list.LastID == "" || len(list.Data) == 0 {
			break
		}
		after = list.LastID
	}
	// Sorted so a picker's numbers do not move between runs.
	sort.Strings(out)
	return out, nil
}
