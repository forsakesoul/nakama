# Nakama reference

English | [简体中文](reference.zh-CN.md)

For your first team, start with the [README](../README.md). For day-to-day operation, see the [guide](guide.md). To look up a specific task, use the links below.

| Task | Where to look |
| --- | --- |
| Choose models or gateways | [Engines](#choosing-an-engine) · [Claude Code environments](#multiple-claude-code-environments) · [Compaction thresholds](#compaction-thresholds) |
| Assign work | [Project context](#project-context-and-related-repositories) · [Commands and handoffs](#usage) · [Change members](#changing-roles-mid-task) |
| Investigate a missing reply | [Messages](#messages-between-members) · [Unconfirmed delivery](#settling-an-unconfirmed-delivery) · [State](#state-and-safety) |
| Check results | [Snapshots](#code-snapshot) · [Acceptance](#acceptance-view) · [Cleanup](#task-directory-and-cleanup) · [Disband](#disbanding-a-team) |
| Resume work | [Herdr](#restoring-teams-after-a-computer-or-herdr-restart) · [Rex](#running-on-rex) · [Orca limits](#running-on-orca-first-release) |

## The engine picker and `up`

Press `prefix+u` in the target pane to open the team panel, then press `m` for the engine picker: choose the Owner engine, then the Worker engine, then the number of Workers (1–4), then the Advisor engine and, only when the Advisor is not `none`, the number of Advisors (1–4) (Enter takes the default; you may type an `engine_map` shorthand or a full `<launcher>/<model>[:effort]`; Advisor accepts `none`). After you confirm the summary, a team is created anchored at the pane that was focused when you pressed the key. `Ctrl-C` cancels (nothing is created before confirmation). When the pane is a team's anchor or one of its role panes, the picker shows that team's management menu instead (add, remove or replace Workers / Advisors, clean task directories — see "Changing roles mid-task"). Exception: Herdr may reuse a closed workspace's pane ID for a new pane. The team is treated as a leftover only when the pane's terminal differs from the record and every other recorded pane is positively shown to be gone — closed, taken over by the picker overlay itself (whose ID must also show a changed terminal), or an idle shell with no agent, a changed terminal ID and a working directory different from the old anchor's directory. When the pane is a member rather than the anchor, that member must also have no agent running; an agent on the anchor does not block the check. After you confirm, a leftover team is disbanded (archived) and the creation flow starts. Any missing evidence (the original terminal, a failed query, a missing record, a same-directory shell, an agent still running) keeps the management menu, so the picker never archives on a guess. After a restart the member panes still exist, so this does not trigger. The engine of an instance on the team stays frozen; changing the model means replacing the instance. The creation flow only creates: if any team (including a half-built one) appears on that pane while you are confirming, it refuses — no recovery, no takeover. A signal received during creation lets the in-flight operation persist, then exits non-zero instead of staying on the result page. Once the agents are up, press `prefix+i` to initialize; inspect results with `herdr plugin action invoke status --plugin forsakesoul.nakama` or `herdr plugin log list --plugin forsakesoul.nakama`.

> The `up` action keeps its original behavior (create a team from `default_profile`, or pass `--owner/--worker/--advisor` on the CLI) and is also used to resume half-built teams. `herdr plugin action invoke up/init/pick` from a shell does not carry the caller's pane and uses the pane currently focused in the UI as the anchor, so trigger `pick` / `up` / `init` via key bindings (or while the target pane has focus).

## Requirements

- macOS
- Go toolchain (to build the binary; go.mod declares 1.24), `git`
- No Ruby / YAML / jq (shared protocol and role prompts are `prompts/<lang>/*.md`)

## Layout

```
herdr-plugin.toml       manifest (actions: up / init / status / rebind / version / update / pick; pane: picker)
cmd/nakama/      implementation (package main: config / engine / state / lock / identity / prompts / team …)
bin/nakama       build output (not committed, see below)
prompts/{en,zh}/      protocol.md + owner.md / worker.md / advisor.md per language
config.example.json     example config (no personal provider / credentials)
cmd/nakama/*_test.go  go test (the test binary acts as a fake herdr and records argv as JSON lines)
tests/fixtures/         real Herdr 0.9.3 output (sanitized)
```

## Build, install / link

The manifest's `[[build]]` only runs on `herdr plugin install`; `herdr plugin link` only registers and does **not build** (Herdr 0.9.3 `plugin.rs`). Run the same build command manually before linking locally:

```sh
go build -trimpath -o bin/nakama ./cmd/nakama
herdr plugin link /path/to/nakama
herdr plugin action list --plugin forsakesoul.nakama
```

`up` / `init` require a pane context (`contexts = ["pane"]`); `status` is global and read-only.

Maintainers: to release, change `version` in `herdr-plugin.toml` in a PR. After the PR is merged to `main`, `.github/workflows/release.yml` creates the `v<version>` release and uploads the packages automatically; no manual tag is needed.

## Configuration

Config directory: `$HERDR_PLUGIN_CONFIG_DIR` (injected by Herdr), otherwise `${XDG_CONFIG_HOME:-$HOME/.config}/nakama`.
Copy [config.example.json](../config.example.json) to `config.local.json` in that directory. Set role defaults, model aliases, provider and local paths there. If `config.local.json` is missing, Nakama reads the existing `config.json`.

- **Language**: CLI output and agent prompts follow `NAKAMA_LANG=en|zh`, otherwise `LC_ALL` / `LC_MESSAGES` / `LANG` (`zh*`), otherwise English. The variable is read by the plugin process, so set it in the environment Herdr is started from. With Rex, put it in `~/.zshenv` or `~/.zprofile`: Rex starts commands with a login shell, which does not read `~/.zshrc`. In a shell startup file it must be exported (`export NAKAMA_LANG=zh`); a plain assignment is not passed to child processes. New teams keep the template language chosen by `up`. Legacy teams without a snapshot still require the original language.
- Precedence: CLI > `default_profile` > built-in neutral defaults (missing config is an error; no personal provider is built in).
- **`notify`**: `default_profile.notify` (boolean, default `true`) controls [system notifications](#system-notifications).
- **`presets`**: see [Create a team from a named preset](#create-a-team-from-a-named-preset).
- **`auto_init`**: with `default_profile.auto_init: true`, `up` (for a newly created team) and `add` / `swap` run `init` right after the launch succeeds, releasing their locks first. It is off by default: the two-step flow exists so that you can check each pane's model and permissions before any prompt is sent. A half-built team resumed with `up` is not initialized automatically.

### Choosing an engine

Enter `<launcher>/<model>[:effort]` or an alias from `default_profile.engine_map`. Check your aliases first. The example configuration already assigns a model and effort to `cc`.

| Goal | What to enter |
| --- | --- |
| Use local Claude Code defaults | Enter `cc` if you have no alias with that name. Use `cc/<model>` to select a model and let Claude choose effort, or specify effort explicitly. |
| Pick a model by role | Use the same `claude` alias for each role. See [Everyday Claude teams](#everyday-claude-teams). |
| Run Codex or Pi | Both default to `medium` effort. Set `default_profile.pi_provider` locally for Pi. Without it, `up` stops before splitting any panes. Keep personal settings out of Git. |
| Load environment variables before starting Claude Code | Choose a [separate environment](#multiple-claude-code-environments) for just those members. |

- **`agy` launcher**: `agy/<model>` starts the Google Antigravity CLI. `model` is required. nakama does not pass `--effort`; choose the level through the model id (list them with `agy models`), and the forms `agy/<model>:<effort>` and `agy/<model>[1M]` are rejected. Like cc and pi it starts in the pane with `pane run` and is renamed and bound at init (so a Worker can carry environment variables), with `--dangerously-skip-permissions`; the status bar showing `auto` is normal. A first start in a new directory shows a trust dialog: Herdr reports `blocked`, and startup evidence waits within the wait budget for you to confirm it in the pane.

### Multiple Claude Code environments

Skip this section if everyone uses your local Claude Code settings. For a single gateway, follow the [guide example](guide.md#use-a-company-gateway-for-selected-members). Set `default_profile.cc_env_file` and replace `<model>` in the `gw` alias (`ccenv/<model>`).

If the Worker and Advisor need different gateways, give each environment file a name. Merge these fields into your existing `config.local.json`. Substitute your own paths and model names.

```json
{
  "default_profile": {
    "cc_env_files": {
      "work": "/Users/yourname/.config/claude/work.env",
      "lab": "/Users/yourname/.config/claude/lab.env"
    },
    "engine_map": {
      "office": "ccenv.work/<model>",
      "test": "ccenv.lab/<model>"
    }
  }
}
```

Choose `office` for the Worker and `test` for the Advisor. In `ccenv.work/<model>`, `work` selects `default_profile.cc_env_files.work`. The same rule applies to `lab`. Both named and default environments require a model and reject `:effort`.

**Use only trusted files.** The shell runs the file with `source` in the member's pane before starting `cc --model <model>`. The file can execute shell commands. Its path appears in the launch command, so keep secrets out of the path. Nakama never inserts the file contents into commands, state, prompts or logs.

- Before creating panes, `up` checks for a configured, readable regular file (`-f` and `-r`) without reading the contents or printing values. Missing entries and directories fail this check.
- If the file returns a nonzero status or loading otherwise fails, the command preserves the failure status and skips `cc`.

### Project context and related repositories

In the entry repository, pass `.` for a single repository or include the paths of its peers. In a regular shell, first select the same configuration directory as Herdr. If `nakama` is outside your PATH, use the executable path printed in the first-use hint.

```sh
export HERDR_PLUGIN_CONFIG_DIR="$(herdr plugin config-dir forsakesoul.nakama)"
nakama project init . ../portal
```

Relative `context_file` paths start at the Git worktree root or, outside Git, the team directory. For unregistered projects, `init` and `rules` still check the source files and protocol digest.

The command prints the absolute path of each editable `projects/<id>/context.md` and the shared `projects/relations.json`. The ID uses the local Git common directory. Linked worktrees share a context and independent clones register separately. Registering again preserves edits and existing links and updates the supplied worktree paths. Any existing `projects.<repo>.context_file` is also included.

A newly created `context.md` contains empty "Long-term conventions" and "Rejected options" sections for confirmed cross-task conventions and rejected options; existing files are not rewritten. Confirmed entries are applied by the user, or by an executor with separately granted write permission, by editing that absolute path outside the team; newly created teams pick them up.

In an unregistered Git repository, the picker and `up` show the setup command. You can exit to register first or continue creating the team. By default only the entry repository is included. For cross-repository work, confirm the listed peers in the picker or use `nakama up --related` to include directly linked repositories. The entry repository uses the current worktree and each peer uses its registered worktree.

In a role pane, run `nakama rules --team <id>` to see worktrees, sources and contents. For registered projects, team creation writes the selected contexts to a team-specific file (0600) under `project-contexts/` in the state directory. It is retained with the team record. Editing or deleting global context files or registering peers again affects future teams. Separate references to worktree `AGENTS.md` files still follow repository rules.

For repositories already listed in `projects`, register the pair once with `nakama project init . ../portal`. Their existing `context_file` entries are included. Use `nakama project unlink . ../portal` to remove that link. If the peer was deleted, use the worktree path printed at registration. Unlinking removes both directions of this one link and preserves edited context files and other links.

`--related` selects the scope at team creation. Existing teams keep their snapshot. If the index is damaged, single-repository mode reports the problem and still loads the entry repository’s local context. Cross-repository mode rejects affected links. If the entire `relations.json` is unreadable as JSON, move the damaged file aside and restore a backup or register the desired links again. A link grants no write, commit, push or deployment permissions.

### Compaction thresholds

Set only the fields you want to change in `default_profile.compact_pct`. Each value is an integer from 1 to 90, expressed as a percentage of the effective context window.

| Role | Field | Default |
| --- | --- | --- |
| Owner | `owner` | 35% |
| Advisor | `advisor` | 30% |
| Codex Advisor | `advisor_codex` | 45% |
| Worker | `worker` | 40% |
| Codex Worker | `worker_codex` | 60% |
| Native compaction for Owners and Advisors | `fallback` | 50% |

#### When changes take effect

`status` reads the config every time, so a change takes effect on `OVER` at once without recreating the team; except that for an Owner or Advisor whose `fallback` was injected at start, its `OVER` threshold never exceeds that injected value minus 1, so the engine does not compact ahead of long-task. The Worker's native threshold is injected at start, so a change applies to Workers started afterwards.

#### Native compaction and validation

`fallback` (default 50) is the native auto-compaction backstop injected when the Owner and Advisors start: normally they consolidate through long-task at a safe stop point using the thresholds above, and if they miss it (for example during a long direct conversation with the user, without looking at the reading) the engine compacts on its own at this percentage.

A safe stop point includes waiting for reports after dispatching, so the Owner may compact then; reply once it has resumed. If a compaction is aborted before anything was submitted, an updated long-task records it as blocked and releases the lock itself; otherwise the lock stays until you clear it as long-task instructs.

`fallback` must be greater than `owner` and `advisor` (and an explicit `advisor_codex` must be below it), and also applies only to roles started afterwards. An invalid value (not an object, an unknown key, outside 1–90, not an integer, `fallback` not greater than `owner`/`advisor`) makes `up` fail; `status` falls back to the defaults.

#### Upgrading older settings

If your old configuration sets only `fallback` to 35 or less, raise it above 35 or set both `owner` and `advisor` below it. For example, with `"fallback": 30`, setting `"owner": 20` alone still leaves `advisor` at 30, so `up` fails. Setting `"advisor": 25` as well satisfies both limits.

Codex Advisors no longer follow the global `advisor`: to keep the old value, set `advisor_codex` (or an engine entry's `advisor`, which for a Codex entry also sets `advisor_codex`). An explicit `advisor_codex` must be below the effective `fallback`; when it is left at the default, it is capped at effective `fallback` − 1, so the default never makes `up` fail. An explicit global `advisor_codex` is first checked on its own against the global `fallback`; for a higher threshold, set both `advisor` and `fallback` in a Codex entry.

#### Overrides for individual engines

`default_profile.compact_pct_by_engine` overrides these per engine: an object whose keys are non-empty prefixes of the role's full engine string (e.g. `cc/haiku`, `codex/gpt-6-luna`, `agy/gemini-4-`) and whose values are objects with the keys `owner`, `worker`, `advisor`, `fallback` (integers 1–90), e.g. `{"codex/": {"worker": 45}, "cc/haiku": {"owner": 20, "fallback": 70}}`. The entry with the longest matching prefix wins; a role key in it beats `compact_pct`, which beats the defaults. For a Codex Worker the entry uses `worker` (`worker_codex` is not allowed there), and if the entry has no `worker` the `compact_pct.worker_codex` value still applies. For a Codex Advisor the entry's `advisor` also sets `advisor_codex`. The Owner and Advisor start-time `fallback` is resolved from their own engine's entry. Each entry's effective `fallback` must still be greater than its effective `owner` and `advisor`. An invalid entry makes `up` fail and `status` fall back to ignoring the setting.

#### Model windows

`default_profile.model_windows` registers model windows: an object from model-name prefix (compared with the model in the record or the configured model, like the built-in table) to a positive integer token count. It beats the built-in table (longest prefix wins) but not a `[1M]` engine suffix or the window the session reports; Codex's injected `model_auto_compact_token_limit` follows it. An invalid value makes `up` fail and `status` ignore the setting. JSON has no comments; to record why a value was chosen, add a key the plugin does not read, such as `"_compact_pct_note": "…"`.

#### Why these defaults

`advisor_codex` applies only to Advisors on the Codex engine (#44 measured gpt-6.3-astra, a 258k window, whose Advisor at 30% compacted at a median gap of 16 minutes); other Advisors use `advisor`. `worker_codex` applies only to Workers on the Codex engine; other Workers use `worker`. Codex keeps about 15% of the window after a compaction (Claude about 2%), so at 40% a Codex Worker compacted every 5–8 minutes (measured in #44). The Owner default was 20%; #44 found Claude Owners rarely consolidated at 20% and were mostly compacted by the 50% backstop, so it is now 35%.

### Everyday Claude teams

Based on the [Claude model selection guide](https://claude.dev/blog/which-claude-model-should-you-build-with/) (2026-11-09), keep Owners and Advisors on Opus / medium for design decisions and review. This project's preference is Haiku / medium for routine Workers. The guide recommends Sonnet for scoped coding; starting on Haiku here still requires full verification, with Sonnet / Opus assessed before creating a team for complex work.

Merge `default_profile.engine_map.claude` from `config.example.json` into the Herdr plugin config described above. In the target pane press `prefix+u` to open the panel, press `m`, enter `claude` for Owner / Worker / Advisor and confirm the summary to create the team. Check the launches, then press `prefix+i` to initialize. Use the plugin picker to keep the config and state directories consistent.

This optional preset is selected by entering `claude` for a role. Check the actual model and effort after launch. Enter `none` for Advisor without independent review. For a known harder task, enter `cc/sonnet:medium` or `cc/opus:medium` for Worker. Verify gateway and Pi model availability with the provider.

Follow the [shared protocol's Claude rules](../prompts/en/protocol.md) for failure verification, model escalation and adjustment authorization. Instances on a team keep their frozen engines; when adjustment is needed, hand off at a safe stop and replace that role instance (see "Changing roles mid-task"), or create a team in a new pane under that protocol.

### Restoring rules after compaction

After a context compaction only a summary remains, not the rule text. When Nakama launches or resumes a `cc` or `ccenv` member, it adds `--settings` to the command with a single `SessionStart` (`compact|resume`) hook. When a rested Owner resumes it prints only the time away, the number of new commits on the current branch and the rules command; other resumes print nothing. After every compaction the hook runs the read-only `nakama compact-hint --team <id>`:

- A Worker receives the recovery content directly: the time of this compaction, the text of the `worker-recovery` section and the team status, with no command to run. If adding the status would exceed 8,000 bytes, it is first cut down to the entries sent by or to that Worker, with a line saying so; if it still does not fit, or the status is not read within 5 seconds, only the status is left out and the status command is given instead.
- Owners, Advisors, and older teams whose rule snapshot has no such section receive a notice with the time of this compaction, asking them to run `rules` and `status` again. A notice does not guarantee that they do.

The text uses the language of the team's frozen rules. If the rules of a current member cannot be read (a damaged snapshot, for example), the same notice is printed in the language of the environment, and running `rules` shows the error. Nothing is printed when the caller is not a current member, the team has been disbanded or its state cannot be read.

- Only Claude Code members are covered. Codex, agy, Pi and Qoder are not covered.
- Members already running before the upgrade do not have the hook until they are restarted or reopened.
- If your `cc` wrapper script or alias passes its own `--settings`, only the later of the two takes effect. Move those settings into Claude Code's `settings.json`.

**Long rules come in parts.** Claude Code saves command output over roughly 30,000 bytes to a file and shows only the beginning. When the full rules of a `cc` or `ccenv` member exceed 24,000 bytes, `rules` prints them in parts: without `--part` you get part 1, and each part starts and ends with a line giving the part number, a checksum of the whole text and the command for the next part. Read one part per command; if the checksum differs from the previous part, the content changed, so start again from part 1. `--part` cannot be combined with `--section` or `--initial`, and a number out of range is rejected. Other engines still get the output in one piece.

### Upgrades and rule recovery

New teams freeze `protocol.md`, `owner.md`, `worker.md` and `advisor.md` in `rule-snapshots/<team-id>.json` in the state directory. Initialization, `rules`, `rules --section` and membership changes use that verified snapshot. Later teams pick up the upgraded templates.

For a legacy team, use the original language directory from a trusted checkout or backup. Use the same plugin state directory as the team (the error prints the command prefix). Nakama checks the full recorded protocol SHA-256 before binding the four files to the specified team. Legacy records lack role hashes, so the source of all four files matters. If the team already has a snapshot, the whole bundle must match. The command can be rerun. Each affected member can then repeat its original `rules` command.

```sh
nakama restore-rules --team <id> --from /path/to/trusted-old-copy/prompts/en
```

## Usage

If `nakama` is not on your `PATH`, replace it below with the actual path, such as `bin/nakama` in the extracted release package.

```sh
nakama project init [REPO ...]
nakama project unlink REPO PEER
nakama up [--related] [--owner E] [--worker E] [--workers N] [--advisor E|none] [--advisors N] [--roles ow|oaw|…] [--preset NAME] [--handoff FILE|-] [--pane P] [--cwd C]
nakama init --team <id> [--pane P] [--cwd C]
nakama status [--team <id>] [--repo] [--json]
nakama attention [--json | --notify]
nakama watch install [--yes] | uninstall | status   # macOS: run attention --notify on a schedule, not installed by default
nakama rebind --team <id> [--preflight | --discard-pending] [--confirm-session <member-key|anchor>=<session>]... [--confirm-anchor <terminal>] [--retire <member-key>]...
nakama rebind --all [--preflight] [--yes]   # Rex only: restore team by team after a Rex restart
nakama add --team <id> [--role worker|advisor] [--engine E]
nakama drop --team <id> [--role worker|advisor] [--instance N]
nakama swap --team <id> --role worker|advisor [--instance N] [--engine E]
nakama reopen <team id|role name> [--member <member key>]... [--all] [--yes]
nakama rest --team <id> [--member <member>]...   # Claude on Rex only: rest idle members
nakama wake --team <id> [--member <member>]...   # resume rested members in their panes
nakama accept --team <id> --task <task_id> [--strict]
nakama report --team <id> --task <task_id> [--findings] [--json]
nakama report --history [--team <id>] [--json]
nakama usage [--json]
nakama evidence --id <id> --result pass|fail|blocked|not_run --check <text> --env <env> [--repo <path> --base <rev> (--paths p1,p2 | --all)] [--artifact <path>]   # read-only: print one evidence JSON line for an nakama-evidence block, self-checked
nakama clean [--team <id>] [--task <task_id>]... [--all] [--yes] [--force]
nakama send --team <id> --task <task_id> --to <member key> --title <title> --file <body file> [--status DONE|BLOCKED|CONTEXT_READY] [--responds-to <req>] [--reply sync|async] [--set key=value]... [--no-deliver] [--from <member key>]
nakama send --team <id> --resend <req> [--to <member key>] [--from <member key>]
nakama send --team <id> --task <task_id> --to-team <team> --title <title> --file <body file> [--reply async]
nakama send --team <id> --task <task_id> --to-team <team> --responds-to <req> --status DONE|BLOCKED --title <title> --file <body file>
nakama rules --team <id> [--from <member key>] [--section <key>[,<key>] | --initial | --part N]   # re-read this role's rules (read-only; after compaction or session recovery); --section reads only the listed on-demand sections, --part reads part N of split output
nakama restore-rules --team <id> --from <old-prompts-language-dir>
nakama down --team <id> [--yes]
nakama resolve --team <id> --delivered | --not-delivered
nakama version [--check]
nakama update [--check] [--yes]
```

### Give the Owner a task at startup

Run `nakama up --roles ow --handoff ./task.md` for an Owner and a Worker. Add an Advisor for independent review.

- **`up --roles <letters>`**: `o` exactly once, `w` at least once, `a` any number (each at most 4), in any order (`ow`, `oaw`, `oww`, `oaaw`). It cannot be combined with `--workers` / `--advisors`; with `a` it cannot take `--advisor none`; without `a` it cannot take `--advisor <engine>`. If `a` is present and no Advisor engine is configured, `up` fails before creating any pane. Instances of the same kind share one engine; use `nakama add --engine` for a different engine. In an interactive terminal, `up --roles` asks for the engine of each role the command line does not name (Enter takes the configured default). Without a terminal on stdin (an agent's shell tool, `--handoff -`) it never prompts and uses the configured defaults; the `== Team: owner=… ==` line shows what was used.
- **`status` handoff line**: `交接：待投` while the marker is waiting, `交接：已投` once the delivered record exists, and `交接：结果不明（UNKNOWN）` (takes precedence) with the `resolve` hint when the handoff pending is unconfirmed. Absence of the marker alone never means delivered.
- **`down` / `clean`** do not delete `handoffs/` (the snapshot is private task text): remove `$HERDR_PLUGIN_STATE_DIR/handoffs/<team>.*` by hand when it is no longer needed. Creating a new team with the same id clears its old handoff files first.
- **`up --handoff <file|->`**: hands the first task to the Owner. The content is read before anything is created (at most 256 KiB, saved byte for byte); empty, unreadable or oversized input fails with no side effects. A team created with `--handoff` is initialized automatically even when `auto_init` is false. After READY, the plugin sends the Owner one short `[HANDOFF]` message that names a private snapshot (`handoffs/<team>.md` in the state directory, mode 0600) and its sha256 and byte count; the text itself never goes on a command line or into another member's context. Workers and Advisors do not receive it. A retry, through `nakama init --team <id>`, reads the snapshot rather than the original file. If the Owner is busy for up to 90 seconds, the marker stays, the command exits non-zero, and `init --team <id>` sends it later. An unknown result is recorded as UNKNOWN; check the Owner's pane, then `nakama resolve --team <id> --delivered` (it was received) or `--not-delivered` (the next `init` sends it again).
- `--roles` and `--handoff` are refused with no side effects for a pane that already has a team or a partial team; resume a partial team with plain `up`.
- **Agent use**: `up` followed by `init` can outlast a foreground tool timeout. Run them in the background (Claude Code: Bash `run_in_background`, or a long timeout), then check the exit code and `nakama status`. Do not rerun an `up` that carries the task text; follow the message's `init --team` or `resolve` instruction instead.

```sh
nakama up --roles oaw --advisor cc --handoff ./task.md
printf '%s\n' 'task text' | nakama up --roles ow --handoff -
```

### Create a team from a named preset

`nakama up --preset <name>` takes team size and engines from a preset. The built-in presets only set the roles; engines come from the configured defaults:

| Name | Roles |
| --- | --- |
| `solo` | 1 Owner + 1 Worker (`ow`) |
| `review` | plus 1 Advisor (`oaw`) |
| `team` | 1 Owner + 2 Workers + 2 Advisors (`owwaa`) |

Define your own in `default_profile.presets`; a preset with a built-in name replaces it. `roles` is written as for `--roles`, engines are optional and may be `engine_map` aliases:

```json
"presets": { "pair": { "roles": "oaw", "advisor": "cc" } }
```

- Engine precedence: `--owner` / `--worker` / `--advisor` > preset > `default_profile`.
- `--preset` cannot be combined with `--roles`, `--workers` or `--advisors`. A preset with `a` cannot take `--advisor none`; one without `a` cannot take `--advisor <engine>`.
- Unknown keys, non-string values, an engine for a role the preset does not have, and unresolvable engines fail before any pane is created. An unknown name lists the available ones.
- A pane that already has a team or a partial team refuses `--preset`; resume a partial team with plain `up`.
- When custom presets are configured, the picker lists presets first; press Enter to choose step by step as before.

### Versions, naming and startup checks

- **`version` / `update`**: `version` prints the `version` of the `herdr-plugin.toml` in the plugin root and makes no network request; the date after it on the first line is the commit time embedded in the binary (UTC) and is omitted when unreadable; `--check` also resolves the latest release. `update` asks Herdr how the plugin was installed: a GitHub install runs `herdr plugin update`; a source checkout (a `.git` in the plugin root) is refused with the commands to run; a linked release package is downloaded for this machine's architecture, verified against the release's `SHA256SUMS` (integrity, not a signature), unpacked next to the plugin root and swapped in entry by entry — files that are not part of the package stay. It needs `--yes` when not interactive, reports when the shared protocol changed, and only upgrades, never downgrades. `version` also prints a second line — `binary <first 12 hex of the build revision>`, with a note when the build had uncommitted changes — whenever the binary carries VCS information, and every subcommand warns on stderr (inside the `pick` overlay, on screen with the rest of the output) when that revision is not the source tree's `HEAD`, naming both short revisions, the plugin directory and the rebuild command `go build -trimpath -o bin/nakama ./cmd/nakama`; it tells agents not to rebuild on their own but to tell the user. Incompatible changes bump the minor version (the major version from 1.0): when `update`, `version --check` or the stale-binary warning sees such a jump (for example `0.0.x → 0.1.0`), it adds a stderr warning that links the target version's release notes, before `update` asks for confirmation or refuses a source checkout. The binary's own version for that check comes from the manifest in its build commit. The warning never changes the exit code and never blocks a command. Both are also plugin actions (`version`, `update`).
- New team names: `<project short name ≤8>_<12hex>`, or `task_` when no project matches. The suffix mixes a nanosecond timestamp with 6 bytes of cryptographic randomness and takes the first 6 bytes of its SHA-256, keeping a fixed format that external tools can recognize. Role names are `<prefix>_design/_execute/_advisor`, full name ≤32; existing teams keep their names.
- The anchor pane/cwd come from the injected context (`HERDR_PLUGIN_CONTEXT_JSON` / `HERDR_PANE_ID`) and are verified read-only with `herdr pane get/current`; **the plugin root `$PWD` is never used as the project directory** — if it cannot be determined, it refuses.
- Every Herdr call goes through `HERDR_BIN_PATH` (default `herdr`) with argv passed per argument — no eval, no shell concatenation.
- `split` always passes `--pane/--cwd/--no-focus` explicitly.
- After a split (`up`, `add`, `swap`), the new pane is labelled with its member key (O1, A1…, W1…) via `pane rename`. The label is display only: Nakama never reads it, and it is separate from the agent name used for delivery. It is set once at split, so a label you change later is kept. If labelling fails, a warning is shown and the team carries on.
- If a role stops at an authorization/trust dialog after launch, `up` waits for you to approve it in that pane; each role's capture has a single wait limit `NAKAMA_START_WAIT_SECONDS` (default 600 s), and no input is sent while waiting.
- The `init` anchor may be any role pane of a team: when a role pane is focused, the team is found by pane, and the caller is first verified to still be that team's role instance (read-only, refused before any prompt/rename). If multiple teams match, it errors and requires `--team`. `up` still decides existing teams by the anchor pane only; `pick` opens the team's management menu from the anchor or any role pane. An existing member pane cannot serve as the anchor for a new team.

## The team panel

In an interactive terminal (stdin and stdout are both TTYs), `nakama` with no arguments opens the panel; when either is not a TTY it prints the usage as before. macOS only. Keys are in [the guide](guide.md#the-team-panel).

- **List:** state files and ledgers are read first, live status follows in the background, at most 2 teams at a time; a Rex team that takes over 15 seconds counts as unreadable. Grouping uses the same sources as `attention` and `status`: anything that needs a person goes under needs you; a working member or a request awaiting its report goes under in progress. A message whose recipient is busy while the background redelivery process is still running (it holds the waiter lock) does not need you: the team is in progress with "will deliver when <member> is free". It goes back to needs you when redelivery stops, times out or cannot be confirmed.
- **Columns:** project, task, status, members, handoffs, talks, tokens and cost; tokens are dropped at 80 columns and a phone width keeps project, status and cost. Task title, task ID and numbers always come from the same task: one with an unanswered request comes first, and among equals the one that most recently issued a new request (by when the request was first registered; re-deliveries, reports and status updates do not count). Usage is read in the background, one read at a time, only after a record changes and at most once a minute; `≥` is a lower bound and `—` unreadable. A team without a task shows its Rex session name.
- **Staying open:** jumping keeps the panel with its cursor, expanded rows and search; `Esc` cancels search, then details, then the message; with nothing left the first press shows a hint and a second within 1.5 seconds quits. Presses closer than 60ms count once, and another `Esc` within 200ms after the second means the key is held, so the whole run is ignored (a system repeat interval over 200ms cannot be told apart). It does not apply to confirmations, renaming, client choice or a running action; `q` and `Ctrl-C` quit with one press. `m` uses the pane, directory and client of the last entry, checked again when pressed, and never the panel's own pane.
- **Actions:** the team is read again before anything runs; if it no longer matches the screen, the panel only refreshes. `s`, `r` and `a` run `rest`, `wake` and `down` (rebinding with `r` is below); `m` opens the create or manage menu of `pick`.
- **Keys beyond navigation:** `n` renames the tab the Owner is in (a Rex window or a Herdr tab; Rex allows up to 128 characters) and never touches agent names (in the input, Ctrl-U clears it and Ctrl-W deletes a word; Ctrl-U also clears the search box); `s` and `r` are Rex only. Below 45 columns the panel shows a single hint line.
- **Enter:** with a rebind plan or an unconfirmed operation nothing is restored and nothing jumps; a resting target is woken first (only that member); a closed target pane or a mismatched identity shows the command to run. Orca teams only get the command for switching by hand. The target is checked to still be the member before and after the jump.
- **Confirmations:** a single-key `y` confirmation ignores `y` for 0.7 seconds after appearing.
- **The resident panel:** the panel process holds `panel/<hash>/live.lock`, keyed by state root, runtime and host server; `record.json` holds the launch generation, container and pane. Before switching, the pane is checked to still be in the recorded container. With no panel running, an idle shell in the recorded pane is reused, otherwise a new one is created; after an unknown creation result or a panel that never became ready, nothing new is created. `ready.json` also records the version and program file (size, modification time) the panel started with; when they differ from the current ones (including an older record without them) the switch happens as usual and a warning goes to stderr and a system notification: "The panel is still the old version; press q to close it and open it again" (the old panel cannot draw it, and with `notify` off only stderr gets it). The panel is never closed for you. `nakama open-panel` (used by the Rex action) only ensures the panel exists and prints the target. On Rex, quitting with `q`, `Esc` or `Ctrl-C` also removes the recorded session when it is the one the panel runs in and the panel is its only pane; opening the panel removes a recorded session that has no pane at all before creating a new one. Only the recorded session id is used, and nothing is touched when the listing is incomplete.
- **Refresh:** nothing is spawned while nothing happens. Every 5 seconds the state file, the ledgers and the Claude/Codex member records are only stat-ed; record paths are remembered once found and a missing one is looked for again after a minute (checks before an action still do the full lookup). A changed state file or ledger reads that team fully; a changed record only asks that member for `program_status`, and a full read follows only when the state differs; two questions about one team are at least 15 seconds apart. Members that are working or waiting for you are asked every 30 seconds; teams with other engines have their member states asked every 60 seconds, and Claude/Codex-only teams with quiet files are read fully every 15 minutes. The host is listed every 5 minutes and the reads of that period share it; when a member state cannot be read the host is listed at once, then no sooner than 60 seconds later; closed teams update only when the listing or their state file changes. Switching into the panel from an entry, or the first key after 15 quiet seconds, catches up at once. Usage is computed only after changes, at most once a minute; after a failed computation it is retried after 1, 2, 4, 8 and then every 15 minutes, starting over when you return to the panel. A team that could not be read is read again fully after the same 1, 2, 4, 8 and then 15 minutes, starting over after a success or when you return; nothing is retried team by team while the host is disconnected, and when every row is unreadable the host is still listed again, at least 60 seconds apart. The first reads run 2 teams at a time, those last seen working or waiting first. Refreshing only reads. The last result is cached in `panel/cache.json` for display only.
- **Rebinding in the panel (Rex only):** when Enter targets a candidate or resumable member, or `r` is pressed on a team with no resting member and a member or the anchor awaiting rebinding, that team goes through the same scan, listing and in-lock recheck as `rebind --all`, and runs after `y` and Enter; ownership conflicts are still checked against every team. A team that needs single-team confirmation or has an unfinished plan only gets the reason and the command. It counts as done only when it finished and was not interrupted.
- **Rejoin everything from the panel (Rex only):** when teams await rejoining after a restart, the top reads "N team(s) waiting to rejoin after a restart; press R to review". N comes from the live status the panel already has; resting, fully closed, unreadable teams and teams showing only a previous result are not counted, and a team whose anchor merely changed directory cannot be told apart, so N may be lower than the listing. `R` hands over the terminal and runs the same scan, listing and per-team recheck as `rebind --all`, asks once, and runs after `y` and Enter; cancelling, losing the terminal or an interrupt before you confirm sends no input to any terminal and writes no record. An interrupt while it is running starts no further team, keeps what has finished, and leaves the unconfirmed team for you to check.
- **Resuming a closed team:** when every member pane is confirmed closed the panel asks first. With the original anchor still bound, all members are resumed from it; when the anchor is closed too, a new container becomes the anchor: on Rex a new session, on Herdr a new workspace in the current Herdr session. If the anchor state changes after you confirm, nothing runs. A candidate, unverified or unreadable anchor is refused. If resuming fails before the team records the new anchor, the container is closed only while it still holds nothing but that idle shell; if the team state cannot be read back, both the container and the record are kept.
- **Interrupted resume:** `reopen/<team>.session` in the state directory records, one per line, the name and pane of what was created, plus workspace and terminal on Herdr (a name-only record from 0.2.27 is still read). While it may still exist, or cannot be read, nothing new is created.
- **Herdr:** team state does not record which Herdr session a team is in, so a team that cannot be found is shown as not found in this session (listed with the closed ones), never as closed. Jumping switches the focus by the member's agent name; every client of that Herdr session shares the focus.
- **Report a problem:** `b` hands over the terminal and runs `nakama bug`; while searching or renaming it is an ordinary character.
- **Which client (Rex):** the client that last ran the Rex action, or the one chosen with `c` afterwards; the header names it and it is frozen when an action starts. If it is gone the panel reports it, switches no other and asks for `c`. With no recorded client, a single local app (connected over unix) is used directly, otherwise the panel asks and remembers.
- **Order and failures (Rex):** `session.select` on that client first (a phone or remote computer needs Remote Control on); a refusal, timeout or disconnect stops there with no retry (a timed-out request may still run later); then `session.focus_block`. Only a macOS app of the current user on this machine is brought to the front.
- **Limits:**
  - Every Rex client shares the current window and focus of a session. Rex for iOS shows one pane at a time and does not follow the server's focus: it turns to the target window, and you may need to swipe to the pane.
  - A Herdr team with a pi member cannot be resumed into a new workspace from the panel: nothing can show that the pi session has ended.
  - On Herdr, if the new workspace gets a pane ID that another team has on record, resuming is refused, the team is left unchanged and the still-empty workspace is closed.
  - If creating a Herdr workspace was interrupted before its ID was recorded, the panel keeps refusing; check the workspace of that name in Herdr, then delete the record file the message names.
  - A new workspace whose shell cannot be recognized as idle (a common shell with no arguments other than `-l` or `-i`) is kept rather than closed.

## Scripting and things that need you

### `status --repo`: progress of the teams in this repository

`nakama status --repo` lists the teams of the same repository that are not down. It submits and types nothing and writes no file (the Rex reattach hint marker included).

**Who sees progress**: when the calling pane can be confirmed as a Worker or Advisor of some team (by pane and frozen identity, whatever `--team` says), only the one summary line per team is shown, stderr says progress is for Owners, and the new JSON fields are `null`. Owners and your own terminal see it. This is a division of roles, not a security boundary: task directories are readable by the same system user anyway.

**Text format**: each team keeps its `repo team=…` line, followed by indented lines:

```
  task <task id>: rework 1; review failed 1 time(s) so far, pending review
    <req>: waiting for W1 to report, 12 min so far
    latest report: A1 "审查：…"
  needs attention: blocked W1 <req>, 25 min so far
```

- Every task in the task directory is listed; none is assumed finished. Tasks whose review passed and that have no open request are listed last and say so.
- Round and review come from the same source as the status line; old rules, a missing body, no execution handoff or any ambiguity give "round and review unknown".
- Each open request is listed with its state and duration: who is awaited; who paused or is blocked, waiting for the requester; being sent (the sender still holds the send lock of that request); delivery to be checked; waiting to be resent; for cross-team requests, the other team. Cancelled, replaced and answered requests are left out. After a resume the duration counts from the resume control.
- "latest report" is the last message with `--status` inside the team in delivery order (replies to other teams do not count); only its sender and title are shown.
- "needs attention" uses the same judgement as `attention`, showing only kind, reason, member, request and duration.
- Teams with a member at work come first, the rest by the latest change in their task directories.
- A team whose member panes are all confirmed closed is not listed; a count is given at the end. A resumable idle shell, a failed query or missing evidence does not count as closed.

**When something cannot be read**: a task whose ledger is missing, empty, unreadable or has unusable lines (bad JSON, wrong owner) still gets a line with the reason, with round and review unknown; open requests that can be read are listed, and when none can be read it does not say "no open requests" (JSON `open` is `null`); bad lines are never printed. An unreadable task directory is reported for that team. Such errors in closed teams are printed too. Other teams are listed as usual and the exit code is unchanged.

**JSON**: `--repo --json` returns every team of the repository (closed ones included) and fills in, on the `status --json` structure:

- Team: `closed` (`true` when every member is confirmed closed, `false` when any is confirmed open, otherwise `null`), `attention[]{kind,reason,member,req,since}`.
- `tasks[]`: `progress{rework,reviews_failed,review,open[]{req,member,state,since},last_report{req,from,title,at}}`. `review` is `not_started`/`pending`/`failed`/`blocked`/`passed`; `state` is `WAITING`/`BLOCKED`/`PAUSED`/`SENDING`/`UNKNOWN`/`NOT_SENT`; `member` of a cross-team request is `<team>:O1`.
- A task whose ledger cannot be read is still in `tasks[]` (`messages` and `open` are 0 when no request is readable) and adds a `task_ledger` entry to `errors[]` whose `message` is the task name; an unreadable task directory adds `task_dir`.
- Anything unknown or unchecked is `null`.

### `status --json`

`nakama status --json [--team <id>] [--repo]` writes exactly one JSON object to stdout in every case, including bad arguments, an invalid `NAKAMA_RUNTIME`, an ambiguous team id or a corrupt state file. Warnings and errors still go to stderr and exit codes match text mode.

```
{"schema":1,"teams":[…],"errors":[{"code","runtime","team_id","message"}]}
```

- `errors[].code`: `bad_argument`, `bad_runtime`, `team_not_found`, `team_ambiguous`, `team_invalid`, `runtime_list`, `host`, `repo_base`, and, with `--repo` only, `task_ledger` and `task_dir`. `message` is for people and follows the language.
- Team: `team_id`, `runtime` (`herdr`/`orca`/`rex`), `phase`, `team_rev`, `cwd`, `anchor{pane,binding}`, `handoff` (`none`/`pending`/`delivered`/`unknown`), `members[]`, `retired[]{key,name,pane,engine,op}`, `task_dir{path,state,files,bytes}` (`state`: `ok`/`missing`/`not_dir`/`none`), `tasks[]`, `inbox`, `pending{step,role,delivery}` (`step` includes `reopen`) or `null`, `rebind_pending`, and `closed` and `attention` (filled in with `--repo` only, otherwise `null`; see above).
- Member: `key`, `role`, `name`, `pane`, `engine`, `inited`, `stale`, `status`, `binding`, `team_update_pending`, `context{used,window,percent,threshold,over,reason}`, `idle_minutes`, `cold`, `compacting` (`none`/`active`/`stuck`/`unreadable`), `native_compactions_seen` (`null` unless the engine is Codex or agy and its transcript was read; counts the compactions of the current turn within the part of the transcript that was read), `auto_compact{state,reason}` (`null` for Workers), `launch_drift[]`, `stalled{req,minutes}` or `null`, `pane_closed` (`true`/`false`, `null` when the pane cannot be read or was not checked; the same evidence `reopen` uses), `rest{at,phase,op_id,head,phase_at,resume_pct}` (present only while resting, when `status` is `unknown` and `binding` is `unverified`).
- `tasks[]`: `task_id`, `messages`, `open`, `items[]{req,from,to,title,state}`, `progress` (with `--repo` only), with `state` one of `NOT_SENT`, `UNKNOWN`, `WAITING`, `BLOCKED`, `PAUSED`. As in text output, one request can appear with both its delivery state and its reply state.
- `inbox` (`null` when there is none): `inbound`, `open[]{req,from,to}`, `unreconciled[]{req,from,to}`; when the inbox ledger has unusable lines it also has `ledger_problem{bad_lines,first_line}`, or `ledger_problem{unreadable:true}` when it cannot be read; the field is absent when there is no problem (and when a Worker or Advisor calls `--repo`).
- Unknown numbers are `null`, never `-1` or `0`. Enum values do not change with the language. Session ids, terminal ids and message bodies are never printed. `--repo` returns the same team objects, only for teams of this repository; the progress fields above are filled in there only.

Compatibility: fields may be added; `schema` changes when a field is removed or changes meaning.

### `attention`

`nakama attention [--json]` is read-only and lists what needs you across every runtime and team, or says that nothing does. `--json` prints `{"schema":1,"items":[…],"errors":[…]}` under the same rules as `status --json`. Each item has `runtime`, `team_id`, `kind`, `reason`, `member`, `req`, `since` and `command` (what to run or where to look). When the same team id exists in two runtimes, the suggested `nakama` commands start with `NAKAMA_RUNTIME=<runtime>`. A state directory that cannot be read is reported as an error (also by `status --json`), never as "nothing needs you".

| `kind` | Meaning |
| --- | --- |
| `awaiting_user` | a member (the Owner included) sits on a dialog waiting for your answer; `reason` `host_blocked` means the host reports the member as blocked but no dialog is recognised (no immediate notification; the scheduled check does notify). Neither is listed for a member whose binding is `unverified` |
| `blocked` | a BLOCKED report has not been handled |
| `undelivered` | a message is confirmed undelivered and no background waiter will retry it |
| `unknown_delivery` | a delivery has an unknown result |
| `stalled` | an idle member holds an unanswered request |
| `closed` | a member's pane is closed: `command` is `reopen <team> --member <key>`. A team whose members are all closed is old business and is not listed. A closed member is not also listed as `rebind_needed`. When `reopen` would refuse the member, `command` is `status --team <team>`: a member with `reason` `no_session` (never initialized or no recorded session) can only be replaced (`swap` / `drop`), or the team recreated if it is the Owner. While a rebind plan is unfinished, closed members are not listed one by one (`plan_unfinished` covers them) |
| `rest_unfinished` | a rest or wake has been stuck for more than 5 minutes: `reason` `stopping` (command `rest`) or `waking` (command `wake`) |
| `rebind_needed` | `reason`: `candidate`, `resumable`, `stale`, `plan_unfinished`; `member` `anchor` means the anchor pane. A stale member that is still online is fixed by closing its pane and running `reopen`. Not listed for `candidate` / `resumable` while a resume or `reopen` is unconfirmed |
| `pending_side_effect` | a side effect is unconfirmed; for `reason` `reopen` the command is that `reopen` |
| `task_dir_missing` | the task directory is gone or is not a real directory |

A send in progress, a NOT_SENT with a live waiter (`--resend --wait-idle`, spawned or run by hand), and a pending step or rebind plan whose command is still running are not listed. Each of these is re-read after checking the lock, so work that just finished is not listed. On Rex, `status` and `attention` list the sessions and blocks once per run.

### System notifications

One notification is raised when a BLOCKED report is first delivered, when a message cannot be delivered because the recipient is waiting for your answer, when a message is registered but not delivered because the sender's session ID does not match the record (Herdr teams only; Rex and Orca teams exit with an error and register nothing), and when background re-delivery or the `[TEAM_UPDATE]` retry gives up (a re-delivery that ends with an unknown result says so: check before sending again). Each request has one waiter: a spawned one that finds a manual `--resend --wait-idle` exits silently, and a manual one that finds another waiter delivers as usual without the waiting-for-you notification. It holds only the team, member, request number and reason, never the message title or body. Herdr teams use `herdr notification show`; Rex and Orca use macOS notifications.

On by default; turn off with `default_profile.notify: false` or `NAKAMA_NO_NOTIFY=1`. A failing or slow notifier (3 s limit) never changes the exit code, delivery or ledger.

#### Scheduled check (macOS)

`nakama attention --notify` checks once: newly seen `awaiting_user`, `stalled`, `blocked`, `undelivered` and `unknown_delivery` items, plus `rebind_needed` items on Rex whose `reason` is `candidate` or `resumable`, are merged per team into one system notification holding only the team, members, kinds and counts; with nothing new it prints nothing. It writes only its own check state (`attention-seen.json` in the state directory) and never re-delivers, resumes or types into any member. An item is notified once it is still there at least 5 minutes after it was first seen, and reminded once more if it is still there 24 hours later; after it has been gone for 30 minutes a new occurrence counts as new. A state that cannot be read does not count as resolved: an error reading one task's ledger skips only that task (its items are neither recorded nor notified, existing ones are kept) while the rest of the team is checked; an error listing the task directory, or reading the inbox ledger or the team state, skips the whole team in that check. Teams whose members are all closed are not notified; items already recorded, including ones no longer listed while closed, are kept until the team is dissolved and do not count as new after a reopen. A check reads state for at most 2 minutes, and writes its check state and sends the notification after that; on that limit or a stop signal while reading, it ends the commands it started, writes no state and sends nothing. When you run it by hand in a pipeline, the limit or a stop signal also ends the other commands in that pipeline. When it runs inside a script, Ctrl-C may not stop it, and it can keep running for up to 2 minutes. With notifications off (`notify=false` or `NAKAMA_NO_NOTIFY=1`) it does nothing.

`nakama watch install` has launchd run that command every 10 minutes. It first says which file it writes and asks for confirmation (`--yes` when not interactive), and writes `~/Library/LaunchAgents/com.forsakesoul.nakama.watch.plist` with only the environment variables needed to find state, configuration, session records and host commands. `nakama watch status` shows whether it is loaded and when a check last succeeded (not updated while no team can be read), plus a line listing the teams and tasks the latest check could not read (up to 3, then a count); a failed reinstall puts the old file back and loads the old job again, and says so if the old job stays stopped; `nakama watch uninstall` unloads it and removes the plist and check state; it keeps the lock file `attention-seen.lock` (delete it only when no check is running). With notifications off (`notify=false` or `NAKAMA_NO_NOTIFY=1`), `install` refuses. It is not installed by default.

Known limits of the scheduled check: characters left in the Owner's input box go unnoticed while nobody sends the Owner a message; two questions asked between two checks may be notified once; a Worker waiting for its own background command may be reported as stalled; nothing is checked during sleep; projects in protected folders such as Documents or Desktop may be unreadable; on Orca, undelivered messages to a member that has been closed are not notified; a check counts as successful when at least one team can be read; errors that belong to no team, such as a team state directory that cannot be listed, are not in the unreadable list and do not update the last successful check; whether a notification appears depends on the system notification permission.

Known limits: apart from the scheduled check above, Nakama has no daemon, so it notifies only while one of its commands runs; dialogs are recognised for Claude Code only, never on Orca (a member the host reports as blocked is listed by `attention` as `host_blocked`, without an immediate notification, though the scheduled check does notify it); a non-Claude recipient refused by a dialog while an older waiter holds the request raises no notification; a new message registered as `NOT_SENT` because of sender session drift is notified at once (Herdr teams), while other drift cases show only in `attention`.

## Task report

```sh
nakama report --team <id> --task <task_id> [--findings] [--json]
nakama report --history [--team <id>] [--json]
```

A read-only summary of one task, attached by the Owner at delivery; the delivery reply itself also states the rounds, rework reasons, review counts and cost. It writes no state, ledger, task directory or transcript, and exits 0 whenever a report can be produced, even a partial one or one with strict gaps. The command needs an active team, so a team cannot be reported after `down`.

| Item | Meaning |
|---|---|
| Period | First to last ledger row, noting whether any request is still waiting, blocked or paused. Owner work after the last row is not counted |
| Handoff rounds | Execution handoffs from the Owner to a Worker (with `handoff`, resume controls and cancel requests excluded), each with state and active time, plus the tokens and cost of that round (see “Cost per round” below) |
| Requests and BLOCKED | Messages that require a reply (excluding resume controls and ones proven unsent) by final state; BLOCKED counts actual stops |
| Active / paused | Active: from delivery of a request or resume to registration of its report, summed. Paused: from a BLOCKED / CONTEXT_READY report to delivery of the resume. A segment without an end is not timed and is shown as open; superseded and cancelled requests are not timed |
| Delivery | For messages to the member: count, total and longest wait from registration to delivery; never delivered (NOT_SENT) and unknown outcome (UNKNOWN) are counted separately |
| Reviews | Owner requests to an Advisor with `reviews`. The result comes from the evidence blocks of the DONE report: fail if any fail, else blocked if any blocked, pass only if all pass. Any other DONE report (no usable evidence, or some `not_run`) is unrecorded; a waiting, blocked or paused review is pending; a superseded or cancelled one is withdrawn |
| Tokens | Input (without cache), cache read, cache write and output within the period. Assigned by time, so other work of the same session in the period is included; usage is split between tasks of one team with overlapping periods (see below). Totals per member, also split by round |
| Cost | Estimate in US dollars at public list prices, per member and for the task, also split by round; see below. The task total line also gives the total tokens |
| Strict acceptance | The same judgment as `accept --strict` against the current code: number of gaps and count per code. When the gaps come only from the current code differing from the evidence snapshots or a code directory being unreadable, and the latest evidence of every required item is a pass (a waiver or self_review declaration alone is not evidence; nothing is shown while a non-pass result may still apply, a valid self_review declaration records a failure, or anything cannot be proven), a note follows the gap line and `--json` has `strict.snapshot_gaps_only: true` (otherwise `false`; a history summary records the same field when the judgment at cleanup time has gaps). It does not mean later changes have been reviewed |

Timestamps have 1 s resolution. Token usage covers Claude Code (subagent files included, deduplicated by message) and Codex (per-request records first; without them, differences of the cumulative totals, in which case only the cost is marked as a lower bound). When Codex reports cache writes, `input` no longer counts them a second time, so it is smaller than in earlier versions. Other engines, Orca teams, no session or a missing transcript are reported with a reason; when only some transcripts are missing, the sum is a lower bound. Cross-team requests are counted without a duration. Sessions come from the ledger, so retired members are covered.

`--json` prints one object with `"schema":1`; durations are seconds, unknown values are `null`, and enums do not change with the language. Each entry of `errors` has a `code`, plus `message` (text for people, follows the language) and `detail` (a reference: ledger or evidence `file:line`, request number, member key) where they apply; failures shared with `status --json` use the same codes (`bad_argument`, `bad_runtime`, `team_not_found`, `team_ambiguous`, `team_invalid`, `host`). Argument, team or task failures still print one object with `errors` and exit non-zero. Fields may be added; `schema` changes only when a field is removed or changes meaning.

### Tasks worked on in parallel

When another task of the same team overlaps this one, each request of a member counts in one task only:

1. Time already counted by a cleaned task, as recorded in its history summary, is excluded.
2. A task's period for a member is the ledger period; while the member has a delivered request there that is not settled, it extends to now for that member.
3. Among the tasks whose period covers the request and in which the member sent or received messages, it goes to the one with the member's latest message up to then (the earliest later one if there is none). In the same second, the task that started later wins, then the task name.
4. A member with no messages in any of these tasks counts in the one that started first. A member with messages only in the other tasks does not count here.

While the Owner drives several tasks at once this is an estimate from the latest message. Other work of the same session that belongs to no team task is still included. The report names the tasks it split with. It cannot split when a ledger is unreadable or has bad lines, when a cleaned task only has a summary written by an older version, or when `history.jsonl` cannot be read or has unreadable lines; the report then says which task overlaps and that usage may be counted twice. `--json` has an optional `attribution` object (`split_with`, `unsplit_with`, `history_unreadable`). Without an overlapping task the output is unchanged, except that unreadable lines in `history.jsonl` add a note and the `attribution` field even then.

Amounts above zero but below one cent print as `<$0.01` (`>$0.00` when the figure is only a lower bound).

### Cost per round

`report` splits the same usage by time into three kinds; together they add up to the member and task totals:

- **Design**: before the first execution handoff was delivered. With no execution handoff everything is here (text output does not list it).
- **Each round**: from the first delivery of that execution handoff to the first delivery of the next one; the last round runs to the end of the period. Review, acceptance and other work in that time belong to the round. Resends, resumes, cancellations and undelivered handoffs do not start a round. Times have 1 s resolution, so several deliveries in one second go to the last; a round whose clock went backwards does not start before the one before it.
- **Unattributed**: when a new handoff is delivered while an execution handoff to another Worker is still unsettled (settled means replied, superseded or cancelled; BLOCKED and paused are not). In that time each Worker's usage goes to its own handoff and that of the Owner, Advisors and others goes here, until the next handoff delivery is judged afresh. Replacing the old handoff with `replaces` in the same message is not parallel work. When the delivery time of a handoff cannot be read, the stretch that cannot be separated is counted here too, and the affected figures are marked as lower bounds.

A message recorded on several lines or in several files is assigned by its earliest time and counted once. Cost is priced per request; segments are rounded to a microdollar and the remainder goes to the last segment that has a cost. A segment with only unpriced usage has no cost; with priced usage as well, the known part is given as a lower bound. For a member with a missing transcript, unparsable lines or Codex usage derived from cumulative totals, it is unknown which segment the missing part belongs to, so the member is listed in every segment as a lower bound; missing data is reported with its reason, never as 0.

### Cost

Costs are estimates at public list prices, not a bill; what a subscription user actually pays is unrelated. Prices come from three sources: your `token_prices`, public prices fetched from [models.dev](https://models.dev), and the built-in table (as of 2026-12-26, from the [Anthropic](https://platform.claude.com/docs/en/about-claude/pricing) and [OpenAI](https://developers.openai.com/api/docs/pricing) Standard price lists). If you reach a model through another channel such as `ccenv`, these are public reference prices, not what you are billed.

**When the network is used**: only after `up` (including the picker) has saved a new team, one background request goes to the fixed address `https://models.dev/api.json`. It carries no model names, configuration, version or machine information (the usual proxy environment variables apply, and the last ETag is sent). After releasing its locks the command waits at most until 10 seconds from the start, and an interrupt ends the wait; any failure keeps the old cache and changes neither the output nor the exit code of `up`. `report` and `clean` only read the cache. `default_profile.price_fetch: false` turns fetching off. The cache is `model-prices.json` in the state directory.

**Matching, by the model name in the session records**: `token_prices` (the name as is, longest prefix) → the `price_models` entry → the vendor's own entry (the full name first, then without date and bracket suffixes) → the built-in table. The vendor follows from the model family: `claude-`→anthropic, `gpt-` and the o series→openai, `gemini-`→google, `deepseek-`→deepseek, `qwen`→alibaba, `grok-`→xai, `kimi-`→moonshotai, `glm-`→zai, `minimax`→minimax, the mistral series→mistral. An unrecognised family gets no fetched price and other providers are not searched. Name other providers' models with `price_models`:

```json
{ "default_profile": { "price_models": { "my-model": "openrouter/vendor/my-model" } } }
```

The value splits at the first `/` into provider and model id. If that entry is unavailable, or lacks a price a request needs, the model has no price; no other source is used. An entry that is not cached yet takes effect after the next new team fetches prices.

A fetched `cache_write` is the 5-minute price; only Anthropic's own Claude entries get a 1-hour price, at twice the input price; only no tiers or a single context-length tier is supported. The total line names the sources and dates actually used. If any request of one member's model cannot be priced, that whole model is left unpriced.

- The price tier is chosen per request and then summed: the higher tier applies to Claude Haiku 5.5 above 100,000 prompt tokens and to Codex models above 272,000 input tokens. Claude cache writes have 5-minute and 1-hour prices; Codex cache writes use the 30-minute price.
- Apart from the `token_prices` prefixes, model names match exactly (a `-YYYYMMDD` date suffix and bracket suffixes such as `[1m]` are allowed). A model without a price is listed as having none, never priced like a similar one, and the amount is a lower bound (`≥`).
- Requests recorded with a non-standard rate (fast mode, US-only inference, batch, priority) are priced at the standard rate and marked as an inexact estimate.
- Not detectable and not included: contract pricing, subscriptions, cloud platforms, regional processing, background-request discounts, Codex 12-hour cache writes and subagents. When Codex reports no cache writes they are priced as ordinary input, which may be low.
- Override or add prices in the configuration: keys are model-name prefixes (longest match, before every other source), values are US dollars per million tokens, all five are required, and there are no tiers.

```json
{ "default_profile": { "token_prices": {
  "my-model": { "input": 1, "cache_read": 0.1, "cache_write_5m": 1.25, "cache_write_1h": 2, "output": 5 }
} } }
```

Besides the earlier fields, `--json` gives each member `cost_usd`, `cost_reasons` (array of codes), `cost_lower_bound`, `models` and `unpriced_models`, and the task `cost_usd`, `cost_lower_bound`, `prices_as_of` (date of the built-in table) and `custom_prices` (`true` when `token_prices` was actually used); when prices other than the built-in ones were used there are also `price_sources` (`builtin`, `custom`, `models.dev`) and `models_dev_date`. An amount that cannot be computed is `null`. Per-round data is in `handoffs.items[].usage`, `handoffs.design` and `handoffs.unattributed`, shaped `{tokens, cost_usd, cost_lower_bound, members:[{key, tokens, tokens_reason, cost_usd, cost_lower_bound}]}`, or `null` when there is none (also for a handoff that was not delivered or whose delivery time cannot be read). A member's `cost_lower_bound` is `true` when any of these holds: its usage is a lower bound (see above), Codex usage was derived from cumulative events (`cost_reasons` has `no_request_records`), or some model has no price. The task's `cost_lower_bound` is `true` when it is `true` for any member considered, or such a member's usage is missing altogether; members with neither a message in this task's ledger nor any usage (usually retired instances) are not considered. Cumulative increments in a Codex session with no per-request record of their own (for example a first part written by an older version) are counted as derived, also under `no_request_records`. When a transcript has lines that cannot be parsed, the amount is marked as a lower bound with `transcript_bad_lines`. In text output a model name that cannot be found in the records is shown as "unknown model".

If the configuration file is not valid JSON, or `token_prices` or `price_models` is invalid, `report` fails and names the configuration problem, and `clean` without `--force` keeps the task directory.

### History summaries

Before deleting a task directory, `clean` appends one line to `history.jsonl` in the state directory: period, handoff and follow-up execution handoff counts, request and review counts, evidence result counts, the strict judgment with its gap codes, and each member's tokens and cost, plus the optional `handoff_usage` (design, unattributed, and per round the request number, recipient and the same figures and reason codes as above). Each line also records which members sent or received messages in the task, the time ranges counted for members that did not get the whole period (an empty list for a member whose usage could not be read, whether or not tasks overlapped), and the names of tasks it could not split with; and whether no execution handoff was ever delivered. Each line stores: runtime, team ID, task name (chosen by the Owner, so it may carry a business name), the times and counts above, member keys, roles and engine names, usage and cost, the nakama version, the rules hash and the price date (plus the price sources and models.dev date when prices other than the built-in ones were used). It does not store titles, handoff versions, bodies, paths, session ids, evidence ids or error text. Evidence counts include only delivered reports (synchronous answers as before). A task with an empty or missing ledger gets no line.

`report --history` needs no running host. It lists each task's end time, outcome, rounds, failed reviews and cost, followed by the cost of each round where the task has per-round data (older lines have none and print as before), followed by the total cost and total cost ÷ passed tasks; both show `≥` when any task has no cost or only a lower bound. Passed means strict acceptance is satisfied, not exempted, and an execution handoff was delivered, with or without `--force`. Cleaning after a merge, a rebase or removing the worktree leaves the evidence no longer matching, so it needs `--force`; the summary then records that the gaps come only from the code having changed or the directory being unreadable while the latest evidence of every required item is a pass (`strict.snapshot_gaps_only`). Such a task is listed as "latest evidence all passed, but does not match the code at cleanup, or the directory is gone", counted separately as `passed_then_changed` in `--json` (`passed` does not include it), and total cost ÷ passed tasks counts both kinds and says how many are the latter. It does not guarantee that this evidence covers the same code, nor that the later changes were reviewed. Force-cleaned lines with gaps written before the upgrade lack the field and stay force-cleaned. Other tasks are listed separately and their cost still counts in the total. Amounts are the ones stored at cleanup and are not recomputed with newer prices. Tasks of one team with overlapping periods split the usage as described above; a pair is marked, and noted next to the total, only when they could not be split (including lines written by an older version). A team cannot be cleaned after `down`, so run `clean` first to keep its summaries.

### Findings

`report --team <id> --task <task_id> --findings` lists only facts recorded for the task, for the Owner to base improvement suggestions on before delivery; the program draws no conclusion and assigns no cause. It prints the list instead of the summary, reads only the ledger, report bodies and the rejection log, and neither reads transcripts nor snapshots the repository. Cross-team rows are ignored. Every entry carries a request number, except rejections by `send`, which give member, kind and count:

- **Results that did not pass**: fail / blocked evidence lines in any member's delivered reports and declarations (such as an Owner self-review); when the same item passed earlier, the latest such pass and whether the snapshot is the same. Answered reviews with no evidence line are listed separately as having no recorded result.
- **Blocked**: BLOCKED and CONTEXT_READY reports.
- **Follow-up execution handoffs**: those after each Worker's first (superseded, cancelled and never delivered ones excluded). Ones with fail / blocked evidence or a BLOCKED report since the previous execution handoff are listed with the most recent of those; the rest are only counted. Reports from this Worker, Advisors and the Owner count, other Workers' do not (`followups_after_failure` in history summaries uses the same rule).
- **Requests reported more than once**, and **same item and snapshot failing, then passing**.
- **Rejected by `send`**: the same member and kind at least twice; rejections before the last successfully written cleanup marker for a task with the same name are not counted; cleanups by 0.2.16 and earlier left no marker, so if the same team and task name are reused afterwards, their old rejections may still be counted.

Requests to an Advisor that have no `reviews`, were answered, and have no evidence line in any answer are listed separately with the request and answer numbers. The program cannot tell a forgotten `reviews` from a design check (which is normal), so they are not counted as findings; the `--json` field is `advisor_answers_without_reviews`.

The `result` of an Owner `self_review` declaration counts like an evidence line. "The same item" means the same id in the same Worker group; an Advisor's verdict belongs to the groups of the handoffs its request lists in `reviews` (a number without `/` refers to this task). A task that has message bodies but no ledger is reported as incomplete (`ledger_missing`).

Text shows at most 10 entries per category; `--json` (with its own `schema`) gives all. The list says it is incomplete while requests are open or when a record cannot be read.

When `send` rejects a message because of an invalid structured block (`evidence`, `acceptance`, `declaration`), an invalid `backfills`, or an inline declaration naming the wrong request (`self_ref`), it appends a line to `rejections.jsonl` in the state directory root: time, runtime, team, task, sender and recipient keys, kinds and version, with no title, body, path or error text. After `clean` deletes a task directory, it appends a cleanup marker (`"cleaned":true`) if the file exists, and earlier rejections no longer count for a task with that name. The file is mode 0600 and meant for local reading only; failing to write it does not affect `send`. Cross-team sends are not logged.

History summaries also record the number of follow-up execution handoffs (`followup_handoffs`) and how many of them followed an unpassed result, the numbers of repeated reports and fail-then-pass retries, rejections per kind (`send_rejections`; `null` when the rejection log cannot be read, unlike `{}` for none), and the repository identifier `repo` (a hash of the Git common directory path, equal across worktrees, `null` outside Git).

## Usage totals

`nakama usage [--json]` is a read-only summary of the current task of every registered team (the one with an unanswered request, otherwise the one whose newest request was issued last; re-delivery, reports and status updates do not count): handoffs, talks, tokens and cost, plus a total for today. It runs no strict check, writes no state or member record, and fetches no prices.

- Handoffs, tokens and cost match `report --json` for the same task: same periods, attribution and prices.
- **Talks** counts the messages a person sent to any member of the team, from the last ledger row of the team's previous task (or from team creation when there is none), so the message that states the requirement counts; what is said after a task ends and before the next one starts still belongs to the current task. Tool results, subagents, client commands and notifications, Nakama deliveries and init prompts, and long-task restore prompts do not count. Claude Code and Codex only.
- **Today** covers every team member session since local midnight (including disbanded teams, old sessions of retired instances and chat that belongs to no task), deduplicated by file and merged by message id. It is not the sum of the tasks.
- A value that cannot be read is `null` (`—` in the table), not 0. When only part could be read, a model has no price or an engine is unsupported, the value is a lower bound (`≥` in the table) and `reason` gives the code.

With `--json` the top level holds `schema: 1`, `as_of`, `today` and `teams[]` (`input`, `handoffs`, `talks`, `tokens`, `cost_usd`, `lower_bound`, `reason`, `members[]`).

## Changing roles mid-task

After a team is initialized you can add, remove or replace Workers / Advisors, including a stuck one. The Owner cannot be replaced. A team holds one Owner, 1–4 Workers and 0–4 Advisors (default: 1 Worker, plus 1 Advisor when the Advisor engine is not `none`, otherwise no Advisor); these limits apply to members at the same time, not to instance numbers. When a kind has more than one member, `swap` and `drop` require `--instance N`. New panes are always split inside the anchor's own tab; if that cannot be verified the operation stops, and no tab or window is created.

- **Entry point**: press `prefix+u` in the anchor or any role pane to open the panel, then `m`; for an existing team it shows a management menu (`i` continue an unfinished team or resend a pending `[TEAM_UPDATE]`, `a` add an Advisor, `n` add a Worker, `x` remove an Advisor, `r` remove a Worker (never the last one), `v` replace an Advisor, `w` replace a Worker, `c` clean task directories; when a kind has several members you type a member key such as `W2`, while the CLI `--instance` takes the number, e.g. `2`). Pick the engine and confirm. Invalid input is explained and asked again, and Ctrl-C cancels at any prompt. The menu has its own title (`nakama: manage team <id>`) and operation hint, so it never reads as creating a new team. Inside the overlay every error, including Herdr's own, is printed with the rest of the output, so the reason stays on screen until you press Enter. The CLI equivalents are `nakama add / drop / swap --team <id>`.
- **Rebind and disband**: the same menu shows `b` (rebind) only when the anchor or a member looks like a rebind candidate (after a restart, or after a session change at runtime) or a rebind plan is unfinished, and always shows `d` (disband). See "Restoring teams after a computer or Herdr restart" and "Disbanding a team".
- **Closed anchor pane**: after a team is built, the anchor is only the lookup entry and a split base. Once the anchor pane is closed (`pane get` reports `pane_not_found`), `add` / `swap` / `drop` / `init` still run, with a one-line notice, as long as at least one initialized member exists and every initialized member still matches its recorded identity; a Worker with no earlier member of its kind is split down from the Owner instead. `status` shows the anchor as `binding=closed`, and the management menu says so on entry. If a member's identity changed (for example after a Herdr restart) the operation is refused with a hint to run `rebind --preflight` first; an anchor pane that exists but whose terminal or identity differs is still refused as before.

### When new members can start

- **Two steps**: `add` / `swap` only create the pane and launch the new instance. After checking its model and permissions, press `prefix+i`: `init` initializes the new role, then delivers one `[TEAM_UPDATE]` (the latest mapping plus that role's new division of work) to each other role on the team. `drop` has no new instance and delivers right away.
- **Only idle roles are notified**: `[TEAM_UPDATE]` goes only to roles whose identity verifies and that are idle/done. A busy or dialog-blocked role keeps a pending flag (`status` shows `team_update=pending`); press `prefix+i` again once it is idle. Such a deferral is a warning, not an error: `drop` and `init` still exit 0 and print a hint to re-run `init`. A real failure (identity drift, or an unknown delivery result) still exits non-zero. A pending `[TEAM_UPDATE]` does not hold `phase` back: once every member is initialized the team is `initialized`, but the handoff waits until the pending updates have been delivered. If `init` or `drop` defers only because a peer is busy and every pending member's engine has a reliable idle state, it starts `init --wait-idle 30m` in the background: it waits outside the team lock for those members to go idle, then runs the normal init (identity checks and gates unchanged). UNKNOWN, uninitialized or stale members, or a timeout end it without retry. If an engine is unreliable or the wait times out, press `prefix+i` again by hand.
- **Old instances**: a replaced or removed instance is recorded under `retired` in the state. Its pane is not closed or renamed and receives no further input from the plugin. Before replacing a Worker, make sure the old one has stopped writing, then deal with that pane yourself.
- **Instance numbers are never reused**: new instances are `W2`, `A2`…, named `<prefix>_execute2`, `<prefix>_advisor2`…; the first instance keeps the original name.
- **Preconditions**: the team is `initialized`, or `launched` and either every member is initialized, identity-frozen and not stale, or no member has been initialized yet (a team created but not yet initialized accepts `add` / `swap`; a partly initialized team does not). `drop` also accepts a `launched` team with unstable members so a failed new member can be removed, has no unconfirmed side effect and no unfinished rebind, and the hashes of `protocol.md` and the context file are unchanged.
- **Recovery**: if a change fails midway the team stays at `phase=changing` and `init` refuses; check, then rerun the same command or `up` to finish it.

## Task directory and cleanup

Herdr stores each team's tasks in `<project dir>/.nakama/<team id>/`. Rex and Orca use `.nakama-rex` and `.nakama-orca` respectively. Nakama records the path in the team state and each member's initialization prompt. The `*` in `.nakama/.gitignore` keeps these records out of `git status` and diffs by default.

- **Purpose**: every message between members is one file here. `nakama send` creates the `<task_id>/` subdirectory on first use and writes each message as `<member key>-<sequence>.md` (for example `O1-000.md`, `W1-003.md`) — the message header and correlation fields first, then the full body — plus a `ledger.jsonl` that records every delivery attempt; delivery rows written by this version carry `wait_ms` (milliseconds waited for the recipient before delivery, excluding the prompt itself); rows written before the upgrade have no such field. Message files are never modified afterwards. A role that joins or is replaced mid-task reads the latest handoff from here. See "Messages between members" and the [shared protocol](../prompts/en/protocol.md).
- **Lost directory**: if the recorded task directory is deleted, `status` prints `task_dir=<path> missing` (or `not_dir` when the path exists but is not a real directory) with a WARN, and `send` fails saying the ledger and bodies cannot be recovered. `init` recreates an empty directory (and `.gitignore`) when the path is missing and continues with a new `task_id`; old reqs cannot be read back. A symlink or file in its place is reported and left untouched. Never `rm` the task directory of any active team; use `clean` only.

### Before you delete task records

The Owner reports the directory at delivery and waits for explicit permission to delete it. Check with the Owner that all requests have settled. Nakama cannot detect writes between its final ledger comparison and deletion.

1. Press `c` in the management menu or run `nakama clean` to list task directories with file counts, sizes and modification times.
2. Choose by number and confirm (if any number is invalid, the whole line is asked again), or pass `--team <id> --task <task_id>` or `--all`. Non-interactive runs also require `--yes`.
3. Before deletion, `clean` checks each task using the rules of `accept --strict` (ACC-38). It keeps tasks with gaps, lists the gaps and exits nonzero. Scripts that only pass `--yes` may now fail. Run `accept --strict`, supply missing handoffs or request reviews, then retry. A task whose ledger is lost (missing, empty or only whitespace) while message bodies remain is also kept: restore the ledger, or add `--force` to delete it; the same applies after a deletion that failed halfway and left only bodies.

**History summary.** Before deleting, `clean` writes the summary line (see "History summaries"). If it cannot be built or written, that task directory is kept and the next one is processed; with `--force` a warning is printed and it is deleted.

**What blocks deletion?** By default, cleanup stops if any Worker or Advisor, including retired instances, is working, blocked or in an unknown state. Cleanup only deletes direct subdirectories of the recorded task directory and never follows symlinks.

**Use `--force` only if you accept the risk of deleting unverified work.** It lists gaps, skips the busy-member check and deletes the records. Confirmation, locking and directory checks still apply. Forced deletion does not count as acceptance.

**Legacy exception.** Even without `--force`, cleanup prints a warning and deletes a legacy task when all these conditions hold.

- The team has no rule snapshot and an empty `RulesSHA256`, or its verified Owner rules lack `--strict`.
- Every actual execution handoff lacks an index block.
- The ledger is readable and contains no malformed lines.
- The only gaps are `no_index` or `handoff_without_block`.

This exception never applies to new teams, unreadable snapshots or broken ledgers. Older teams without task directories still send message bodies inline.

## Messages between members

Roles deliver every business message with `nakama send` instead of a hand-written `herdr agent prompt`; the exact command line, with the state directory and team id filled in, is part of each role's init prompt.

- **What one send does**: it allocates the request number `<task_id>/<member key>-<sequence>`, one above the highest sequence this member has used in the task directory or the ledger (undelivered numbers and ones still readable on a bad ledger line count), so deleting a body never reuses its number; it refuses to send when the ledger or the task directory cannot be read, or when the sequence has reached its limit. It then writes the message file, verifies the recipient's frozen identity, and delivers a prompt that holds only the header, the correlation fields and `file=<path>`. `--reply sync` waits up to 120 seconds and then prints the recipient's latest output.
- **Size limits**: a body over 16KB prints a hint to pass paths instead; a body over 64KB is refused, and so is a message header (title plus all `--set` fields) over 2KB. Both are checked before a request number is allocated, so no message file or ledger line is left behind. The `--reply sync` read-back keeps only the last 16KB and prints the command that reads it in full.

### Resuming a request

- **Resume guard**: a resume control (`resumes` without `status`) is refused while the pause/block event it points to is still `NOT_SENT`; this is checked before a request number is allocated, so no file or ledger line is left. End the turn and send the resume after that event is notified. For an `UNKNOWN` event it only warns: check with `herdr agent read` (on Rex or Orca, the command the warning prints) whether it arrived, then it proceeds.
- **Resume field autofill**: once a resume control is consumed, a later report that omits `resume_req` and `resumes` gets them filled in by `send` from the ledger. An explicit value that differs is refused without writing a message. When the original request is not waiting on a consumed resume, nothing is filled and nothing is refused.
- **Report naming the resume control**: when `--responds-to` names a resume control that is the original request's current consumed resume, `send` changes it to the original request, fills `resume_req` and `resumes`, and prints one line saying so. It refuses without writing a message, naming the original request, when the control is stale or its delivery unconfirmed, the request is settled or cancelled, or the version or direction does not match. To decline a resume, send an ordinary message without `--status`.
- **Original number after a blocked resume**: when you delivered a hook-blocked resume control by pressing Enter in the recipient's pane, `send` records it before the report so that the report counts. If delivery cannot be proven, or more than one control qualifies, nothing is recorded; the report is still registered with a warning to check that resume message. After a `replaces` swaps out a resume that already took effect, naming either control is refused and the message says how to report with the original number.

### Busy recipients and delivery status

- **When the recipient is not available**: only an idle/done recipient receives input. A working recipient is waited on once for at most 60 seconds; if it is still working, blocked or unknown, or its identity drifted, nothing is sent, the command prints `delivery=NOT_SENT` and exits non-zero. The message and its number stay on disk, and `--resend <req>` delivers the same message later; or run `--resend <req> --wait-idle <duration>` (1s–60m) in the background (time spent while the recipient waits for the user, `awaiting_user`, does not use up the duration and is capped at 24 hours in total): it waits outside any lock for the recipient to become idle (polling the compaction lock while the recipient is in a long-task compaction window), re-delivers only a message whose last result is still `NOT_SENT`, exits once it finds the message delivered, and stops on an unknown result. Background re-delivery trusts only the recipient and sender identities frozen in the ledger at the first send, and before submitting it checks that neither the request nor its linked execution request was cancelled, replaced or invalidated; engines whose idle state is unreliable (Pi, Qoder, agy) refuse it. The first send, explicit re-deliveries and background re-deliveries of the same request number are serialized by a request attempt lock (kept in the plugin state directory), so a background re-delivery started while the first send is still waiting never delivers twice. If the sender itself has only its session ID drifted (pane, terminal and name unchanged), a new message is still registered as `NOT_SENT` with `note=sender_identity_drift` and the observed identity as `sender`, nothing is delivered, and the command exits non-zero; run `rebind --team <id> --preflight`, rebind, then `send --resend <req>` in that pane. `--resend` and `--wait-idle` (including relaying by another member) are refused for this message before the rebind, with one exception: if the session ID reported at registration is verifiably without any native Codex record while the frozen session has exactly one, the original sender may, once their identity verifies, check the body and run `send --resend <req>` in their own pane (no relaying, no `--to`, no background re-delivery; if the recipient is busy, run it again later; this holds whatever the last result was, but after an unknown result check first whether it arrived). Only Herdr teams register and notify this: on Rex and Orca teams a sender that fails verification gets an error and exit, and nothing is registered. **Misreported Codex session ID**: Codex internal threads can make the pane report a session ID that has no record. The sender is then let through on the frozen session, with a warning on stderr, only when all of these hold: a Codex member whose session ID alone differs, the command runs in that member's own pane (`--from` alone does not count), `CODEX_THREAD_ID` equals the frozen session, the reported session has no native record (archived and compressed ones count) while the frozen one has exactly one, and every record directory is readable. Anything that cannot be checked is treated as drift. When the recipient is busy and its engine's idle state is reliable, `send` already starts background re-delivery (`--resend <req> --wait-idle 30m`); a manual one is needed only when no re-delivery was started.
- **Blocked by a hook**: the `UserPromptSubmit` hook of a `cc` or `ccenv` recipient can reject input after processing appears to start. After a successful send Nakama reads the recipient's session record to confirm, waiting at most 30 seconds; a rejection is recorded as `delivery=NOT_SENT` (`hook_blocked`) and is never resent automatically. Claude puts the rejected text back into the input box: check the reason in the recipient's pane and press Enter there to deliver it, or clear the box (Ctrl-U) and `--resend <req>` from the sender's pane. After a delivery by Enter, `--resend` only records it and submits nothing again, and it is also recorded when the recipient reports back. A rejection that appears after those 30 seconds leaves the ledger unchanged and is only reported by `status` and `attention`, and no longer once the request was replaced, cancelled or answered. Nothing is reported while a resend is in progress. When the record cannot be read the message stays `SENT`; Codex and other engines, and Orca teams, are not checked.
- **Delivery gate**: before any input is submitted to a role (business messages, initialization, `[TEAM_UPDATE]`), the sender takes the input lock of that role's identity, `${XDG_STATE_HOME:-~/.local/state}/long-task/compactions/input/<digest>.lock` (flock), and re-checks identity, status and long-task's compaction lock inside it; long-task creates its compaction lock under the same lock, so "start compacting" and "submit input" never interleave. A recipient in a compaction window gives `NOT_SENT` with reason `compacting`; an unreadable compaction state gives `compaction_state_unreadable`; a lock held too long gives `input_busy`. When the recipient's context reading is at 90% or more and no native auto-compaction is in effect, new requests are not delivered (`context_full`); reports and control messages such as resumes and cancellations are delivered as usual. For a Claude Code recipient whose conversation has moved into a background job, both this reading and the delivered input follow the job session: input sent to the pane is written into that job's transcript. A Claude Code recipient sitting on a dialog that waits for the user (a question, a permission or folder-trust prompt) gives `awaiting_user`; nothing is sent and the dialog is never answered. A draft, a scrolled viewport or an unrecognized editor gives `input_draft_or_unknown`. Finish editing and return to the bottom before retrying. When the caller's own pane is the recipient (for example `init` run in the foreground from a Worker's pane), that pane never goes idle while nakama runs, so delivery is refused; the error then also suggests running `nakama init --team <id>` from another pane or in the background: `herdr agent wait <role> --until idle --until done && nakama init --team <id>`. Herdr 0.9.5 reads the screen and submits in separate calls, so typing during submission can still race.
- **Delivery states**: `SENT`; `NOT_SENT`; `UNKNOWN` (the prompt command failed in a way that cannot prove whether the input arrived — check with `herdr agent read` (on Rex or Orca, the command in the hint) before resending); and `SYNC` (`--no-deliver`: a synchronous answer that is recorded but not prompted back). A delivery is recorded as `UNKNOWN` before the prompt is sent, so a killed process never leaves a possibly delivered message marked as unsent.
- **General forwarding**: `--resend <req> --to <member>` run by a member other than the author forwards the message unchanged and adds `relayed_by` to the header. Workers do not use this as a Worker → Advisor → Owner relay strategy.

### Senders and outstanding requests

- **Sender**: the member whose pane is `HERDR_PANE_ID`. `--from` is only needed where that variable is missing, and must agree with it otherwise.
- **`status`**: for each task that has a ledger it prints the message count and the open items — requests with no `DONE` answer yet (`WAITING`, `BLOCKED`, `PAUSED`) and messages whose last delivery is `NOT_SENT` or `UNKNOWN`. The view is derived from the ledger; whether a request is settled is still decided by the roles under the protocol. Each undelivered message is followed by a hint naming the member who can resend it and the `--resend` command. Both `NOT_SENT` and `UNKNOWN` hints first ask you to confirm the original `send` has ended and rerun `status`; if it is still `UNKNOWN`, check with `herdr agent read` (on Rex or Orca, the command in the hint) before resending. If the recipient is not initialized, the hint asks for `init` and then a rerun of `status`; if its identity needs checking (stale or missing), the Owner handles it. If the resending member or the recipient is no longer on the roster, no command is given. A `WAITING` request whose recipient has a `candidate` binding (shown as `binding=` in `status`) also gets a hint under its row, because the recipient's report would be rejected by the sender side; the hint is not counted in `open` and points to `rebind --team <id> --preflight`. A report answers a request when its `handoff` equals the request's; a request without `handoff` is not version-filtered. The hints only suggest and never resend.
- **Cross-team messages (Owner ↔ Owner)**: an Owner can send `--to-team <team>` to the Owner of another team in the same repository (the same git common directory; unknown or non-git paths are refused), and the recipient team's Owner must already be initialized with a frozen identity. Only information is synced: the message grants no write, approval or deployment rights, and Workers and Advisors cannot use it. A request takes `--reply async`; a reply takes `--responds-to <req>` with `--status DONE|BLOCKED`, and is accepted only when the replier's inbox holds a matching inbound async request. The sender's ledger records the recipient as `<team>:O1`; the recipient's `.inbox/` in its task directory keeps the inbound row (`From=<team>:O1`) and a copy of the body, and rows are keyed by (From, Req). Delivery, `--resend` and `--wait-idle` follow the same rules as in-team messages, except that a cross-team message can only be re-delivered from the original sender's own pane (`--from`, `--to` and a different sender are refused). A recipient whose team is no longer a same-repository team, or whose identity changed while waiting, is not delivered to. Only requests carry the reply hint. A delivered `BLOCKED` reply shows the request as `BLOCKED`; it settles only when a `DONE` reply is delivered later. Writes are ordered: an in-flight row is written to the recipient's inbox before submission, and if that write fails nothing is submitted and the sender records `NOT_SENT`. The terminal rows follow the submission; the sender's terminal row is authoritative, and if the recipient's terminal row cannot be written only a warning is printed. Recording a delivery made by Enter follows the same order; if the sender already shows `SENT` (`pane_submitted`) but the inbox did not catch up, `--resend` from the original sender only writes the inbox and submits nothing. The warning for a failed final inbox row says so. In the opposite case (the sender still shows the hook-blocked `NOT_SENT`, the inbox row is still in flight and a submission by the user cannot be proven), `--resend` submits nothing and exits non-zero; check the recipient pane by hand. `status` lists an inbox row whose last write was still in flight as `UNRECONCILED <from> <req>`, counted apart from `open`. `status` on the sender shows the request as `WAITING` until a `BLOCKED` or `DONE` reply is delivered, and as settled only after `DONE`; the recipient's `status` shows `inbox: inbound=<n> open=<m>`. `status --repo [--team <id>]` lists every team in the same repository, one line each, and reports an unreadable state file on stderr without stopping the list. When the inbox ledger has lines that cannot be parsed or lack `req`, or the ledger cannot be read, `status` says after the `inbox:` line, and `status --repo` says under that team (closed teams included), that cross-team request states may be wrong, with the number of bad lines and the first line number (or just that it cannot be read) and without their text; request states are still derived from the valid lines only. The `status --repo` shown to a Worker or Advisor carries no such notice.
- **No lock**: `send` only reads team state and does not take the team lock. Request numbers are allocated with an exclusive hard link, so an interrupted `send` cannot leave a stale lock that blocks the team.
- **Without a task directory** (the `.nakama` path is a symlink): `send` refuses, and roles fall back to inlining bodies as the protocol describes.
- **focus (trial)**: `send --set focus=<value>` attaches domain focus points to a request (e.g. `security`, `ui-a11y`). Only the Owner sets it; it does not change roles, write scope or authorization. The body must carry a "Focus points" section with 3–5 concrete terms in total, each with a verifiable behavior, a threshold (where one exists) and an acceptance method; vague words such as "more usable" are not allowed. The approach follows [product-words](https://github.com/sorrycc/product-words) (CC-BY-4.0); it is credited here only, and its word list is not copied. During the trial, its wording or mechanism may change based on feedback from real tasks.

- **Block preflight**: before a message is written to the ledger, `send` validates the `nakama-evidence`, `nakama-acceptance` and `nakama-declaration` blocks in its body with the rules `accept` uses. It also requires an evidence line with `env` `local` or `review` to carry a complete `snapshot` object, a `result=pass` line to have a non-empty `check`, and a control message (one with `resumes` or `execution_request`) to carry no acceptance block. A malformed body is rejected with one line per problem (block type, file:line, reason): nothing is delivered, and no task directory or ledger row is created. It also rejects, in a report sent with `--status`, an evidence line that stands outside every code fence (it would not be recorded; cross-team messages are not checked), and a declaration whose `handoff`, `target` or `evidence` is not a suitable request ID in this task's ledger (`handoff` takes the request ID of the handoff, such as `op/O1-022`, not its version; `evidence` takes one request ID). `--resend` is not checked again. A new execution handoff whose body has no `nakama-acceptance` block is still sent; `send` prints one warning on stderr: once the handoff is delivered, `accept --strict` reports `handoff_without_block` unless an index is backfilled. It gives the request number and how (after delivery, the index block plus `--set backfills=<req>` in the next handoff to the same Worker, or a handoff of its own when none follows; when reassigning to another Worker, as `accept --strict` suggests). A newly sent review request is also checked: when the task has an execution handoff with index items and a `reviews` entry cannot carry review evidence (a report number, a number not in the ledger, or no usable entry at all, where an old handoff with a superseded index is not usable), one stderr line names it and what to list instead. It only warns: delivery, the ledger and the exit code are unchanged, it does not check that `reviews` is complete, and `--resend` does not warn.
- **Stalled hint**: `status` appends `stalled=<N>m` to a Worker or Advisor row and prints a WARN on stderr when the member is idle (its engine reports idle reliably, and it is not inside a compaction window) and an unanswered request was delivered to it. The clock starts at the later of the transcript's modification time and the request's delivery (or the consumed resume control), so a fresh request is not reported. Nothing is delivered automatically; resend `CONTEXT_RESUME` or ask for progress.

## Code snapshot

`nakama snapshot --repo <path> --base <rev> (--paths p1,p2 | --all)` prints one JSON line. It is read-only: it writes no file, and `git` runs against a temporary copy of the index (modification time preserved), because `git diff` may refresh and rewrite the real one; the copy is deleted afterwards. `--repo` must be the root of a Git worktree; exactly one of `--paths` (comma-separated, relative to the root) and `--all` is required. `--paths '*'` means the same as `--all`; `*` mixed with other paths is passed to Git as written.

`nakama evidence --id <id> --result pass|fail|blocked|not_run --check <text> --env <env> [--repo <path> --base <rev> (--paths p1,p2 | --all)] [--artifact <path>]` prints one evidence JSON line for an `nakama-evidence` block. It is read-only. `local` and `review` lines (and any line given `--repo`) take the snapshot from the same code as `snapshot`; `--artifact` records the file's sha256 (a relative path is resolved against the current directory). `ci` must name its run as `ci:<run>`. The line is self-checked with the rules `send` applies, so the output can be pasted into a block as is.

- `repo`: the real absolute path; `base` and `head`: the full SHAs of `<rev>` and of `HEAD`; `paths`: the given list, or `"*"` with `--all`.
- `patch_sha256`: the sha256 of the stdout of `git diff --binary --full-index <base> -- <paths>` (no pathspec with `--all`), streamed. It covers staged and unstaged changes relative to `base`. With default Git configuration the result is byte-identical to `git diff --binary --full-index <base> -- <paths>`; the command additionally passes `--no-color --no-ext-diff --no-textconv` so that color, external-diff and textconv settings cannot change it. Clean filters such as LFS still run.
- `untracked`: every untracked file (sorted by path) with its sha256: file content for a regular file, the `readlink` target string for a symlink (not followed); any other file type is an error.
- Files ignored by `.gitignore`, including the `.nakama/` task directory, are not counted. A failing `git` call, an unresolvable `base` or a non-worktree `--repo` exits non-zero.

Committing files that were untracked when the evidence was taken, without changing them, keeps the evidence matching: `accept` removes them from a copy of the index and compares again, leaving the real index and working tree untouched. Any other content change is still stale. Snapshots record neither permissions nor file types, so a permission-only change, or a symlink replaced by a regular file whose content equals its target, is not detected here; a same-content file that is only `git add`ed and not committed also counts as unchanged.

It is only a fingerprint that proves "the code has not changed" between two points; it says nothing about whether the change is acceptable.

## Acceptance view

Run `nakama accept --team <id> --task <task_id>` to read the report. Add `--strict` to check for outstanding gaps before delivery.

| Mode | Output and exit status |
| --- | --- |
| Ordinary | Without an index, prints “No acceptance index is enabled for this task.” With an index, lists results and summaries by group and ends with “The final verdict is Owner's.” A generated report returns 0 even for failed, blocked or unknown items and incomplete indexes. |
| `--strict` | Appends strict checks to the ordinary report. Returns 0 only if no gaps remain. Otherwise it returns nonzero and suggests a remedy for each gap. |

The report matches the handoff's `nakama-acceptance` index to `nakama-evidence` in delivered reports. Each item has a result (`pass`, `fail`, `not_run`, `blocked` or missing evidence) and validity (`match`, `stale`, `unknown` or `external`). The report never prints `ACCEPTED`. For gap codes including `effective_failure`, `no_valid_pass`, `request_open` and `waiver_unconfirmed`, see ACC-37 in `spec/v1/08-acceptance.md`.


### Matching evidence to requirements

- Index line (JSON Lines in the handoff): `{"id":"gate","required":true,"via":"local|ci|browser|manual|review","scope":{"repo":"<absolute worktree root>","base":"<rev>","paths":["cmd/nakama"]|"*"},"ref":"<clause>"}`. A malformed line, a duplicate `id` or an unclosed block is reported with `file:line` and marks the index incomplete; the readable items are still judged.
- Evidence line (JSON Lines in a report): `{"id":"gate","result":"pass","check":"go test ./...","env":"local","artifact":"<path>","artifact_sha256":"<hex>","snapshot":<output of nakama snapshot, unchanged>}`. `env` is `local`, `ci:<run>`, `browser[:x]`, `manual[:x]`, or `review[:x]`; `via` is the part before the colon. A local result cannot fill a browser item.
- Only a report that answers a qualifying handoff from the Owner to a Worker counts (async, carrying `handoff`, delivered); an index block in a handoff to an Advisor has no effect. Preheat requests and requests without `handoff` provide no index and cannot fill it. Without an Advisor in the team, `review` items stay missing evidence for the Owner to decide. In an ordinary report this only shows missing evidence and does not change the exit code; `--strict` appends the gaps as failures, and a qualifying reviewer=owner self-review can satisfy those items (see ACC-37). Advisor evidence fills only `via=review` items, through a review request that names the reviewed execution with `--set reviews=<req>`. When an index block is replaced, earlier evidence stays in the history as superseded.
- `local` and `review` items are `match` only when the recorded snapshot still matches the current code: the same repository, base, paths, `patch_sha256` and untracked hashes. `ci`, `browser` and `manual` items are `external`, with a note when the snapshot still matches. A snapshot that changes while the view is being computed turns all snapshot-based items into `unknown`. An unreadable code directory or base is treated the same way, but is reported as unreadable rather than changed; the remedy is to restore the directory, check permissions and the base, and check again (the gap code stays `moved_during_check`).
- A report whose body exceeds the 64 KiB message limit cannot be sent. Its evidence is therefore missing, not truncated, and the item shows as missing evidence.

The command does not write the ledger or the task directory, run the `check` commands or deliver messages. Running it twice on the same task gives the same output. The rules are in `spec/v1/08-acceptance.md`.
The index block may also carry `reviewer` (`advisor|owner`, review items only, default `advisor`) and `waiver` (`A|B|no-code`, review items only, with a non-blank `waiver_reason`). A handoff body may carry an inline `nakama-declaration` block, which accepts only `change`; a declaration message is a plain Owner-to-Worker message without `handoff`, `reply` or `status`. The output and exit status of `accept` are unchanged. Requirement-lineage gaps (such as a missing index block or an undeclared change to a required item, `undeclared_change`) are reported by `accept --strict`; the rules are in ACC-26 onward of `spec/v1/08-acceptance.md`. To backfill an older block-less execution handoff, send a new handoff with `--set backfills=<old req>`. When the work moves to another Worker, that Worker's new handoff may backfill the original Worker's block-less handoff: set `--set replaces=<original request>` and `--set backfills=<original request>` together; `replaces` must include the original Worker's last handoff, and backfilling never approves old passes. Requirements added by a change that was not approved are kept too: restoring the old item is not enough, and dropping the additions needs a `change` declaration. Because the ledger is append-only, `send` rejects what would be hard to fix afterwards: an index block with no valid item; an inline `change` whose hand-written request number is not the one this handoff gets (omit `target` to mean this handoff); and `backfills` that do not hold (not on a handoff with a valid index, or a target that cannot be backfilled).

To move work to another Worker, send that Worker a handoff with `--set replaces=<original request>` whose index covers the original required items. `accept --strict` then asks the new Worker for them. An item that is missing or weaker stays with the original Worker as `undeclared_change` until a `change` declaration (sent to the new Worker, or inline in the new handoff) approves it; a different repository path or base counts as a change. Cancelling without a successor keeps the requirements. `replaces` and `cancels` accept a comma-separated list of requests; a `cancels` list with more than one request applies only to the requests sent to the same member as the cancel message. Messages sent to another team do not take part in the check. When a declaration did not take effect, the gap it was meant to close names it and says why.

A rework handoff carries `--set rework=<which rework>` (a fix after a failed review or failed acceptance; the same number for one batch sent to several Workers; not for backfills, added evidence or new requirements). Only the current number or the next one is accepted; other values are rejected. After the Owner sends an execution handoff or a review request with `reviews`, `send` appends a status line to its output; a `DONE`/`BLOCKED` report answering either of them carries the same line in the prompt delivered to the Owner. The line is derived from the ledger (first implementation or rework number, failed review count, current review state) and leaves "This round", "Next" and "Needed from you" to the Owner. It is omitted when it cannot be worked out reliably (several reviews at once, a review without evidence, a self-review declaration, a handoff without `rework` after a failed review when the ledger cannot confirm that the failure was dealt with, and so on). Dealt with means: before that handoff, a reviewed Worker has received a rework handoff, and every rework handoff after the failure has been reviewed again with a pass or a fail (a fail has to be dealt with in turn), and each review item that did not pass (the same item in the same repository) has since passed in a review requested after the failure. A part left unfixed within one item cannot be seen from the ledger if the re-review misses it. The ledger cannot tell a failed acceptance with a forgotten `rework` from a new requirement, so once dealt with it counts as a new requirement and the rework number does not go up. It is also omitted for older teams whose rule snapshot lacks `--set rework=`.

Following the remedy printed after a gap clears that gap, and there may be a next step: run `accept --strict` again and follow the new remedy. The common cases:

- A later pass does not override an earlier failure. If the request is closed, report on the same request again with `--set replaces=<failed reports>`; the original report becomes invalid as a whole, so report every item in it again, along with the items in the reports made after resuming from it, which become invalid too. While the request is still waiting, paused or blocked, resume and close it first, without `replaces`. For a failure from a review, send a new review request with `replaces=<original review request>`; every review item in the original answer needs a new verdict. A new handoff with the full index to the Worker also works.
- A review request answered without evidence: have the same Advisor answer that request with review evidence, or send a new review request with `replaces=<that request>`.
- A retired Worker: have another Worker take over with a new handoff using the `replaces` and `backfills` in the remedy, carrying all required items of both; write the `change` declarations the remedy lists inline in that handoff.

Records broken by older versions cannot be cleared by any message; the remedy says so, and the Owner checks them.

## Disbanding a team

`nakama down --team <id>` (or `d` in the management menu) moves the team's state file to `$HERDR_PLUGIN_STATE_DIR/archive/<id>.json`. The anchor pane can then host a new team, and `init` / `send` / `rebind` / `status` no longer see the old one.

- No pane is closed or renamed and no input is sent to any member; the command then lists the member panes left for you to deal with: panes confirmed closed are not listed, and those it cannot check within 5 seconds (and unverifiable Orca panes) are shown as unknown. A failed query never affects the disband.
- An empty task directory is removed; one that holds messages is kept and its path is printed.
- It asks for confirmation, and a non-interactive run needs `--yes`. `--team` is required and is never inferred from the pane.
- It also works when the state file no longer passes validation — the case that would otherwise keep the anchor occupied.

## Settling an unconfirmed delivery

When `init` or a `[TEAM_UPDATE]` ends with an unknown result (for example `agent_prompt_stalled`), the team stops and nothing is resent. Look at the pane, then tell the plugin what you saw: `nakama resolve --team <id> --delivered` records the role as initialized (after verifying its identity again) or the update as delivered; `--not-delivered` clears the mark so that the next `init` sends it again. `status` prints this hint whenever it applies.

- It covers the `prompt`, `team_update` and `rename` steps only. An unknown `split` or launch involves pane and process ownership and is not guessed at: disband with `down` and create a new team.
- `--not-delivered` is refused when a role recorded with an empty session now reports one: Codex and agy create their session on the first input, so that is evidence the prompt arrived.
- A failed identity capture after launch needs no `resolve`: capture is read-only, so the next `up` / `init` simply tries it again, and `up` then launches the members that were not started yet.

## State and safety

- State: `$HERDR_PLUGIN_STATE_DIR/teams/<safe-id>.json` (default: `${XDG_STATE_HOME:-$HOME/.local/state}/herdr/plugins/forsakesoul.nakama` if that directory exists, otherwise `${XDG_STATE_HOME:-$HOME/.local/state}/nakama`); directory 0700, files 0600, atomic replace via a temp file in the same directory + `os.Rename`; JSON is only parsed, never executed; missing required fields / null are always invalid — Go zero values never pass as valid.
- Locks: `mkdir` locks (not flock: auto-release on process exit would break "stale locks are never taken over"). Lock order is fixed anchor → team; a new team holds the team lock before publishing discoverable state until the transaction ends, and every write to an existing team uses the same team lock. **Stale locks are never taken over automatically** — it errors and asks for manual inspection. State and pending are re-read inside the lock before deciding; only the exact paths acquired by this process are released.
- Instance identity: after each role launches / is verified, `terminal|pane|kind|session` is persisted; before `init` / re-entry / `rename` / `prompt` it is re-checked with `agent get`, and a missing or drifted pane/identity field → refuse. Identity comparison has a single implementation comparing terminal/pane/kind/session in full (empty ↔ non-empty session also counts as drift). For manual launchers (`cc`/`ccenv`/`pi`), before `rename` the pane's current instance must match the launch observation — later occupants are never renamed; after `rename` the full fingerprint is checked again against the same baseline (launch observation or frozen identity), and only then is it frozen and prompting allowed (`rename` cannot be undone; on drift the one `rename` already done remains).
- Side-effect ordering: `pending` is written before every `split`/`pane run`/`rename`/`prompt` and updated afterwards; a successful `split` persists the pane immediately. Re-entry verifies first; `UNKNOWN` stops without resending. Only "`agent_pane_busy` before launch" has bounded retries.

### Authorization at startup

- Initialization that hit `agent_prompt_stalled` is marked "delivered, unconfirmed", and `status` points you to a manual `get/read`. `timeout` counts as delivered (the peer is still processing) and init continues with the remaining roles.
- During launch capture, every observation (including the first) that is `blocked` (authorization/trust dialog) or `unknown` is re-observed within the same wait budget until it leaves those states, then frozen; `start` returning `agent_not_ready` (name reserved) enters the same wait. The budget is `NAKAMA_START_WAIT_SECONDS` per capture (default 600 s) and is not reset by switching between `unknown`/`blocked`; a timeout is treated as a launch failure and reported as an authorization-wait timeout. While waiting it only observes and never sends input; each role is notified once. cc/ccenv/pi waiting time does not count toward the `NAKAMA_START_POLL_TRIES` session polling window.
- When `init`'s `prompt` returns `agent_blocked`, the input was not sent: pending is cleared and it exits non-zero; handle the dialog and press `prefix+i` (or run `init`) again. This is not UNKNOWN.
- For manual launchers (cc/ccenv/pi) the session is reported by a SessionStart hook only after the process is recognized: the launch observation waits for the session within the same bounded polling (`NAKAMA_START_POLL_TRIES`) before persisting, so the first freeze does not treat empty → non-empty as drift; if it is never reported it is recorded as empty.
- Roles frozen with an empty session (codex and agy report their session only after the first prompt): on `init` re-entry, an observed non-empty session may be filled into the identity one-way (terminal/pane/kind must be identical); any later change is drift. This exception applies only to re-entering roles that are inited and not stale; stale roles are never cleared automatically and need manual handling (`up` a new team). Known limit: replacement by a new instance in the same terminal with the same kind before the fill-in cannot be distinguished.

### Interruptions and retries

- After SIGHUP/SIGINT/SIGTERM, the one Herdr operation that already passed the dispatch checkpoint completes and is persisted, and no new side effect starts; the command exits non-zero and locks are released on the normal exit path. SIGKILL cannot be handled; stale locks fail closed per "never taken over" and must be removed after manual inspection.
- `up` re-entry checks the protocol/context hash only on the `starting` path (which performs new writes); the launched/initialized paths add no Herdr writes and `init` checks the hash.
- Never closes or renames the user's existing panes; never takes over running old teams.
- Problem reports: when a command fails with an `ERROR` line and its output goes to a terminal (including the picker's result page, before "press Enter"), Nakama prints one line, "Run nakama bug to report it". Member sessions, hooks and `--json` output never get it.
- **Local log**: commands append one JSON line to `logs/` under the state directory (all runtimes share the Herdr state root): time, version, runtime, pid, subcommand and flag names (never values), duration, exit code and the `ERROR`/`WARN` messages. A message keeps its fixed template plus numbers, durations, booleans and team, task, request and member IDs; file errors keep their category and the path with your home directory as `~`; other strings and unknown errors are replaced by their type. Paths, task names and request IDs are written between markers (`⟦p:…⟧`, `⟦t:…⟧`, `⟦r:…⟧`) so a report can replace each one as a whole. Titles, message bodies, conversation and host output are never written. The panel writes a line as things happen: a failed jump, rest, wake, rejoin, archive or rename, the start of a failure to read a team, host lost and back, one result per team rejoined, and every ten minutes its own CPU time, memory and host call count. Successful read-only commands (`status`, `attention` without `--notify`, `rules`, `report`, `usage`, `accept`, `snapshot`, `evidence`, `version`, `help`, `compact-hint`, `rebind --preflight`, `watch status`) are not logged. A panic records function names and file:line only. Files are 0600 in a 0700 directory, split by UTC day and size, removed after 7 days and capped at 10 MB in total; cleanup happens when the log is written or read. A logging failure never changes a command's output or exit code. SIGKILL leaves no record.
- **`nakama bug [--show]`** builds an issue from the version and build, OS, host and its version, and the recent failures in the log; it also works with no errors. Team, task and repository names, including the task name inside a request ID, become codes (`team-1`, `task-1/O1-001`, `repo-1`). A path inside a repository is written as `repo-1/<path>` and any other path, relative ones included, as `<path>`. A line that may contain a credential, was written in an older format, or cannot be read with certainty is dropped entirely; only the version number is taken from host output. The full text is printed first. Only when stdin and stdout are terminals does it ask `[y/N]`; `y` opens a prefilled new-issue page in the browser (`open` / `xdg-open`, no shell) and you submit it yourself. The link is kept to about 2000 bytes by dropping whole old log lines; the full redacted text is then saved to `bug-*.md` (0600) in the state directory for you to attach if you want. If no browser can be opened, the link is printed. `--show` only prints. Nakama uploads nothing.

## Reopening a closed role

When a role's pane (or every pane of a team) has been closed, find it again **on the machine that created the team** by team id or role name, and continue its original conversation:

```sh
nakama reopen <team id>                      # read-only: engine, directory, state and command for each member
nakama reopen <team id> --member W1          # reopen one member; repeatable
nakama reopen <team id> --all                # reopen every current member
```

`<id>` is matched exactly: a team id, or a recorded role name such as `task_x_design`, including retired ones. Active teams of every runtime are searched first, then the archives; several matches are listed and the command exits. Team records exist only on the creating machine; nothing is synced between machines.

There are two outcomes, and the output always says which one happened:

- **Rejoined the team**: a current member gets a new pane in the recorded tab, resumes its session and can send and receive as before. It counts only once the original session has been observed, which is also when stale is cleared. Other members are unaffected; afterwards run `init --team` as suggested to deliver TEAM_UPDATE (while a member is still closed, reopen it first, or `init` marks it stale). Earlier undelivered messages are not resent. A member that is online but marked stale is left as is and cannot receive: close its pane and run `reopen` again. `<role name> --all` still means the whole team.
- **Conversation history opened only**: retired members and disbanded (archived) teams resume in a window beside your current pane. It is not part of the team, cannot send or receive there, and no team state file is changed. If your pane cannot be located, the command is printed for you to run.

These cases are refused without writing state or opening a pane:

- The pane still exists. A new terminal in the same tab is a `rebind` case; on Herdr a reused pane ID counts as closed only when the terminal differs from the record and either the workspace/tab/cwd differs too, or that terminal is already recorded for another member on that pane. An unreadable host never counts as closed.
- The session is still running, or cannot be proven finished. pi offers nothing to check, so add `--yes` once you know no other process has the session open. For a retired or archived pi member, a session still reported in its recorded pane counts as running, with or without `--yes`.
- No session recorded, no conversation record (qoder has no lookup and only warns), missing working directory, or unmet engine prerequisites.
- Orca teams: Orca cannot confirm that a terminal is closed, so they are not supported yet.

When every pane of the team is closed, open a new pane on the same host that belongs to no team and has the team's working directory, and run `reopen` there; it becomes the new anchor. While the anchor or any member is still alive, the recorded anchor is kept.

The resume command runs exactly once. If it is not confirmed (an authorization dialog, a different session, or codex/agy not having reported a session yet), the pending entry is kept: rerunning only reconciles; follow the hint in that pane, or close the pane and rerun. `resolve` and `rebind` do not handle this entry.

## Resting and waking members (Claude on Rex)

A team can be kept for a long time. `rest` makes an idle member's engine process exit while its pane and conversation stay; the same conversation is later resumed in the same pane. Only `cc` and `ccenv` members on Rex are supported, and nothing rests automatically.

```sh
nakama rest --team <id> [--member W1]   # without --member: every member that can rest, the Owner last
nakama wake --team <id> [--member W1]   # without --member: every resting member
```

There are three ways to resume: press Enter in that pane, run `wake`, or send the member a message. `send` first records the request number and `NOT_SENT`, then delivers normally once the member is awake; if waking fails the message stays `NOT_SENT` with reason `wake_failed`, so fix the cause and `--resend`. `--no-deliver` does not wake anyone.

A member is not rested, and the reason is reported, when: it is not idle/done; its input box is not empty or it is on a dialog; its identity does not match or it is stale; a compaction is running; the team phase is not `initialized`; there is an unconfirmed side effect, a rebind plan or a pending `[TEAM_UPDATE]`; the team has an open request or an undelivered message (including the cross-team inbox); a ledger cannot be read; or there is background work (background commands, async subagents, Monitor, Workflow, scheduled tasks, wake-ups) or that cannot be determined. Anything uncertain means no rest. The command exits non-zero if any member was not rested; members already rested stay rested.

The resume command is chained as `rest-wait ... && { ...; }`, which fish before version 4 cannot run; do not rest members whose pane runs such a shell.

Resting takes two steps: type `/exit` and confirm the process is gone, then run one line in the idle shell, `nakama rest-wait ... && { <resume command>; }`. On a timeout the member stays in stopping and nothing is killed; rerunning `rest` only reconciles: it continues if the engine has exited, and withdraws the rest if the engine is still idle after 60 seconds. When it cannot tell whether the waiting command ran, it never types it again; follow the message and run it in that pane by hand. Every resume command of one rest carries the same native compaction ratio; a `compact_pct` changed while the member rests takes effect at its next launch. A dialog raised by `/exit` is left for you to answer.

`status` shows the resting time on the member line and `attention` does not list resting members; a member stuck in stopping or waking for more than 5 minutes is listed as `rest_unfinished`. `rebind`, `rebind --all` and the restart hint skip resting members, and when every current member is resting `attention` does not ask for an anchor rebind either. A rebind plan records the members it skipped because they were resting, so waking one while the plan is unfinished does not stop it from completing. When a member is woken after a Rex restart, a separate shell anchor that also got a new terminal is adopted with it. If a member is stuck in stopping with its engine still running, run `/exit` in that pane by hand, then `rest` again. `init` and `[TEAM_UPDATE]` do not deliver to them: `wake` first. `drop`, `swap` and `down` work as usual.

**Enter does nothing after a Rex restart:** the waiting process died with Rex and only a shell is left in the pane. Run `nakama wake` (or send the member a message) and Nakama runs the resume command once more in the same pane; a new terminal process is recorded automatically, without `rebind`. If the pane is gone, use `reopen`.

A team with a resting member is stored as schema 8 and goes back to 7 once all are awake. Older Nakama versions refuse to open a team with a resting member.

## Restoring teams after a computer or Herdr restart

**What happens.** After Herdr (or the computer) restarts, each role pane's `pane_id` and kind usually stay the same, but every `terminal_id` changes (including the anchor's).
Task names may be cleared, or auto-renamed by an external tool (Bridge) to `<project slug>-<terminal digest>`. The claude conversation is usually still the same one; codex and agy sessions only appear after their first prompt.
`status` still shows the roles, but the terminal and name checks of `init` / `prompt` refuse, so the team is unusable for the runtime.

### Check the preflight and restore the team

1. Run a read-only preflight first (zero writes): `nakama rebind --team <id> --preflight`. It prints, per role and anchor, `terminal old → new` and the differences in session and task name.
2. Add the confirmation arguments from the output and run: `nakama rebind --team <id> [--confirm-session <member-key|anchor>=<session>]...`; add `--confirm-anchor <new terminal>` only when the preflight lists it (a shell anchor without an identity). The member key is O1, W1, W2, A1… (for example `--confirm-session W2=<session>` confirms the session of the second Worker).
   - `--confirm-session` covers only two cases: a recorded session that is empty (e.g. codex or agy frozen before its first prompt, including after a restart that also changed the terminal and name), or a session change while the role's terminal is unchanged and its task name is still the role name (verify the candidate against the foreground session ID in the engine). For an anchor with an identity, replacing a recorded non-empty session additionally requires the original terminal to be unchanged. The value must equal the non-empty session observed now.
   - Codex native compaction preserves the session ID. For a session change on the same terminal, preflight looks up the candidate and frozen native transcripts and checks the frozen file for growth over one polling interval. If no growth is observed, compare the displayed modification time with the first known drift. For Codex and Claude, if the frozen transcript is available but a unique candidate transcript cannot be verified, both confirmation and retrying an interrupted plan are refused even during a quiet sample. Check the foreground ID using the transcript directory of the relevant engine. Once you verify that the foreground session uses the frozen ID, follow the preflight instructions in the same Herdr instance, check `agent_session.value` with `herdr pane get <pane>`, and rerun preflight. Herdr 0.9.5 supports `--session-start-source resume`. The correction also supplies a fresh nanosecond sequence number to follow the integration hook’s reports. Omitting the source or sequence may return success without updating the record. Once the session ID is corrected and `status` reads the member back as `bound`, that member needs no rebind; an anchor cwd mismatch only affects rebinding.
   - `--confirm-anchor` is only for shell anchors without an identity; the value must equal the new terminal observed now.
   - When the anchor pane is closed, the preflight skips the anchor and keeps its record unchanged, rebinding only the members; `--confirm-anchor` or `--confirm-session anchor=…` is then refused as unused.
   - A recorded non-empty session replaced by a different non-empty value is refused, even with a confirmation value, when the terminal or task name also changed (evidence is insufficient): rebuild that member with `swap` / `up`. Filling in an empty recorded session is not affected.
   - `--retire <member-key>` (repeatable) is for a Worker or Advisor that cannot be recovered (pane closed, or session replaced): the same rebind moves it to `retired` (as `drop` does; the pane is kept, not closed), does not observe it, and rebinds the other members as usual. The Owner cannot be retired, and at least one Worker must remain. On commit `team_rev` goes up by one and current members get a pending `[TEAM_UPDATE]`; run `init` to deliver it. After a restart the anchor terminal has changed, so `drop` refuses on the anchor check; that is why retiring is part of `rebind`.
3. If no rebind is needed (identity and names already match), it prints `no rebind needed` and writes no state; repeated runs are a full no-op, without incrementing `team_rev` or adding audit entries.

**Launch arguments after a rebind.** A member that Herdr or a reconnect restarted is not necessarily running with the arguments Nakama launched it with: `--model` or the native auto-compaction override may be gone. Rebind reads each member's process (`herdr pane process-info` for the agent's argv, `ps` for its environment). On commit, `native_compact_pct` records the ratio the process actually carries, or 0 when it carries none or cannot be read. On Rex, a member that Nakama resumes itself keeps the ratio it was resumed with. When the model or the override is missing, the preflight warns per member (rebinding still goes ahead and does not change the process) and prints the command that resumes the original session with the original arguments (for `pi`/`ccenv`, which carry private settings, it only says to resume with the original arguments). `status` then flags the member with `model_mismatch(<actual>)` and/or `native_compact=not_injected`.

**From the management menu.** `b` appears when the team looks like a rebind candidate (after a restart, or after a member's session changed at runtime). It prints the same preflight, lists the values that need explicit confirmation, and after you confirm runs `rebind` with exactly those values; `rebind` observes again and refuses if they no longer match.

**Refusal conditions (always zero renames, zero state writes).** The team is neither `initialized` nor `launched` (for example `changing`), has a pending operation, or any role is stale or uninitialized; a pane is unreadable;
a pane's workspace/tab/cwd differs from the record; kind changed; the observed session is empty, or a recorded non-empty session is replaced by a different non-empty value while the terminal or task name also changed; the task name is neither empty nor the exact Bridge auto-name (possibly taken by someone else);
the target task name is taken by another pane; a confirmation value differs from the observation or targets a field that needs no confirmation. On refusal only the candidate differences are printed; they are never written as a new identity. When the failing role is a Worker or Advisor, it also suggests adding `--retire <member-key>` (a suggestion only; nothing is retired automatically). `init` also refuses while an unfinished rebind plan exists: re-run `rebind` to reconcile it, or abandon it with `rebind --discard-pending`.

**Semantics: acceptance, not proof.** Same pane + same kind + non-empty session only means the user explicitly accepts "the same conversation resumed in a new terminal"; it does not prove the same process or credentials.
The CLI cannot prove the Herdr server namespace; anchor evidence is the continuity of workspace/tab/cwd from `pane get` plus the pane id.

**Execution and interruption.** After preflight passes, the complete plan (old/new identities, rename steps) is persisted as `rebind_pending`, then per role: re-read before renaming → `agent rename` → verify both by pane and by task name,
persisting each step's result. Only after all verifications pass are the current identities and anchor terminal (and `pane_terminal`) committed at once, `team_rev` incremented, pending cleared and an audit record appended. The audit (`rebinds`) records the operation id, time, result (`committed` or `discarded`), confirmation method, each step's full old/new identity (including the session before and after confirmation), and the anchor's old/new terminal; when the anchor has an identity, its full old/new identity is also recorded. No output excerpts are recorded.
`launch_identity` is kept as launch history and no longer used for current checks. On failure, signal or unknown result midway, pending and completed steps are kept and it exits non-zero — **no blind rollback**.
Before execution and before commit the whole team is re-verified: stable-team conditions, each planned role's pane context (workspace/tab/cwd) and full identity, and the anchor's context and identity (also when the anchor is unchanged). Completed steps are re-verified too; they just don't rename again. Before any execution or resumption starts, the current observation must equal the planned new identity; if it is still the old identity it stops (preflight again or wait) with zero new renames, and partially renamed results never count as success. Any drift stops before any new rename, keeping the plan and the current identity. If the persisted plan is inconsistent with the team record across fields (missing or duplicated steps, nonexistent roles, different old identities, unconfirmed session changes, etc.), it is treated as corrupt: execution and commit are refused and no defaults are filled in.

### Recover from a partial failure

1. Use `herdr agent get <pane>` and `herdr agent get <name>` to check each role's pane, terminal, kind, session and task name.
2. If reconciliation can continue, re-run `rebind --team <id>` with the original confirmation arguments (they may only echo values already confirmed in the plan; different values are refused).
3. If identities no longer match the plan (e.g. another restart happened), abandon it with `rebind --team <id> --discard-pending`; identity records are unchanged and completed renames stay in Herdr. Then run `--preflight` again before executing.
   Discarding is safe because the plan changes no current identity before commit; the next preflight re-evaluates from current observations.

**Racing with Bridge.** Herdr's rename has no compare-and-swap semantics, so Bridge auto-naming between read and rename cannot be ruled out mathematically.
On detected drift it stops and keeps the plan; the plugin does not chase or modify Bridge. Success does not mean the name never changes; later `init` / `prompt` still apply strict checks.

**State compatibility.** New teams for registered projects reference their snapshot through the schema 5 `context.file`, so a CLI supporting schema 5 can still read the shared state directory. Registering projects and creating other teams do not migrate existing teams. Schemas 1–4 retain their original upgrade to 5 on save. Schema 6 teams created by the preview keep their format and original source-file digest checks.

**Never automatic.** `init` and `up` never rebind; when `init` detects a "candidate with only terminal, name or session changes" it only hints that `an explicit rebind --team <id> may be needed`,
without marking stale or writing state. `status` is read-only, observes by recorded pane, prints `binding=bound|candidate|resumable|unverified` (plus `closed` for an anchor whose pane is closed), and distinguishes the lifecycle `status` from whether the binding is valid. `bound` also requires the current task name to equal the recorded role name; a foreign or empty name gives at most `unverified`. `candidate` is only a candidate (same pane and kind, terminal, name or session changed; a runtime session drift counts as a candidate too) and does not guarantee `rebind` passes preflight — check with `--preflight` first. `resumable` is Rex only: the frozen session is present, the block has no agent and is an idle shell. Preflight lists such members as "will resume" instead of failing, and `init` only hints about them and never marks them stale.

## Running on Rex

For setup, see the [Rex instructions](guide.md#running-on-rex) or the [iPhone guide](rex-ios.md). The differences from Herdr are listed below. See `spec/v1/profiles/rex.md` for the runtime specification.

- **Selection:** `NAKAMA_RUNTIME=rex`, or a Rex context: `REX_BLOCK` must match the block that `rex whoami` reads back, otherwise the command refuses (`rex_context_missing`, `rex_unreachable`, `rex_context_mismatch`). Inside a Herdr pane the inherited `REX_BLOCK` belongs to the outer Rex terminal and is ignored, so Herdr wins. Several other contexts at once (for example Rex and Orca) are refused as `dual_context`. Nakama runs `rex` with `--autostart=false`, taken from `NAKAMA_REX_BIN`, `REX_BIN_DIR/rex`, `PATH` or the Rex for Mac install, and never starts a server.
- **Addressing and identity:** members are addressed by block ID, which survives a Rex restart. `terminal_id` is `pid:<top-level process of the block>` and changes on restart. Rex has no agent names: block labels are set to the member keys (O1, A1…, W1…) for display only, and identity checks ignore names. Status comes from the block's program status (OSC 7501); `error` counts as `idle`, and a blocked startup dialog counts as `blocked`.
- **Sessions:** Rex reports no session, so Nakama resolves it from the process that reports the status and accepts exactly one candidate: Claude Code's `sessions/<pid>.json`, the rollout file Codex keeps open (Codex members start with `--no-daemon`), agy's `brain/<id>` directory, Qoder's session segments, and Pi's own resume command.
- **Sending:** text goes in as one paste followed by Enter; delivery counts only once the turn is seen to start (`working`, or a newer `done`/`blocked`). A swallowed Enter is retried at most twice; otherwise the result is unknown and handled like any unknown delivery. A `blocked` member is not typed into.
- **Rebind:** after a Rex server restart the blocks keep their IDs and labels but hold a shell. `rebind` first restarts every initialized member whose block is an idle shell and that this run does not `--retire`, with its engine's resume command and the frozen session, waits for the agent and its startup dialogs, then rebinds as usual (same pane, same session, new terminal). A block that already runs a program is left alone. Preflight reports resumable members read-only, without observing an agent. The anchor is never resumed: an anchor with a frozen identity on an idle shell is refused with a manual-resume hint, and a closed anchor refuses preflight while resumable members exist. The anchor still needs `--confirm-anchor`.
- **Automatic compaction:** same gate as Herdr, plus the long-task `contract` must list `rex` under `hosts` (`long_task_no_host` otherwise). The lock key is D0, which long-task's Rex host computes from the same identity.
- **Entry points:** `rex/nakama.lua` defines the actions `nakama_pick`, `nakama_up`, `nakama_init`, `nakama_status` and `nakama_rebind`. Load it with `dofile` from `~/.config/rex/init.lua`; Nakama never edits that file. `nakama_pick` runs `open-panel`, which records the focused block, its directory and the client, makes sure [the resident panel](#the-team-panel) is running, and prints its location; the action then switches that client to it. The other actions open a floating terminal in the focused block's directory, with that block as the anchor. When Rex for iOS runs an action or owns the anchor block, the action also asks it to turn to the target (`session.select`); from `rex do` this needs Remote Control on the phone, and a refusal only prints a hint. `nakama_rebind` runs `pick --rebind`: it opens the rebind of the focused block's team (preflight, then `[y/N]`) and never creates or disbands a team; `pick --rebind` is accepted only on Rex. `nakama_rebind` closes its overlay when the command completes (pick waits for Enter on its exit paths); the other actions keep the terminal open after nakama exits so the output can be read. `NAKAMA_BIN` set before `dofile` overrides the binary (default: `bin/nakama` next to the `rex/` directory).
- **Session names:** Nakama does not rename Rex sessions. With Rex's session naming on (`rex skill setup --session-naming`), agents rename the session when it starts and after compaction, which can overwrite the name you chose. To keep your name, turn the switch off: `rex skill setup --session-naming=false`. When a team is created and an engine in use has naming on, Nakama prints that command on stderr and changes nothing itself. A team rule asking members not to rename was tried; it did not pass the model comparison and was not kept.
- **Where things live:** state in `<state root>/runtimes/rex/` (schema 7, or 8 while a member is resting; `runtime = "rex"`), task directories in `<cwd>/.nakama-rex/<team_id>/`. `status` and `clean --all` list Rex teams with `runtime=rex`.

### After a Rex restart

A Rex restart keeps blocks and labels, but the programs in them have to start again. Default behaviour per engine:

| Engine | After a Rex restart |
| --- | --- |
| Claude Code (`cc`, `ccenv`) | Rex's built-in rule runs `claude --resume <session>` by itself |
| Codex, agy | Left at a shell by default; started by Rex once the auto resume rules below are on |
| Pi, Qoder | Whatever Rex already does; unchanged in this version |

A process that Rex starts by itself (including via the built-in Claude Code rule) does not necessarily carry the environment variables Nakama injected at launch: whether a compaction threshold override, for example, is still in effect is unknown, and `status` cannot measure it on Rex.

Auto resume only starts the program again; it does not rebind the team. Run `rebind` afterwards to resume members still at a shell and to update the terminal records.

**Restoring in batch (Rex only).** `nakama rebind --all` first lists, read-only, every team on the current Rex that needs restoring: its directory, the members to resume (block and session) and the anchor's old → new terminal; a team that cannot be handled in batch is listed with the reason and the single-team command. One `y` then runs them one by one; the default is `N`. Outside a terminal it needs `--yes`, otherwise it only lists. `--preflight` only lists. If Rex cannot list its sessions or blocks, the command reports it, exits non-zero and types nothing. `--all` cannot be combined with `--team`, `--confirm-session`, `--confirm-anchor`, `--retire` or `--discard-pending`.

Apart from the anchor terminal change shown in the list, a team that needs any extra confirmation is left alone: one that needs `--confirm-session`, lacks a frozen session, has a stale member, has a pending operation (including `rex_resume`) or an unfinished rebind plan, needs `--retire`, records the same block as another team, cannot be read or judged, or has an idle shell that still carries a resume record Rex runs on its own (it may be resuming). Each team is observed again under its locks before anything is typed; any difference from the list skips the whole team with no input. A failed team does not affect the others and nothing is resent; the end lists restored, unconfirmed, skipped and not executed teams. A team whose state changed after listing, no longer needs restoring or no longer qualifies counts as skipped and the exit stays 0; one whose lock is held, whose record cannot be read or that otherwise could not run counts as not executed, with the reason, and the exit is non-zero when any is unconfirmed or not executed. A team whose members are all closed and only whose anchor changed is not waiting to be restored: it is neither listed nor counted by the notice. The host gives no atomicity between a check and the input that follows; that short window is the same as for a single-team `rebind`.

**When a team cannot be rejoined.** If the resume command of a Codex member ran but the session was not detected, and the block now shows the "This conversation is open in another app" page, the message says so instead: close the conversation in that app, go back to the block and press `r`, then rebind the team. The screen is only matched, never printed or recorded; Nakama presses no key and starts no forked conversation, and `rex_resume` is kept without resending. A pane whose current directory differs from the record is still refused; the message names both directories, and for the anchor also the `cd` command followed by the rebind command. A workspace or tab change is reported separately.

Each team is announced as "i/N" when it starts, and after the run every team that was not rejoined (including the ones not eligible for batch) is listed with its reason and next step.

**Notice.** The first time after a Rex restart that you open the pick menu or run `status` in a terminal while teams wait to be restored, one line on stderr gives the count and `nakama rebind --all`. It appears once per Rex run, and never for `--json`, redirected output, background runs or members sending messages; it is skipped when Rex does not answer within a few seconds.

**Auto resume for Codex and agy (off by default).** In `~/.config/rex/init.lua`, set `NAKAMA_AUTO_RESUME = true` before the `dofile` to register the rules `nakama-codex` and `nakama-agy` next to Rex's built-in ones. Before turning it on:

- The rules match command lines, not team membership: a `codex resume <id>` or `agy --conversation <id>` you typed yourself is also started again after a restart, with the same flags, including permission-skipping ones such as `--dangerously-bypass-approvals-and-sandbox` and `--dangerously-skip-permissions`.
- What comes back is the session named on the command line. If you switched sessions inside the program (`/new`, `/resume`), the latest one is not guaranteed.
- A newly created member that has never been resumed has no session ID on its command line, so these rules do not cover it; use `nakama rebind --all` after the restart.
- According to Rex, a process resumed by such a rule carries no environment variables, so agy's compaction threshold override may no longer apply (not measured).

## Running on Orca (first release)

For your first team, see [Orca setup](guide.md#running-on-orca-preview). When you use several terminals, Nakama chooses the runtime for each command as follows.

- **`NAKAMA_RUNTIME=herdr|orca|rex`** selects it explicitly. Commands that take `--team <id>` look the team up in the chosen runtime only; without the variable they use whichever state directory holds the team, and refuse with a request to set the variable if the same id exists in both. When creating a team (`up`), the variable chooses the host when it cannot be inferred.
- **Dual context is refused.** If both a Herdr context (`HERDR_PLUGIN_CONTEXT_JSON` / `HERDR_PANE_ID`) and an Orca context (`ORCA_TERMINAL_HANDLE`) are present, commands that locate the team by pane stop and ask for `NAKAMA_RUNTIME`. A context that is present but fails read-back verification is refused too; there is no fallback to the other host. With no context at all, Herdr is used as before.
- **Supported in the first release:** `codex` and `cc`/`ccenv` (claude) members. Other engines are refused before any pane is split. There is no automatic compaction (`status` shows `auto_compact=disabled(orca_unsupported)` and `ctx=unknown(orca_unsupported)`), no `rebind` (Orca handles and terminal incarnations change when Orca restarts; `down` and create a new team), and no automatic interrupt: the rules tell the Owner to ask the user to interrupt manually. Resuming a half-built team is refused because Orca cannot prove a pane idle.
- **Init readiness and states:** `up` prints an Orca-specific NEXT line: run `init` once each role's agent appears in `orca agent list`. `agentStatus` maps Orca's `working` and `done` states (the only ones observed for claude and codex, PR #69 O-4) to `working` / `done`; every other value, and an orphaned or disconnected terminal, stays `unknown`.
- **Where things live:** state in `<state root>/runtimes/orca/` (schema 7), task directories in `<cwd>/.nakama-orca/<team_id>/`; Herdr state and `<cwd>/.nakama/` are untouched, so a Herdr team and an Orca team with the same id never overwrite each other. `status` and `clean --all` list both; Orca rows carry `runtime=orca`.
- **Addressing:** members are addressed by their verified Orca terminal handle rather than a name. Members are launched by typing the engine command into the new terminal and are bound on `init` without renaming. Orca rules are rendered from the same templates with the four Herdr commands in `protocol.md` replaced by their `orca terminal send` equivalents; the snapshot and its hash are of the rendered text.

## Protocol source

`prompts/<lang>/{protocol,owner,worker,advisor}.md` are the single source of truth for the shared protocol and role prompts and are captured when a team is created; `protocol_version` is the sha256 of the selected language's `protocol.md`. The Chinese text is the original; English is a translation that must keep the same `<!-- … -->` markers (checked by tests). Downstream projects reusing these templates should sync from this directory and verify the source version themselves. Authorization for manual Skills is written in the project context file or the request; the protocol itself ships no Skill allowlist.

In `protocol.md`, the lines between `<!-- role:owner,worker -->` and `<!-- /role -->` are sent only to the listed roles; everything else goes to every role. `protocol_version` remains the sha256 of the whole file. Lines between `<!-- section:<key> -->` and `<!-- /section -->` are on-demand sections: a default `rules` re-read omits them, `rules --section <key>` prints only the listed sections. The init prompt carries only the role's core rules and the section index, plus the `multi` section when the team has several Workers or several Advisors; other sections are read on demand after initialization. Section markers are never printed.

For architecture tasks, the `architecture` Skill (user-defined, not provided by the plugin) is read per role when installed; otherwise the original handoff contract continues and the gap is noted. The plugin does not install Skills, change role division or spawn teams. Template changes do not refresh existing role contexts; old teams that have not finished initialization remain protected by the original protocol-hash drift check, which is never bypassed by clearing state.

When the user asks any role to compact its context, the automatic compaction branch of an installed [`long-task`](https://github.com/forsakesoul/awesome-skills/tree/main/long-task) Skill (a user-defined compaction Skill, not bundled with the plugin) is used; this plugin only keeps the rules connecting it to existing duties, pause/resume authorization and request state. Background control targets only the caller's own session; when not installed or unsupported by the control plane, recovery information is kept and the gap reported. With `auto_compact=enabled`, the Owner and Advisor consolidate on their own at the threshold as the protocol describes; otherwise they only report "threshold reached, not compacted" and the manual /compact entry.

`status` ends each role line with a context reading such as `ctx=412k/1M(41%)`. The reading comes only from the native record of the role's frozen session (Claude Code transcript, Codex rollout, Pi session file, agy transcript), never from a guessed newest file. When a Claude Code conversation has moved into a background job (the frozen interactive record carries `parkedJobId` and exactly one `kind=bg` record has the same `jobId`), the reading is taken from that job's session; if the evidence is not unique or any session record cannot be read or parsed, the frozen session is read as before. Usage includes the turn's output (Codex `total_tokens`; Pi matches its native calculation; agy sums `input_tokens + cache_read_tokens + output_tokens`). The window is taken, in order, from the value the session reports (Codex), a `[1M]` suffix in the engine, `default_profile.model_windows` (longest prefix), or a table measured on this machine (by the model in the record, else the configured model); when none applies only the usage is shown (`/?`). After a compaction boundary with no new usage yet, or when the record cannot be located uniquely, it prints `ctx=unknown(<reason>)`; when the observed identity no longer matches the frozen one (new session, terminal or name) it prints `ctx=unknown(identity_drift)` instead of the old session's reading. `OVER` marks a role at its threshold (see the `compact_pct` setting); run from an Owner's or Advisor's own pane, the command also prints a `WARN` line on stderr when that role is at its threshold, so it survives grep on stdout. Workers are started with a native auto-compaction threshold (the Worker threshold): `CLAUDE_AUTOCOMPACT_PCT_OVERRIDE` for Claude Code, and for Codex a `model_auto_compact_token_limit` derived from the window (not set when the window is unknown or the limit would be under 60k). agy gets `AGY_CLI_AUTO_COMPACT_OVERRIDE=40%`; Pi and Qoder get none. On supported engines Owners and Advisors get the fallback percentage `compact_pct.fallback` (default 50%) the same way, with the same skip conditions; normally the protocol has them compact through long-task at `OVER` and a safe stop point. The percentage actually injected is recorded as the instance's `native_compact_pct`: delivery skips the 90% `context_full` guard only for instances with that record, so old records, instances started without injection and rebound instances stay guarded. `auto_compact=enabled` at the end of an Owner or Advisor line means the conditions hold (the engine's usage is readable, long-task supports the engine, its idle state is reliable, and the installed long-task's `compact.py contract` reports `input_lock≥1` and includes the engine in `agents`); otherwise it prints `auto_compact=disabled(<reason>)`. long-task is optional: the reason is `long_task_missing` when it is not installed, `long_task_outdated` when it is too old to support the input lock, and `long_task_no_engine` when the installed long-task does not include that engine in `agents` (an older contract without `agents` covers `claude/codex/pi` only); nothing else depends on it. A Claude Code role whose conversation has moved into a background job gives `auto_compact=disabled(claude_bg_job)`: long-task resolves only the pane process's session, so it is not consulted. A role in a compaction window is marked `compacting`, and `compaction-stuck` after 10 minutes without finishing (the lock is never removed automatically; check it by hand). The decision recursively expands the candidates (following symlinks; a directory named `long-task` or whose `SKILL.md` declares `name: long-task` counts) from where the member's engine actually loads Skills (user, project, plugin and engine-config directories) and lists them under the row as `long_task=`: every trusted install must meet the conditions above (intersection), a directory whose script is unreadable gives `long_task_unreadable`, a `contract` run that exits with status 2 is treated as an old version without that subcommand (`long_task_outdated`), while one that times out, fails otherwise or prints something other than JSON gives `long_task_contract_failed`, and an `agents` value that is not an array (such as `null`) gives `long_task_no_engine`. Any long-task copy in the project (the start directory and its parents, up to the Git root when there is one; for Claude Code also `.claude/skills` in subdirectories below the start directory, for Codex also the project config layer `.codex/skills`), in a plugin or in a directory declared by the engine's config, or a user-level entry that actually points at a file inside the project or a plugin, gives `long_task_untrusted_copy` (marked `(untrusted)` in the list) even if it is byte-identical to the user install, and that copy is never executed. A source that exists but cannot be queried, or a Skill source in the engine config that Nakama does not parse (such as agy's `skills.json`, or `project_root_markers` or a `[[skills.config]]` that may disable long-task in a Codex config), or a `SKILL.md` whose `name` cannot be determined, gives `long_task_coverage_unproven` (marked `(unproven)`). The decision runs only in the role's own pane with the row showing `binding=bound`; a row seen from another terminal is display-only, shows `other_terminal`, and does not probe the viewer's own installs. A role whose own terminal also carries an Orca context gives `dual_context`. Trusted installs are the explicit `NAKAMA_LONG_TASK_DIR` plus the per-engine user directories: `~/.claude/skills` for Claude Code (follows `CLAUDE_CONFIG_DIR`, including `synced/` and the enterprise managed directory), `~/.codex/skills` (follows `CODEX_HOME`, including `.system/`), `~/.agents/skills` and `/etc/codex/skills` for Codex, `~/.gemini/config/skills` and `~/.agents/skills` for agy, each taking its `long-task`. When the Git root is HOME (such as a dotfiles repository) or the user install is a link into the current repository (such as a team opened in the long-task repository itself), the user install also counts as a project copy, so auto compaction is unavailable in such repositories. Sources added by a manual `/add-dir` in the session or by launch flags such as `--add-dir` or `--plugin-dir` are outside the guarantee (Nakama passes no such flags when it starts members); see `spec/v1/profiles/herdr.md`.

Viewed from another terminal (including the Rex `nakama_status` overlay), a role line shows `auto_compact=disabled(other_terminal)`. That only means this status run is not in the role's own terminal; it does not mean the role has auto-compaction off. Use the status run in the role's own pane.

`status` also appends `idle=<N>m` after the context reading: the minutes since the frozen native record (the same file the reading comes from) was last modified (file metadata only, nothing is written). It is shown only while the role's status is `idle` or `done`, and omitted when there is no such record (Qoder, Orca, unreadable or ambiguous transcript), during `identity_drift`, and while the role is in a compaction window. When N exceeds the engine's prompt-cache TTL (60 minutes for each of Claude, Codex, agy and Pi; Claude and Codex measured locally in #73, agy and Pi have no measurement; fixed in code) and the context is at least 10%, `cold` follows. The mtime is only an approximation, and `cold` only means the cache may have expired: it does not mean you must compact now, and it triggers nothing.

Engine capabilities (checked on this machine on 2026-12-05; features are enabled only by this table):

| Engine | Reads usage | Native threshold | long-task | Reliable idle | Owner can send `/compact` |
|---|---|---|---|---|---|
| cc / ccenv | ✅ | ✅ (trigger observed) | ✅ | ✅ | ✅ |
| codex | ✅ | ✅ (trigger observed on 0.172.0) | ✅ | ✅ | ✅ |
| pi | ✅ | ❌ (global or project settings only) | ✅ | not verified | ✅ |
| agy | ✅ | ✅ (`AGY_CLI_AUTO_COMPACT_OVERRIDE`, trigger observed) | ✅ | ✅ | ✅ |
| qoder | ❌ | ❌ | ❌ | ❌ | ❌ |

## Tests

```sh
gofmt -l .
go vet ./...
go test ./...
go build -trimpath -o bin/nakama ./cmd/nakama
```

The fixtures `tests/fixtures/agent_get.json` / `pane_get_shell.json` come from real Herdr 0.9.3 output (sanitized): plain shell panes also have a `terminal_id`; in `agent get`, the `agent` field is the kind and `agent_session.value` is the session.

`plugin_context_invoke.json` is the `context` from a real `plugin.action.invoke` response (source-confirmed to equal the injected `HERDR_PLUGIN_CONTEXT_JSON`; the sample comes from the invoke response, not a child-process environment): its `tab_label` / `focused_pane_agent` are per-field overrides from the UI's active tab and differ from the explicitly passed tab/pane, so the program only uses `focused_pane_id`. `agent_start.json` is the stdout of native `agent start` from a real `up` action log (sanitized), kept only as a sample and never parsed.

## Known limitations

- The binary identity exists only in binaries built by `go build` inside a Git checkout; `-buildvcs=false`, `go run` or a build outside Git carry none, so `version` prints no second line. Release packages are built in a Git checkout and do print it, but the stale-binary warning only compares against a plugin root that is itself a Git checkout (has `.git`), so release installs never warn. The check compares committed revisions only: edits made after the build but not committed are not detected (a binary built from a dirty tree is marked on the second line of `version`).
- The Herdr server namespace cannot be proven directly from the CLI; anchor evidence uses `terminal_id` continuity from `pane get` (compared at init / for existing teams) instead, and this page documents that boundary.
- There is an unavoidable race window between `rebind` renames and Bridge auto-naming (see "Restoring teams after a computer or Herdr restart"); on drift it stops and keeps the plan.
- `rebind`'s Herdr calls are only verified with the fake herdr harness; the return of `agent rename` and the argument passing of `plugin action invoke` on real Herdr 0.9.3 were not sampled in this version.
- `send` and `down` were run end to end on real Herdr 0.9.5 with Claude Code, Codex, Pi and Qoder members: each engine received a handoff, did the work and reported back by running `send` itself; also covered were the bounded wait on a working recipient followed by `NOT_SENT`, `--resend`, synchronous requests answered with `--no-deliver`, and 30 concurrent sends. Not sampled on real Herdr: rebind from the menu and the timing of `auto_init` right after launch.
- Everything the plugin knows about a member's state comes from Herdr's status detection. Qoder CLI 1.1.89 matches no rule in Herdr's detection manifest and is always reported `idle`, so a working Qoder still receives prompts, and `--reply sync` or `init` can end with `agent_prompt_stalled` although the prompt arrived (use `resolve`). Codex was once reported idle in the middle of a turn; `send` therefore requires two consecutive idle observations, which narrows that window but cannot close it.
- Startup dialogs that Herdr reports as idle swallow input. `init` refuses when the pane shows a dialog footer of the form `enter … · esc …` (seen on Codex: folder trust, hook review, and one more); this is a text match against the screen, so other dialogs — Qoder's folder trust keeps no distinguishable footer — are not caught. A Codex instance that was still starting has also accepted an init prompt without answering it.
- agy 1.5.25 has been verified on Herdr 0.9.5 for transcript context reading (`gemini-4-*` window `1,048,576`, within ±2% of `/context`), Worker native threshold auto-compaction (`AGY_CLI_AUTO_COMPACT_OVERRIDE=40%` triggered `CHECKPOINT`, post-compact baseline ~1.9%–2.5%, keeping `compact_pct.worker`), Owner `/compact` + `worker-recovery` continuation, all four idle-state scenarios, `--resend --wait-idle` background redelivery, and Owner `OVER` auto-compaction via `long-task` (including `compacting` veto and background redelivery after unlock). When two senders race, agy queues the second message after the current turn instead of dropping it, which is safer than Claude Code while keeping Nakama's delivery rules unchanged. `rebind` and the `cc/haiku`-based `tests/live-recovery` matrix have not been run in this pass.
- `send` checks the recipient's status and then prompts; two senders that both see the same recipient idle can both deliver, and the second prompt arrives while the recipient is already working. Herdr offers no compare-and-send, so receivers still rely on the protocol's rule of advancing each req only once.
- The first freeze of manual launchers (pi/cc/ccenv) requires "terminal_id recorded at split == terminal_id from the first agent get" + "kind equals the expected kind" + "the instance is not named by someone else"; if any fails it stops with UNKNOWN. The only name compatibility is the exact external Bridge auto-name (project directory slug + first 4 hex of SHA-256 of terminal_id): it may be replaced by the role name while the full launch fingerprint still matches; other names, missing launch fingerprints or fingerprint drift are still refused. Timestamps distinguish creation batches; this compatibility keeps auto-naming from blocking init.
- Rebuilding a half-built team only launches when the pane occupancy is `idle` (confirmed `agent_not_found`); `occupied` and `unknown` (get failed / incomplete object) both terminate non-zero before launch.
- The response structure of `agent start` was not sampled and is not relied on for capture; native identity always uses a bounded `agent get`.

## Not yet supported

popup / TUI, `startup` / `events`, replacing the Owner, `sync`, taking over old teams, CI.
