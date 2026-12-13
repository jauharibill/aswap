package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/proxy"
)

const providerUsage = `usage: aswap provider add <name> --url URL --key KEY [options]
       aswap provider list
       aswap provider remove <name>

Providers are the upstreams aswap serve forwards requests to. Adding one
stores it in "providers" in aswap's config.json (mode 0600), so the key
lives on this machine instead of in an environment variable. Adding a
name that already exists updates it; the built-in names (anthropic,
claude, openai, qwen, deepseek) keep their own URL and models unless you
pass new ones.

Options for add:
  --url URL           base URL the provider is called at
                      (https://host/v1 for an OpenAI-style API)
  --key KEY           API key to store
  --key-env VAR       read the key from environment variable VAR instead
                      (repeatable, tried in order when one is rate limited)
  --type DIALECT      openai (default) or anthropic
  --models LIST       comma-separated globs routed here, e.g. "gemini-*"
  --default-model M   model this provider serves for the round-robin alias
  --header "K: V"     extra request header (repeatable)

Examples:
  aswap provider add aihubmix --url https://aihubmix.com/v1 --key sk-… \
      --models "gemini-*" --default-model gemini-3-pro
  aswap provider add openai --key sk-…        # store the key for a built-in
  aswap provider list
  aswap provider remove aihubmix`

// cmdProvider manages the upstreams in "providers" in aswap's config.
func cmdProvider(cfg *config.Config, args []string) (int, error) {
	if len(args) == 0 {
		fmt.Print(providerUsage)
		return 0, nil
	}
	switch args[0] {
	case "add", "set":
		return providerUpsert(cfg, args[1:])
	case "list", "ls":
		providerList(cfg)
		return 0, nil
	case "remove", "rm":
		return providerRemove(cfg, args[1:])
	case "help", "-h", "--help":
		fmt.Print(providerUsage)
		return 0, nil
	}
	return 2, fmt.Errorf("unknown provider command %q\n%s", args[0], providerUsage)
}

