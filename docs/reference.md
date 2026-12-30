<!-- Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/ -->

# Behavioural and Configuration Reference

Detailed command contracts, protocol routing, credential handling,
configuration editing and stream rules for `aiven-ai-gateway`. For
installation and quickstart usage, see [`README.md`](../README.md).

`avn-aig` and `aiven-ai-gateway` are the same command; `go install` provides
only the long name, and after `npx` setup prints `npx -p @aivenio/ai-gateway avn-aig`
commands, since the package has two bins and `npx` needs one named.

## Terminal Interaction and Plain Mode

`avn-aig --help` prints this help, and so does bare `avn-aig`; both exit zero, even without credentials or a valid gateway
environment. `avn-aig claude --help` passes `--help` to Claude Code.
`--version` (or `version`) prints the build's version, commit and date without
reading credentials or configuration. The primary commands (`setup` and `launch`)
accept `claude`, `codex`, `copilot`, `pi`, `opencode`, `omp` or `hermes`;
without a terminal, name the harness explicitly.

Bare `setup` first scans `PATH` locally. When no supported harness is
installed, it prints installation hints and `avn-aig login` and
exits cleanly without asking for a key. Otherwise it validates the key,
lists `/v1/models`, snapshots candidate configurations read-only, and opens
an inline multi-select list of installed harnesses pre-selected with live
status badges (`new`, `configured (<model>)`, or `! ungranted: <id> in
<file>`) and a dimmed list of harnesses not on `PATH`. Arrow keys or
`j`/`k` move, `Space` marks, `a` toggles all/none, `/` enters filter mode,
`Shift+Tab` or `Esc` steps back (clearing a non-empty filter first), and
`Enter` continues. Long lists such as `Custom model…` clamp to terminal
height (`height - 1` rows) with `↑`/`↓ N more` indicators. Bare `launch`
offers the installed tools and starts the one under the cursor. `Ctrl-C`
cancels before any key or file is written, and nothing is launched. Lists
draw in place without switching to the alternate screen and collapse to
durable vertical-rail lines (`┌`, `│`, `◇`, `✓`, `└`), closing the rail
before review tables, unified diffs and copyable commands.

Inline keyboard decoding on macOS, Linux and Windows keeps arrow-key and
UTF-8 fragments across reads and bounds standalone `Esc` to 100 ms. On
Windows, virtual terminal input/output modes are enabled and restored on
exit; legacy ConHost consoles where VT modes are unavailable automatically
fall back to `--plain`. Other platforms require `--plain`.

`--plain` on `setup` or `launch`, a nonempty `NO_COLOR` or `TERM=dumb`
replaces the lists with numbered prompts that read one line each, and turns
off colour, spinners and cursor motion. Non-UTF-8 locales (`LC_ALL=C` or
`POSIX`) use ASCII markers instead of UTF-8 box-drawing glyphs. Screen
readers and terminals without cursor control use this mode. End of input at
any question never counts as an answer.

## Setup Workflow, Probes and Exit Status

`setup` never starts a harness. After local discovery, key validation and
read-only inspection of dedicated and native-default files (including
Claude Code's `~/.claude/settings.json` and project `.claude/settings*.json`
layers), interactive `setup` runs three reversible steps before review:

1. **Harnesses** (bare `setup` only): pre-selected installed tools with
   live selection count, status badges and missing-tools footer.
2. **Default model & inline conflict resolution:** offers curated presets
   (`Anthropic`, `OpenAI`, `Gemini`, `Open-weight`, filtered to granted
   models) and a searchable `Custom model…` picker. For two or more tools, a single menu
   handles `Recommended defaults`, presets, `Customize per tool…`, and
   inline resolution of ungranted Claude Code or Codex models (offering
   `Switch <tool> -> <alias> & use Recommended defaults` when setup matches a
   wrapped provider or dated model ID to a granted alias, or defaulting to `Leave unchanged (cancel setup)` when no
   alias matches). `Customize per tool…` opens a per-tool menu where you can
   configure any specific harness (then choose `Done — continue` or customize
   another) or pick `Customize one by one…` to step through every selected
   tool. Single-tool runs prompt directly, keeping existing granted models as
   `Keep current (<alias>)` and defaulting ungranted models to
   `Keep unchanged (refuse setup)`. Fresh Codex setup highlights the preset
   matching its automatic default (`OpenAI` when the OpenAI preset is
   available, and the first choice when no preset matches) while keeping the
   preset order unchanged. When no preset matches the granted models, Codex,
   GitHub Copilot CLI, Pi, OpenCode, OMP and Hermes Agent offer `Recommended defaults`, the
   catalogue's
   default model, before `Custom model…`; it replaces a configured model
   rather than keeping it.
3. **Default provider:** asks *"Use Aiven AI Gateway as the default?"*,
   defaulting to `Yes` for all selected tools, with options to keep
   launcher-only (`avn-aig launch`) or choose per tool (naming
   each config file).

Claude Code has its own menu instead of presets: `Recommended defaults` and
`Choose models`, plus `Keep current` when the key grants the configured model.
The other tools keep their preset list. `Recommended defaults` stays on Claude
models whenever Anthropic models are granted and removes any stale
`ANTHROPIC_CUSTOM_MODEL_OPTION`. A shared vendor preset in the Default model
step sets Claude Code's default model, and the custom model option when that
model is not one of the tier models. The tiers stay on granted Claude models. On
a key with no Anthropic models Claude Code takes the whole preset, so a preset's
fast model goes in the haiku tier. On the
single-model path, taken by a shared vendor model or by `Recommended defaults`
when no preset fits, the chosen model replaces any non-blank
`env.ANTHROPIC_MODEL`. `Keep current`, `--yes` and the shared
`Recommended defaults` keep every tier slot the key still grants, including an
older setup with one model in all tiers. `Recommended defaults` in Claude Code's
own menu resets them.

