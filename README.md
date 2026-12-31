<h1 align="center">Nakama</h1>

<p align="center">
  <a href="https://github.com/forsakesoul/nakama/stargazers"><img src="https://img.shields.io/github/stars/forsakesoul/nakama?style=flat&amp;label=%E2%98%85&amp;color=08C" alt="GitHub stars" /></a>
  <a href="https://github.com/forsakesoul/nakama/releases/latest"><img src="https://img.shields.io/github/v/release/forsakesoul/nakama?style=flat&amp;color=08C" alt="Latest release" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-08C?style=flat" alt="License: MIT" /></a>
  <img src="https://img.shields.io/badge/macOS-4493F8?style=flat" alt="Supported platform: macOS" />
</p>

<p align="center">
  <sub>English · <a href="README.zh-CN.md">简体中文</a></sub>
</p>

<h2 align="center">Several AI coding agents, one project, clear roles</h2>

<p align="center">
  Give your request to the Owner, who designs the solution, assigns the work and checks the result. Workers implement it, and Advisors review it independently when you want them to.<br />
  Run Nakama in Herdr, Rex or Orca (preview).
</p>

<h3 align="center"><a href="#install"><ins>Install</ins></a> &nbsp;·&nbsp; <a href="docs/guide.md"><ins>Guide</ins></a> &nbsp;·&nbsp; <a href="https://nakama.forsakesoul.cc/#en"><ins>Project page</ins></a></h3>

https://github.com/user-attachments/assets/bc844c03-a698-421f-832f-380a46a49d62

