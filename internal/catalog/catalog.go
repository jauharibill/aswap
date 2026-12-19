// Package catalog reads the models.dev provider list, the same one
// OpenCode offers in "opencode auth login", and turns its entries into
// upstreams aswap serve can call.
package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jauharibill/aswap/internal/config"
)

// DefaultURL is the models.dev API. ASWAP_CATALOG_URL overrides it.
const DefaultURL = "https://models.dev/api.json"

// maxAge is how long a cached copy is used before it is fetched again.
const maxAge = 24 * time.Hour

// Model is one model a provider serves.
type Model struct {
	ID        string
	Name      string
	Context   int
	ToolCall  bool
	Reasoning bool
	Released  string
}

// Provider is one catalog entry aswap can speak to.
type Provider struct {
	ID      string
	Name    string
	Type    string // config.APIOpenAI or config.APIAnthropic
	BaseURL string // may hold ${VAR} placeholders, see Vars
	KeyEnv  string // environment variable the key is usually kept in
	Vars    []string
	Doc     string
	Models  []Model
}

type rawModel struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ToolCall    bool   `json:"tool_call"`
	Reasoning   bool   `json:"reasoning"`
	ReleaseDate string `json:"release_date"`
	Modalities  struct {
		Output []string `json:"output"`
	} `json:"modalities"`
	Limit struct {
		Context int `json:"context"`
	} `json:"limit"`
}

type rawProvider struct {
	ID     string              `json:"id"`
	Name   string              `json:"name"`
	NPM    string              `json:"npm"`
	API    string              `json:"api"`
	Env    []string            `json:"env"`
	Doc    string              `json:"doc"`
	Models map[string]rawModel `json:"models"`
}

// sdkURLs are the OpenAI-style endpoints of providers that models.dev
// lists with a dedicated AI SDK package instead of an "api" URL.
var sdkURLs = map[string]struct{ url, typ string }{
	"@ai-sdk/openai":     {"https://api.openai.com/v1", config.APIOpenAI},
	"@ai-sdk/anthropic":  {"https://api.anthropic.com/v1", config.APIAnthropic},
	"@ai-sdk/groq":       {"https://api.groq.com/openai/v1", config.APIOpenAI},
	"@ai-sdk/xai":        {"https://api.x.ai/v1", config.APIOpenAI},
	"@ai-sdk/mistral":    {"https://api.mistral.ai/v1", config.APIOpenAI},
	"@ai-sdk/cerebras":   {"https://api.cerebras.ai/v1", config.APIOpenAI},
	"@ai-sdk/deepinfra":  {"https://api.deepinfra.com/v1/openai", config.APIOpenAI},
	"@ai-sdk/togetherai": {"https://api.together.xyz/v1", config.APIOpenAI},
	"@ai-sdk/google":     {"https://generativelanguage.googleapis.com/v1beta/openai", config.APIOpenAI},
	"@ai-sdk/perplexity": {"https://api.perplexity.ai", config.APIOpenAI},
	// OpenRouter's own package talks the OpenAI API at its "api" URL.
	"@openrouter/ai-sdk-provider": {"", config.APIOpenAI},
}

var varRe = regexp.MustCompile(`\$\{([A-Za-z0-9_]+)\}`)