`Choose models` lists every granted model by vendor. Tick any number of Claude
models and up to five models from other vendors; a sixth is refused. The
arrow-key list refuses it where you tick it, and plain mode refuses the answer
and asks again. A model counts as a Claude model when the gateway lists it under
Anthropic, or names no publisher for it and its id starts with `claude-`. On a
key with no Claude models, the list says up to five models without mentioning
Claude models, and Review does not promise discovered Claude models. Both forms
of the list note that other granted models still work with `avn-aig claude
--model <id>`, which carries the Aiven settings whether or not Aiven is Claude
Code's default. Then choose
the default, which setup writes to `model`. A ticked Claude model goes in the
tier its id names, and when two ticked models name the same tier the first
ticked takes it. The other picks fill `ANTHROPIC_CUSTOM_MODEL_OPTION` first,
then the tier slots `ANTHROPIC_DEFAULT_{FABLE,OPUS,SONNET,HAIKU}_MODEL`: first
tiers with no granted Claude model, then tiers holding a Claude model you did
not tick, then tiers holding one you ticked. Order within each group is fable,
opus, sonnet, haiku. A tier no pick takes keeps its granted Claude model, else
another granted Claude model, else the default. `Choose models` and Review name
the slot each model from another vendor takes, warn when the haiku tier goes to
one, since Claude Code also sends background requests there, and name ticked
Claude models that got no tier. Choosing again with the same
picks gives the same slots, because an explicit choice takes tier defaults from
the gateway's catalogue and not from pins already in the file. `Keep current`
and `--yes` keep every slot the key still grants.

Claude Code sends some work to a tier by name, so a non-Claude model in a tier
slot receives that work. Setup sets
`CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY=1` in every settings file it wires,
on `Keep current` too, which lists the granted Claude
models in `/model` too, including one moved out of its tier. This discovery
behaviour was observed in Claude Code and is not documented. Every chosen model
gets one basic check request, so several picks mean several requests. A
chosen model that fails its check fails Claude Code and any tool that depends
on the same check; the other selected tools still proceed. To change the picks, run setup again. Setup recomputes
`[1m]` for each slot and the context-window variables for the default model. In Codex, the choice updates
`aiven.config.toml` (and canonical `config.toml` when Aiven is set as the
default provider). In GitHub Copilot CLI, Pi, OpenCode and OMP, the full
granted catalogue is written to the provider file (Hermes Agent writes granted
chat models only), the chosen default alias is
persisted per gateway in `~/.config/aiven/ai-gateway-models.json` (`0600`) for `avn-aig <tool>`, and
the native default is updated when Aiven is set as the default provider.

With `--yes` or without a terminal, `setup` skips interactive model and
default-provider menus: fresh configurations use natural defaults
(falling back through the Open-weight preference order when no Anthropic or
OpenAI model is granted), existing granted models stay unchanged, and
ungranted Codex or Claude Code models (across dedicated and user layers) fail
before probes or writes, naming any derived gateway alias. An ungranted model
selected by a project `.claude/settings*.json` does not stop a launcher-only
setup, which never writes project files: setup warns, plans and probes its own
model, and keeps a note on the Claude Code outcome line. Setup and the launcher
read that one file as if it selected no model; another project file with a
granted model still applies. With Aiven as Claude Code's default, setup refuses,
because plain `claude` started in that folder would read the file.

Next, `setup` prints one dimmed usage notice and probes each distinct
uncached `(protocol, model)` concurrently (Chat Completions, Messages or
Responses, 16 output tokens each) with a live spinner on styled terminals and
deterministic sorted status rows with elapsed latency. Completed probe
results and terminal quota or budget exhaustion (`429` with
`upstream_quota_exceeded`, `budget_exceeded` or `X-Should-Retry: false`) are
memoized across `Back` navigation so stepping back and forward never
re-sends verified probes or terminal quota/budget failures. These basic
checks may incur usage. Transient failures (such as `5xx` or retryable `429`
responses) are sent again after `Back`. Each check has 10 seconds and all
checks of one round share 60; none is retried. They do not show that a
tool's own requests, or the models its other slots and pins name, are
accepted. A request refusal (`4xx`/`5xx`), `403` provider-credential refusal
(`provider_credential_disabled`, `upstream_provider_auth_error`,
`web_search_not_supported_with_provider_credential`), or `429`
quota/budget/rate-limit failure (`upstream_quota_exceeded`,
`budget_exceeded`, `X-Should-Retry: false`, or transient `429` with
`Retry-After` capped at 300 seconds) fails only the tools depending on that
model and never prompts for re-login or key replacement. Only HTTP `401`
authentication failure cancels remaining checks and prevents saving any key
or configuration.

Finally, `setup` closes the vertical rail (`└`) and shows, for each tool, the
default model, the other models Claude Code's `/model` will list, the default
provider and the files it will write, then asks `Apply` (`Apply all` for several
tools), `Show file changes` (when files will change), `Back` or `Cancel`. `Show file changes` prints the
redacted diff, each generated model list on one summary line, and asks again;
`Cancel` stops the run with a nonzero exit, while answering `n` to one tool
declines it; `--yes` and runs
without a terminal print the same table and no diff. Only after explicit approval (or `--yes`)
does `setup` write approved files atomically with timestamped `.bak`
backups, persist launcher model preferences for approved Pi, OpenCode and
OMP targets, and then save the key (`0600`). The key is saved last and only
when a tool was configured or wrote one of its files, so a run whose writes
all fail leaves the saved key as it was. A new key for tools that are all up to date is saved with
`--yes` or at a terminal. When a change is cancelled or declined, or the run
is non-interactive without `--yes`, neither the key nor
`ai-gateway-models.json` is written.

