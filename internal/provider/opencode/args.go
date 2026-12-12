// Package opencode drives OpenCode. OpenCode keeps every account in one
// place and can switch between them itself
// (`opencode auth switch <integration> <credential>`), so an aswap
// profile names an account rather than a config directory. All accounts
// share one session database, which is what lets
// `opencode --session <id>` continue the same session after a switch.
package opencode

import "strings"

// Subcommands of opencode (opencode --help, v2.5.1) that aswap passes
// straight through. "run" is not one of them: it is a normal session
// that aswap can watch, like the interactive command.
var Subcommands = map[string]bool{
	"upgrade": true, "update": true, "uninstall": true, "acp": true,
	"api": true, "debug": true, "auth": true, "mcp": true, "plugin": true,
	"models": true, "stats": true, "session": true, "service": true,
	"reload": true, "machine": true, "pair": true, "serve": true,
}

type arity int

const (
	boolean arity = iota
	required
)

var flags = map[string]arity{
	"--session": required, "-s": required,
	"--prompt": required, "-p": required,
	"--model": required, "-m": required,
	"--agent": required, "--format": required, "--file": required,
	"-f": required, "--title": required, "--server": required,
	"--log-level": required, "--completions": required,

	"--continue": boolean, "-c": boolean, "--fork": boolean,
	"--auto": boolean, "--standalone": boolean, "--archived": boolean,
	"--thinking": boolean, "--print-logs": boolean, "--wizard": boolean,
}

// Parsed is an opencode command line.
type Parsed struct {
	Subcommand bool
	Run        bool   // `opencode run …`: one message, then exit
	SessionID  string // --session/-s
	Continue   bool   // --continue/-c
	Fork       bool   // --fork: opencode makes a new session id
	Worktree   bool   // --worktree: another folder
	Standalone bool   // --standalone already given by the user
	Keep       []string
	Prompt     []string
}

// Parse splits args. Unknown flags are taken as switches without a
// value.
func Parse(args []string) Parsed {
	var p Parsed
	if len(args) > 0 && Subcommands[args[0]] {
		p.Subcommand = true
		return p
	}
	rest := args
	if len(args) > 0 && args[0] == "run" {
		p.Run = true
		rest = args[1:]
	}
	onlyPositional := false
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if onlyPositional || a == "-" || !strings.HasPrefix(a, "-") {
			p.Prompt = append(p.Prompt, a)
			continue
		}
		if a == "--" {
			onlyPositional = true
			continue
		}
		name, _, hasEq := strings.Cut(a, "=")
		group := []string{a}
		val := ""
		if hasEq {
			_, val, _ = strings.Cut(a, "=")
		} else if flags[name] == required && i+1 < len(rest) {
			i++
			group = append(group, rest[i])
			val = rest[i]
		}
		switch name {
		case "--session", "-s":
			p.SessionID = val
		case "--continue", "-c":
			p.Continue = true
		case "--fork":
			p.Fork = true
		case "--standalone":
			p.Standalone = true
		case "--worktree", "-w":
			p.Worktree = true
		}
		if !dropOnResume[name] {
			p.Keep = append(p.Keep, group...)
		}
	}
	return p
}

// dropOnResume are options that pick or start a session; a switch
// replaces them with --session <id>.
var dropOnResume = map[string]bool{
	"--session": true, "-s": true, "--continue": true, "-c": true,
	"--fork": true, "--prompt": true, "-p": true,
}

// ResumeArgs continues sessionID with the same options. The first
// prompt is not sent again; prompt, when set, is the message to send
// after the switch.
func (p Parsed) ResumeArgs(sessionID, prompt string) []string {
	var out []string
	if p.Run {
		out = append(out, "run")
	}
	out = append(out, p.Keep...)
	out = append(out, "--session", sessionID)
	switch {
	case prompt != "" && p.Run:
		// `opencode run` takes its message as a positional argument.
		out = append(out, prompt)
	case prompt != "":
		out = append(out, "--prompt", prompt)
	case p.Run:
		// `opencode run` with no message would exit at once; keep the
		// session going with a short nudge instead.
		out = append(out, "continue")
	}
	return out
}
