// Package proxy is the local HTTP proxy behind `aswap serve`. It speaks
// both the OpenAI and the Anthropic wire formats, routes a model name to
// one configured upstream, and rotates API keys when an upstream says
// the current one is rate limited.
//
// It never forwards the client's own credentials upstream: a request
// arriving with an Authorization or x-api-key header is authenticated
// against aswap's configuration, not against the provider. That keeps a
// subscription login from being turned into a shared API endpoint.
package proxy

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/jauharibill/aswap/internal/config"
)

// DefaultProviders are the upstreams `aswap serve` knows without any
// config. Each one is used only when it has a credential: an API key in
// its environment variable, or, for "claude", a Claude Code login.
func DefaultProviders() []config.Provider {
	return []config.Provider{
		{
			Name:         "anthropic",
			Type:         config.APIAnthropic,
			BaseURL:      "https://api.anthropic.com",
			APIKeyEnv:    "ANTHROPIC_API_KEY",
			Models:       []string{"claude-*"},
			DefaultModel: "claude-opus-5-5",
		},
		{
			Name:         "claude",
			Type:         config.APIAnthropic,
			BaseURL:      "https://api.anthropic.com",
			Auth:         config.AuthClaudeOAuth,
			Models:       []string{"claude-*"},
			DefaultModel: "claude-opus-5-5",
		},
		{
			Name:         "openai",
			Type:         config.APIOpenAI,
			BaseURL:      "https://api.openai.com/v1",
			APIKeyEnv:    "OPENAI_API_KEY",
			Models:       []string{"gpt-*", "o1*", "o3*", "o4*", "chatgpt-*"},
			DefaultModel: "gpt-6.3-sol",
		},
		{
			Name:         "qwen",
			Type:         config.APIOpenAI,
			BaseURL:      "https://dashscope-intl.aliyuncs.com/compatible-mode/v1",
			APIKeyEnv:    "DASHSCOPE_API_KEY",
			Models:       []string{"qwen*"},
			DefaultModel: "qwen3-coder-plus",
		},
		{
			Name:         "deepseek",
			Type:         config.APIOpenAI,
			BaseURL:      "https://api.deepseek.com/v1",
			APIKeyEnv:    "DEEPSEEK_API_KEY",
			Models:       []string{"deepseek-*"},
			DefaultModel: "deepseek-chat",
		},
	}
}

// MergeProviders applies config entries over the built-in list. An entry
// with a built-in name replaces it (empty fields keep the built-in
// value); other entries are appended in config order.
func MergeProviders(custom []config.Provider) []config.Provider {
	out := DefaultProviders()
	index := make(map[string]int, len(out))
	for i, p := range out {
		index[p.Name] = i
	}
	for _, c := range custom {
		if c.Name == "" {
			continue
		}
		c.Type = strings.ToLower(c.Type)
		if c.Type == "" {
			if base, ok := builtinByName(c.Name); ok {
				c.Type = base.Type
			} else {
				c.Type = config.APIOpenAI
			}
		}
		if i, ok := index[c.Name]; ok {
			base := out[i]
			if c.BaseURL == "" {
				c.BaseURL = base.BaseURL
			}
			if c.APIKeyEnv == "" && len(c.APIKeyEnvs) == 0 && c.APIKey == "" {
				c.APIKeyEnv = base.APIKeyEnv
				c.APIKeyEnvs = base.APIKeyEnvs
			}
			if len(c.Models) == 0 {
				c.Models = base.Models
			}
			if c.DefaultModel == "" {
				c.DefaultModel = base.DefaultModel
			}
			if c.Auth == "" {
				c.Auth = base.Auth
			}
			out[i] = c
			continue
		}
		index[c.Name] = len(out)
		out = append(out, c)
	}
	return out
}

func builtinByName(name string) (config.Provider, bool) {
	for _, p := range DefaultProviders() {
		if p.Name == name {
			return p, true
		}
	}
	return config.Provider{}, false
}

// Resolver routes a model name to a provider.
type Resolver struct {
	providers []config.Provider
	aliases   map[string][]string
	// Available overrides how a provider is judged usable. The server
	// sets it so a subscription login counts as a credential.
	Available func(config.Provider) bool
}

// Target is one resolved upstream: a provider and the model name that
// provider understands. Target is the string the alias listed.
type Target struct {
	Provider config.Provider
	Model    string
	Target   string
}

// NewResolver merges config providers with the defaults.
func NewResolver(custom []config.Provider) *Resolver {
	return &Resolver{providers: MergeProviders(custom)}
}

// DefaultAlias is the model name that rotates across every provider
// that has a key, using each provider's DefaultModel.
const DefaultAlias = "round-robin"

// usable reports whether a provider can serve a request right now.
func (r *Resolver) usable(p config.Provider) bool {
	if r.Available != nil {
		return r.Available(p)
	}
	return len(p.Keys()) > 0
}

