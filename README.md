# aswap

![aswap demo: a Claude Code session hits the 5-hour limit on one account and continues on the next](docs/demo.svg)

<sub>Simulated demo with made-up accounts. The `[aswap]` lines are what aswap prints; the Claude Code screen is simplified. Regenerate with `python3 docs/demo/make_demo.py`.</sub>

Run Claude Code across several of **your own** Claude accounts. When the
account you are on hits its 5-hour or weekly limit, aswap stops Claude
Code and resumes the same session on the next account that has usage left.

> Use only accounts that belong to you. Anthropic's terms forbid sharing
> accounts, and rotating accounts to get around usage limits can get them
> flagged. Set `"auto_switch": false` to only record limits.

## How it works

- Each account is a profile: its own `CLAUDE_CONFIG_DIR` (`~/.aswap/profiles/<name>`).
  Profile `main` is your normal `~/.claude`. An empty config dir reports
  "not signed in", but whether a login there gets its own Keychain item has
  **not been verified yet**. `aswap login` compares Keychain item names
  (never their contents) before and after, and warns if no new item
  appeared: that would mean the new login may have replaced main's.
- Every profile links `settings.json`, `CLAUDE.md`, `RTK.md`, `skills/`, `plugins/`,
  `projects/`, `plans/`, `todos/`, `file-history/` (…) to `~/.claude`, so all accounts
  share the same transcripts, settings and tools. Sharing `projects/` is what makes
  `--resume` work across accounts.
- `.claude.json` stays per profile (it holds the login). `aswap sync` and every
  `aswap run` copy the user MCP servers and per-folder trust from `~/.claude.json` into it.
- `aswap run` gives a new conversation its own `--session-id` (or uses the id from
  `--resume <id>`, or the newest session for `-c`) and watches only that
  `projects/<cwd>/<id>.jsonl`, so other sessions in the same folder never trigger a switch. Claude Code writes a record with
  `"apiError":"usage_limit_reached"` and `quotaLimits.resetsAt` when an account runs out.
  aswap saves the reset time in `~/.aswap/state.json`, sends claude SIGTERM, and
  starts `claude <same options> --resume <session>` on the next profile.
  The first prompt is not sent again.

## Use

```sh
aswap init                 # profile "main" = your current login
aswap add work             # new profile, opens the browser to sign in
aswap status
aswap run                  # instead of `claude`; all claude flags work
alias claude='aswap run'   # optional
```

After a switch, Claude Code may say the session belongs to another account
and ask you to choose. Pick the new account and carry on. Set
`"resume_prompt": "continue"` in `~/.aswap/config.json` to send a message
automatically after a switch.

## Updates

Every `aswap run` checks GitHub for a newer release in the background, so
claude starts without waiting. If a newer version is found, aswap says so
before claude starts on the next run, or after claude exits if the check
finished during this run. It only reads the `releases/latest` redirect, so
it does not use the GitHub API quota. `aswap version` checks right away.
Turn it off with `ASWAP_NO_UPDATE_CHECK=1`. Local `dev` builds never check.

## Limits

- Each profile is used at most once per `aswap run`. When every account is
  limited, aswap stays on the current one and tells you the first reset time.
- After `/clear` (new session id), the resume picker (`-r` with no id) or
  `--fork-session`, aswap does not know the session id and stops watching for that run.
- `-p/--print` and `--worktree` runs pick an account but do not switch mid-run.
- If Claude Code rewrites `settings.json` in a profile instead of writing
  through the link, `aswap sync` moves that copy aside (`*.aswap-bak-*`) and relinks.

## Install

Homebrew (macOS or Linux):

```sh
brew install jauharibill/tap/aswap
brew upgrade jauharibill/tap/aswap   # later, to update
```

Or with Go, or download an archive for your OS from
[Releases](https://github.com/jauharibill/aswap/releases):

```sh
go install github.com/jauharibill/aswap/cmd/aswap@latest
```

Needs Claude Code (`claude`) on your PATH. Tested on macOS.

## Build

```sh
go test ./... && go install ./cmd/aswap
sh scripts/release.sh v0.1.0   # archives + checksums in dist/
```

## License

MIT