Ready tools end with one launch command per line, each followed by its default model on a line of its own so that a copied command passes no extra argument, and the direct native command. Tools that need attention or were declined get the
`avn-aig setup <harness>` command to run again. The exit status is
nonzero when any tool failed, was not installed, was partially written or
the run was cancelled; a decline alone exits zero but is not reported as
complete.

### Optional Shell Shortcuts

`setup` never edits shell startup files or prints shell-specific alias
blocks. If you want short commands that forward native arguments, add
equivalents for your shell:

```sh
# bash / zsh
alias claude-aiven='avn-aig claude'
alias codex-aiven='avn-aig codex'
alias pi-aiven='avn-aig pi'
alias opencode-aiven='avn-aig opencode'
alias omp-aiven='avn-aig omp'
```

```fish
# fish
abbr -a claude-aiven 'avn-aig claude'
abbr -a pi-aiven 'avn-aig pi'
```

```powershell
# PowerShell
function claude-aiven { avn-aig claude @args }
function pi-aiven { avn-aig pi @args }
```

When forwarding native arguments to Pi, OMP, OpenCode `run`, or OpenCode v2
`mini` without a model, provider, help/version or built-in meta flag or
management subcommand, `launch` still injects the persisted gateway default
model (for OpenCode, immediately after `run` or v2 `mini`). Pass an explicit
`--model` or `-m` to override it. Root interactive `opencode` reads `model`
from global `opencode.json` (or `opencode.jsonc`) when Aiven is set as the native default.

### Credential Input and Prompts

Setup displays the selected gateway URL before reading or checking a key. It
uses `--key-stdin` first, otherwise the key saved for that gateway. A
working saved key is reused automatically without prompting; run
`avn-aig login` or pass `--key-stdin` to replace it. Without a
usable saved key, interactive setup shows the masked `AIVEN_AI_GATEWAY_KEY`
and asks whether to use it with the displayed gateway (via an inline menu on
styled terminals or a numbered menu in plain mode). Only an explicit approval sends
it; otherwise setup reads a key with echo disabled before prompting. `--yes`
does not answer this question.

For unattended setup without a working saved key, provide the key with
`--key-stdin`, even when `AIVEN_AI_GATEWAY_KEY` is set. Add `--yes` to apply
configuration without further prompts. Without a terminal or `--yes`,
configuration is skipped and no key is saved. Never put a key in command
arguments; clipboard input is not supported.

```text
avn-aig setup pi --key-stdin --yes < /path/to/gateway-key
```

## Protocol Routing and Model Catalogue

Pi and OMP use Messages for `claude-*`, Responses for `gpt-*` except
`gpt-oss`/`gpt-oss-*`, and Chat Completions for every other listed model.
Both store explicit per-model protocols and base URLs. OMP uses ordinary
API-key authentication and an explicit granted model list instead of
provider discovery; rerun setup to refresh either tool's catalogue. All
models returned by the gateway are retained in listings and catalogue
configurations, including embedding, rerank and decision models.

Coding commands use only chat models. Automatic defaults, presets, saved
model preferences, the `Custom model…` picker and protocol checks skip
every other model, and `setup` refuses a Codex or Claude Code setting that
selects one. `launch` likewise ignores a saved preference that names a
non-chat model. A non-empty string `type` in `/v1/models` decides: `chat` is a
chat model, and any other string or non-string value is not. Entries that omit
`type` or send `null` or an empty string fall back to their id, which marks
them non-chat when they name an embedding, reranker or decision (`clef`) model.
`setup`, `login` and `launch` refuse a key that grants no chat model before
any probe or write; `models` still lists that key's models. The gateway
controls catalogue access; the launcher applies
no public-model allowlist. Publisher and display names do not establish a
protocol. GitHub Copilot CLI checks a granted representative on its one
protocol, OpenAI Chat Completions. OpenCode sends Claude models over Anthropic
Messages, through a per-model `@ai-sdk/anthropic` package so that its prompt
caching applies, and every other model over Chat Completions; it checks its
default model on the protocol that model uses.
Successful basic checks establish only the tested model's route.

OMP runs as the ordinary coding harness, with its native tools. The
configuration has been checked against OMP 18.15.0; there is no runtime
version gate.

Pi and OMP write a model's `cost` block only when the catalogue lists finite,
non-negative input and output rates and at least one valid rate is positive.
Rates are per million tokens. An explicitly listed base rate of zero is
valid. Missing or invalid cache rates are written as zero in an included
`cost` block.

`login` displays the selected gateway before reading an explicitly supplied
key, checks model listing and saves the key. It does not use an environment
key, test inference or configure a harness. `models` displays the gateway on
stderr before its request. `models` and `login` after saving list the
granted models grouped by publisher, omitting prices and billing labels.
When `/v1/models` includes `billing_source: "provider"`, `setup` prints a
rail note summarising each `Billed by <Provider>` label after fetching the
catalogue, and both `Custom model…` and Claude Code's `Choose models`
show each model's billing label (`Billed by <Provider>`, or Aiven
per-million token prices when a positive rate is present) in inline and
plain modes. Entries with all-zero prices (such as `aiven-model`) or an
unrecognized `billing_source` render no billing label and are never labelled
`Free`. Each entry leads with a readable name
when one is known, followed by the exact id that harness flags take. The
group is the catalogue's `owned_by` when it states one, then a reviewed
table of exact gateway ids (`internal/models/groups.go`); a model with
neither is listed under "Publisher unknown". A private alias reported with
another owner, such as Aiven, stays under that owner with its id, even when
it reuses a public id. Ids are never grouped by prefix. Lowercase
`owned_by: openai` is treated as a placeholder owner rather than a publisher,
so that value alone does not place a model. A terminal wide enough shows
several entries per line;
redirected output has one entry per line and no colour. Pi, OMP and OpenCode
show the same readable names in their model pickers once setup has rewritten
their configuration.

## Key Storage, Helpers and Environment Isolation

