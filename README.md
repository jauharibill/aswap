# aswap: auto-switch Claude Code, Codex CLI and OpenCode accounts when you hit the usage limit

[![Release](https://img.shields.io/github/v/release/jauharibill/aswap)](https://github.com/jauharibill/aswap/releases/latest)
[![Homebrew](https://img.shields.io/badge/homebrew-jauharibill%2Ftap%2Faswap-orange)](https://github.com/jauharibill/homebrew-tap)
[![Go](https://img.shields.io/github/go-mod/go-version/jauharibill/aswap)](go.mod)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)
[![Website](https://img.shields.io/badge/website-aswap.bill.web.id-E3A57C)](https://aswap.bill.web.id)

**aswap** is a small CLI that runs [Claude Code](https://code.claude.com/docs/en/overview),
the [Codex CLI](https://developers.openai.com/codex/cli) and
[OpenCode](https://opencode.ai) across several of **your own** accounts. When
the account you are on hits its **5-hour limit**, **weekly limit** or quota,
aswap stops the tool and **resumes the same session on your next account**
that still has usage left, with the same options and the same conversation.

No proxy, no API keys. aswap drives each tool's own CLI and its own resume:
`claude --resume`, `codex resume` and `opencode --session`.

Full usage guide: **[aswap.bill.web.id/docs](https://aswap.bill.web.id/docs/)**.

| Tool | Accounts are | Limit comes from | Resumed with |
| --- | --- | --- | --- |
| Claude Code | one `CLAUDE_CONFIG_DIR` per account | the account's usage API (`/api/oauth/usage`), and `usage_limit_reached` in the session transcript | `claude --resume <id>` |
| Codex CLI | one `CODEX_HOME` per account | the refused request in the thread's rollout file | `codex resume <thread>` |
| OpenCode | OpenCode's own accounts | `provider.quota` in the session database | `opencode --session <id>` |

![aswap demo: a Claude Code session hits the 5-hour limit on one account and continues on the next](docs/demo.svg)

<sub>Simulated demo with made-up accounts. The `[aswap]` lines are what aswap prints; the Claude Code screen is simplified. Regenerate with `python3 docs/demo/make_demo.py`.</sub>

## The problem

You are in the middle of a task and the tool stops with:

```text
You've hit your 5-hour limit · resets 2:10pm
You've hit your weekly limit · resets 8am
```

If you have a second account (for example personal and work), you normally
have to quit, log out, log in to the other account, and find your session
again. aswap does that for you, as soon as the limit appears.

> Use only accounts that belong to you. The terms of Anthropic and OpenAI
> forbid sharing accounts, and rotating accounts to get around usage limits
> can get them flagged. Set `"auto_switch": false` to only record limits and
> switch by hand.

## Features

- **Automatic account switch on usage limit**: asks each Claude account's usage
  API how much is left (at start and every 45 seconds), and also watches the
  session transcript for Claude Code's `usage_limit_reached` record. A full
  account moves the session to the next one, even when Claude Code only shows
  a "hit your limit" banner and keeps the session open.
- **Starts on an account that has usage**: `aswap run` skips accounts the API
  reports as full, instead of trusting limits recorded days ago.
- **Falls back across tools**: when every account of one tool is at its limit,
  `aswap run` starts an account of another tool that still has usage (in
  provider order) instead of exiting. `aswap codex` falls back the same way.
- **Resume picker included**: `claude --resume` with no id, `--fork-session`
  and `/clear` are followed too; aswap finds the transcript the run writes.
- **Same session, same options**: continues with `claude --resume <session>`
  and keeps your flags (`--model`, `--permission-mode`, `--add-dir`, …). Your
  first prompt is not sent twice.
- **Shared setup across accounts**: settings, `CLAUDE.md`, skills, plugins, MCP
  servers and transcripts are shared, so every account behaves the same.
- **Knows when each account resets**: `aswap status` shows which account is
  limited and until when (5-hour or weekly).
- **Drop-in for `claude`**: `alias claude='aswap run'`. All claude flags work.
  `aswap codex …` and `aswap opencode …` do the same for the other two tools.
- **Update check and self-update**: tells you when a new aswap release is out,
  without slowing down startup. `aswap update` installs it.
- **Local API proxy with your subscription first**: `aswap serve` speaks both
  the OpenAI and the Anthropic wire format. Model `round-robin` rotates across
  your Claude Code logins and only falls back to API-key providers when they
  fail or are rate limited. `aswap set` points pi, opencode, Codex, Claude Code,
  Hermes Agent and Helix at it without any environment variables. The same port
  serves a setup page, opened with the generated client token, for adding
  providers and changing settings without the terminal. `aswap serve
  --show-key` prints that token, creating it on first use.
- macOS and Linux, a single Go binary, installable with Homebrew.
  (OpenCode support also needs the `sqlite3` command, to read its session
  database.)

## Install

Homebrew (macOS or Linux):

```sh
brew install jauharibill/tap/aswap
brew upgrade jauharibill/tap/aswap   # later, to update
```

Debian or Ubuntu, from the apt repository:

```sh
curl -fsSL https://aswap.bill.web.id/deb/aswap.asc \
  | sudo gpg --dearmor -o /usr/share/keyrings/aswap.gpg
echo "deb [signed-by=/usr/share/keyrings/aswap.gpg] https://aswap.bill.web.id/deb stable main" \
  | sudo tee /etc/apt/sources.list.d/aswap.list
sudo apt update && sudo apt install aswap
sudo apt install --only-upgrade aswap   # later, to update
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

### Codex CLI

Each Codex account gets its own `CODEX_HOME` under `~/.aswap/codex/<name>`.
Codex keys its keyring entry by that path, so the logins stay apart, and the
`sessions` folder is shared between them so a thread can be resumed anywhere.

```sh
aswap add main --provider codex --dir ~/.codex   # the account you already use
aswap add work --provider codex                  # a new one: runs `codex login`
aswap codex                                      # instead of `codex`
```

### OpenCode

OpenCode already holds several accounts and switches between them itself, so
an aswap profile points at one of its accounts. Use the integration id and the
account label that `opencode auth list` shows:

```sh
opencode auth list
aswap add work  --provider opencode --integration opencode --credential "Work"
aswap add spare --provider opencode --integration opencode --credential "Spare"
aswap opencode                                   # instead of `opencode`
```

Switching here means `opencode auth switch`, which changes the active account
for **every** OpenCode run on the machine, and aswap does not change it back.

After a switch, Claude Code may say the session belongs to another account
and ask you to choose. Pick the new account and carry on. Set
`"resume_prompt": "continue"` in `~/.aswap/config.json` to send a message
automatically after a switch.

### Local proxy with your own API keys

`aswap serve` listens on `127.0.0.1:8787` and forwards both OpenAI
(`/v1/chat/completions`, `/v1/responses`) and Anthropic (`/v1/messages`)
requests to the upstream that owns the model. Credentials come from the
environment, from a Claude Code login, or from aswap's own config.

The quickest way to add one is the same list OpenCode offers in
`opencode auth login` ([models.dev](https://models.dev), 300+ providers):
pick a provider, paste the key, choose the default model. aswap fills in
the URL and the API dialect, checks the key against the provider's model
list, and offers to restart `aswap serve` and point an agent at it.

```sh
aswap provider connect            # search, pick, paste key, pick model
aswap provider connect zai        # start at one provider
aswap provider connect openrouter --key sk-… --model anthropic/claude-sonnet-5 --agent opencode
```

For a provider that is not in the catalog, give the URL yourself:

```sh
aswap provider add aihubmix --url https://aihubmix.com/v1 --key sk-… \
    --models "gemini-*" --default-model gemini-3-pro
aswap provider list
aswap serve --daemon
```

The key is kept in `providers` in `~/.aswap/config.json`, readable only by
you. Keys sent by a client are never forwarded upstream.

A provider is only part of `round-robin` once it names a model. Let aswap
ask the upstream and pick from the list instead of typing names:

```sh
aswap provider models aihubmix     # print what the key can call
aswap provider add aihubmix --pick # choose the default and the routed models
```

`--pick` fills `--default-model` (the model `round-robin` asks this provider
for) and `--models` (the names an explicit `aihubmix/<model>` request may
use). Model ids that already contain a slash, such as an aggregator's
`deepseek/deepseek-v4.1-flash`, are kept whole: `round-robin` still
qualifies them with their provider, and a model whose first segment matches
an unusable provider goes to a usable provider that lists it verbatim.

`round-robin` has two tiers. Requests rotate across your Claude Code logins
first; only when they fail or are rate limited does a request fall back to
the API-key providers, which rotate among themselves. A login that answered
`429` is skipped until the reset time it announced (`Retry-After`, or
`anthropic-ratelimit-unified-reset`, capped at 6 hours), so the fallback
costs no extra request. A provider whose balance, pass allowance or budget
is used up (`402`, or a quota message on `400`/`422`) is skipped the same
way, for an hour by default (capped at 6 hours) and even when it is the last
target. `aswap serve` prints the tiers it will use:

```
Aliases (rotate inside a tier; the next tier only when the one above fails or is limited):
  round-robin  1. subscription  claude/claude-opus-5-5
               2. api key       sumopod/deepseek-v4.1-flash-1017, aihubmix/gemini-3-pro
```

`aswap provider list` shows the same in its `TIER` column. `--priority N` on
`aswap provider add` moves a provider to another tier (lower is tried first,
`0` resets to the default), so an API key can be preferred on purpose:

```sh
aswap provider add sumopod --priority 1   # API keys first
aswap provider add sumopod --priority 0   # back to subscriptions first
```

### Point an agent at the proxy

`aswap set` writes the proxy URL and its client token into the agent's own
config, so nothing has to be exported. `aswap unset` takes it out again.

```sh
aswap set pi           # ~/.pi/agent/models.json, default model aswap/round-robin
aswap set opencode     # ~/.config/opencode/opencode.json, provider aswap
aswap set codex        # ~/.codex/config.toml, model_providers.aswap
aswap set claude       # ~/.claude/settings.json, ANTHROPIC_BASE_URL and token
aswap set hermes       # ~/.hermes/config.yaml, custom_providers.aswap and model
aswap set hx           # ~/.hx/config.toml, custom_providers entry and [model]
aswap set claude --model sumopod/glm-5.3   # or ask for one model directly
```

`aswap set hermes` adds a `custom_providers` entry named `aswap` and points
`model.provider`, `model.base_url` and `model.api_key` at the proxy; the rest
of `~/.hermes/config.yaml` (other providers, comments, key order) is left
alone. The previous `model` values are saved in `~/.aswap/hermes-model.json`,
and `aswap unset hermes` puts them back.

`aswap set hx` does the same for [Helix](https://github.com/jauharibill/hx), the
Rust coding agent (`helix` works as an alias too): it writes a
`[[custom_providers]]` entry named `aswap` (dialect `openai_compat`, the proxy
URL and token) and sets `[model]` to `provider = "aswap"` with that model. The
`base_url`, `api_key` and `api_key_env` keys of `[model]` are cleared, since
they would otherwise outrank the entry, and their previous values are saved in
`~/.aswap/hx-model.json` for `aswap unset hx` to put back. Other
`[[custom_providers]]` entries and every comment in `~/.hx/config.toml` stay
as they were.

pi with `aswap/round-robin`: the answer comes from the Claude Code login, and
the status bar shows the provider and model it used.

![pi running with model aswap/round-robin through aswap serve](docs/screenshots/pi.png)

opencode goes through the same proxy:

![opencode run with model aswap/round-robin through aswap serve](docs/screenshots/opencode.png)

Providers are read when the daemon starts, so after changing one:

```sh
aswap serve --restart             # stop, then start again on the same address
aswap serve --restart --addr 127.0.0.1:9000
```

To have the proxy up after every restart of the Mac, install it as a login
item (a LaunchAgent that runs `aswap serve --daemon`):

```sh
aswap serve --autostart on        # also takes --addr, --verbose, --no-token
aswap serve --status              # pid, url, health and whether autostart is on
aswap serve --autostart off
```

### Setup in the browser

While `aswap serve` runs, its port also answers the setup page at
`http://127.0.0.1:8787/`. The password is the generated client token the
server prints (`~/.aswap/proxy_token`), so there is one secret to keep, not
two. The page lists the providers, their tier and whether a key is set, the
Claude Code logins and their expiry, and it edits the same
`~/.aswap/config.json` the CLI does:

- add, edit or remove a provider (name, type, base URL, key or key env vars,
  models, default model, priority)
- add or remove `proxy_aliases`
- change the listen address, quota fallback, resume prompt and telemetry
- restart the proxy when `aswap serve --daemon` started it, so changes apply

```sh
aswap serve --daemon      # then open http://127.0.0.1:8787/ and sign in
```

Logging into a Claude account still happens in the terminal (`aswap add`,
`aswap login`), because the sign-in opens a browser page of its own. The page
only shows which logins this machine already has.

## FAQ

**How do I keep working when Claude Code says "You've hit your 5-hour limit"?**
Wait for the reset time it shows, or, if you have another Claude account of
your own, let aswap continue the same session on it automatically.

**Can I use two Claude accounts in Claude Code at the same time?**
Yes. Claude Code reads its login and settings from `CLAUDE_CONFIG_DIR`, so each
account can have its own directory. aswap creates and manages those
directories (`aswap env <name>` prints the export line if you want to use one
by hand).

**Does aswap use a proxy or a provider API?**
`aswap run` uses no proxy. It starts the official `claude`, `codex` or
`opencode` binary and reads the session logs they write locally; your
conversation never goes through aswap. For Claude Code it also asks
`api.anthropic.com/api/oauth/usage` with the account's own login how much
usage is left (the same answer `/usage` shows). That call only reads, and
never refreshes the token, so a running Claude Code session is not signed out.

**Claude Code showed "You've hit your limit" but did not exit. Will aswap notice?**
Yes, since v0.15.0. Claude Code can show the banner without writing anything
to the transcript, so aswap asks the usage API every 45 seconds and switches
when the account reads 100%. Older releases waited for a transcript record
that never came; run `aswap update`.

**Does it work with Codex and OpenCode too?**
Yes, with `aswap codex …` and `aswap opencode …`. Each tool keeps its own
accounts and its own resume; see the table above. Note that Codex and OpenCode
support is newer and has not yet been run end to end against two real
accounts.

**Will I lose my conversation when switching accounts?**
No. All accounts share Claude Code's `projects/` directory, so the next
account resumes the same transcript with `--resume`.

**Does it work with Claude Pro and Claude Max?**
It works with any Claude subscription that Claude Code can sign in to. Each
account has its own limits; aswap just moves to the one that has usage left.

**Why does `aswap codex --profile work` not pick codex's own profile?**
`--profile` before the tool's arguments is aswap's account. Codex has a flag
of the same name for its config profiles: pass that one after `--`, or as
`-p`, for example `aswap codex -p my-codex-profile`.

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
- Before starting, `aswap run` asks each account's usage API
  (`GET api.anthropic.com/api/oauth/usage`, with that profile's Claude Code
  login) and starts on the first one whose 5-hour and weekly windows are
  below 100%. When the API cannot be asked (no stored login, expired token,
  no network) the limits in `~/.aswap/state.json` decide instead.
- `aswap run` gives a new conversation its own `--session-id` (or uses the id from
  `--resume <id>`, or the newest session for `-c`) and watches that
  `projects/<cwd>/<id>.jsonl`, plus other transcripts of the same account in
  that folder (so `/clear` is covered); sessions of other accounts never
  trigger a switch. Without an id (the resume picker, `--fork-session`, a
  session name), it adopts the transcript Claude Code writes during the run.
- Two signals stop the run. Claude Code may write a record with
  `"apiError":"usage_limit_reached"` and `quotaLimits.resetsAt`; and every
  45 seconds the usage API is asked again, which catches the limit Claude
  Code only shows as a banner. Either way aswap saves the reset time in
  `~/.aswap/state.json`, sends claude SIGTERM, and starts
  `claude <same options> --resume <session>` on the next profile.
- The usage probe never refreshes a token: a refresh rotates the refresh
  token, and a Claude Code session already running would be signed out.

## Updates

Every `aswap run` checks GitHub for a newer release in the background, so
claude starts without waiting. If a newer version is found, aswap says so
before claude starts on the next run, or after claude exits if the check
finished during this run. It only reads the `releases/latest` redirect, so
it does not use the GitHub API quota. `aswap version` checks right away.

`aswap update` installs the newest release the same way aswap was installed:
`brew upgrade` for Homebrew, `go install …@<tag>` for Go, and for a release
binary it downloads the archive, checks its SHA-256 against `checksums.txt`
and replaces the binary. A package installed with apt is upgraded by apt
(`sudo apt update && sudo apt install --only-upgrade aswap`); aswap says so
instead of replacing a file dpkg owns. A build from source (`go build`, `go install ./cmd/aswap`)
is replaced by the release binary the same way. `aswap update --check` only
tells you what it would do. Turn the check off with `ASWAP_NO_UPDATE_CHECK=1`;
unversioned `dev` builds never check on their own.

## Limits

- Each profile is used at most once per run. When every account is limited,
  aswap stays on the current one and tells you the first reset time.
- The usage probe needs a Claude Code login stored in the profile. With an
  API key, or a login whose token has expired, aswap falls back to the
  transcript records and `state.json`.
- In a run started from the resume picker (or `--fork-session`), a limit
  found by the probe before Claude Code has written to the transcript has no
  session to resume yet: aswap says so and stays. As soon as the run writes
  a message, the next probe switches normally.
- `codex resume` with the picker, and `codex fork`, are not watched.
- `-p/--print` and `--worktree` runs pick an account but do not switch mid-run.
  A `-p` run still records the limit it hits, so the next run starts elsewhere.
- If Claude Code rewrites `settings.json` in a profile instead of writing
  through the link, `aswap sync` moves that copy aside (`*.aswap-bak-*`) and relinks.
- **Codex:** aswap switches when the backend refuses a request, not when a
  usage window merely reads 100%, so it does not stop codex in the middle of a
  turn. A thread resumed on another account may not appear in the first
  account's `codex resume` picker; `aswap codex` passes the id, so it still
  resumes.
- **OpenCode:** aswap runs opencode with `--standalone`, so the run uses the
  account that is active now rather than the one the background server signed
  in as (set `"opencode_shared_server": true` to turn that off). When a
  provider reports a quota error without saying when it resets, aswap waits
  one hour before trying that account again; change it with
  `"quota_fallback": "30m"`.

## Anonymous usage statistics

aswap counts its installs with an anonymous ping. By default it is on:
starting a tool (`aswap run`, `codex`, `opencode`) and checking for
updates send at most one ping per hour to
`https://aswap.bill.web.id/ping`. The whole payload is the aswap
version, the platform and a random install id kept in
`~/.aswap/config.json`. No API keys, model names, requests, account or
machine names ever leave the machine.

```sh
aswap telemetry off      # stop being counted
aswap telemetry on       # start again
aswap telemetry status   # say where the pings go
```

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
by Anthropic, OpenAI or the OpenCode project. Claude and Claude Code are
trademarks of Anthropic; Codex is a trademark of OpenAI.
