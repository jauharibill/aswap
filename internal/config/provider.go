package config

import (
	"os"
	"strings"
)

// Keys returns the API keys for this provider, without duplicates. An
// entry of APIKeyEnvs is an environment variable name; APIKey is a
// literal fallback and is meant for hand-written local config only.
func (p Provider) Keys() []string {
	var out []string
	seen := map[string]bool{}
	add := func(k string) {
		k = strings.TrimSpace(k)
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for _, env := range p.APIKeyEnvs {
		add(os.Getenv(env))
	}
	if p.APIKeyEnv != "" {
		add(os.Getenv(p.APIKeyEnv))
	}
	add(p.APIKey)
	return out
}

// KeyEnvNames lists the environment variables this provider reads its
// keys from, in the order they are tried.
func (p Provider) KeyEnvNames() []string {
	var out []string
	for _, env := range p.APIKeyEnvs {
		if env = strings.TrimSpace(env); env != "" {
			out = append(out, env)
		}
	}
	if p.APIKeyEnv != "" {
		out = append(out, p.APIKeyEnv)
	}
	return out
}

// Dialect is the wire format a provider speaks.
func (p Provider) Dialect() string {
	if strings.EqualFold(p.Type, APIAnthropic) {
		return APIAnthropic
	}
	return APIOpenAI
}

// Endpoint builds an upstream URL without doubling a trailing /v1.
func (p Provider) Endpoint(path string) string {
	base := strings.TrimRight(p.BaseURL, "/")
	if base == "" {
		return path
	}
	if p.ExactURL && strings.HasPrefix(path, "/v1/") {
		return base + strings.TrimPrefix(path, "/v1")
	}
	if strings.HasSuffix(base, "/v1") && strings.HasPrefix(path, "/v1/") {
		return base + strings.TrimPrefix(path, "/v1")
	}
	return base + path
}