After the checks, setup saves the bare key and a newline, mode `0600`, in
the key file of the configured gateway. The default gateway's
(`https://ai.aiven.io`) is `~/.config/aiven/ai-gateway-key`, the file the
Aiven Console's instructions write. Any other gateway's is
`~/.config/aiven/ai-gateway-keys/<name>`, where `<name>` is the gateway URL
with each run of characters other than `a`-`z`, `0`-`9`, `.` and `-`
replaced by `-`, then the first 12 hex digits of the URL's SHA-256:
`https://gw.example:8443` gets `https-gw.example-8443-` and its hash.

`logout` removes the configured gateway's key file and lists any saved
sign-in profiles. Other gateways' key files, harness configuration, server
keys and inherited environment variables stay in place.

Each configured tool reads the key file of the gateway it was set up for, so
a later login to another gateway changes no configured tool's key. Claude
Code, Codex, GitHub Copilot CLI, Pi, OMP and Hermes Agent run a helper that
prints that key file and fails without it; OpenCode reads the file when it
starts. The launcher clears an inherited `AIVEN_AI_GATEWAY_KEY` when starting
these file-backed tools, clears `AIVEN_TOKEN` for every launched harness, and
clears `ANTHROPIC_AUTH_TOKEN` and `ANTHROPIC_CUSTOM_HEADERS` for Claude
Code, so a credential held in either is not sent to the gateway or tool. For
compatible manual configuration that reads `AIVEN_AI_GATEWAY_KEY`, launch
sets it to the selected gateway's validated saved key. Unrelated inherited
environment entries stay.

The generated helpers do not fall back to `AIVEN_AI_GATEWAY_KEY`, which
names no gateway. The Aiven Console's helper does, so launch refuses a tool
configured with it until `avn-aig setup <tool>` rewires it. A save
replaces the key file in one rename, and a new key for a gateway reaches a
running session of a tool set up for it the next time that tool runs its
helper.

On Windows the helpers run PowerShell, except Pi's: Pi runs key commands in
bash, so setup configures Pi on Windows only when Git Bash, or another bash
on `PATH` other than the WSL launcher, is where Pi looks for it.

Pi sends a credential saved for the `aiven` provider in
`~/.pi/agent/auth.json` instead of running the helper, so setup and launch
refuse while one is there; `/logout` in Pi removes it. They read that file
and never change it.

The launcher supports the documented default config locations. It refuses
`CODEX_HOME`, `PI_CODING_AGENT_DIR`, `OPENCODE_CONFIG`,
`OPENCODE_CONFIG_DIR`, `CLAUDE_CONFIG_DIR`, `COPILOT_HOME`,
`COPILOT_PROVIDERS_CONFIG` or `COPILOT_PROVIDER_BASE_URL` redirects rather
than configuring files or a provider the tool would not use. Configure
redirected installations manually. OMP additionally refuses `OMP_PROFILE`,
`PI_PROFILE` and `PI_CONFIG_DIR`; Hermes Agent refuses `HERMES_HOME`,
`HERMES_DATA_DIR_SUFFIX`, `HERMES_MANAGED_DIR`, `HERMES_CONFIG_BACKEND`,
`HERMES_IGNORE_USER_CONFIG`, `HERMES_MANAGED`, `HERMES_TUI_GATEWAY_URL`
and `HERMES_SAFE_MODE`.

## Sign-in Profiles and the Token Command

`login --idp --profile <name>` signs in with the company identity provider
(`oidc-pkce` in a browser, `entra-az` through Azure CLI, or a local `exec`
token helper), checks that the token lists models, then saves the profile in
`~/.config/aiven/ai-gateway-auth.json` and its tokens in
`~/.cache/aiven/ai-gateway-tokens`, both mode `0600`. `setup <tool> --idp
--profile <name> [--project <uuid>]` wires Codex, Claude Code, Pi or OMP to
run the token command instead of reading a key file, and sends the project
as `X-Aiven-Project`; no key file is read or written. GitHub Copilot CLI,
Hermes Agent and OpenCode have no sign-in adapter (OpenCode sign-in requires
a future verified dynamic-bearer plugin hook), so `setup <tool> --idp` and
`launch --profile <name> <tool>` refuse them and write nothing; set them up
with a gateway key instead. `launch --profile <name>` lists models with the
profile's token. `doctor --profile <name>` checks the files, the token's
claims and expiry, and model access without printing the token. `logout
--profile <name>` removes the profile and its cached tokens and leaves tool
configuration in place.
The browser opener, Azure CLI and local token helpers inherit the environment
with `AIVEN_TOKEN` and `AIVEN_AI_GATEWAY_KEY` removed.

Tools run `avn-aig token --profile <name> --gateway <origin>`, whose stdout
is the access token and a newline on success and empty on failure. The
token is served from the cache while it has more than 5 minutes left and
refreshed otherwise. `--gateway` names the gateway the tool was set up for:
the command prints nothing when the profile now signs in to another gateway,
for example after `logout --profile` and a new login under the same name.
Setup for that tool must then run again. A token with 4 minutes or less left
is refused rather than printed, since Claude Code and Codex reuse a token
for 4 minutes; raise the access token lifetime at the identity provider if
this happens. `--refresh` replaces a cached token that the gateway refused
even when it is fresh.

### Headless and SSH Sign-in

On an SSH or headless host without a browser:

- **Microsoft Entra ID:** use `--provider entra-az` so the launcher calls
  Azure CLI (`az`).
- **Browser PKCE over SSH:** `oidc-pkce` prints the authorization URL
  without launching a browser. Forward the loopback port shown in its
  `redirect_uri` with `ssh -L <port>:127.0.0.1:<port>` and open the URL in a
  local browser.
