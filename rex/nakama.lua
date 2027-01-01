-- Nakama actions for Rex. Load this file from ~/.config/rex/init.lua and reload the config:
--
--   dofile("/path/to/nakama/rex/nakama.lua")   -- then: rex config reload
--
-- It uses bin/nakama next to this directory; set NAKAMA_BIN before dofile to use another binary.
-- nakama_panel switches to the resident panel (in its own "Nakama" session), creating it first
-- when none is running; the focused block is remembered as the anchor for "m" in the panel.
-- Every other action opens a floating terminal in the focused block's directory and runs nakama there with
-- the focused block as the anchor. The overlay closes when the command completes. Actions other than pick
-- and rebind wait for Enter first, so the output can be read; the wrapper traps INT so a Ctrl-C from nakama does not
-- close the overlay before that.

-- Optional: set NAKAMA_AUTO_RESUME = true before dofile to let Rex bring codex and agy back by itself after
-- a restart. Rex then re-runs them from the command line they were started with. This is not limited to
-- Nakama teams: a "codex resume <id>" or "agy --conversation <id>" you typed yourself is re-run too, with
-- the same flags, including the ones that skip permission prompts. It returns to the session named on that
-- command line, so a session switched to inside the program is not followed. A member started fresh has no
-- session id on its command line yet and is not covered; use "nakama rebind --all" for those.

local here = debug.getinfo(1, "S").source:match("^@?(.*)/rex/[^/]*$")
local bin = NAKAMA_BIN or (here and here .. "/bin/nakama") or "nakama"
local terminal = "com.superlogical.terminal"

if NAKAMA_AUTO_RESUME then
  local one = { action = "keep", values = 1 }
  rex.set("resume.trust.nakama-codex", {
    command = { "codex", "resume", rex.match.uuid },
    flags = {
      ["--no-daemon"] = "keep", ["--model"] = one, ["-c"] = one,
      ["--dangerously-bypass-approvals-and-sandbox"] = "keep", ["--no-alt-screen"] = "keep",
    },
    detect = true,
  })
  rex.set("resume.trust.nakama-agy", {
    command = { "agy", "--conversation", rex.match.uuid },
    flags = { ["--model"] = one, ["--dangerously-skip-permissions"] = "keep" },
    detect = true,
  })
end

-- Same order as Nakama's own anchor check: the directory the shell reported, then the foreground program's.
local function cwd_of(block)
  local r = rex.block.call(terminal, "pwd", { block_id = block })
  local path = r and r.pwd and r.pwd:match("^file://[^/]*(/.*)$")
  if path then
    return (path:gsub("%%(%x%x)", function(h) return string.char(tonumber(h, 16)) end))
  end
  local p = rex.block.call(terminal, "process", { block_id = block })
  return p and p.foreground and p.foreground.cwd
end

-- These actions keep their output on screen until Enter. The pickers already wait for Enter on their own
-- exit paths, so they are not wrapped.
local wait_for_enter = 'trap : INT; "$@"; printf "\\nPress Enter to close..."; read -r _'

local function client_info(id)
  local r = id and rex.call("client.inspect", { client_id = id })
  return r and r.client and r.client.info
end

local function is_app(id)
  local info = client_info(id)
  return info and info.kind == "app"
end

-- The device the person is on. "rex do" in a terminal reports its own CLI client, which shows nothing
-- and cannot be switched, so it counts as no client.
local function app_client(ctx)
  if is_app(ctx.client_id) then return ctx.client_id end
end

-- The app that shows the block the action is anchored on.
local function block_owner(ctx, view)
  for _, w in ipairs(view and view.windows or {}) do
    for _, l in ipairs(w.layers or {}) do
      for _, b in ipairs(l.blocks or {}) do
        if b.block_id == ctx.block_id and is_app(b.owner) then return b.owner end
      end
    end
  end
end

-- Rex for iOS shows one pane at a time and does not follow the server's focus, so a new overlay stays on a
-- page the person never sees. Returns the iOS client to turn to it: the one that ran the action, or, for
-- `rex do` in a terminal, the one that owns the anchor block. Desktop clients draw the overlay themselves.
local function ios_client(ctx, view)
  local id = app_client(ctx) or block_owner(ctx, view)
  local info = client_info(id)
  return info and info.platform == "ios" and id or nil
end

-- The overlay is already open here, so a phone that refuses is a hint for the person, not an error.
local function show_on_ios(ctx, client, view)
  local args = { session_id = view.session_id, window_id = view.active_window_id }
  if client == ctx.client_id then
    -- The phone is waiting for this action, so ask it to turn the page after the action returns.
    rex.client.queue("session.select", args)
    return
  end
  local _, err = rex.call("client.perform",
    { client_id = client, action = "session.select", args = args, session_id = view.session_id, timeout_ms = 3000 })
  if err ~= nil then
    return "Nakama is open in a floating pane: swipe to it. To switch automatically, turn on "
      .. "Settings > General > Remote Control in Rex for iOS. (" .. tostring(err) .. ")"
  end
end

local function base_command(ctx)
  if not ctx.block_id then error("Nakama: no focused block", 0) end
  return { "env", "NAKAMA_RUNTIME=rex", "NAKAMA_ANCHOR_PANE=" .. ctx.block_id }
end

