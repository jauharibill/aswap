package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jauharibill/aswap/internal/catalog"
	"github.com/jauharibill/aswap/internal/config"
	"github.com/jauharibill/aswap/internal/proxy"
)

const connectUsage = `usage: aswap provider connect [provider] [options]

Pick a provider from the models.dev catalog (the list OpenCode offers in
"opencode auth login"), paste its API key and choose the default model.
aswap fills in the URL, the API dialect and the model list itself.

  aswap provider connect            search the catalog, then follow the prompts
  aswap provider connect zai        start at one provider

Options (each one skips its prompt):
  --key KEY          API key (otherwise asked for without echo; Enter
                     reuses the provider's usual env variable when set)
  --model M          default model for round-robin
  --name NAME        store it under another name (two accounts, say)
  --var NAME=VALUE   fill a URL part such as CLOUDFLARE_ACCOUNT_ID
  --agent A          also make it the default model of claude, codex,
                     opencode, pi, hermes or hx (aswap set A)
  --no-verify        do not call the provider to check the key
  --refresh          fetch the catalog again instead of the day-old cache`

// popular is shown before anything is typed, the way OpenCode lists the
// providers most people pick first.
var popular = []string{
	"anthropic", "openai", "google", "openrouter", "deepseek", "zai",
	"moonshotai", "alibaba", "minimax", "xai", "groq", "mistral",
	"fireworks-ai", "togetherai", "opencode",
}

type connectOpts struct {
	query, key, model, name, agent string
	vars                           map[string]string
	noVerify, refresh              bool
}

// Seams for tests: where the catalog and the live model list come from.
var (
	loadCatalog = func(refresh bool) ([]catalog.Provider, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if refresh {
			_ = os.Remove(config.Home() + "/catalog.json")
		}
		return catalog.Load(ctx, nil)
	}
	liveModels = func(p config.Provider) ([]string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return proxy.ListModels(ctx, p, nil)
	}
	readSecretFn = readSecret
)