// TrackClaudeLogins makes a provider with AuthClaudeOAuth usable while
// src reports a login, so the resolver judges "claude" the same way the
// proxy does instead of calling it keyless.
func (r *Resolver) TrackClaudeLogins(src interface{ Available() bool }) {
	r.Available = func(p config.Provider) bool {
		if len(p.Keys()) > 0 {
			return true
		}
		return p.Auth == config.AuthClaudeOAuth && src.Available()
	}
}

// SetAliases installs the model aliases from config.
func (r *Resolver) SetAliases(m map[string][]string) {
	r.aliases = m
}

// aliasList returns the targets of an alias. When the config does not
// define "round-robin", an implicit one is built from the providers that
// have a key, so the proxy works without any alias configuration.
func (r *Resolver) aliasList(name string) ([]string, bool) {
	if list, ok := r.aliases[name]; ok {
		return list, true
	}
	if name == DefaultAlias || name == "auto" || name == "default" {
		if list := r.defaultRoundRobin(); len(list) > 0 {
			return list, true
		}
	}
	return nil, false
}

// defaultRoundRobin is the implicit round-robin target list: one model
// per provider that currently has a key, ordered by tier so the
// subscription logins come before any API key.
func (r *Resolver) defaultRoundRobin() []string {
	type entry struct {
		tier   int
		target string
	}
	var entries []entry
	for _, p := range r.providers {
		if !r.usable(p) {
			continue
		}
		model := p.DefaultModel
		if model == "" {
			for _, m := range p.Models {
				if !strings.ContainsAny(m, "*?[") {
					model = m
					break
				}
			}
		}
		if model == "" {
			continue
		}
		target := model
		if !strings.HasPrefix(model, p.Name+"/") {
			// Always qualify with the provider: an aggregator's model ids
			// often contain a vendor slash (deepseek/..., Qwen/...), and a
			// bare id would be read as another provider's name.
			target = p.Name + "/" + model
		}
		entries = append(entries, entry{tier: p.Tier(), target: target})
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].tier < entries[j].tier })
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.target)
	}
	return out
}

// TierGroup is the targets of one priority tier.
type TierGroup struct {
	Tier    int
	Targets []string
}

// AliasTargetsByTier groups an alias's targets by priority tier, lowest
// first, each in the order the alias lists them.
func (r *Resolver) AliasTargetsByTier(name string) ([]TierGroup, error) {
	targets, ok := r.aliasList(name)
	if !ok {
		return nil, &ErrUnknownModel{Model: name, Known: r.Names()}
	}
	groups := map[int][]string{}
	var tiers []int
	for _, target := range targets {
		p, _, err := r.Resolve(target)
		if err != nil {
			continue
		}
		tier := p.Tier()
		if _, seen := groups[tier]; !seen {
			tiers = append(tiers, tier)
		}
		groups[tier] = append(groups[tier], target)
	}
	sort.Ints(tiers)
	out := make([]TierGroup, 0, len(tiers))
	for _, tier := range tiers {
		out = append(out, TierGroup{Tier: tier, Targets: groups[tier]})
	}
	return out, nil
}

// Aliases returns alias names in sorted order, including the implicit
// round-robin alias when it has targets.
func (r *Resolver) Aliases() []string {
	out := make([]string, 0, len(r.aliases)+1)
	for name := range r.aliases {
		out = append(out, name)
	}
	if _, ok := r.aliases[DefaultAlias]; !ok && len(r.defaultRoundRobin()) > 0 {
		out = append(out, DefaultAlias)
	}
	sort.Strings(out)
	return out
}

// AliasTargets returns the target list of an alias, including the
// implicit round-robin one.
func (r *Resolver) AliasTargets(name string) ([]string, bool) {
	return r.aliasList(name)
}

// NoKeyMessage explains why the implicit round-robin alias has no
// target, or is "" when it has one.
func (r *Resolver) NoKeyMessage() string {
	if len(r.defaultRoundRobin()) > 0 {
		return ""
	}
	var usable []string
	for _, p := range r.providers {
		if r.usable(p) {
			usable = append(usable, p.Name)
		}
	}
	if len(usable) > 0 {
		// Credentials exist, but none of those providers names a plain
		// model round-robin could call.
		return "round-robin has nothing to call: " + strings.Join(usable, ", ") +
			" has credentials but no default_model (only model patterns); set default_model," +
			" or list targets under proxy_aliases.round-robin in aswap's config.json"
	}
	var keys []string
	seen := map[string]bool{}
	claude := false
	for _, p := range r.providers {
		if p.Auth == config.AuthClaudeOAuth {
			claude = true
			continue
		}
		hint := p.APIKeyEnv
		if len(p.APIKeyEnvs) > 0 {
			hint = p.APIKeyEnvs[0]
		}
		if hint == "" || seen[hint] {
			continue
		}
		seen[hint] = true
		keys = append(keys, hint)
	}
	sort.Strings(keys)
	var options []string
	if len(keys) > 0 {
		options = append(options, "export "+strings.Join(keys, ", "))
	}
	if claude {
		options = append(options, "sign in to Claude Code (`claude` once)")
	}
	if len(options) == 0 {
		return "round-robin has nothing to call: add api_key or api_key_env under \"providers\" in aswap's config.json"
	}
	return "round-robin has nothing to call yet: " + strings.Join(options, ", or ") +
		"; then restart aswap serve"
}

