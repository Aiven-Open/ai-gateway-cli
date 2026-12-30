<!-- Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/ -->

# aiven-ai-gateway

Configure and launch Claude Code, Codex, GitHub Copilot CLI, Pi, OpenCode,
OMP or Hermes Agent against Aiven AI Gateway.

## Install

- **macOS (Homebrew)**, once the first release is out:
  `brew install aiven/tap/aiven-ai-gateway` (notarized). Maintainers: see
  [`RELEASING.md`](RELEASING.md).
- **npm / npx** (Node 20 or later), once the npm packages are published:
  `npm install -g @aivenio/ai-gateway`, or `npx -p @aivenio/ai-gateway avn-aig` to try it
  without installing; nothing is left on `PATH`, so each run goes through `npx`
  and the commands setup prints use that form. See
  [`npm/README.md`](npm/README.md). Configured harnesses
  read their saved key file directly, so they keep working whichever way the
  launcher was run. Homebrew and npm both install `aiven-ai-gateway` and the
  short name `avn-aig`.

- **Go module**, once a release is tagged (Go 1.27.5 or later, or default
  `GOTOOLCHAIN=auto`):

  ```sh
  go install github.com/aiven-open/ai-gateway-cli/cmd/aiven-ai-gateway@latest
  ```

  Put `$(go env GOPATH)/bin` (or `GOBIN`) in `PATH`, or run
  `go run github.com/aiven-open/ai-gateway-cli/cmd/aiven-ai-gateway@latest <command>`
  without installing. The Go module path is lowercase
  `github.com/aiven-open/ai-gateway-cli`. This installs `aiven-ai-gateway` only.

- **From a local clone**:

  ```sh
  go install ./cmd/aiven-ai-gateway
  ```

## Quickstart

Create an API key in Aiven Console, install the coding harness you want to
use, configure it once, then launch sessions:

```sh
avn-aig setup claude
avn-aig claude
avn-aig codex resume
avn-aig copilot
avn-aig pi --model aiven/claude-sonnet
avn-aig models
```

On a terminal, bare `setup` detects harnesses installed on `PATH`, checks
your key and granted models, then guides you through three reversible steps
(harnesses pre-selected with live status badges, model/preset selection with
inline ungranted-model recovery, and optional direct `<tool>` invocation)
before probing configured protocols concurrently and showing a review table.
Arrow keys or `j`/`k` move, `Space` toggles (`a` toggles all), `/` filters,
`Esc` or `Shift+Tab` steps back, and `Ctrl-C` cancels before saving any key
or file. When no supported harness is found on `PATH`, bare `setup` prints
install hints and `avn-aig login` without asking for a key. Bare
`launch` opens a single-select list of installed harnesses. Without a
terminal, pass the harness name (`claude`, `codex`, `copilot`, `pi`,
`opencode`, `omp` or `hermes`).

Pass `--plain` on `setup` or `launch`, or set a nonempty `NO_COLOR` or
`TERM=dumb`, to use numbered line prompts without colour, spinners or cursor
motion. Non-UTF-8 locales (`LC_ALL=C`/`POSIX`) fall back to ASCII markers.

## Commands

| Command | Summary |
| --- | --- |
| `<harness> [native args]` | Start a configured tool, the same as `launch <harness>`. Arguments after the harness name go to the tool unchanged. |
| `setup [harness] [--key-stdin] [--idp ...] [-y\|--yes] [--plain]` | Discover installed harnesses, validate a key or sign-in profile (`--idp` / `--profile` / `--project`), choose a model or curated preset (resolving ungranted configured models), probe each configured protocol and model concurrently (16 output tokens each, which may incur usage), review what will be configured, with redacted file changes on request, save the key or profile (`0600`) and launcher model preferences, and write harness configuration with timestamped `.bak` backups. Never starts a session. |
| `launch [--plain] [--profile <name>] [--project <uuid>] [harness] [--] [native args]` | Start one configured harness against the selected gateway without modifying persistent configuration. Arguments after the harness name (or after `--` when picking a harness) are forwarded literally to the native tool; an optional `--` after the harness name is also accepted. |
| `login [--idp ...]` | Check that an explicitly supplied key or identity-provider sign-in profile (`oidc-pkce` in a browser, `entra-az`, or `exec`) can list models, save it (`0600`), and list granted models. For headless SSH without a browser, use `entra-az` or a local `exec` token helper. Sends no inference request and configures no harness. |
| `logout [--profile <name>]` | Remove the saved key file for the selected gateway and list any sign-in profiles. Use `--profile <name>` to remove the named profile and its cached tokens. Other gateways' key files and harness configurations stay in place. Server keys and environment variables stay active. |
| `token --profile <name> [--gateway <url>] [--refresh]` | Print a valid raw bearer token for a saved sign-in profile on stdout for native harness credential helpers. |
| `doctor [--profile <name>]` | Check the launcher path, list saved sign-in profiles, and check the saved gateway key's model access. With `--profile`, check that profile instead: its files, the launcher path, its token's claims and expiry, and model access. Never prints a token or key, and changes nothing except a cached token that needed a refresh, as `token` does. |
| `models` | List granted models on stdout grouped by publisher, with the exact model IDs that harness flags take (`avn-aig models > models.txt`). |
| `provider-credentials list\|set\|pause\|resume\|delete\|test --org <id>` | For organization admins: list, store, rotate, pause, resume, test and delete the organization's own Anthropic and OpenAI API keys through the Aiven API. Authenticates with `AIVEN_TOKEN` or `--token-stdin`; reads a vendor key only from `--secret-stdin` or a hidden prompt. |
| `help`, `-h`, `--help` | Print usage to stdout and exit zero without reading credentials or configuration; bare `avn-aig` does the same. |
| `version`, `--version` | Print the build's version, commit and date without reading credentials or configuration. |