- **Other identity providers (`exec` profile):** add an `exec` profile by
  hand to `~/.config/aiven/ai-gateway-auth.json` at mode `0600` (`chmod 600
  ~/.config/aiven/ai-gateway-auth.json`). The file rejects unknown fields,
  requires `version: 1`, `mode: "oidc"`, an HTTPS `base_url` origin,
  `provider: "exec"`, and an absolute `exec.command` path (`args`,
  `project_id`, and `organization_id` are optional):

```json
{
  "version": 1,
  "profiles": {
    "work": {
      "base_url": "https://ai.aiven.io",
      "mode": "oidc",
      "provider": "exec",
      "exec": {
        "command": "/usr/local/bin/my-token-helper",
        "args": ["--audience", "aiven-ai-gateway"]
      }
    }
  }
}
```

The helper runs with no stdin (8 s timeout) and must print either a raw
compact JWT containing an `exp` claim or a JSON object
`{"access_token": "<jwt>", "expires_in": 3600}` on stdout. Validate the
profile and cache its initial token with `avn-aig login --idp --profile
work`.

## Diff Previews, Redaction and File Replacement

Setup shows what it will configure before writing, and its table says that a previous version is kept beside each changed file; `Show
file changes`, or `v` at a numbered prompt, prints the redacted diff with the backup paths, generated GitHub Copilot CLI, Pi, OpenCode and OMP model lists summarised on one line. The launcher model preference in `ai-gateway-models.json` has a row of its own and no diff. Both diff sides redact unrelated provider and MCP
credentials. Redaction goes by field name: it masks the values of fields
named like a key, token, secret, password, credential, bearer, auth, cookie
or session, except the number in a token count such as `max_tokens` or `CLAUDE_CODE_MAX_CONTEXT_TOKENS`,
comments that mention one, URL user info and key-shaped strings.
The preview masks values under TOML headers named like credentials, such as
`[auth]`, through the next table header. It keeps recognised references such
as generated helper commands and project selectors where the file allows them.
Credentials under unrelated field names or escaped JSON field names can still appear.

Each changed existing file gets an exclusively created timestamped backup,
such as `models.json.aiven-20261028T120000Z.bak`; collisions receive a
numeric suffix. Unchanged reruns make no config backup. JSON and TOML files
are edited in place: only the values setup changes are rewritten, so
comments and layout elsewhere are kept. A JSON file written on one line
without comments is rewritten in the standard layout. Syntax a tool's own
reader rejects is removed rather than kept: comments and trailing commas in
Claude Code's settings and Pi's `settings.json`, and block comments in Pi's
`models.json`. The preview shows those lines go. Codex's files must declare
the Aiven provider as a `[model_providers.aiven]` table; setup refuses other
forms.

Setup refuses files edited since inspection, symlink targets and nonregular
targets, and writes only inside the directories it inspected. Setup and
launch read configuration and key files only when they are regular files: a
symlink, such as one a dotfiles manager made, or a FIFO is refused rather
than followed or waited on. Replace a symlink with the file it points to.

Replacements are atomic per file; an edit saved in the instant between
setup's last check and the replacement is lost. Backups and atomic
replacements preserve POSIX permission bits on Unix and the file's DACL on
Windows; extended ACLs on Unix (`chmod +a` on macOS, `setfacl` on Linux) are
not preserved. A multi-file failure can leave earlier files configured: the
error names completed files and recovery copies. Fix the cause and rerun, or
restore those copies before retrying. Declining or skipping all tool
configurations saves neither the key nor model preferences.

## Per-Harness Setup and Launch Rules

### Shared Launch Rules

`launch` requires compatible native Aiven setup for the target gateway.
Missing or incompatible wiring prints `avn-aig setup <harness>` and
exits. Compatible manual configuration counts; no launcher completion marker
is used. Launch displays the selected gateway on stderr, announces its
model-access request, and selects a session profile/model without refreshing
persistent provider metadata or changing defaults. It sends no test request
and prints no model list before starting the tool. Native clients still
write their own session/history data.

Arguments after the harness name (or after `--` when picking a harness; an
optional leading `--` after the harness name is also stripped) are passed as
a literal native argument vector. Launcher flags such as `--plain` or
`--help` go before the harness name. For GitHub Copilot CLI, Pi and OMP,
`launch` prepends `--model aiven/<alias>` unless the arguments already
specify a model, provider, help/version flag or management subcommand
(`update`, `install`, `remove`, `list`, `config`, `plugin`, `commit`, plus
`uninstall` for Pi; Copilot CLI also skips its native subcommands such as
`mcp`, `config`, `sessions` and `plugin`). For OpenCode, `launch` injects `-m
aiven/<alias>` immediately after `run` (or `mini` on OpenCode v2) unless a
model, provider, help/version or built-in meta flag (`--wizard`,
`--completions`) is already present, leaving root interactive `opencode` (where
OpenCode v2 rejects `-m` and `--model` and reads `model` from global `opencode.json`/`opencode.jsonc` — validating `aiven/<alias>` against the configured catalogue or printing a stderr note when using a non-Aiven or unset native model) and other subcommands (`models`,
`auth`, `serve`, …) untouched. In GitHub Copilot CLI, Pi, OpenCode, OMP and Hermes Agent,
`<alias>` is the model persisted by `setup` in
`~/.config/aiven/ai-gateway-models.json` for that gateway when still granted
(otherwise falling back to the catalogue default). OMP keeps all its native
tools. Codex selects `-p aiven`; later
native profile/config/model options follow Codex's own precedence. Claude
adds launcher-owned inline settings; a later `--model` follows native
precedence. Use native configuration overrides deliberately: they can change
the selected provider or settings.

### Claude Code

Setup writes `~/.claude/aiven.settings.json` (and `~/.claude/settings.json`
when Aiven becomes the native default), retaining unrelated fields in
`aiven.settings.json` for the direct `claude --settings
~/.claude/aiven.settings.json` invocation. Launcher execution does not copy
those dedicated-file extras into argv; it passes only launcher-owned
settings.

