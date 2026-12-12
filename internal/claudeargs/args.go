// Package claudeargs reads the claude command line aswap wraps, so a
// switch can resume the session with the same options but without the
// first prompt or the original --resume/--continue.
package claudeargs

import "strings"

// Subcommands of claude (claude --help, 2.1.346). `aswap run auth …`
// and friends are passed straight through.
var Subcommands = map[string]bool{
	"accept-program": true, "agents": true, "attach": true, "auth": true,
	"auto-mode": true, "doctor": true, "gateway": true, "import": true,
	"install": true, "logs": true, "mcp": true, "plugin": true, "plugins": true,
	"purge": true, "respawn": true, "rm": true, "setup-token": true,
	"stop": true, "kill": true, "ultrareview": true, "update": true, "upgrade": true,
}

type arity int

const (
	boolean  arity = iota
	required       // --flag value
	optional       // --flag [value]: takes the next token unless it is a flag
	variadic       // --flag a b c: takes tokens until the next flag
)

var flags = map[string]arity{
	"--agent": required, "--agents": required, "--append-system-prompt": required,
	"--append-system-prompt-file": required, "--autocompact": required,
	"--debug-file": required, "--effort": required, "--environment": required,
	"--fallback-model": required, "--input-format": required, "--json-schema": required,
	"--max-budget-usd": required, "--model": required, "-n": required, "--name": required,
	"--output-format": required, "--permission-mode": required,
	"--permission-prompts": required, "--permission-prompt-tool": required,
	"--plugin-dir": required, "--plugin-url": required,
	"--remote-control-session-name-prefix": required, "--session-id": required,
	"--setting-sources": required, "--settings": required, "--system-prompt": required,
	"--system-prompt-file": required, "--system-prompt-snapshot": required,

	"--add-dir": variadic, "--allowedTools": variadic, "--allowed-tools": variadic,
	"--betas": variadic, "--disallowedTools": variadic, "--disallowed-tools": variadic,
	"--file": variadic, "--mcp-config": variadic, "--tools": variadic,

	"-r": optional, "--resume": optional, "-d": optional, "--debug": optional,
	"--cloud": optional, "--from-pr": optional, "--prompt-suggestions": optional,
	"--remote-control": optional, "--teleport": optional, "-w": optional, "--worktree": optional,
}

// dropOnResume are options that pick or start a session; a switch replaces
// them with --resume <id>.
var dropOnResume = map[string]bool{
	"-c": true, "--continue": true, "-r": true, "--resume": true,
	"--session-id": true, "--fork-session": true,
	"--cloud": true, "--from-pr": true, "--teleport": true,
}

// Parsed is a claude command line.
type Parsed struct {
	Subcommand bool // first token is a claude subcommand
	Print      bool // -p/--print: non-interactive
	Worktree   bool // -w/--worktree: Claude Code runs in another folder
	Keep       []string
	Prompt     []string // positional arguments (the first message)

	SessionID string // --session-id value
	Resume    bool   // -r/--resume given
	ResumeID  string // its value; empty means the interactive picker
	Continue  bool   // -c/--continue
	Fork      bool   // --fork-session: claude picks a new session id
}

// Parse splits args. Unknown flags are taken as switches without a value.
func Parse(args []string) Parsed {
	var p Parsed
	if len(args) > 0 && Subcommands[args[0]] {
		p.Subcommand = true
		return p
	}
	onlyPositional := false
	for i := 0; i < len(args); i++ {
		a := args[i]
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
		if !hasEq {
			switch flags[name] {
			case required:
				if i+1 < len(args) {
					i++
					group = append(group, args[i])
				}
			case optional:
				if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++
					group = append(group, args[i])
				}
			case variadic:
				for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++
					group = append(group, args[i])
				}
			}
		}
		val := ""
		if hasEq {
			_, val, _ = strings.Cut(a, "=")
		} else if len(group) > 1 {
			val = group[1]
		}
		switch name {
		case "--session-id":
			p.SessionID = val
		case "-r", "--resume":
			p.Resume, p.ResumeID = true, val
		case "-c", "--continue":
			p.Continue = true
		case "--fork-session":
			p.Fork = true
		case "-p", "--print":
			p.Print = true
		case "-w", "--worktree":
			p.Worktree = true
		}
		if !dropOnResume[name] {
			p.Keep = append(p.Keep, group...)
		}
	}
	return p
}

// ResumeArgs is the command line that continues sessionID with the same
// options. prompt, if not empty, is sent as the first message.
func (p Parsed) ResumeArgs(sessionID, prompt string) []string {
	out := append([]string{}, p.Keep...)
	out = append(out, "--resume", sessionID)
	if prompt != "" {
		out = append(out, "--", prompt)
	}
	return out
}