For unattended `setup` without a working saved key, supply the key via
`--key-stdin` and pass `--yes` to apply on-demand configuration without
interactive diff prompts (`--yes` never changes a tool's native default):

```sh
avn-aig setup pi --key-stdin --yes < /path/to/gateway-key
```

An organization admin can store, rotate, pause and resume the
organization's own vendor key. The Aiven API verifies the key before
saving it (pass `--test-first` for an explicit pre-check). Load
`AIVEN_TOKEN` without putting it in shell history, then unset it when
finished (`--token-stdin` works for subcommands that do not read a vendor
key from stdin, such as `list`, `pause`, `resume`, `delete --yes` and
`test --stored`; `set` and candidate `test` require `AIVEN_TOKEN` because
stdin is reserved for the vendor key prompt or `--secret-stdin`):

```sh
read -rs AIVEN_TOKEN && export AIVEN_TOKEN && printf '\n'
avn-aig provider-credentials set anthropic --org org1a2b3c4d5e6 \
  --secret-stdin < /path/to/anthropic-key &&
avn-aig provider-credentials list --org org1a2b3c4d5e6 &&
avn-aig provider-credentials pause --org org1a2b3c4d5e6 --provider anthropic &&
avn-aig provider-credentials resume --org org1a2b3c4d5e6 --provider anthropic
unset AIVEN_TOKEN
```

To verify a stored key, set `CREDENTIAL_ID` to its ID from `list` (such as
`aigc01ab23cd45e`) and run the stored test (optionally piping the token with
`--token-stdin`):

```sh
avn-aig provider-credentials test anthropic --org org1a2b3c4d5e6 \
  --stored --credential-id "$CREDENTIAL_ID" --token-stdin < /path/to/aiven-token
```

Full behavioural details (protocol routing, credential consent, diff
redaction rules, Claude Code context-window variables, in-place config
editing and stream handling) are in [`docs/reference.md`](docs/reference.md).

## Harness Configuration

`setup` retains unrelated providers and settings in your existing
configuration files:

| Harness | On-demand configuration | Direct native invocation |
| --- | --- | --- |
| Claude Code | `~/.claude/aiven.settings.json` | `claude --settings ~/.claude/aiven.settings.json` (`claude --settings "%USERPROFILE%\.claude\aiven.settings.json"` on Windows) |
| Codex | Aiven provider in `~/.codex/config.toml`, profile in `~/.codex/aiven.config.toml` | `codex -p aiven` |
| GitHub Copilot CLI | Aiven provider and model catalogue in `~/.copilot/providers.json` | `copilot --model aiven/<alias>` |
| Pi | Aiven provider in `~/.pi/agent/models.json` | `pi --model aiven/<alias>` |
| OpenCode | Aiven provider in `~/.config/opencode/opencode.json`, or `opencode.jsonc` when it exists; `$XDG_CONFIG_HOME/opencode` when set | `opencode` (when default); `opencode run -m aiven/<alias> ...` or, on OpenCode v2, `opencode mini -m aiven/<alias>` |
| OMP | Aiven provider in `~/.omp/agent/models.yml` (or existing `models.yaml`) | `omp --model aiven/<alias>` |
| Hermes Agent | Aiven provider in `~/.hermes/config.yaml` | `hermes --provider custom:aiven -m <alias>` |

OpenCode setup removes `providers.aiven` and keeps a backup of the file; custom
options there are not copied over. Launch asks you to rerun setup if the entry
is there.

Pi and OMP copy catalogue prices when the input and output rates are valid
and at least one input, output or cache rate is positive.

Setting Aiven as the default provider during `setup` also updates Claude's
`~/.claude/settings.json`, Codex's top-level model/provider, GitHub Copilot
CLI's `~/.copilot/settings.json`, Pi's `~/.pi/agent/settings.json`, OpenCode's
`model`, OMP's `modelRoles.default` in `~/.omp/agent/config.yml` (or existing
`config.yaml`), or Hermes's `model.provider` and `model.default`. Choosing
launch-only keeps native defaults untouched; for GitHub Copilot CLI, Pi,
OpenCode, OMP and Hermes, `setup` persists your chosen default
model per gateway in `~/.config/aiven/ai-gateway-models.json` (`0600`) so
`avn-aig <tool>` injects it automatically for GitHub Copilot CLI, Pi, OMP,
Hermes (without native arguments), OpenCode `run`, and OpenCode v2 `mini`
sessions (explicit `-- --model`/`-m` flags still override, ungranted persisted
aliases fall back cleanly to the catalogue default, and interactive root
`opencode` reads `model` from global `opencode.json` (or `opencode.jsonc`)
because OpenCode v2 removed `-m`/`--model` on the root command, validating
`aiven/<alias>` against the configured catalogue or printing a stderr note
when a non-Aiven or unset native model is used).