// Parse turns the models.dev JSON into the providers aswap can call,
// sorted by name. Entries that need their own SDK (Bedrock, Vertex,
// Azure, …) are left out.
func Parse(b []byte) ([]Provider, error) {
	var raw map[string]rawProvider
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("provider catalog is not valid JSON: %w", err)
	}
	var out []Provider
	for id, r := range raw {
		if r.ID == "" {
			r.ID = id
		}
		p, ok := convert(r)
		if ok {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func convert(r rawProvider) (Provider, bool) {
	p := Provider{ID: r.ID, Name: r.Name, Doc: r.Doc, BaseURL: r.API, Type: config.APIOpenAI}
	if p.Name == "" {
		p.Name = r.ID
	}
	switch r.NPM {
	case "@ai-sdk/openai-compatible":
	default:
		known, ok := sdkURLs[r.NPM]
		if !ok {
			return Provider{}, false
		}
		p.Type = known.typ
		if p.BaseURL == "" {
			p.BaseURL = known.url
		}
	}
	if p.BaseURL == "" {
		return Provider{}, false
	}
	for _, m := range varRe.FindAllStringSubmatch(p.BaseURL, -1) {
		p.Vars = append(p.Vars, m[1])
	}
	// The first env name that is not a URL part is the key.
	for _, e := range r.Env {
		isVar := false
		for _, v := range p.Vars {
			isVar = isVar || v == e
		}
		if !isVar && !strings.HasSuffix(e, "_BASE_URL") && !strings.HasSuffix(e, "_HOST") {
			p.KeyEnv = e
			break
		}
	}
	for id, m := range r.Models {
		if !producesText(m) {
			continue
		}
		if m.ID == "" {
			m.ID = id
		}
		p.Models = append(p.Models, Model{
			ID: m.ID, Name: m.Name, Context: m.Limit.Context,
			ToolCall: m.ToolCall, Reasoning: m.Reasoning, Released: m.ReleaseDate,
		})
	}
	sort.Slice(p.Models, func(i, j int) bool { return p.Models[i].ID < p.Models[j].ID })
	return p, true
}

// producesText drops embedding, image and audio models: the proxy only
// carries chat.
func producesText(m rawModel) bool {
	if len(m.Modalities.Output) == 0 {
		return true
	}
	for _, o := range m.Modalities.Output {
		if o == "text" {
			return true
		}
	}
	return false
}

// URL fills the ${VAR} placeholders of the base URL.
func (p Provider) URL(vars map[string]string) (string, error) {
	var missing []string
	u := varRe.ReplaceAllStringFunc(p.BaseURL, func(s string) string {
		name := varRe.FindStringSubmatch(s)[1]
		v := strings.TrimSpace(vars[name])
		if v == "" {
			missing = append(missing, name)
		}
		return v
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("%s needs %s", p.ID, strings.Join(missing, ", "))
	}
	return strings.TrimRight(u, "/"), nil
}

// ModelIDs lists the model ids, in order.
func (p Provider) ModelIDs() []string {
	out := make([]string, len(p.Models))
	for i, m := range p.Models {
		out[i] = m.ID
	}
	return out
}

// Model finds one model by id.
func (p Provider) Model(id string) (Model, bool) {
	for _, m := range p.Models {
		if m.ID == id {
			return m, true
		}
	}
	return Model{}, false
}

// Search returns the providers whose id or name contains q, ignoring
// case. An exact id match comes first.
func Search(ps []Provider, q string) []Provider {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return ps
	}
	var exact, rest []Provider
	for _, p := range ps {
		id, name := strings.ToLower(p.ID), strings.ToLower(p.Name)
		switch {
		case id == q || name == q:
			exact = append(exact, p)
		case strings.Contains(id, q) || strings.Contains(name, q):
			rest = append(rest, p)
		}
	}
	return append(exact, rest...)
}

// Find returns the provider with this id.
func Find(ps []Provider, id string) (Provider, bool) {
	for _, p := range ps {
		if p.ID == id {
			return p, true
		}
	}
	return Provider{}, false
}

func cachePath() string { return filepath.Join(config.Home(), "catalog.json") }

// Load returns the catalog, from a cache in aswap's home younger than a
// day, else from models.dev. When the network fails an older cache is
// still used, so setup works offline once it has run.
func Load(ctx context.Context, client *http.Client) ([]Provider, error) {
	path := cachePath()
	cached, cerr := os.ReadFile(path)
	if cerr == nil {
		if fi, err := os.Stat(path); err == nil && time.Since(fi.ModTime()) < maxAge {
			if ps, err := Parse(cached); err == nil {
				return ps, nil
			}
		}
	}
	b, err := fetch(ctx, client)
	if err == nil {
		ps, perr := Parse(b)
		if perr == nil {
			_ = config.WriteFileAtomic(path, b, 0o600)
			return ps, nil
		}
		err = perr
	}
	if cerr == nil {
		if ps, perr := Parse(cached); perr == nil {
			return ps, nil
		}
	}
	return nil, err
}

func fetch(ctx context.Context, client *http.Client) ([]byte, error) {
	u := os.Getenv("ASWAP_CATALOG_URL")
	if u == "" {
		u = DefaultURL
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("provider catalog %s: %w", u, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("provider catalog %s: %s", u, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}
