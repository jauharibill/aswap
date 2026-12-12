// Package codex drives the Codex CLI: one CODEX_HOME per account,
// limits read from the session's rollout file, and
// `codex resume <thread-id>` to continue the same thread on the next
// account.
package codex

import "strings"

// Subcommands of codex (codex --help, 0.172.0). `aswap codex mcp …` and
// friends run as given. "resume" and "fork" are not here: they start an
// interactive session that aswap can watch like any other.
var Subcommands = map[string]bool{
	"agents": true, "exec": true, "e": true, "review": true, "login": true,
	"logout": true, "mcp": true, "plugin": true, "app-server": true,
	"remote-control": true, "app": true, "completion": true, "update": true,
	"doctor": true, "sandbox": true, "debug": true, "apply": true, "a": true,
	"queue": true, "archive": true, "delete": true, "migrate-rollouts": true,
	"migrate-nfs-db": true, "unarchive": true, "cloud": true,
	"exec-server": true, "features": true, "help": true,
}

type arity int

const (
	boolean arity = iota
	required
	variadic
)

// flags of the interactive codex command. Note -c is --config here, not
// --continue, and -p is codex's own config profile.
var flags = map[string]arity{
	"-c": required, "--config": required,
	"--enable": required, "--disable": required,
	"--remote": required, "--remote-auth-token-env": required,
	"-m": required, "--model": required,
	"--local-provider": required,
	"-p":               required, "--profile": required,
	"-s": required, "--sandbox": required,
	"-C": required, "--cd": required,
	"-a": required, "--ask-for-approval": required,
	"--add-dir": required,

	"-i": variadic, "--image": variadic,

	"--strict-config": boolean, "--oss": boolean, "--approve-for-me": boolean,
	"--dangerously-bypass-approvals-and-sandbox": boolean,
	"--dangerously-bypass-hook-trust":            boolean,
	"--worktree":                                 boolean,
	"--search":                                   boolean, "--no-alt-screen": boolean,
	"--no-daemon": boolean,
}

// Parsed is a codex command line.
type Parsed struct {
	Subcommand bool     // run as given, without watching
	Worktree   bool     // codex runs in another folder
	Resume     bool     // `codex resume …`
	ResumeID   string   // its session id, when given
	ResumeLast bool     // `codex resume --last`
	Fork       bool     // `codex fork …`: a new thread id aswap cannot predict
	Keep       []string // options to carry into the resumed run
	Images     []string // -i/--image: they went with the first prompt
	Prompt     []string // positional arguments (the first message)
}

// Parse splits args. Unknown flags are taken as switches without a
// value, as in the Claude Code parser.
func Parse(args []string) Parsed {
	var p Parsed
	if len(args) > 0 && Subcommands[args[0]] {
		p.Subcommand = true
		return p
	}
	rest := args
	if len(args) > 0 && (args[0] == "resume" || args[0] == "fork") {
		p.Resume, p.Fork = args[0] == "resume", args[0] == "fork"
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
		if !hasEq {
			switch flags[name] {
			case required:
				if i+1 < len(rest) {
					i++
					group = append(group, rest[i])
				}
			case variadic:
				for i+1 < len(rest) && !strings.HasPrefix(rest[i+1], "-") {
					i++
					group = append(group, rest[i])
				}
			}
		}
		switch name {
		case "--worktree":
			p.Worktree = true
		case "--last":
			p.ResumeLast = true
			continue // --last is replaced by the id on a switch
		case "--all":
			if p.Resume || p.Fork {
				continue // only meaningful for the picker
			}
		case "-i", "--image":
			p.Images = append(p.Images, group...)
			continue // the images went with the first prompt
		}
		p.Keep = append(p.Keep, group...)
	}
	// `codex resume <id> [prompt]`: the first positional is the id.
	if (p.Resume || p.Fork) && len(p.Prompt) > 0 && looksLikeUUID(p.Prompt[0]) {
		p.ResumeID = p.Prompt[0]
		p.Prompt = p.Prompt[1:]
	}
	return p
}

// ResumeArgs continues sessionID with the same options.
// `codex resume [OPTIONS] [SESSION_ID] [PROMPT]`.
func (p Parsed) ResumeArgs(sessionID, prompt string) []string {
	out := append([]string{"resume"}, p.Keep...)
	out = append(out, sessionID)
	if prompt != "" {
		out = append(out, prompt)
	}
	return out
}

// looksLikeUUID reports whether s has the shape of a codex thread id.
// Codex itself only resumes ids that parse as a UUID.
func looksLikeUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			isHex := c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
			if !isHex {
				return false
			}
		}
	}
	return true
}