Claude loads canonical user/project settings additively, preserving MCP,
hooks and project model pins. It clears conflicting gateway auth/backend
fields and wires the selected gateway/model slots for the session. Canonical
user model pins override the generated dedicated default; project settings
and then local project settings override user pins. As in Claude Code, `env`
merges apart from `model`, so an `ANTHROPIC_MODEL` from any of these files
runs over every file's `model`, and a blank one in a later file clears an
earlier one. A blank slot pin such as `ANTHROPIC_DEFAULT_OPUS_MODEL` clears
an earlier one too, leaving the launcher's default for that slot. Explicit
native `--model` follows Claude's own precedence. Setup validates each
settings file it writes and probes the effective model resolved across
these layers, refusing before any inference request or key save when the
key does not grant it.

The context window follows the model the session runs, including a native
`--model` and Claude's `opus`, `sonnet`, `haiku` and `fable` aliases. Setup
drops a `[1m]` suffix, in any case, from a kept model whose catalogue window
is under 1M, and never adds one to a model the user chose. Below 1M, setup
and launch declare it with `CLAUDE_CODE_MAX_CONTEXT_TOKENS` for a model id
Claude Code does not recognise, and with `CLAUDE_CODE_AUTO_COMPACT_WINDOW`
for one it does, since Claude Code ignores the first for its own models; the
second outranks `/autocompact`. The one not in use is set blank, which
Claude Code reads as unset, so a value left in the environment or in other
settings cannot lower the window. They are set when the session starts, so a
model picked later with `/model` keeps them.

### Codex

Codex setup writes the Aiven provider in `~/.codex/config.toml` and the
dedicated profile in `~/.codex/aiven.config.toml` (plus top-level
model/provider in `config.toml` when Aiven becomes the native default). It
validates both TOML files and keeps an existing dedicated profile's MCP
servers and unrelated settings while updating the Aiven wiring. It keeps the
profile's model on `Keep current` and unattended (`--yes`) reruns, and
replaces it when you choose another model.

Codex no longer reads profiles from `config.toml`, so setup moves the
settings of a legacy `[profiles.aiven]` table into `aiven.config.toml`,
unless that file sets them already, and removes the table and a top-level
`profile = "aiven"`. It refuses a top-level `profile` naming another
profile, which Codex also refuses: remove it and run `codex --profile
<name>`, which reads `<name>.config.toml`.

Codex setup disables hosted web search in the Aiven profile for every model,
since the gateway refuses it on Gemini models. It never changes `web_search`
in canonical `config.toml`, even when Aiven becomes the native default:
plain `codex` then keeps your own setting, or Codex's default, and its
requests to Gemini models fail unless that setting is `"disabled"`. Rerun
setup to apply this setting to existing Aiven configuration.

### GitHub Copilot CLI

GitHub Copilot CLI setup writes the Aiven provider and the granted model
catalogue to `~/.copilot/providers.json`. The provider is an OpenAI-compatible
endpoint at `<gateway>/v1`; `apiKeyCommand` runs the launcher's key helper, so
Copilot reads the gateway's key file before each request and the file never
contains the key. Setup replaces only the `aiven` provider and model entries,
retaining other bring-your-own-key providers. Setting Aiven as the default
writes `model` to `~/.copilot/settings.json`. Launch selects
`--model aiven/<alias>` unless native arguments already choose a model or
start a management subcommand. Copilot CLI's legacy `COPILOT_PROVIDER_*`
environment provider would bypass the saved provider, so setup and launch
refuse `COPILOT_PROVIDER_BASE_URL` along with `COPILOT_HOME` and
`COPILOT_PROVIDERS_CONFIG` redirects.

### OpenCode

OpenCode setup writes the Aiven provider in
`~/.config/opencode/opencode.json`, or `opencode.jsonc` when it exists
(`$XDG_CONFIG_HOME/opencode` when set), and updates `model` when Aiven
becomes the native default. Because OpenCode v2 removed `-m` and `--model`
on the root `opencode` command, `setup` omits a direct native invocation
when Aiven is not set as the native default. During `launch`, when injecting `-m` for `run` (and `mini` on OpenCode v2) sessions, it verifies that the configured catalogue contains the selected default; on interactive root launches (excluding meta flags and management subcommands), it validates any configured `aiven/<alias>` native default (ignoring any `#variant` suffix) against the configured catalogue and prints a stderr note when OpenCode will use a non-Aiven or unset global model. OpenCode reads both `opencode.json` and
`opencode.jsonc`, so when setup edits `opencode.jsonc` it also removes an
Aiven provider left in `opencode.json`. Setup and launch refuse a relative
`XDG_CONFIG_HOME`, which OpenCode would resolve against the directory each
session starts in.

Setup writes `provider.aiven`, which both OpenCode v1 and v2 read, and removes
`providers.aiven`, which v2 would read instead. Launch refuses a file that has
`providers.aiven` until setup is rerun.

OpenCode sign-in is not yet supported because it requires a future verified
dynamic-bearer plugin hook; `setup opencode --idp` and `launch --profile
<name> opencode` refuse cleanly without modifying files. Use a gateway key
with OpenCode instead.

### Hermes Agent

Setup asks before it runs Hermes: Hermes can install dependencies and write
files on first use, and cancelling Apply does not undo that. A bare `setup`
asks after the picker (declining skips Hermes and continues with any other
selected tools), `setup hermes` asks once the catalogue is ready, and
`setup --yes` counts as consent; when it cannot ask, setup stops with
guidance. `launch hermes` checks the binary and the stored key first, so a
launch without a key stops before Hermes runs.