Interactive `setup` offers curated presets (`Anthropic`, `OpenAI`,
`Gemini`, `Open-weight`, filtered to models your key grants) and a
searchable `Custom model…` picker; fresh Codex setup highlights `OpenAI`
when the OpenAI preset is available (and uses the first choice when no
preset matches). When no preset matches, Codex, GitHub Copilot CLI, Pi,
OpenCode, OMP and Hermes Agent offer `Recommended defaults`, the catalogue's default model, before `Custom model…`.
Claude Code instead offers `Recommended defaults`
and `Choose models`, plus `Keep current` when the key grants the configured model.
`Choose models` takes any granted Claude models plus up to five models from
other vendors; the reference describes how they fill Claude Code's model slots. When an existing Claude Code (including
`~/.claude/settings.json`) or
Codex configuration selects an ungranted model, `setup` badges the conflict
and offers the matching gateway alias (when known via provider-ID
normalization), the other menu items, or a custom model; leaving it unchanged
or running with `--yes` refuses before probes or writes. A project
`.claude/settings*.json` that selects an ungranted model only produces a warning
when Aiven is reached through the launcher, since setup never writes project
files; choosing Aiven as Claude Code's default is refused there.

When the gateway marks any granted model with `billing_source: "provider"`,
`setup` displays a provider-billing note after fetching the catalogue and
labels those models `Billed by <Provider>` (such as `Billed by Anthropic`
or `Billed by OpenAI`) in model pickers (`Choose models` and
`Custom model…`) while omitting Aiven cost fields from Pi's configuration.
Models with all-zero prices (such as `aiven-model`) or unrecognized
`billing_source` values show no billing label, and `avn-aig models` output
leaves out billing labels and prices. Authentication failures (HTTP `401`)
prompt to replace your gateway key; `403` provider-credential refusals
(`provider_credential_disabled`, which directs you to resume the key in
Aiven Console or with
`avn-aig provider-credentials resume --org <organization-id> --provider <provider>`,
`upstream_provider_auth_error`, and
`web_search_not_supported_with_provider_credential`) and `429` quota,
budget (`budget_exceeded`) or rate-limit responses do not prompt for key
replacement and report the gateway message (including terminal quota or
budget exhaustion and bounded `Retry-After` delays).

Keys are stored with mode `0600` at `~/.config/aiven/ai-gateway-key` for the
default gateway (`https://ai.aiven.io`), and under
`~/.config/aiven/ai-gateway-keys/` for custom origins. `setup` reuses a
valid saved key automatically; run `avn-aig login` or pass
`--key-stdin` to replace it. The key is saved last, after the approved changes
are written, and only when at least one tool was configured or wrote one of
its files. With nothing to change, a new key is saved when every selected
tool is already up to date and the run has `--yes` or a terminal. A key file that already holds the key with
mode `0600` is not rewritten. No preference file is written unless at least
one configuration change is approved.

## Environment