▶ 121-second usage video · [中文版](https://github.com/user-attachments/assets/544a21dd-4909-4f8d-86e6-9d06c26cc2ed)

## Features

<table>
<tr>
<td width="50%" valign="middle">

### Clear roles

The Owner designs the solution, splits the work and accepts the result. One to four Workers implement it in scopes that never overlap. Add one to four Advisors for independent review.

[Docs →](docs/reference.md#the-engine-picker-and-up)

</td>
<td width="50%">
  <a href="docs/reference.md#the-engine-picker-and-up"><img src="docs/media/feature-roles.jpg" alt="O1 points at a task board split into three areas, W1 and W2 work in their own areas, and A1 checks with a magnifying glass" width="100%" /></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### An engine for each role

The Owner, Workers and Advisors can use different engines and models. You can also route only some members through a company gateway.

[Docs →](docs/reference.md#choosing-an-engine)

</td>
<td width="50%">
  <a href="docs/reference.md#choosing-an-engine"><img src="docs/media/feature-engines.jpg" alt="O1, W1 and A1 each plug a differently shaped engine module into their own laptop" width="100%" /></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Handoffs and acceptance

Every message between members is numbered, stored and marked as delivered or not. Before delivery, `accept --strict` checks the evidence item by item. Task records are cleaned up only after you explicitly agree.

[Docs →](docs/guide.md#task-records)

</td>
<td width="50%">
  <a href="docs/guide.md#task-records"><img src="docs/media/feature-handoff.jpg" alt="W1 hands a sealed envelope to O1, who holds an acceptance checklist; a drawer between them stores their messages" width="100%" /></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Change members mid-task

Add, remove or replace Workers and Advisors while a task is running. Before replacing a Worker, make sure the old one has stopped writing.

[Docs →](docs/guide.md#changing-members-mid-task)

</td>
<td width="50%">
  <a href="docs/guide.md#changing-members-mid-task"><img src="docs/media/feature-members.jpg" alt="W1 closes its laptop and stops work while W2 arrives with its own laptop to take over" width="100%" /></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Restore after a restart

After your computer, Herdr or Rex restarts, run the read-only preflight, confirm, and rebind the original team. Each member keeps its conversation. On Rex, `nakama rebind --all` restores teams one by one. Orca does not support this yet.

[Docs →](docs/guide.md#restoring-after-a-restart)

</td>
<td width="50%">
  <a href="docs/guide.md#restoring-after-a-restart"><img src="docs/media/feature-restore.jpg" alt="Three terminals disconnected by a restart light up again after a checklist, and O1, W1 and A1 each keep their own conversation" width="100%" /></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### Project context across repositories

Register background for a repository and every member receives it at initialization. To also load the context of directly linked repositories, confirm them in the picker when you create the team, or use `up --related`.

[Docs →](docs/reference.md#project-context-and-related-repositories)

</td>
<td width="50%">
  <a href="docs/reference.md#project-context-and-related-repositories"><img src="docs/media/feature-projects.jpg" alt="Two project folders joined by a chain bridge, where O1 passes project notes to W1" width="100%" /></a>
</td>
</tr>
</table>

**Also included:**

- **[Hand over an existing session](docs/reference.md#usage)**: pass a task you are already discussing with an agent to a new team with `up --roles ow --handoff`.
- **[Context compaction](docs/reference.md#compaction-thresholds)**: whether it is automatic depends on the engine, the runtime and [long-task](https://github.com/forsakesoul/awesome-skills/tree/main/long-task). To check an Owner or Advisor, run `nakama status` in that member's own pane and read `auto_compact` on its line.
- **[What needs you](docs/reference.md#scripting-and-things-that-need-you)**: system notifications, `nakama attention` across all teams, `status --json` for scripts, and an optional scheduled check, `nakama watch install` (macOS, not installed by default).
- **[Team presets](docs/reference.md#create-a-team-from-a-named-preset)**: `up --preset` builds a usual line-up in one command.
- **[Reopen a closed role](docs/guide.md#reopening-a-closed-role)**: `nakama reopen` brings a closed pane back with its original conversation.
- **[Task report](docs/reference.md#task-report)**: `nakama report` sums up rounds, reviews, time, tokens and an estimated cost of one task, per round too; `--findings` lists what went wrong on the way, and `--history` lists tasks already cleaned up.
- **[Company gateways](docs/guide.md#use-a-company-gateway-for-selected-members)**: load a local environment file for the members you choose. Credentials stay on your machine.
- **[iPhone](docs/rex-ios.md)**: create a team or give the Owner more work from Rex for iOS.
- **[Automatic initialization](docs/guide.md#configuration)**: off by default so that you can check models and permissions first. Creating a team with `--handoff` always initializes it that time.
- **[English and Chinese](docs/guide.md#configuration)**: the interface and prompts follow your system language, or set `NAKAMA_LANG`.
- **[Problem reports](#reporting-problems)**: `nakama bug` turns recent errors into a redacted issue. You see it first, and nothing is sent automatically.

## Nakama at a glance

![Nakama overview: one Owner, 1–4 Workers and 0–4 optional Advisors work in defined roles; Nakama creates the team with the counts you choose, initializes it, shows its status, rebinds it after a restart, and adds, removes or replaces members mid-task.](docs/media/nakama-overview-en.png)

## Supported engines and runtimes

<p>
  <a href="https://claude.com/product/claude-code"><kbd><img src="https://www.google.com/s2/favicons?domain=claude.com&amp;sz=64" alt="" width="16" valign="middle" /> Claude Code</kbd></a> &nbsp;
  <a href="https://github.com/openai/codex"><kbd><img src="https://www.google.com/s2/favicons?domain=openai.com&amp;sz=64" alt="" width="16" valign="middle" /> Codex</kbd></a> &nbsp;
  <a href="https://pi.dev"><kbd><img src="https://pi.dev/favicon.svg" alt="" width="16" valign="middle" /> Pi</kbd></a> &nbsp;
  <a href="https://antigravity.google/docs/overview/?tab=cli"><kbd><img src="https://www.google.com/s2/favicons?domain=antigravity.google&amp;sz=64" alt="" width="16" valign="middle" /> agy (Antigravity CLI)</kbd></a> &nbsp;
  <a href="https://qoder.com/cli"><kbd><img src="https://www.google.com/s2/favicons?domain=qoder.com&amp;sz=64" alt="" width="16" valign="middle" /> Qoder</kbd></a>
</p>

| Runtime | Support |
| --- | --- |
| [Herdr](https://herdr.dev) | Full workflow with all five engines. [Install the native plugin](#install) and use keyboard shortcuts. |
| [Rex](https://www.superlogical.com/rex) | Full workflow with all five engines, from the command palette or terminal. See [Running on Rex](docs/guide.md#running-on-rex). |
| [Orca](https://orca.dev) | Preview. Codex and Claude Code only, with no automatic compaction and no rebinding: after a restart, run `nakama down` and create the team again. Interrupt members manually. See [Running on Orca (preview)](docs/guide.md#running-on-orca-preview). |

## Install

The Herdr plugin requires macOS and Herdr 0.9.3 or later. For [Rex](docs/guide.md#running-on-rex) or [Orca](docs/guide.md#running-on-orca-preview), skip to the instructions for your runtime.

### Build with Go

Herdr runs the build in the plugin manifest. You'll need Go 1.24 or later.

```sh
herdr plugin install forsakesoul/nakama
```

For local development, run `go build -trimpath -o bin/nakama ./cmd/nakama` followed by `herdr plugin link "$PWD" --enabled` in your checkout. Rebuild after each `git pull`.

### Without Go: use a release package

The release archive already contains the compiled binary, so you need neither Go nor a clone:

```sh
arch="$(uname -m | sed 's/x86_64/amd64/')"
dir="$HOME/.local/share/herdr-nakama"
mkdir -p "$dir" && curl -fsSL "https://github.com/forsakesoul/nakama/releases/latest/download/nakama-darwin-$arch.tar.gz" | tar -xz -C "$dir" --strip-components=1
```

For Herdr, link the extracted directory in the same shell.

```sh
herdr plugin link "$dir" --enabled
```

Packages are available from v0.0.3 onward. To pin a version, replace `latest/download` in the download URL with a release path such as `download/v0.0.3`. To upgrade, repeat the download and extraction step with the new version. From v0.2.12, release packages are signed with a Developer ID and notarized by Apple after publication.

### Configure Herdr and bind shortcuts

Both installation methods use the same local settings. This creates `config.local.json` with permissions `0600` only if neither config file exists. [Choose models](docs/guide.md#configuration) available on your machine before you create a team.

```sh
cfg="$(herdr plugin config-dir forsakesoul.nakama)/config.local.json"
[ -e "$cfg" ] || [ -e "${cfg%/*}/config.json" ] || (umask 077 && mkdir -p "${cfg%/*}" && curl -fsSL https://raw.githubusercontent.com/forsakesoul/nakama/main/config.example.json -o "$cfg.tmp" && mv "$cfg.tmp" "$cfg")
```

Append these shortcuts to `~/.config/herdr/config.toml`.

```toml
[[keys.command]]
key = "prefix+u"
type = "plugin_action"
command = "forsakesoul.nakama.pick"
description = "nakama: open the team panel"

[[keys.command]]
key = "prefix+i"
type = "plugin_action"
command = "forsakesoul.nakama.init"
description = "nakama: init (initialize the team of the current anchor)"
```

Save the file and reload the configuration.

```sh
herdr server reload-config
```

## Quick start

1. **Create a team.** In a Herdr pane inside your project directory, press `prefix+u` to open the team panel, then `m`. Choose the engine for each role and the number of Workers and Advisors. Press Enter to accept a default, or choose `none` if you don't need an Advisor.
2. **Initialize.** The plugin opens one pane per member in the current tab and starts the agents. Once they are all up, clear any approval prompts first, then press `prefix+i`. Each member receives its role description and the collaboration rules.
3. **Assign the task.** Describe the request and acceptance criteria in the Owner's pane. The Owner hands the work to the Workers, checks their results and asks the Advisors for a review when needed.

Each pane is labelled with its member key, such as `O1`, `W1` or `A1`. Use that key to choose a member when you replace one. To see team status, run `herdr plugin action invoke status --plugin forsakesoul.nakama`.

Run `nakama` in a terminal (in Rex, also the *Nakama: teams* palette action) to open the team panel: every team on this machine, grouped by what needs you, what is in progress and what is idle, and Enter jumps to its terminal (Rex and Herdr). `n` renames the tab of the selected team's Owner. One panel stays open in a Rex session or Herdr workspace named Nakama and refreshes itself; opening it again switches back to it. See [the team panel](docs/guide.md#the-team-panel).

### Hand a task from an existing session to a team

Have your current agent write the task to `./task.md`, then run `nakama up --roles ow --handoff ./task.md`. Nakama creates and initializes the team and sends the task to the Owner. If you need an Advisor, replace `ow` with `oaw` and configure an Advisor engine. See [`up --roles` and `up --handoff`](docs/reference.md#usage).

## Documentation

| Topic | Where to look |
| --- | --- |
| Members, restarts and task records | [Changing members mid-task](docs/guide.md#changing-members-mid-task) · [Restoring after a restart](docs/guide.md#restoring-after-a-restart) · [Task records](docs/guide.md#task-records) |
| Other runtimes | [Rex](docs/guide.md#running-on-rex) · [Orca (preview)](docs/guide.md#running-on-orca-preview) · [iPhone](docs/rex-ios.md) |
| Configuration and upgrades | [Configuration](docs/guide.md#configuration) · [Company gateway](docs/guide.md#use-a-company-gateway-for-selected-members) · [Upgrading](docs/guide.md#upgrading) · [Moving from herdr-nakama](docs/guide.md#moving-from-herdr-nakama) |
| Every command, rule and known limitation | [Reference](docs/reference.md) · [Command usage](docs/reference.md#usage) |
| What each role actually receives | [Shared protocol and role prompts](prompts/en/) |
| Demo | [Project page](https://nakama.forsakesoul.cc/#en) |

## Reporting problems

When something goes wrong, run `nakama bug`. It collects the version, environment and recent errors from a local log, hides team, task and repository names, paths and credentials, and shows you the full text. The browser opens a prefilled issue only after you confirm, and you submit it yourself. Nakama uploads nothing. See [the reference](docs/reference.md#state-and-safety).

## Why "Nakama"

*Nakama* (仲間) is what Luffy calls his crew in *One Piece*: companions. The Owner is the captain, who sets the course, hands off the work and accepts the result, and edits directly only for trivial changes such as a version number or doc wording when nothing else is in flight. Workers are the crew: they make the rest of the code changes and report back when done, blocked or running out of context. The Advisor is the navigator, an optional role that checks the plan and the changes independently. Each member has its own pane and engine, talks through NOTICEs and answers only for itself. After a restart, `nakama rebind` finds the same crew again, like a Vivre Card. The name is a tribute: this project is not associated with *One Piece*, Eiichiro Oda, Shueisha or Toei Animation.

## Community

Community link: [LINUX DO](https://linux.do/)

## Acknowledgements

- [Herdr](https://herdr.dev) ([herdrdev/herdr](https://github.com/herdrdev/herdr), Apache-2.0) — the terminal multiplexer for coding agents that Nakama plugs into; every pane, agent and rename goes through its CLI.
- [Rex](https://www.superlogical.com/rex) — the terminal multiplexer that Nakama also runs on; blocks, program status and input go through its CLI.
- [Orca](https://orca.dev) ([stablyai/orca](https://github.com/stablyai/orca), MIT) — the agent terminal workspace that Nakama can also run on (preview); members are driven through its CLI.
- [motion-use](https://github.com/leeguooooo/motion-use) (MIT) — used to direct and render the usage video, including its subtitle, text and narration checks.
- [Azure AI Speech](https://azure.microsoft.com/products/ai-services/ai-speech) — neural text-to-speech for the video narration.

## License

[MIT](LICENSE)