Once allowed, setup and launch inspect Hermes once per run: they run
`hermes config path`, `hermes --version` (requiring Hermes Agent 1.0.0 or
newer) and `hermes config get` for the `providers`, `model`, `model_aliases`
and `custom_providers` sections, then pass that view through the rest of the
run. Before Apply writes files or saves the key (and before launch hands off to
`hermes`), they re-check `hermes config path`, the `config.yaml` bytes on disk
and the local and inherited `auth.json` stores; named-profile launches also pin
`HERMES_HOME` to the inspected profile directory. The answers follow Hermes's
profiles, managed settings and environment references, so the file setup edits
is the one Hermes reads (`~/.hermes/config.yaml` by default). The endpoint,
provider and alias checks use the sections and alias tables Hermes reports.
When Hermes cannot answer or is older than 1.0.0, setup and launch stop.

Hermes setup writes `providers.aiven` with `transport: chat_completions`, a
`key_cmd` that prints the gateway's key file, and every granted chat model
with its context length when the gateway reports one. An existing entry
keeps its display name. Every model uses Chat Completions, since a Hermes
provider entry has one transport, and setup checks that protocol with the
chosen model. The rewrite preserves unrelated YAML comments and anchors, as
for OMP, and refuses a file that is, or would become, larger than 1 MiB. As
the native default, setup sets `model.provider` to `custom:aiven` and
`model.default`, replaces a `model.context_length` with the new model's, and
leaves the other `model` fields as they are. A config that already starts on
Aiven has its own default model checked against the key.

Without native arguments, `launch hermes` runs `hermes --provider
custom:aiven -m <alias>` with the model chosen in setup; native arguments
pass through unchanged, so a native chat command without those options uses
Hermes's own default provider.

Setup and launch refuse what would make Hermes use another endpoint, key or
model: another enabled provider that answers to `aiven`,
`model.openai_runtime: codex_app_server`, an `Authorization` or API-key
header in the model or provider headers, a credential stored for the
provider with `hermes auth add`, a `model.api_key` or `model.api` that
Hermes would seed for a model targeting the same endpoint, and a model alias
named like the gateway model. Setup replaces an existing `providers.aiven`
route when Hermes's resolved endpoint matches the user's file and is not pinned
by managed settings (confirming the switched route with `hermes config get
providers --json` before saving credentials, rolling back the file if a managed
layer still overrides it), and refuses a managed override or environment
reference that redirects it elsewhere. They
refuse disabled TLS certificate verification in `providers.aiven`, any matching
resolved provider, or the legacy `custom_providers` list, and check the
inherited root's credential pool for a named profile too. Setup refuses a
native default that contains `/` or `:` (the chosen model when setup makes
it the default, or a retained Aiven default otherwise), because Hermes
resolves those as provider routes; an explicit-provider launch still passes
the model ID literally. Launch accepts only the `key_cmd` that setup writes,
with no other key beside it. Hermes's own
`fallback_providers` and `fallback_model` are left as they are, so a failed
request can still move to another provider.

Known limits:

- These checks run through `avn-aig`; starting Hermes directly bypasses them
  and can send the gateway key to the overridden endpoint.
- Setup and launch do not check request-body overrides such as
  `extra_body.model`, so Hermes can still send a different model in the
  request body.

On earlier Hermes 1.0.x releases, Hermes's classic CLI refuses to chat without
a default provider even with `--provider`: make Aiven the default, or run
`hermes setup` first (on Hermes 1.1.2, `--provider custom:aiven -m <alias>`
works on a fresh providers-only profile). Setup prints a reminder when Hermes's
settings select no provider. Setup and launch require Hermes Agent 1.0.0 or
newer (earlier releases such as 0.20.0 lack `key_cmd`).

### Pi and OMP

Pi setup updates `~/.pi/agent/models.json`, plus `~/.pi/agent/settings.json`
when Aiven becomes the native default. For both Pi and OMP, provider-billed
models omit Aiven `cost` fields, even when the gateway sends prices.

OMP updates the first native-consumed YAML file: `.yml` wins when it exists
(`~/.omp/agent/models.yml`, and `modelRoles.default` in
`~/.omp/agent/config.yml` when Aiven becomes the native default), otherwise
existing `.yaml` is used. OMP's stored default can be overridden by native
project settings or enabled-model scope. Setup preserves `enabledModels` and
`disabledProviders`; a disabled Aiven provider must be enabled in OMP before
using it.

OMP rewrite preserves unrelated YAML comments and anchors, and refuses edits
that would change unrelated alias values. The rewrite may normalise
formatting whitespace in unrelated nodes, such as spaces before a trailing
comment or padding in flow sequences. A shared or aliased owned mapping may
need to be made independent before setup. Without consumed YAML, legacy
`models.json` or `settings.json` stops setup before credentials, network
requests or writes: run `omp` once to let OMP migrate, then rerun setup. If
native migration fails, fix the legacy file first. An `agent.db` alone does
not trigger that refusal. Setup never changes the database.

## Organization Provider Credentials

`provider-credentials` lets an organization admin manage the vendor API keys
the gateway sends instead of Aiven's, for Anthropic and OpenAI. It calls the
Aiven API, not the gateway, at
`/v1/organization/<organization_id>/ai-gateway/provider-credentials`, and
reads no gateway key, gateway configuration (`AIVEN_AI_GATEWAY_BASE_URL`),
home directory, working directory or harness file.

