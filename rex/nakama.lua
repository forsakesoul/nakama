-- Nakama actions for Rex. Load this file from ~/.config/rex/init.lua and reload the config:
--
--   dofile("/path/to/nakama/rex/nakama.lua")   -- then: rex config reload
--
-- It uses bin/nakama next to this directory; set NAKAMA_BIN before dofile to use another binary.
-- The team panel action switches to the resident panel (in its own "Nakama" session), creating it first
-- when none is running; the focused block is remembered as the anchor for "m" in the panel.
-- Every other action opens a floating terminal in the focused block's directory and runs nakama there with
-- the focused block as the anchor. The overlay closes when the command completes. Actions other than rebind
-- wait for Enter first, so the output can be read; the wrapper traps INT so a Ctrl-C from nakama does not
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

-- These actions keep their output on screen until Enter. The rebind picker already waits for Enter on
-- its own exit paths, so it is not wrapped.
local wait_for_enter = 'trap : INT; "$@"; printf "\\nPress Enter to close..."; read -r _'

-- Rex for iOS shows one pane at a time and does not follow the server's focus, so a new overlay stays on a
-- page the person never sees. Returns the iOS client to turn to it: the one that ran the action, or, for
-- `rex do` in a terminal, the one that owns the anchor block. Desktop clients draw the overlay themselves.
local function ios_client(ctx, view)
  local id = ctx.client_id
  if not id then
    for _, w in ipairs(view.windows or {}) do
      for _, l in ipairs(w.layers or {}) do
        for _, b in ipairs(l.blocks or {}) do
          if b.block_id == ctx.block_id then id = b.owner end
        end
      end
    end
  end
  local r = id and rex.call("client.inspect", { client_id = id })
  local info = r and r.client and r.client.info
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

local function command_of(ctx, argv)
  if not ctx.block_id then error("Nakama: no focused block", 0) end
  local cwd = cwd_of(ctx.block_id)
  if not cwd or cwd == "" then error("Nakama: cannot read the focused block's working directory", 0) end
  local command = { "env", "NAKAMA_RUNTIME=rex", "NAKAMA_ANCHOR_PANE=" .. ctx.block_id,
    "NAKAMA_ANCHOR_CWD=" .. cwd }
  -- The client that ran the action: the panel jumps on this one.
  if ctx.client_id then command[#command + 1] = "NAKAMA_CLIENT=" .. ctx.client_id end
  command[#command + 1] = bin
  for _, a in ipairs(argv(ctx.block_id, cwd)) do command[#command + 1] = a end
  return command, cwd
end

-- Makes sure the panel is running, then switches to it. The client that ran the action is waiting for it
-- to return, so its switch is queued; calling back into that client here would deadlock.
local function panel(ctx)
  local command, cwd = command_of(ctx, function() return { "open-panel" } end)
  local r, err = rex.exec(command, { cwd = cwd })
  if not r then error("Nakama: " .. tostring(err), 0) end
  if not r.ok then error("Nakama: " .. ((r.stderr or "") .. (r.stdout or "")), 0) end
  local line = r.stdout:match("{[^\n]*}")
  if not line then error("Nakama: " .. r.stdout, 0) end
  local target = rex.json.decode(line)
  if target.session_id == "" or target.window_id == "" then
    error("Nakama: the panel is in the session named Nakama; switch to it by hand", 0)
  end
  rex.session.focus_block{ session_id = target.session_id, block_id = target.block_id }
  local args = { session_id = target.session_id, window_id = target.window_id }
  if ctx.client_id then
    rex.client.queue("session.select", args)
    return
  end
  -- `rex do` from a terminal: nobody is waiting, ask the app that shows the focused block.
  local view = rex.session.view{}
  for _, w in ipairs(view and view.windows or {}) do
    for _, l in ipairs(w.layers or {}) do
      for _, b in ipairs(l.blocks or {}) do
        if b.block_id == ctx.block_id and b.owner then
          local _, e = rex.call("client.perform",
            { client_id = b.owner, action = "session.select", args = args, session_id = view.session_id, timeout_ms = 3000 })
          if e ~= nil then error("Nakama: switch to the session named Nakama by hand (" .. tostring(e) .. ")", 0) end
          return
        end
      end
    end
  end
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
  name = "nakama_pick", title = "Nakama: teams (open, create and manage)", category = "Nakama",
  keywords = "nakama team", run = panel,
}

for _, a in ipairs{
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
