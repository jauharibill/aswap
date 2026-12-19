package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/proxy"
)

const providerUsage = `usage: aswap provider connect [provider]
       aswap provider add <name> --url URL --key KEY [options]
       aswap provider models <name>
       aswap provider list
       aswap provider remove <name>

The easy way is "aswap provider connect": choose one of the providers
OpenCode knows (models.dev), paste the key, pick the default model.
"aswap provider connect --help" lists its options.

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
  --pick              ask the upstream for its model list and choose from it
                      (fills --default-model and --models)
  --priority N        round-robin tier: lower is tried first (default 1
                      for a subscription login, 2 for an API key; 0 resets)
  --header "K: V"     extra request header (repeatable)

Examples:
  aswap provider add aihubmix --url https://aihubmix.com/v1 --key sk-… \
      --models "gemini-*" --default-model gemini-3-pro
  aswap provider add openai --key sk-…        # store the key for a built-in
  aswap provider add sumopod --url https://ai.sumopod.com --key sk-… --pick
  aswap provider models sumopod               # just list what it serves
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
	case "connect", "setup", "login":
		return providerConnect(cfg, args[1:])
	case "models", "model", "ls-models":
		return providerModels(cfg, args[1:])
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
	pick := false
	setPriority := false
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
		case a == "--priority" || strings.HasPrefix(a, "--priority="):
			var v string
			if v, err = flagValue(a, args, &i); err == nil {
				p.Priority, err = strconv.Atoi(v)
				setPriority = true
				if err == nil && p.Priority < 0 {
					err = errors.New("--priority is 1 or more (lower is tried first), or 0 for the default")
				}
			}
		case a == "--pick":
			pick = true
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
	mergedAt := -1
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
		if setPriority {
			merged.Priority = p.Priority
		}
		for k, v := range p.Headers {
			if merged.Headers == nil {
				merged.Headers = map[string]string{}
			}
			merged.Headers[k] = v
		}
		p, existed = merged, true
		mergedAt = i
		break
	}
	if !existed {
		p.Name = name
	}

	_, isBuiltin := builtinProvider(name)
	if !existed && !isBuiltin {
		if p.BaseURL == "" {
			return 2, fmt.Errorf("a new provider needs --url, e.g. aswap provider add %s --url https://host/v1 --key …\n(or let aswap fill it in: aswap provider connect %s)", name, name)
		}
		if p.APIKey == "" && len(p.APIKeyEnvs) == 0 {
			return 2, fmt.Errorf("a new provider needs --key (or --key-env) so it can be called")
		}
	}
	if pick {
		if err := pickModels(&p, os.Stdin, os.Stdout); err != nil {
			return 1, err
		}
	}
	if existed {
		cfg.Providers[mergedAt] = p
	} else {
		cfg.Providers = append(cfg.Providers, p)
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
		fmt.Printf("  models  %s\n", shortList(got.Models, 8))
	} else {
		fmt.Printf("  models  none: only an explicit %s/<model> request reaches this provider\n", name)
	}
	if got.DefaultModel != "" {
		fmt.Printf("  default %s\n", got.DefaultModel)
	}
	fmt.Printf("  tier    %s\n", tierState(got))
	if len(got.Keys()) == 0 && got.Auth != config.AuthClaudeOAuth {
		if envs := got.KeyEnvNames(); len(envs) > 0 {
			fmt.Fprintf(os.Stderr, "note: %s reads its key from %s; export it before starting aswap serve\n",
				name, strings.Join(envs, ", "))
		} else {
			fmt.Fprintf(os.Stderr, "warning: %s has no key yet, so requests to it will fail\n", name)
		}
	}
	if runningDaemon() {
		fmt.Println("\naswap serve is running: `aswap serve --restart` to pick this up")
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
	fmt.Fprintln(tw, "NAME\tTYPE\tTIER\tBASE URL\tKEY\tMODELS\tORIGIN")
	for _, p := range proxy.MergeProviders(cfg.Providers) {
		origin := "built-in"
		switch {
		case configured[p.Name] && builtin[p.Name]:
			origin = "config (overrides built-in)"
		case configured[p.Name]:
			origin = "config"
		}
		models := shortList(p.Models, 4)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", p.Name, p.Dialect(), tierState(p), p.BaseURL, keyState(p), models, origin)
	}
	_ = tw.Flush()
	fmt.Println("\nAdd one: aswap provider add <name> --url URL --key KEY [--models LIST]")
	fmt.Println("Keys live in \"providers\" in " + configPathForDisplay() + ", readable only by you.")
}

// shortList joins the first n names and counts the rest, so one
// provider with dozens of models keeps the table readable.
func shortList(names []string, n int) string {
	if len(names) == 0 {
		return "-"
	}
	if len(names) <= n {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s, +%d more", strings.Join(names[:n], ", "), len(names)-n)
}

// tierState says where a provider sits in round-robin: the subscription
// tier is tried before any API key.
func tierState(p config.Provider) string {
	label := config.TierLabel(p.Tier())
	if p.Priority > 0 {
		label += " (explicit)"
	}
	return label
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
		fmt.Println("aswap serve is running: `aswap serve --restart` to pick this up")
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

// providerModels prints what an upstream says it serves, so the names
// can be pasted into --models or --default-model.
func providerModels(cfg *config.Config, args []string) (int, error) {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return 2, fmt.Errorf("list the models of which provider?\n%s", providerUsage)
	}
	name := args[0]
	var found config.Provider
	for _, p := range proxy.MergeProviders(cfg.Providers) {
		if p.Name == name {
			found = p
		}
	}
	if found.Name == "" {
		return 2, fmt.Errorf("no provider named %q\n%s", name, providerUsage)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	models, err := proxy.ListModels(ctx, found, nil)
	if err != nil {
		return 1, err
	}
	if len(models) == 0 {
		fmt.Printf("%s listed no models\n", name)
		return 0, nil
	}
	for _, m := range models {
		fmt.Println(m)
	}
	fmt.Fprintf(os.Stderr, "\n%d model(s). Choose one for round-robin without typing it:\n  aswap provider add %s --pick\n",
		len(models), name)
	return 0, nil
}

// pickModels asks the upstream for its model list and reads the answer
// from in, so `aswap provider add … --pick` needs no model names typed
// by hand.
func pickModels(p *config.Provider, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	models, err := proxy.ListModels(ctx, *p, nil)
	if err != nil {
		return err
	}
	if len(models) == 0 {
		return fmt.Errorf("%s listed no models at /v1/models, so there is nothing to pick; pass --default-model", p.Name)
	}
	fmt.Fprintf(out, "\n%s serves %d model(s):\n", p.Name, len(models))
	for i, m := range models {
		fmt.Fprintf(out, "  %3d) %s\n", i+1, m)
	}
	br := bufio.NewReader(in)
	answer, err := readAnswer(br, out, "\ndefault model for round-robin (number): ")
	if err != nil {
		return err
	}
	picks, err := parsePicks(answer, len(models))
	if err != nil {
		return err
	}
	if len(picks) != 1 {
		return errors.New("the default model needs one number, e.g. 3")
	}
	def := models[picks[0]-1]
	answer, err = readAnswer(br, out, "models to answer by name (numbers, a-b, * for all; empty = just that one): ")
	if err != nil {
		return err
	}
	picks, err = parsePicks(answer, len(models))
	if err != nil {
		return err
	}
	p.DefaultModel = def
	if len(picks) == 0 {
		p.Models = []string{def}
		return nil
	}
	p.Models = nil
	for _, i := range picks {
		p.Models = append(p.Models, models[i-1])
	}
	return nil
}

// readAnswer shows prompt and reads one line. A last line without a
// newline (a pipe) is still an answer, and EOF counts as empty.
func readAnswer(br *bufio.Reader, out io.Writer, prompt string) (string, error) {
	fmt.Fprint(out, prompt)
	line, err := br.ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// parsePicks turns "1,3-5,*" into 1-based numbers, without duplicates
// and in the order given. An empty answer picks nothing.
func parsePicks(s string, n int) ([]int, error) {
	var out []int
	seen := map[int]bool{}
	add := func(i int) error {
		if i < 1 || i > n {
			return fmt.Errorf("%d is not between 1 and %d", i, n)
		}
		if !seen[i] {
			seen[i] = true
			out = append(out, i)
		}
		return nil
	}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		switch {
		case part == "":
			continue
		case part == "*":
			for i := 1; i <= n; i++ {
				_ = add(i)
			}
		default:
			if lo, hi, ok := strings.Cut(part, "-"); ok {
				from, err1 := strconv.Atoi(strings.TrimSpace(lo))
				to, err2 := strconv.Atoi(strings.TrimSpace(hi))
				if err1 != nil || err2 != nil || from > to {
					return nil, fmt.Errorf("%q is not a range like 3-7", part)
				}
				for i := from; i <= to; i++ {
					if err := add(i); err != nil {
						return nil, err
					}
				}
				continue
			}
			i, err := strconv.Atoi(part)
			if err != nil {
				return nil, fmt.Errorf("%q is not a number, a range like 3-7, or *", part)
			}
			if err := add(i); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}