func providerConnect(cfg *config.Config, args []string) (int, error) {
	o := connectOpts{vars: map[string]string{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		var err error
		switch {
		case a == "--key" || strings.HasPrefix(a, "--key="):
			o.key, err = flagValue(a, args, &i)
		case a == "--model" || strings.HasPrefix(a, "--model=") ||
			a == "--default-model" || strings.HasPrefix(a, "--default-model="):
			o.model, err = flagValue(a, args, &i)
		case a == "--name" || strings.HasPrefix(a, "--name="):
			o.name, err = flagValue(a, args, &i)
		case a == "--agent" || strings.HasPrefix(a, "--agent="):
			o.agent, err = flagValue(a, args, &i)
		case a == "--var" || strings.HasPrefix(a, "--var="):
			var kv string
			if kv, err = flagValue(a, args, &i); err == nil {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || k == "" {
					err = fmt.Errorf("--var wants NAME=VALUE, got %q", kv)
				}
				o.vars[k] = v
			}
		case a == "--no-verify":
			o.noVerify = true
		case a == "--refresh":
			o.refresh = true
		case a == "--help" || a == "-h":
			fmt.Println(connectUsage)
			return 0, nil
		case strings.HasPrefix(a, "-"):
			return 2, fmt.Errorf("unknown option %q\n%s", a, connectUsage)
		default:
			if o.query != "" {
				return 2, fmt.Errorf("one provider at a time\n%s", connectUsage)
			}
			o.query = a
		}
		if err != nil {
			return 2, err
		}
	}
	if o.name != "" {
		if err := validProviderName(o.name); err != nil {
			return 2, err
		}
	}
	return connect(cfg, o, bufio.NewReader(os.Stdin), os.Stdout)
}

func connect(cfg *config.Config, o connectOpts, in *bufio.Reader, out io.Writer) (int, error) {
	ps, err := loadCatalog(o.refresh)
	if err != nil {
		return 1, fmt.Errorf("%w\nadd it by hand instead: aswap provider add <name> --url URL --key KEY --pick", err)
	}
	cp, err := chooseProvider(cfg, ps, o.query, in, out)
	if err != nil {
		return 1, err
	}
	name := o.name
	if name == "" {
		name = cp.ID
	}
	fmt.Fprintf(out, "\n%s (%s)\n", cp.Name, cp.ID)
	if cp.Doc != "" {
		fmt.Fprintf(out, "  docs  %s\n", cp.Doc)
	}

	for _, v := range cp.Vars {
		if strings.TrimSpace(o.vars[v]) != "" {
			continue
		}
		if env := os.Getenv(v); env != "" {
			o.vars[v] = env
			continue
		}
		if o.vars[v], err = readAnswer(in, out, fmt.Sprintf("%s: ", v)); err != nil {
			return 1, err
		}
	}
	base, err := cp.URL(o.vars)
	if err != nil {
		return 2, err
	}

	p := config.Provider{Name: name, Type: cp.Type, BaseURL: base, ExactURL: true}
	var models []string
	for attempt := 0; ; attempt++ {
		if err := askKey(&p, cp, &o, in, out); err != nil {
			return 1, err
		}
		if o.noVerify {
			break
		}
		fmt.Fprintf(out, "checking the key with %s…\n", p.Endpoint("/v1/models"))
		live, err := liveModels(p)
		if err == nil {
			models = live
			fmt.Fprintf(out, "key works: %d model(s)\n", len(live))
			break
		}
		if !rejected(err) {
			fmt.Fprintf(out, "could not list models (%v); using the catalog's list\n", err)
			break
		}
		fmt.Fprintf(out, "the provider refused this key: %v\n", err)
		if o.key != "" || attempt >= 2 {
			return 1, errors.New("key rejected; nothing was saved")
		}
		p.APIKey, p.APIKeyEnvs = "", nil
	}
	models = mergeModels(models, cp)
	if len(models) == 0 {
		return 1, fmt.Errorf("%s lists no chat models; add it by hand with aswap provider add %s --url %s --key … --default-model M", cp.ID, name, base)
	}

	def := o.model
	if def == "" {
		if def, err = chooseModel(cfg, name, cp, models, in, out); err != nil {
			return 1, err
		}
	} else if !contains(models, def) {
		fmt.Fprintf(out, "note: %s is not in %s's model list; saving it anyway\n", def, cp.ID)
		models = append(models, def)
	}
	p.DefaultModel = def
	p.Models = models

	replaced := false
	for i := range cfg.Providers {
		if cfg.Providers[i].Name == name {
			// Keep what the user tuned by hand on an earlier entry.
			p.Priority = cfg.Providers[i].Priority
			p.Headers = cfg.Providers[i].Headers
			cfg.Providers[i] = p
			replaced = true
		}
	}
	if !replaced {
		cfg.Providers = append(cfg.Providers, p)
	}
	if err := cfg.Save(); err != nil {
		return 1, err
	}
	fmt.Fprintf(out, "\naswap provider %s: %s\n  type    %s\n  url     %s\n  key     %s\n  models  %s\n  default %s\n",
		verb(replaced), name, p.Dialect(), p.BaseURL, keyState(p), shortList(p.Models, 6), def)
	fmt.Fprintf(out, "\nAsk for it as %s/%s, or as round-robin to rotate it with your other providers.\n", name, def)

	if o.agent == "" && isTerminal(os.Stdin) {
		ans, err := readAnswer(in, out, "\nUse it as the default model of an agent? (opencode, pi, claude, codex, hermes, hx; Enter to skip): ")
		if err != nil {
			return 1, err
		}
		o.agent = ans
	}
	if o.agent != "" {
		if rc, err := cmdSet(cfg, []string{o.agent, "--model", name + "/" + def}); err != nil || rc != 0 {
			return rc, err
		}
	}
	if runningDaemon() {
		restart := true
		if isTerminal(os.Stdin) {
			ans, err := readAnswer(in, out, "\naswap serve is running. Restart it to pick this up? [Y/n] ")
			if err != nil {
				return 1, err
			}
			restart = ans == "" || strings.HasPrefix(strings.ToLower(ans), "y")
		}
		if restart {
			return cmdServe(cfg, []string{"--restart"})
		}
		fmt.Fprintln(out, "run `aswap serve --restart` when you want it")
	}
	return 0, nil
}

// chooseProvider searches the catalog until one provider is picked.
func chooseProvider(cfg *config.Config, ps []catalog.Provider, query string, in *bufio.Reader, out io.Writer) (catalog.Provider, error) {
	if query != "" {
		if p, ok := catalog.Find(ps, query); ok {
			return p, nil
		}
	}
	added := map[string]bool{}
	for _, p := range cfg.Providers {
		added[p.Name] = true
	}
	for {
		var shown []catalog.Provider
		if query == "" {
			for _, id := range popular {
				if p, ok := catalog.Find(ps, id); ok {
					shown = append(shown, p)
				}
			}
			fmt.Fprintf(out, "\nPopular providers (%d in the catalog; type a name to search):\n", len(ps))
		} else {
			shown = catalog.Search(ps, query)
			if len(shown) == 1 {
				return shown[0], nil
			}
			if len(shown) == 0 {
				fmt.Fprintf(out, "no provider matches %q\n", query)
			} else {
				fmt.Fprintf(out, "\nProviders matching %q:\n", query)
			}
		}
		const max = 40
		for i, p := range shown {
			if i == max {
				fmt.Fprintf(out, "  … %d more, type more of the name\n", len(shown)-max)
				break
			}
			mark := ""
			if added[p.ID] {
				mark = "  (added)"
			}
			fmt.Fprintf(out, "  %3d) %-28s %-22s %3d models%s\n", i+1, p.Name, p.ID, len(p.Models), mark)
		}
		ans, err := readAnswer(in, out, "\nprovider (number or name): ")
		if err != nil {
			return catalog.Provider{}, err
		}
		if ans == "" {
			if query == "" {
				return catalog.Provider{}, errors.New("no provider chosen")
			}
			query = ""
			continue
		}
		if n, err := strconv.Atoi(ans); err == nil {
			if n >= 1 && n <= len(shown) && n <= max {
				return shown[n-1], nil
			}
			fmt.Fprintf(out, "%d is not on the list\n", n)
			continue
		}
		if p, ok := catalog.Find(ps, ans); ok {
			return p, nil
		}
		query = ans
	}
}

// askKey fills the provider's credential: --key, a typed key, or the
// env variable the provider is usually configured with.
func askKey(p *config.Provider, cp catalog.Provider, o *connectOpts, in *bufio.Reader, out io.Writer) error {
	if o.key != "" {
		p.APIKey = strings.TrimSpace(o.key)
		return nil
	}
	prompt := "API key: "
	envSet := cp.KeyEnv != "" && os.Getenv(cp.KeyEnv) != ""
	if envSet {
		prompt = fmt.Sprintf("API key (Enter to read it from $%s): ", cp.KeyEnv)
	}
	for {
		k, err := readSecretFn(in, out, prompt)
		if err != nil {
			return err
		}
		k = strings.TrimSpace(k)
		switch {
		case k != "":
			p.APIKey = k
			return nil
		case envSet:
			p.APIKeyEnvs = []string{cp.KeyEnv}
			return nil
		}
		if _, err := in.Peek(1); err != nil {
			return errors.New("no API key given; nothing was saved")
		}
		fmt.Fprintln(out, "the key is needed to call the provider (Ctrl-C to stop)")
	}
}

// chooseModel shows the models and reads a number, or text to filter.
func chooseModel(cfg *config.Config, name string, cp catalog.Provider, models []string, in *bufio.Reader, out io.Writer) (string, error) {
	current := ""
	for _, p := range cfg.Providers {
		if p.Name == name {
			current = p.DefaultModel
		}
	}
	filter := ""
	for {
		shown := filterModels(models, filter)
		fmt.Fprintf(out, "\n%s models", cp.ID)
		if filter != "" {
			fmt.Fprintf(out, " matching %q", filter)
		}
		fmt.Fprintln(out, ":")
		const max = 60
		for i, id := range shown {
			if i == max {
				fmt.Fprintf(out, "  … %d more, type part of a name to narrow it\n", len(shown)-max)
				break
			}
			fmt.Fprintf(out, "  %3d) %s\n", i+1, describeModel(cp, id, id == current))
		}
		prompt := "\ndefault model (number, or text to filter): "
		if current != "" {
			prompt = fmt.Sprintf("\ndefault model (number, text to filter, Enter keeps %s): ", current)
		}
		ans, err := readAnswer(in, out, prompt)
		if err != nil {
			return "", err
		}
		switch {
		case ans == "" && current != "":
			return current, nil
		case ans == "":
			if filter == "" {
				return "", errors.New("no default model chosen")
			}
			filter = ""
			continue
		}
		if n, err := strconv.Atoi(ans); err == nil {
			if n >= 1 && n <= len(shown) && n <= max {
				return shown[n-1], nil
			}
			fmt.Fprintf(out, "%d is not on the list\n", n)
			continue
		}
		if contains(models, ans) {
			return ans, nil
		}
		if f := filterModels(models, ans); len(f) == 1 {
			return f[0], nil
		}
		filter = ans
	}
}

func describeModel(cp catalog.Provider, id string, current bool) string {
	s := id
	if m, ok := cp.Model(id); ok {
		var bits []string
		if m.Name != "" && m.Name != id {
			bits = append(bits, m.Name)
		}
		if m.Context > 0 {
			bits = append(bits, contextSize(m.Context))
		}
		if m.Reasoning {
			bits = append(bits, "reasoning")
		}
		if !m.ToolCall {
			bits = append(bits, "no tools")
		}
		if len(bits) > 0 {
			s = fmt.Sprintf("%-40s %s", id, strings.Join(bits, " · "))
		}
	}
	if current {
		s += "  (current)"
	}
	return s
}

func contextSize(n int) string {
	if n >= 1_000_000 {
		return strings.TrimSuffix(strconv.FormatFloat(float64(n)/1_000_000, 'f', 1, 64), ".0") + "M ctx"
	}
	return strconv.Itoa(n/1000) + "k ctx"
}

func filterModels(models []string, f string) []string {
	f = strings.ToLower(strings.TrimSpace(f))
	if f == "" {
		return models
	}
	var out []string
	for _, m := range models {
		if strings.Contains(strings.ToLower(m), f) {
			out = append(out, m)
		}
	}
	return out
}

// mergeModels prefers what the provider says it serves now and falls back
// to the catalog when it could not be asked.
func mergeModels(live []string, cp catalog.Provider) []string {
	if len(live) > 0 {
		return live
	}
	return cp.ModelIDs()
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// rejected reports whether a model-list error means the key is wrong,
// as opposed to the provider having no /models endpoint.
func rejected(err error) bool {
	s := err.Error()
	return strings.Contains(s, "401") || strings.Contains(s, "403")
}

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// readSecret reads a line without echoing it when stdin is a terminal.
func readSecret(in *bufio.Reader, out io.Writer, prompt string) (string, error) {
	if !isTerminal(os.Stdin) {
		return readAnswer(in, out, prompt)
	}
	stty := func(arg string) {
		c := exec.Command("stty", arg)
		c.Stdin = os.Stdin
		_ = c.Run()
	}
	stty("-echo")
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case <-sig:
			stty("echo")
			fmt.Fprintln(out)
			os.Exit(130)
		case <-done:
		}
	}()
	defer func() {
		close(done)
		signal.Stop(sig)
		stty("echo")
		fmt.Fprintln(out)
	}()
	return readAnswer(in, out, prompt)
}