local function command_of(ctx, argv)
  local command = base_command(ctx)
  local cwd = cwd_of(ctx.block_id)
  if not cwd or cwd == "" then error("Nakama: cannot read the focused block's working directory", 0) end
  command[#command + 1] = "NAKAMA_ANCHOR_CWD=" .. cwd
  command[#command + 1] = bin
  for _, a in ipairs(argv(ctx.block_id, cwd)) do command[#command + 1] = a end
  return command, cwd
end

-- Runs open-panel and decodes the line it prints.
local function open_panel(command, extra)
  local argv = {}
  for _, v in ipairs(command) do argv[#argv + 1] = v end
  for _, v in ipairs(extra) do argv[#argv + 1] = v end
  local r, err = rex.exec(argv, {})
  if not r then error("Nakama: " .. tostring(err), 0) end
  if not r.ok then error("Nakama: " .. ((r.stderr or "") .. (r.stdout or "")), 0) end
  local line = r.stdout:match("{[^\n]*}")
  if not line then error("Nakama: " .. r.stdout, 0) end
  return rex.json.decode(line)
end

local function filled(v) return type(v) == "string" and v ~= "" end

-- Where the block is now, asked inside Rex so no process is started. nil unless it is in a window.
local function place_of(block)
  local r = rex.call("target.resolve", { kinds = { "block" }, queries = { block }, scope = { session = block } })
  local hit = r and r.results and r.results[1]
  local at = hit and hit.status == "resolved" and hit.target
  if at and at.block_id == block and filled(at.session_id) and filled(at.window_id) then return at end
end

-- The quick way to a panel that is already running: Nakama records where this device came from without
-- starting any rex process, and the position is checked here. Returns nil when anything is off, having
-- switched nothing, so the full open-panel can take over.
local function running_panel(command)
  local status = rex.call("server.status")
  if not (status and status.host_id) then return end
  local t = open_panel(command, { "open-panel", "--host", status.host_id })
  -- A binary that ignores --host has already done the full open.
  if t.fast == nil then return t end
  if not t.fast then return end
  local at = place_of(t.block_id)
  if not at or ((t.session_id or "") ~= "" and at.session_id ~= t.session_id) then return end
  return { session_id = at.session_id, window_id = at.window_id, block_id = t.block_id }
end

-- Switches to the panel, starting it first when none is running. The client that ran the action is waiting
-- for it to return, so its switch is queued; calling back into that client here would deadlock.
local function panel(ctx)
  -- No working directory here: reading it delays the switch, and the panel looks it up afterwards.
  local command = base_command(ctx)
  -- The panel remembers where each device came from, to send it back there.
  local client = app_client(ctx)
  if client then command[#command + 1] = "NAKAMA_CLIENT=" .. client end
  command[#command + 1] = bin
  local target
  if client then
    local ok, found = pcall(running_panel, command)
    if ok then target = found end
  end
  target = target or open_panel(command, { "open-panel" })
  -- Pressed inside the panel and there is nowhere to go back to: stay, and say why.
  if target.message then error("Nakama: " .. target.message, 0) end
  if target.session_id == "" or target.window_id == "" then
    error("Nakama: the panel is in the session named Nakama; switch to it by hand", 0)
  end
  rex.session.focus_block{ session_id = target.session_id, block_id = target.block_id }
  local args = { session_id = target.session_id, window_id = target.window_id }
  if client then
    rex.client.queue("session.select", args)
    return
  end
  -- "rex do" from a terminal: nobody is waiting, ask the app that shows the focused block.
  local view = rex.session.view{}
  local owner = block_owner(ctx, view)
  if not owner then
    error("Nakama: the panel is open in the session named Nakama; no app shows this block, so switch to it by hand", 0)
  end
  local _, e = rex.call("client.perform",
    { client_id = owner, action = "session.select", args = args, session_id = view.session_id, timeout_ms = 3000 })
  if e ~= nil then error("Nakama: switch to the session named Nakama by hand (" .. tostring(e) .. ")", 0) end
end

local function open(ctx, argv, wrap)
  local command, cwd = command_of(ctx, argv)
  if wrap then
    local wrapped = { "sh", "-c", wait_for_enter, "sh" }
    for _, c in ipairs(command) do wrapped[#wrapped + 1] = c end
    command = wrapped
  end
  local view = rex.session.view{}
  local phone = view and ios_client(ctx, view)
  local _, err = rex.session.new_layer{
    bounds = { 0.1, 0.1, 0.8, 0.8 },
    focus = true,
    layout = rex.layout.block{
      flavor = "com.superlogical.terminal.shell",
      options = { command = command, cwd = cwd, exit = { on_completion = true } },
    },
  }
  if err ~= nil then error(err, 0) end
  if phone then return show_on_ios(ctx, phone, view) end
end

rex.action{
  name = "nakama_panel", title = "Nakama: open the team panel", category = "Nakama",
  keywords = "nakama team panel", run = panel,
}

for _, a in ipairs{
  -- The management menu of the block's team, or team creation when it has none.
  { "nakama_pick", "Nakama: manage this team (create, add, replace, remove)", function() return { "pick" } end, false },
  { "nakama_up", "Nakama: up", function(b, c) return { "up", "--pane", b, "--cwd", c } end, true },
  { "nakama_init", "Nakama: init", function(b, c) return { "init", "--pane", b, "--cwd", c } end, true },
  { "nakama_status", "Nakama: status", function() return { "status" } end, true },
  -- Restores the team this block belongs to (preflight shown, then confirmation). Non-interactive use: rebind --team.
  { "nakama_rebind", "Nakama: rebind (restore the team after a Rex restart)", function() return { "pick", "--rebind" } end, false },
} do
  local argv, wrap = a[3], a[4]
  rex.action{
    name = a[1], title = a[2], category = "Nakama", keywords = "nakama team",
    run = function(ctx) return open(ctx, argv, wrap) end,
  }
end