func providerUpsert(cfg *config.Config, args []string) (int, error) {
	name := ""
	p := config.Provider{}
	existed := false
	setType := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		var err error
		switch {
		case a == "--url" || strings.HasPrefix(a, "--url="):
			p.BaseURL, err = flagValue(a, args, &i)
		case a == "--key" || strings.HasPrefix(a, "--key="):
			p.APIKey, err = flagValue(a, args, &i)
		case a == "--key-env" || strings.HasPrefix(a, "--key-env="):
			var env string
			if env, err = flagValue(a, args, &i); err == nil {
				p.APIKeyEnvs = append(p.APIKeyEnvs, env)
			}
		case a == "--type" || strings.HasPrefix(a, "--type="):
			p.Type, err = flagValue(a, args, &i)
			setType = true
		case a == "--models" || strings.HasPrefix(a, "--models="):
			var list string
			if list, err = flagValue(a, args, &i); err == nil {
				p.Models = splitList(list)
			}
		case a == "--default-model" || strings.HasPrefix(a, "--default-model="):
			p.DefaultModel, err = flagValue(a, args, &i)
		case a == "--header" || strings.HasPrefix(a, "--header="):
			var h string
			if h, err = flagValue(a, args, &i); err == nil {
				err = addHeader(&p, h)
			}
		case a == "--help" || a == "-h":
			fmt.Print(providerUsage)
			return 0, nil
		case strings.HasPrefix(a, "-"):
			return 2, fmt.Errorf("unknown option %q\n%s", a, providerUsage)
		default:
			if name != "" {
				return 2, fmt.Errorf("one provider name at a time\n%s", providerUsage)
			}
			name = a
		}
		if err != nil {
			return 2, err
		}
	}
	if name == "" {
		return 2, errors.New("which provider? pass a name, e.g. aswap provider add aihubmix --url … --key …")
	}
	if err := validProviderName(name); err != nil {
		return 2, err
	}
	if setType {
		p.Type = strings.ToLower(p.Type)
		if p.Type != "" && p.Type != config.APIOpenAI && p.Type != config.APIAnthropic {
			return 2, fmt.Errorf("--type must be openai or anthropic, not %q", p.Type)
		}
	}
	if p.BaseURL != "" && !strings.HasPrefix(p.BaseURL, "http://") && !strings.HasPrefix(p.BaseURL, "https://") {
		return 2, fmt.Errorf("--url must start with http:// or https://: %q", p.BaseURL)
	}

	// An entry already in config keeps the fields this command did not
	// change, so `--key` alone updates just the key.
	for i, existing := range cfg.Providers {
		if existing.Name != name {
			continue
		}
		merged := existing
		if p.BaseURL != "" {
			merged.BaseURL = p.BaseURL
		}
		if p.APIKey != "" {
			merged.APIKey = p.APIKey
		}
		if len(p.APIKeyEnvs) > 0 {
			merged.APIKeyEnvs = p.APIKeyEnvs
		}
		if setType {
			merged.Type = p.Type
		}
		if len(p.Models) > 0 {
			merged.Models = p.Models
		}
		if p.DefaultModel != "" {
			merged.DefaultModel = p.DefaultModel
		}
		for k, v := range p.Headers {
			if merged.Headers == nil {
				merged.Headers = map[string]string{}
			}
			merged.Headers[k] = v
		}
		cfg.Providers[i] = merged
		p, existed = merged, true
		break
	}
	if !existed {
		p.Name = name
		cfg.Providers = append(cfg.Providers, p)
	}

	_, isBuiltin := builtinProvider(name)
	if !existed && !isBuiltin {
		if p.BaseURL == "" {
			return 2, fmt.Errorf("a new provider needs --url, e.g. aswap provider add %s --url https://host/v1 --key …", name)
		}
		if p.APIKey == "" && len(p.APIKeyEnvs) == 0 {
			return 2, fmt.Errorf("a new provider needs --key (or --key-env) so it can be called")
		}
	}
	if err := cfg.Save(); err != nil {
		return 1, err
	}

	effective := proxy.MergeProviders(cfg.Providers)
	var got config.Provider
	for _, e := range effective {
		if e.Name == name {
			got = e
		}
	}
	fmt.Printf("aswap provider %s: %s\n  type    %s\n  url     %s\n", verb(existed), name, got.Dialect(), got.BaseURL)
	fmt.Printf("  key     %s\n", keyState(got))
	if len(got.Models) > 0 {
		fmt.Printf("  models  %s\n", strings.Join(got.Models, ", "))
	} else {
		fmt.Printf("  models  none: only an explicit %s/<model> request reaches this provider\n", name)
	}
	if got.DefaultModel != "" {
		fmt.Printf("  default %s\n", got.DefaultModel)
	}
	if len(got.Keys()) == 0 && got.Auth != config.AuthClaudeOAuth {
		if envs := got.KeyEnvNames(); len(envs) > 0 {
			fmt.Fprintf(os.Stderr, "note: %s reads its key from %s; export it before starting aswap serve\n",
				name, strings.Join(envs, ", "))
		} else {
			fmt.Fprintf(os.Stderr, "warning: %s has no key yet, so requests to it will fail\n", name)
		}
	}
	if runningDaemon() {
		fmt.Println("\naswap serve is running: `aswap serve --stop && aswap serve --daemon` to pick this up")
	}
	return 0, nil
}