// ResolveAlias expands an alias into resolved targets, skipping targets
// that name an unknown provider or another alias.
func (r *Resolver) ResolveAlias(name string) ([]Target, error) {
	list, ok := r.aliasList(name)
	if !ok {
		return nil, &ErrUnknownModel{Model: name, Known: r.Names()}
	}
	var out []Target
	var problems []string
	for _, target := range list {
		if _, nested := r.aliasList(target); nested {
			problems = append(problems, target+": alias cannot point at another alias")
			continue
		}
		p, model, err := r.Resolve(target)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		out = append(out, Target{Provider: p, Model: model, Target: target})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("alias %q has no usable target: %s", name, strings.Join(problems, "; "))
	}
	return out, nil
}

// Providers returns the configured providers in routing order.
func (r *Resolver) Providers() []config.Provider { return r.providers }

// ErrUnknownModel names a model that matches no provider.
type ErrUnknownModel struct {
	Model string
	Known []string
}

func (e *ErrUnknownModel) Error() string {
	if len(e.Known) == 0 {
		return fmt.Sprintf("no provider is configured for model %q: add one under \"providers\" in aswap's config.json", e.Model)
	}
	return fmt.Sprintf("no provider is configured for model %q (providers: %s); use \"provider/model\" or add it under \"providers\"",
		e.Model, strings.Join(e.Known, ", "))
}

// Resolve returns the provider for model and the upstream model name.
//
// Order: an explicit "provider/model" prefix, then the provider's model
// globs, then a name heuristic, then the only provider that has a key.
func (r *Resolver) Resolve(model string) (config.Provider, string, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		return config.Provider{}, "", &ErrUnknownModel{Model: model}
	}
	if name, rest, ok := strings.Cut(model, "/"); ok && rest != "" {
		for _, p := range r.providers {
			if p.Name != name {
				continue
			}
			if !r.usable(p) {
				// A keyless provider can still share its name with the
				// first segment of an aggregator's literal model id
				// (deepseek/deepseek-v4.1-flash on commandcode). Prefer a
				// usable provider that lists the whole id verbatim.
				for _, q := range r.providers {
					if q.Name == p.Name || !r.usable(q) {
						continue
					}
					for _, pattern := range q.Models {
						if pattern == model {
							return q, model, nil
						}
					}
				}
			}
			return p, rest, nil
		}
	}
	// Prefer a provider that can serve the request now (a key is set,
	// or a subscription login is present), then fall back to a name
	// match so the error names the provider that was expected.
	for _, checkCredentials := range []bool{true, false} {
		for _, p := range r.providers {
			if checkCredentials && !r.usable(p) {
				continue
			}
			for _, pattern := range p.Models {
				if ok, _ := path.Match(pattern, model); ok {
					return p, model, nil
				}
			}
		}
	}
	for _, p := range r.providers {
		if p.Name != "" && strings.HasPrefix(strings.ToLower(model), strings.ToLower(p.Name)) {
			return p, model, nil
		}
	}
	// One provider with a usable key: send everything there.
	var usable []config.Provider
	for _, p := range r.providers {
		if r.usable(p) {
			usable = append(usable, p)
		}
	}
	if len(usable) == 1 {
		return usable[0], model, nil
	}
	return config.Provider{}, "", &ErrUnknownModel{Model: model, Known: r.Names()}
}

// Names lists provider names for error messages.
func (r *Resolver) Names() []string {
	out := make([]string, 0, len(r.providers))
	for _, p := range r.providers {
		out = append(out, p.Name)
	}
	return out
}

// Models lists model ids for GET /v1/models: literal glob patterns and a
// few well-known names, qualified by provider.
func (r *Resolver) Models() []string {
	var out []string
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	wellKnown := map[string][]string{
		"anthropic": {"claude-opus-5-5", "claude-sonnet-4-5", "claude-opus-4-1", "claude-haiku-4-5"},
		"openai":    {"gpt-6.3-sol", "gpt-5", "gpt-5-mini", "gpt-4.1", "o3", "o4-mini"},
		"qwen":      {"qwen3-coder-plus", "qwen3-max", "qwen-plus"},
		"deepseek":  {"deepseek-chat", "deepseek-reasoner"},
	}
	for _, p := range r.providers {
		names := wellKnown[p.Name]
		var literals []string
		for _, m := range p.Models {
			if !strings.ContainsAny(m, "*?[") {
				literals = append(literals, m)
			}
		}
		sort.Strings(literals)
		names = append(names, literals...)
		for _, m := range names {
			add(p.Name + "/" + m)
		}
	}
	for _, name := range r.Aliases() {
		add(name)
	}
	return out
}