| Subcommand | Request | Stdout |
| --- | --- | --- |
| `list --org <id> [--json]` | `GET …/provider-credentials` | Each vendor's stored credential status (`Active` or `Paused`, with `disable_time` when set), ID, host, last four key characters, creator and timestamps. `--json` prints the `providers` document. |
| `set <provider> --org <id> [--host <host>] [--credential-id <id>] [--secret-stdin] [--test-first]` | `POST …/provider-credentials` (when none is stored) or `PUT …/provider-credential/<credential_id>` (when rotating an existing credential) | The stored credential's ID, host and last four key characters (noting when a rotated credential remains paused). |
| `pause --org <id> (--credential-id <id> \| --provider <provider>)` | `PATCH …/provider-credential/<credential_id>` (`{"disabled": true}`) | The paused credential's ID, host and last four key characters. |
| `resume --org <id> (--credential-id <id> \| --provider <provider>)` | `PATCH …/provider-credential/<credential_id>` (`{"disabled": false}`) | The resumed credential's ID, host and last four key characters. |
| `delete <credential_id> --org <id> [-y\|--yes]` | `DELETE …/provider-credential/<credential_id>` | A confirmation. |
| `test <provider> --org <id> --stored --credential-id <id>` | `POST …/provider-credentials/test`, `mode: stored` | The outcome, vendor HTTP status and message when available. |
| `test <provider> --org <id> [--secret-stdin] [--host <host>]` | `POST …/provider-credentials/test`, `mode: candidate` | The outcome, vendor HTTP status and message. The key is not stored. |

`<provider>` is `anthropic` or `openai`. `--host`
takes the vendor's canonical API host: `api.anthropic.com` for Anthropic,
`api.openai.com` (the default on initial create) or `eu.api.openai.com` for
OpenAI. When `set` rotates an existing credential (with or without
`--credential-id` or `--test-first`), omitting `--host` keeps the existing
credential's `canonical_host` so data residency is preserved; pass `--host`
explicitly to change it. `<organization_id>` is an Aiven organization id,
`org` followed by letters and digits; credential ids are Aiven provider
credential ids (`aigc` followed by 11 lowercase ASCII letters or digits,
such as `aigc01ab23cd45e`), as `list` shows them. `list` ignores unknown
providers returned by newer API versions. Each stored secret has its own
credential ID. Use that ID with `test --stored`, `delete`, or explicit
`pause`/`resume`/`set --credential-id`. Passing `--provider` to `pause` or
`resume` looks up the provider's stored credential ID via
`GET …/provider-credentials` before sending `PATCH`.

The command reads the Aiven API token strictly from `--token-stdin` (the first
line of piped or redirected stdin) or `AIVEN_TOKEN`; there is no interactive
token prompt. It sends `Authorization: Bearer <token>`, preserving an explicit
`Bearer ` or `aivenv1 ` prefix if already present in the token. `AIVEN_WEB_URL`
overrides the default `https://api.aiven.io` origin; it must be HTTPS and is
checked only by this command, so a value set for another tool does not break
`setup` or `launch`. Redirects are refused, so the token and key reach only
that origin.

`set` and a candidate `test` read the vendor key from the first line of
piped or redirected stdin with `--secret-stdin`, otherwise from a hidden
terminal prompt; without a terminal, `--secret-stdin` is required. Both
`--token-stdin` and `--secret-stdin` refuse terminal stdin so typed or pasted
credentials never echo. Only the `\n` or `\r\n` line ending is removed; a
bare trailing `\r` at EOF stays and fails validation.
`--secret`, `--token`, `--key`, `--api-key` and `--password` are refused,
and no error repeats an argument, since it may be a pasted key.
`--token-stdin` cannot be combined with `--secret-stdin` (or used for `set`
and candidate `test`, which need stdin for the vendor key); set
`AIVEN_TOKEN` instead. Before any request the key is checked offline, as the
Aiven API checks it before storing it:

- 16 to 512 characters, each printable non-space ASCII (`0x21` to `0x7e`),
  so surrounding spaces and tabs are refused rather than trimmed.
- Anthropic keys start with `sk-ant-`; admin keys (`sk-ant-admin…`) are
  refused.
- OpenAI keys start with `sk-` (`sk-proj-…`, `sk-svcacct-…` and legacy
  keys); keys starting with `sk-ant-`, `sk-admin` or `sk-aig` are refused.

The API verifies candidate keys before storing or rotating them and returns
HTTP `422` (`ai_gateway_provider_credential_validation_failed`) when the
pre-swap probe does not pass, leaving any existing key untouched; `set`
surfaces the failure on stderr and exits non-zero without printing a saved
confirmation. Optional `set --test-first` resolves any existing credential
and host first, then tests the key in candidate mode against that host and
stops before `POST`/`PUT` unless the outcome is `verified` or
`inference_verified`. `test` validates the outcome and any vendor HTTP status
before printing, redacting any returned message, and exits zero only for
`verified` or `inference_verified`. Without `--yes`, `delete` asks for
confirmation on a terminal and refuses without one. Only `y` or `yes` deletes.

The Aiven API origin and organization go to stderr first, with errors.
Transport failures emit fixed diagnostics without unwrapping raw URL errors
that could contain a malformed redirect `Location`. Error messages from the
API have control characters removed and the token, the key and anything shaped
like a credential replaced with `[redacted]`. Recognized Aiven API error
codes (`user_not_organization_admin`,
`ai_gateway_provider_credential_validation_failed`,
`ai_gateway_provider_credential_not_found`,
`ai_gateway_provider_credential_conflict`, and
`ai_gateway_provider_credential_already_exists`) are preserved before
redaction; an HTTP `401` adds a hint to check `AIVEN_TOKEN` or
`--token-stdin`, and an HTTP `409`
(`ai_gateway_provider_credential_conflict`) on `test --stored` directs
callers to resume the key if paused or run `list` if it was rotated.

## Output Streams and Terminal Safety

Help and the model list go to stdout. Prompts, progress, previews, errors
and next steps go to stderr, so `avn-aig models > models.txt`
captures only the list. Each stream is checked separately: colour and the
inline lists need a terminal on stderr (and stdin for the lists), whatever
stdout is. Help and the model list are styled only when stdout itself is a
terminal; redirected or plain help has the same words without escapes.

Catalogue and configuration text is stripped of control characters before it
is shown, so it cannot move the cursor or recolour the terminal. Copyable
commands are preserved exactly. If a native command's arguments contain
terminal controls, setup omits that command and explains how to use the
launcher instead. Saved selectors and launcher arguments keep their original
values.