| Variable | Effect |
| --- | --- |
| `AIVEN_AI_GATEWAY_BASE_URL` | HTTPS gateway origin, optionally with a port. Defaults to `https://ai.aiven.io`. Custom origins use their own key files. The server certificate must be trusted, and redirects are refused. HTTP, including loopback, is rejected because it exposes bearer credentials. |
| `AIVEN_AI_GATEWAY_KEY` | Key offered by interactive `setup` when there is no `--key-stdin` or usable saved key. `setup` shows a mask and requires explicit confirmation for the selected gateway before sending it. `launch` uses the saved key for a compatible manual provider that reads this variable. |
| `AIVEN_TOKEN` | Aiven API token that `provider-credentials` sends, unless `--token-stdin` supplies one. The CLI strips it from child harness and sign-in process environments. |
| `AIVEN_WEB_URL` | HTTPS Aiven API origin for `provider-credentials`. Defaults to `https://api.aiven.io`. Validated like `AIVEN_AI_GATEWAY_BASE_URL`, and only by `provider-credentials`. |

## Troubleshooting and Limitations

- **Symlinked config or key files are refused:** `setup` and `launch` read
  and write regular files only; symlinks (for example from a dotfiles
  manager) and FIFOs are refused rather than followed. Replace the symlink
  with a regular file.
- **Custom config-directory variables are refused:** `CODEX_HOME`,
  `PI_CODING_AGENT_DIR`, `OPENCODE_CONFIG`, `OPENCODE_CONFIG_DIR`,
  `CLAUDE_CONFIG_DIR`, `COPILOT_HOME`, `COPILOT_PROVIDERS_CONFIG`,
  `COPILOT_PROVIDER_BASE_URL`, `OMP_PROFILE`, `PI_PROFILE`, `PI_CONFIG_DIR`,
  `HERMES_HOME`, `HERMES_DATA_DIR_SUFFIX`, `HERMES_MANAGED_DIR`,
  `HERMES_CONFIG_BACKEND`, `HERMES_IGNORE_USER_CONFIG`, `HERMES_MANAGED`,
  `HERMES_TUI_GATEWAY_URL`, `HERMES_SAFE_MODE` and relative
  `XDG_CONFIG_HOME` values are rejected; configure redirected
  installations manually.
- **Pi `auth.json` overrides the key helper:** if `~/.pi/agent/auth.json`
  holds an `aiven` credential, `setup` and `launch` refuse until you remove
  it with `/logout` inside Pi.
- **Pi on Windows requires Git Bash:** Pi runs key commands in `bash`, so
  `setup` configures Pi on Windows only when Git Bash (or another non-WSL
  `bash` on `PATH`) is where Pi looks for it.
- **Codex hosted web search on Gemini:** `setup` disables `web_search` in
  `~/.codex/aiven.config.toml` (used by `launch codex` and
  `codex -p aiven`), because the gateway rejects hosted web search on Gemini
  models. `setup` never edits `web_search` in canonical
  `~/.codex/config.toml`, so plain `codex` against Gemini fails unless
  `web_search = "disabled"`.
- **OMP legacy JSON files:** without `models.yml`/`models.yaml`, existing
  legacy `models.json` or `settings.json` stops `setup`; run `omp` once so
  OMP migrates its files, then rerun `setup`.
- **Hermes Agent with no provider of its own:** Hermes's classic CLI will not
  chat until it has a usable provider. Make Aiven the default for Hermes in
  `setup`, or run `hermes setup` first. `setup` says so when Hermes's
  settings select no provider.
- **Hermes Agent is asked for its configuration:** Setup asks permission
  before running Hermes, because `hermes --version`, `hermes config path` and
  `hermes config get` may prepare its runtime and write files on first use;
  `--yes` grants that permission, and declining skips Hermes when other tools
  are selected. The launch checks for a stored key first, then inspects Hermes
  once per run. Both require Hermes Agent 1.0.0 or newer and stop when Hermes
  cannot answer.
- **Extended Unix ACLs and legacy consoles:** atomic backups and
  replacements preserve POSIX mode bits on Unix and DACLs on Windows, not
  extended Unix ACLs (`chmod +a`, `setfacl`). Windows terminals enable
  virtual terminal processing and bounded `Esc` waits automatically,
  falling back to `--plain` on legacy ConHost consoles where VT modes are
  unavailable; hidden key input works there too, and the console's modes are
  restored before the tool starts; other non-Unix platforms require `--plain`.

## Development

```sh
mise run build   # builds ./dist/aiven-ai-gateway
mise run check   # vets, gofmt, lint, race tests, govulncheck, gitleaks, npm
```

See [`CONTRIBUTING.md`](CONTRIBUTING.md#development) for prerequisites, raw
`go`/`npm` commands without `mise`, repository layout and commit rules, and
[`npm/README.md`](npm/README.md) for npm package preparation and checks.

## License

Apache-2.0: see [`LICENSE`](LICENSE). Contributions:
[`CONTRIBUTING.md`](CONTRIBUTING.md).
