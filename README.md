# aswap: auto-switch Claude Code accounts when you hit the usage limit

[![Release](https://img.shields.io/github/v/release/jauharibill/aswap)](https://github.com/jauharibill/aswap/releases/latest)
[![Homebrew](https://img.shields.io/badge/homebrew-jauharibill%2Ftap%2Faswap-orange)](https://github.com/jauharibill/homebrew-tap)
[![Go](https://img.shields.io/github/go-mod/go-version/jauharibill/aswap)](go.mod)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

**aswap** is a small CLI that runs [Claude Code](https://code.claude.com/docs/en/overview)
across several of **your own** Claude accounts (Pro or Max). When the account
you are on hits its **5-hour limit** or **weekly limit**, aswap stops Claude
Code and **resumes the same session on your next account** that still has
usage left, with the same options, transcript and project.

No proxy, no API keys. aswap drives the official `claude` CLI with one config
directory per account.

![aswap demo: a Claude Code session hits the 5-hour limit on one account and continues on the next](docs/demo.svg)

<sub>Simulated demo with made-up accounts. The `[aswap]` lines are what aswap prints; the Claude Code screen is simplified. Regenerate with `python3 docs/demo/make_demo.py`.</sub>

## The problem

You are in the middle of a task and Claude Code stops with:

```text
You've hit your 5-hour limit · resets 2:10pm
You've hit your weekly limit · resets 8am
```

If you have a second Claude account (for example personal and work), you
normally have to quit, log out, log in to the other account, and find your
session again. aswap does that for you, as soon as the limit appears.

> Use only accounts that belong to you. Anthropic's terms forbid sharing
> accounts, and rotating accounts to get around usage limits can get them
> flagged. Set `"auto_switch": false` to only record limits and switch by hand.

## Features

- **Automatic account switch on usage limit**: watches the running session for
  Claude Code's `usage_limit_reached` record and moves to the next account.
- **Same session, same options**: continues with `claude --resume <session>`
  and keeps your flags (`--model`, `--permission-mode`, `--add-dir`, …). Your
  first prompt is not sent twice.
- **Shared setup across accounts**: settings, `CLAUDE.md`, skills, plugins, MCP
  servers and transcripts are shared, so every account behaves the same.
- **Knows when each account resets**: `aswap status` shows which account is
  limited and until when (5-hour or weekly).
- **Drop-in for `claude`**: `alias claude='aswap run'`. All claude flags work.
- **Update check**: tells you when a new aswap release is out, without
  slowing down startup.
- macOS and Linux, a single Go binary, installable with Homebrew.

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

## Quick start

```sh
aswap init                 # profile "main" = your current Claude Code login
aswap add work             # add another of your accounts (opens the browser to sign in)
aswap status               # accounts, plans, who is limited until when
aswap run                  # use instead of `claude`; all claude flags work
alias claude='aswap run'   # optional
```

After a switch, Claude Code may say the session belongs to another account
and ask you to choose. Pick the new account and carry on. Set
`"resume_prompt": "continue"` in `~/.aswap/config.json` to send a message
automatically after a switch.

## FAQ

**How do I keep working when Claude Code says "You've hit your 5-hour limit"?**
Wait for the reset time it shows, or, if you have another Claude account of
your own, let aswap continue the same session on it automatically.

**Can I use two Claude accounts in Claude Code at the same time?**
Yes. Claude Code reads its login and settings from `CLAUDE_CONFIG_DIR`, so each
account can have its own directory. aswap creates and manages those
directories (`aswap env <name>` prints the export line if you want to use one
by hand).

**Does aswap use a proxy or the Anthropic API?**
No. It starts the official `claude` binary and reads its local transcripts. No
traffic goes through aswap.

**Will I lose my conversation when switching accounts?**
No. All accounts share Claude Code's `projects/` directory, so the next
account resumes the same transcript with `--resume`.

**Does it work with Claude Pro and Claude Max?**
It works with any Claude subscription that Claude Code can sign in to. Each
account has its own limits; aswap just moves to the one that has usage left.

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
  `projects/<cwd>/<id>.jsonl`, so other sessions in the same folder never trigger a switch.
  Claude Code writes a record with `"apiError":"usage_limit_reached"` and
  `quotaLimits.resetsAt` when an account runs out. aswap saves the reset time in
  `~/.aswap/state.json`, sends claude SIGTERM, and starts
  `claude <same options> --resume <session>` on the next profile.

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

## Related

- [tokmon](https://github.com/jauharibill/tokmon): terminal dashboard for AI
  token usage, cost and limits (Claude Code, Codex, opencode).

## Build

```sh
go test ./... && go install ./cmd/aswap
sh scripts/release.sh vX.Y.Z   # archives + checksums in dist/
```

## License

MIT. aswap is an independent project and is not affiliated with or endorsed
by Anthropic. Claude and Claude Code are trademarks of Anthropic.
