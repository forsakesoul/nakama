# Nakama guide

English | [简体中文](guide.zh-CN.md)

To install Nakama and create your first team, start with the [README](../README.md). For every command and rule, see the [reference](reference.md).

- Day to day: [Changing members mid-task](#changing-members-mid-task) · [Restoring after a restart](#restoring-after-a-restart) · [Task records](#task-records)
- By runtime: [Running on Herdr](#running-on-herdr) · [Running on Rex](#running-on-rex) · [Running on Orca (preview)](#running-on-orca-preview) · [Using an iPhone](rex-ios.md)
- Settings and upgrades: [Configuration](#configuration) · [Company gateway](#use-a-company-gateway-for-selected-members) · [Upgrading](#upgrading) · [Moving from herdr-nakama](#moving-from-herdr-nakama)

## Changing members mid-task

Press `prefix+u` again in any pane of the team (in Rex, run *Nakama: manage this team*) to open its management menu in a floating window. Pressing `m` in [the team panel](#the-team-panel) opens the same menu:

| Key | Action |
|---|---|
| `n` / `a` | Add a Worker / an Advisor |
| `r` / `x` | Remove a Worker / an Advisor |
| `w` / `v` | Replace a Worker / an Advisor (to change its engine, or to swap out a member that is stuck) |
| `c` | Clean up task records |
| `b` | Rebind the team after a restart (shown only when needed) |
| `d` | Disband the team: its state is archived and panes stay open |

- After adding or replacing, wait for the new member to start, then press `prefix+i` once more: the new member is initialized and the others receive the updated member list.
- New members only open in the current tab. A team keeps at least 1 Worker, has at most 4 Workers and 4 Advisors, and its Owner cannot be replaced.
- The pane of a removed or replaced member is left open for you to close. Before replacing a Worker, make sure the old one has stopped writing, so two Workers never edit the same scope at once.
- When a role has more than one member, removing or replacing first asks for the member key (for example `W2`).

## Reopening a closed role

Start with `nakama attention`: it lists closed panes and everything else that needs you, with the command to run.

To keep talking to a role whose pane you closed, run `nakama reopen <team id>` on the machine that created the team to see each member's state, then reopen with `--member <member key>` (or `--all`). Current members rejoin the team and can send and receive again; retired members and disbanded teams only get their conversation history opened. If every pane of the team is closed, run it from a new pane in the project directory. Details are in the [reference](reference.md#reopening-a-closed-role).

## Restoring after a restart

After a computer or Herdr restart every pane gets a new terminal ID, so the team has to be rebound before you can use it again:

```sh
nakama rebind --team <id> --preflight      # read-only: lists what changed
nakama rebind --team <id> --confirm-anchor <new anchor terminal>
```

Add the confirmation arguments the preflight asks for. You get the original team back, and each member keeps its conversation. For the refusal conditions and what to do after a partial failure, see the [reference](reference.md).

If a Worker or Advisor cannot be recovered (its pane was closed, or its session was replaced by another one), the preflight refuses and suggests adding `--retire <member-key>`: that retires those members in the same rebind (panes kept) and rebinds the others as usual. Use `add` afterwards to bring the team back to size.

You can also press `prefix+u` in any pane of the team and choose `b`: it shows the same preflight and, once you confirm, rebinds with the values it observed.

## Running on Herdr

Install the plugin and bind the shortcuts as described under [Use with Herdr in the README](../README.md#use-with-herdr). Day to day:

- `prefix+u` creates a team in a pane that has none, and opens the management menu in a pane of a team.
- `prefix+i` initializes the team of the current anchor.
- `prefix+m` opens [the team panel](#the-team-panel).
- `herdr plugin action invoke status --plugin forsakesoul.nakama` shows team state; `herdr plugin log list --plugin forsakesoul.nakama` shows what the actions printed.

## Running on Rex

Nakama runs the same full workflow in [Rex](https://www.superlogical.com/rex): create and initialize a team, send messages, add or remove members, automatic compaction, and rebinding after a restart, with all five engines.

- **Install.** Follow [Use in Rex in the README](../README.md#use-in-rex). Rex has no plugin manager; Nakama never starts a Rex server on its own.
- **Actions and key bindings.** With `rex/nakama.lua` loaded from `~/.config/rex/init.lua`, the command palette then has *Nakama: manage this team (create, add, replace, remove)* (`nakama_pick`), *Nakama: open the team panel* (`nakama_panel`), *up*, *init*, *status* and *rebind*. `nakama_panel` switches to [the resident panel](#the-team-panel), creating it first if needed; the other actions open a floating terminal in the focused block's directory, and `nakama_pick` shows the block's management menu there, or creates a team when the block has none. All of them use the focused block as the anchor. Bind them with `rex.bind`, for example `rex.bind("shift+cmd+u", "nakama_pick")`, `rex.bind("shift+cmd+i", "nakama_init")` and `rex.bind("shift+cmd+j", "nakama_panel")`.
- **From the command line.** In a Rex terminal in your project directory, `nakama up …` and `nakama init --team <id>` work as in Herdr. Members open as split blocks labelled O1, A1…, W1…; init runs once each agent reports its status in Rex.
- **Automatic compaction** needs a [long-task](https://github.com/forsakesoul/awesome-skills/tree/main/long-task) that supports Rex (its `contract` lists `rex` under `hosts`); with an older one, `status` run in the Owner's or an Advisor's own block shows `auto_compact=disabled(long_task_no_host)` on its line. Codex members are started with `--no-daemon` so Nakama can find their session.
- **After a Rex restart.** Blocks and their labels come back as shells, and `nakama status` shows the members as `binding=resumable`. You can select the team in [the team panel](#the-team-panel) and press Enter or `r`. In any block of the team, run the `Nakama: rebind` action from the command palette (or run *Nakama: manage this team* and choose `b`). It runs the read-only preflight and lists each member that will resume its frozen session; answer `y` to resume the sessions and rebind the team, or `n` to change nothing. The command-line two steps still work: `nakama rebind --team <id> --preflight`, then `nakama rebind --team <id>` with the confirmation arguments the preflight asks for. Each member is started again in its own session (`claude --resume`, `codex resume`, `pi --session`, `agy --conversation`, `qodercli --resume`). The anchor shell needs `--confirm-anchor` as in Herdr; an anchor that was an agent is not resumed for you and must be restored by hand.
- **Several teams at once.** Run `nakama rebind --all`, read the list, then answer `y`. A team that needs extra confirmation is left out, with the reason and the single-team command. Codex and agy are not started by Rex after a restart by default; see [the reference](reference.md#after-a-rex-restart) for how to turn that on and what it affects.
- **Messages and open requests.** Once the team is rejoined, messages that were queued for background delivery before the restart continue on their own; requests that were delivered but not yet reported are listed so you can nudge them. Messages already queued before upgrading to 0.2.37 are not continued: `--resend` them. See [the reference](reference.md#busy-recipients-and-delivery-status) for the conditions.
- **Session names.** With Rex session naming on, members may overwrite the name you gave the session; creating a team prints the command that turns it off, `rex skill setup --session-naming=false`. See [the reference](reference.md#running-on-rex).
- **Where data lives.** Team state is under `runtimes/rex/` in the state directory and task records in `.nakama-rex/<team id>/`, separate from Herdr and Orca teams. When a team id exists in more than one runtime, choose with `NAKAMA_RUNTIME=herdr|orca|rex`. Herdr running inside a Rex terminal is treated as Herdr.

To create or continue a team from your iPhone, see [Using Nakama on Rex for iOS](rex-ios.md). For runtime details, see [Running on Rex in the reference](reference.md#running-on-rex).

### The team panel

Run `nakama` with no arguments in any terminal, press `prefix+m` in Herdr (the `panel` action), or run *Nakama: open the team panel* in Rex.

There is one panel and it stays open: in a Rex session named Nakama, or in a Herdr workspace named Nakama. When it is already running, all three entries switch to it instead of opening another. Outside Rex and Herdr (Orca included) the panel runs in the current terminal. When a launch has an unknown result or the host cannot be read, you are told and no second panel is created.

The panel needs no other app. It lists every team on this machine (Herdr and Orca teams too), grouped as needs you, done, stalled, in progress, idle, resting and closed; teams whose state cannot be read are listed as unknown. Needs you holds only teams waiting for your approval (a choice or permission dialog read on screen, “may be waiting for your approval” for an engine whose dialogs are not recognised); other problems keep the team in its group and its row says what to do.

The first line is the conclusion: how many teams wait for you, are done, working, stalled, unknown, idle or closed, leaving out the zeros. Click one to show only those teams, click again or press `Esc` to clear; the filter and the search apply together. When a team has just finished, the line announces it instead. On the right are today’s tokens and cost of all teams since local midnight, dropped first when space runs out. `≥` means not everything could be read, so the real number is higher; `—` means it could not be read.

Each row shows the number, a status block, the project, the task, and the current task’s time and estimated cost. Teams that need you, are stalled or are in progress take two lines; the second says who is doing what, for how long, and whether you need to go to its window. The two lines are one item for the arrow keys and clicks. Other states take one line. A narrow window drops the cost first, then the time.

From 150 columns the panel has two columns: the list on the left and the details of the selected team on the right (whether you need to act, then members, rounds, totals and older open requests). Narrower, the details are below the list. The picture is at most 200 columns wide. The details open with “nothing needs you right now” only when the records were read in full and no member is blocked; otherwise they say who is blocked, whose status cannot be read, or that the records are incomplete. Resting members do not count. The list names blocked members too (what they wait for is not recognised, so the team is not under needs you): an idle team shows it in place of the time, a team in progress opens its second line with it; a member whose screen is back at the input box is not reported.

Below the list are the details of the team under the cursor; moving there is enough, no key is needed:

- Totals: rounds, time taken, messages you sent, messages delivered between members (“team”), tokens and cost.
- Each round: what it was, who did it, time, your messages and team messages (one bar in two parts, drawn with two different characters without colour), tokens and cost; a running round is marked `●`. The latest 4 entries are listed and earlier ones merged into one line; press `t` for all of them. What cannot be tied to a round has its own line.
- Members: engine, status, what each is doing and for how long, how many messages you sent each, and cost (dropped one by one when the window is too narrow). At 120 columns they sit on the right; narrower, press `→` to show them instead. On a phone width “you” and “team” read as `4/0`.
- A team with no task shows rounds, your messages, tokens, cost and members since it was created, without “team” or a round table.
- In a short window the details shrink to one line of totals and the list comes first; `t` still shows everything.

The time of a running task keeps counting and stops when no request is open.

Both columns use the same colours and icons for the status blocks, with a sea and a small scene showing a boat for each working or stalled team. While the panel has focus the icons and the sea change frame on each beat; without focus, with the timer stopped or under `NO_COLOR` they stay still. The configuration file can change this:

```json
{ "panel": { "icons": "voyage", "motion": "on" } }
```

`icons` is `voyage` (default), `animals` or `none` (words only, no sea); `motion` is `on` (default) or `off`. Any other value falls back to the default with one notice. Reopen the panel after changing it.

The closing time is the last change to the team state or its task records. Only the 3 most recently closed teams are listed; select the line with the rest and press Enter or `→` to show them, `←` to fold them again. Search looks at all of them.

The panel updates itself. On Rex a member state change shows within a few seconds; on Herdr it saves power rather than being instant and a change usually shows within tens of seconds. Either way it is current within a few seconds after you switch back. The top right reads how long ago it was updated, "last seen" (just opened, new state not read yet) or how long ago the host was lost. The cursor follows the selected team and member and a refresh never moves it; while a confirmation, rename, search or menu is open the screen holds still and updates afterwards. For 0.7 seconds after the selected team disappears and the cursor moves, Enter, `s`, `r`, `a` and `n` are ignored.

 The list is drawn from the last result first and live status follows. With no team yet, press `m` to create one.

| Key | Effect |
| --- | --- |
| ↑↓ | Move |
| Enter | Jump to the member waiting for you, else the Owner; when the window to act in belongs to another team, nothing is jumped to and the panel names the team and window |
| → ← | `→` goes into the members in the details and shows the team id and acceptance counts, `←` goes back; inside, ↑↓ move between members and Enter, `s` and `r` act on that member only |
| `t` | Show all rounds full screen (leaves the members), ↑↓ scroll, press again for the list |
| `s` / `r` | Rest / wake resting members, or rebind a team after a restart (Rex only) |
| `n` | Rename the Rex window or Herdr tab the Owner is in |
| `Esc` | Cancel step by step: search, filter, all rounds, members, message; with nothing left, one press shows a hint and a second within 1.5 seconds quits (holding the key does not) |
| `a` | Archive the team (asks first; same as `nakama down`) |
| `/` | Search by project, task title, short team number or team id |
| `m` | Create or manage the team of the pane you last came from; refused when that pane is closed or changed directory |
| `b` | Report a problem: shows the full text first, opens the browser only if you answer `y` (same as `nakama bug`) |
| `?` / `q` | Help / quit (`Ctrl-C` quits too) |

The two bottom lines list only the keys that work on the selected row; under 45 columns there is a single line, `ret n ? q`.

**Clicking.** Underlined text and shaded blocks can be clicked: a project name selects the team and does what Enter does; a member number selects that member and goes there; elsewhere on a row only selects it; the bottom keys, the search box and the "ret open" block at the end of the selected row press that key; the wheel is ↑↓. Archiving still asks for `y`. The mouse is ignored in a confirmation, a rename and the device list, and while searching only rows can be clicked. Clicks in the half second after the panel opens, is switched back to or gains focus are dropped. Press and release must land on the same thing, and nothing runs if the screen changed in between. Dragging and hovering are not supported; to select text in the panel most terminals need `Shift` held while dragging. Without colour the blocks are shown in square brackets.

**Values that change.** Teams and rounds in progress, working members and today's total are bright, with a green dot before the status of rounds and members (a team’s status is a colour block); a value that just changed flashes on a green background for about a second (an elapsed time ticking along does not); finished ones are grey.

On Enter, a resting target is woken first and only that member (the others wake when a message reaches them). When an identity does not match, the state cannot be read or an operation is unconfirmed, the panel only says why and which command comes next. Members in the details read "awaiting rebind", "exited, resumable" or "unverified".

**Rebinding in the panel after a Rex restart.** Press Enter on a team whose target member awaits rebinding: the panel lists the members it will resume and any change to the anchor terminal, runs after you type `y` and Enter, and then jumps. When only other members await rebinding, Enter jumps as usual and `r` rebinds. With resting members in the team, `r` still wakes. Cases that need your judgement only show the reason and the single-team command.

When the top reads "N team(s) waiting to rejoin after a restart", press `R`: it lists the teams that can be rejoined and the ones to handle one by one, rejoins after a single confirmation, and ends with the reason and next step for any team left.

**Resuming a team that was closed.** When every member pane is closed, Enter first names the members it will resume and runs only on `y`. It reuses the anchor pane when that is still the recorded one; when the anchor is closed too, a Rex team gets a new session in its directory, and for a Herdr team see below.

A single-key `y` confirmation does not accept `y` within 0.7 seconds of appearing; rebinding asks for `y` and Enter.

**Herdr teams** do not record which Herdr session they live in, and the panel only sees the current one:

- Jumping checks the member's agent name and identity and switches only when they match. An uncertain result is reported and not retried. Herdr shares the focus of a session, so **every client attached to that session switches together**.
- When neither the anchor nor the members can be found, the list says "not found in this session" rather than closed. Enter first tells you to open it in the other session if it is there. Only after you confirm it really is closed with `y` does the panel create a workspace in the current session and resume it; it refuses while a member's original conversation is still running.
- If that resume fails, the new workspace is closed automatically only while it is still an empty shell; otherwise it is kept and you are told.

Orca teams are listed, and Enter shows the terminal and the command to switch by hand.

**Renaming** (`n`) renames the Rex window or Herdr tab the Owner is in now; agent names are untouched. The current name is prefilled, Enter confirms and `Esc` cancels; an empty or unchanged name writes nothing. The Owner and the tab are checked when the input opens and again on confirm, and any change cancels. Rex names are limited to 128 characters.

**The panel stays after a jump**; press the shortcut to come back with the cursor, the selected member and the search as they were. Pressing the panel shortcut again while in the panel takes you back to the pane this device just left; if that pane is closed or none is recorded, you stay in the panel and it says why.

**Several computers.** Only the device you are using is switched: Enter switches the one operating the panel, the shortcut switches the one it was pressed on, and there is nothing to choose. When the device cannot be told and several apps are connected, the panel lists them and asks once, for that jump only. To jump from the panel on a computer, turn on Remote Control under Settings > General in Rex on that computer (once); using only the shortcut to go to the panel and back does not need it. Rex shares the current window and focus of a session: another computer that is looking at the same session sees the window change too; other sessions are not affected.

## Running on Orca (preview)

Nakama can also create and run a team in Orca terminals. The first release supports Codex and Claude Code members only.

https://github.com/user-attachments/assets/f6404f73-84cd-421e-a3b9-58ffbfe51fd3

Running on Orca · 55 seconds, Mandarin audio and Chinese captions

- **Install.** Follow [Use in Orca in the README](../README.md#use-in-orca-preview).
- **Create and initialize.** In an Orca terminal opened in your project directory, run `nakama up --owner <cc/model> --worker <codex/model:effort>` with engines you can actually use, wait until the agents show up in Orca, then run `nakama init --team <id>`. Always write the Codex model explicitly: Orca's default Codex model is not available on some accounts.
- **Preview limits.** Only Codex and Claude Code are available. Automatic compaction is disabled (`auto_compact=disabled(orca_unsupported)`). Orca does not support `rebind`. After a restart, run `nakama down` and create the team again. Interrupt members manually.
- **Where data lives.** Team state is under `runtimes/orca/` in the state directory, and task records are in `.nakama-orca/<team id>/` inside the project. Both are separate from Herdr teams, so a Herdr team and an Orca team never overwrite each other.
- **Using Herdr and Orca together.** If you start Herdr inside an Orca terminal, or a Herdr team and an Orca team share an id, choose the host with `NAKAMA_RUNTIME=herdr` or `NAKAMA_RUNTIME=orca`.

Details and refusal conditions: [Running on Orca in the reference](reference.md#running-on-orca-first-release).

## Task records

A Herdr team keeps handoffs, reports and review conclusions in `.nakama/<team id>/` inside the project, which is kept out of Git by default. Rex teams use `.nakama-rex/<team id>/` and Orca teams use `.nakama-orca/<team id>/`. Nothing is deleted when a task finishes: the Owner cleans up only after you say so, or you can do it yourself with `c` in the management menu or `nakama clean`. Before delivery the Owner must pass `nakama accept --team <id> --task <task_id> --strict`, which checks the acceptance checklist in the handoff against each report's evidence. Evidence covers only the code snapshot it was taken from, so a code change within that scope or a missing required review is listed as a gap with a remedy. `clean` repeats the same check before deleting and keeps a task with gaps; the one exception is a legacy team without an index that meets the conditions in the reference, which is deleted with a warning and no `--force`. `--force` deletes any task with gaps, and that does not mean acceptance passed. See [Task directory and cleanup](reference.md#task-directory-and-cleanup). Members exchange messages through `nakama send`, which numbers each message, stores its body here and records delivery in a ledger; `nakama status` lists requests still waiting for an answer and messages that were not delivered.

To see how many rounds a task took and where the time and tokens went, run `nakama report --team <id> --task <task_id>`. It only reads the ledger and local transcripts, and the Owner attaches it at delivery. If the Owner made visible or irreversible choices for you along the way, its delivery reply (not the report output) also lists them under “Decisions made for you”. The cost figure is an estimate at public list prices, not a bill. Add `--findings` to list failed results, blocks, follow-up handoffs, repeated rejections and valid rulings of that task. `nakama report --history` shows the summaries `clean` saved for earlier tasks. See the [reference](reference.md#task-report) for what each number means.

## Configuration

Config directory: `$HERDR_PLUGIN_CONFIG_DIR` (injected by Herdr), otherwise `${XDG_CONFIG_HOME:-$HOME/.config}/nakama`.
If installation did not already create a configuration, copy [config.example.json](../config.example.json) to `config.local.json` in that directory. Set role defaults, model aliases, provider and local paths there. If `config.local.json` is missing, Nakama reads the existing `config.json`.

- **Choose engines.** Enter a model directly, such as `cc/haiku`, or use an alias from `engine_map`. The sample `claude` alias selects a model by role. For Pi, set `default_profile.pi_provider` first. See [Choosing an engine](reference.md#choosing-an-engine) for the full `<launcher>/<model>[:effort]` syntax.
- `projects` gives a repository its team-name prefix and a project context file that every member receives at initialization.
- On first use, Nakama shows the `nakama project init` command to generate context and link repositories. Use `nakama project unlink` to remove a link. [Project context and related repositories](reference.md#project-context-and-related-repositories)
- To let the Owners of two linked repositories sync with each other, run `nakama project grant` in a terminal outside any team. [Authorize cross-repository sync](reference.md#authorize-cross-repository-sync)
- `default_profile.auto_init: true` initializes the team right after it is created or a member is added or replaced. It is off by default so that you can check each pane's model and permissions first. An `up` with `--handoff` always initializes that time, whatever this setting says.
- **Fixed line-ups.** `nakama up --preset solo|review|team` uses a built-in preset; define your own in `default_profile.presets`. See [presets](reference.md#create-a-team-from-a-named-preset).
- **Know when you are needed.** Without the scheduled check, a system notification is raised only when a message cannot be delivered because the member is waiting for you to answer a dialog, and in a Rex team not while you are looking at that member (macOS, [conditions](reference.md#system-notifications)); BLOCKED reports and re-delivery giving up show in the panel and in `attention`; `nakama attention` lists pending items across all teams. `nakama watch install` optionally checks on a schedule (macOS, not installed by default). See [scripting and attention](reference.md#scripting-and-things-that-need-you).
- **Compact context.** To see whether an Owner or Advisor can compact itself through long-task, run `nakama status` in that member's own pane and read `auto_compact` on its line. Worker lines do not have this field.
  - `enabled`: once it reaches the threshold, the member compacts its context at a safe stopping point without asking you again.
  - `disabled(<reason>)`: the member only reports that it reached the threshold and why it did not compact, and points you to a manual `/compact`.
  - `disabled(other_terminal)`: you are looking from another terminal, so this says nothing about the member. Check again in its own pane.
  - The engine's built-in compaction is separate from this field. When a threshold was set at launch, Claude Code, Codex and agy compact a Worker once it gets there. For the Owner and Advisors they step in only at a higher fallback threshold, if the compaction above was missed. Codex gets no threshold when its window is unknown or the result is below 60,000 tokens, so this is not guaranteed.
- The language of the interface and prompts is set by `NAKAMA_LANG=en|zh` and otherwise follows the system locale; set it in the environment that starts Herdr. With Rex, put it in `~/.zshenv` or `~/.zprofile`: Rex starts commands with a login shell, which does not read `~/.zshrc`. In a shell startup file it must be exported (`export NAKAMA_LANG=zh`); a plain assignment is not passed to child processes.

Project context and cross-repository teams · 49 seconds, Mandarin audio and Chinese captions

https://github.com/user-attachments/assets/17e57c2f-5797-4bd9-993b-0c3ef1a781c2

### Use a company gateway for selected members

Skip this step if you normally start Claude Code directly. If you load an environment file to connect to a gateway, Nakama can load it for just the members you choose.

For example, to route only the Worker through the gateway, edit these entries in your existing `config.local.json`. Keep the other settings. Use the absolute path to a trusted local file and replace `<model>` with a model your gateway serves.

```json
{
  "default_profile": {
    "cc_env_file": "/Users/yourname/.config/claude/work.env",
    "engine_map": {
      "gw": "ccenv/<model>"
    }
  }
}
```

Choose `gw` for the Worker and keep your usual models for the Owner and Advisors. The sample alias `gw` uses `ccenv` to load the file before launching Claude Code. Keep credentials in the local environment file.

For separate gateways, see [Multiple Claude Code environments](reference.md#multiple-claude-code-environments).

## Upgrading

If you are still on 0.0.44 or earlier, read [Moving from herdr-nakama](#moving-from-herdr-nakama) first.

Check what you have and what is available with `herdr plugin action invoke version --plugin forsakesoul.nakama`, and upgrade with the `update` action (or `bin/nakama update` in the plugin directory). How it upgrades depends on how you installed: a GitHub install is handed to `herdr plugin update`; a linked release package is downloaded, checked against `SHA256SUMS` and replaced in place; a source checkout is left alone and you are told to `git pull` and rebuild. A linked source checkout must be rebuilt after every `git pull`: until you do, every `nakama` command warns on stderr that the binary is older than the checkout. Incompatible changes bump the minor version (`0.0.x → 0.1.0`); upgrades and that warning then point you to the release notes, so read them before continuing with existing teams. Run `herdr server reload-config` afterwards.

Teams created with 0.0.16 keep their shared protocol and role templates across upgrades. An older team reporting drift can recover from the trusted templates used at creation. Run `nakama restore-rules --team <id> --from /path/to/trusted-old-copy/prompts/en` with the team's original language, then reread `rules` in each affected member pane.

## Moving from herdr-nakama

The repository moved to [forsakesoul/nakama](https://github.com/forsakesoul/nakama). The old GitHub URLs redirect, and the old project page redirects to the new one. The plugin ID `forsakesoul.nakama`, the `nakama` CLI, `NAKAMA_*` variables, config, state and task directories, team IDs and key bindings are unchanged, so running teams need no migration, and there is nothing to roll back.

Installs at 0.0.44 or earlier need a one-time upgrade, because their `nakama update` and `version --check` cannot follow the rename redirect:

- GitHub install: `herdr plugin update forsakesoul.nakama`.
- Release package: rerun the [release download command](../README.md#without-go-use-a-release-package), or run `NAKAMA_RELEASE_BASE_URL=https://github.com/forsakesoul/nakama nakama update --yes`.
- Source checkout: optionally run `git remote set-url origin https://github.com/forsakesoul/nakama.git`, then `git pull` and rebuild.

Japanese was removed in 0.1.0. Japanese locales now get English CLI output and prompts; set `NAKAMA_LANG=zh` or `en` explicitly if you prefer another language. Teams created with rule snapshots keep their frozen rules. A team created before rule snapshots existed with Japanese prompts must run `nakama restore-rules --team <id> --from <prompts/ja from release v0.0.44>`, or be recreated.