// providerList prints every provider aswap serve would use, in the order
// it considers them.
func providerList(cfg *config.Config) {
	configured := map[string]bool{}
	for _, p := range cfg.Providers {
		configured[p.Name] = true
	}
	builtin := map[string]bool{}
	for _, p := range proxy.DefaultProviders() {
		builtin[p.Name] = true
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tTYPE\tBASE URL\tKEY\tMODELS\tORIGIN")
	for _, p := range proxy.MergeProviders(cfg.Providers) {
		origin := "built-in"
		switch {
		case configured[p.Name] && builtin[p.Name]:
			origin = "config (overrides built-in)"
		case configured[p.Name]:
			origin = "config"
		}
		models := strings.Join(p.Models, ", ")
		if models == "" {
			models = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", p.Name, p.Dialect(), p.BaseURL, keyState(p), models, origin)
	}
	_ = tw.Flush()
	fmt.Println("\nAdd one: aswap provider add <name> --url URL --key KEY [--models LIST]")
	fmt.Println("Keys live in \"providers\" in " + configPathForDisplay() + ", readable only by you.")
}

func providerRemove(cfg *config.Config, args []string) (int, error) {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return 2, fmt.Errorf("remove which provider?\n%s", providerUsage)
	}
	name := args[0]
	out := cfg.Providers[:0]
	removed := false
	for _, p := range cfg.Providers {
		if p.Name == name {
			removed = true
			continue
		}
		out = append(out, p)
	}
	cfg.Providers = out
	if !removed {
		if _, ok := builtinProvider(name); ok {
			fmt.Printf("aswap provider remove: %s is built in; nothing of yours to remove\n", name)
			return 0, nil
		}
		return 1, fmt.Errorf("no provider named %q in %s", name, configPathForDisplay())
	}
	if err := cfg.Save(); err != nil {
		return 1, err
	}
	fmt.Printf("aswap provider remove: %s\n", name)
	if _, ok := builtinProvider(name); ok {
		fmt.Println("  the built-in one is used again, with its own URL and models")
	}
	if runningDaemon() {
		fmt.Println("aswap serve is running: `aswap serve --stop && aswap serve --daemon` to pick this up")
	}
	return 0, nil
}

// keyState says where a provider's credential comes from, without
// printing a stored key in full.
func keyState(p config.Provider) string {
	var parts []string
	if p.Auth == config.AuthClaudeOAuth {
		parts = append(parts, "Claude Code login")
	}
	if p.APIKey != "" {
		parts = append(parts, "stored "+maskKey(p.APIKey))
	}
	envs := append([]string{}, p.APIKeyEnvs...)
	if p.APIKeyEnv != "" {
		envs = append(envs, p.APIKeyEnv)
	}
	for _, env := range envs {
		if os.Getenv(env) == "" {
			parts = append(parts, "env "+env+" (unset)")
			continue
		}
		parts = append(parts, "env "+env)
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

func maskKey(k string) string {
	if len(k) <= 8 {
		return "…"
	}
	return k[:4] + "…" + k[len(k)-4:]
}

func builtinProvider(name string) (config.Provider, bool) {
	for _, p := range proxy.DefaultProviders() {
		if p.Name == name {
			return p, true
		}
	}
	return config.Provider{}, false
}

func validProviderName(name string) error {
	if strings.ContainsAny(name, " \t/\\") {
		return fmt.Errorf("provider names cannot contain spaces or slashes: %q", name)
	}
	return nil
}

// flagValue reads "--flag value" and "--flag=value".
func flagValue(a string, args []string, i *int) (string, error) {
	if _, v, ok := strings.Cut(a, "="); ok {
		return v, nil
	}
	if *i+1 >= len(args) {
		return "", fmt.Errorf("%s needs a value", a)
	}
	*i = *i + 1
	return args[*i], nil
}

// addHeader stores one "Name: value" header.
func addHeader(p *config.Provider, h string) error {
	name, value, ok := strings.Cut(h, ":")
	if !ok || strings.TrimSpace(name) == "" {
		return fmt.Errorf(`--header wants "Name: value", got %q`, h)
	}
	if p.Headers == nil {
		p.Headers = map[string]string{}
	}
	p.Headers[strings.TrimSpace(name)] = strings.TrimSpace(value)
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func verb(existed bool) string {
	if existed {
		return "updated"
	}
	return "added"
}

// runningDaemon reports whether `aswap serve --daemon` is up, so a
// provider change can say a restart is needed.
func runningDaemon() bool {
	d, ok := readDaemon()
	return ok && !processGone(d.PID)
}

func configPathForDisplay() string {
	return shortenHomePath(config.Home() + "/config.json")
}
