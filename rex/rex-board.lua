-- rex-board: Vercel Board conversations and coding tasks in Rex.
--
-- ~/.config/rex-board/install.lua is written by install.sh. settings.lua is
-- yours and is never overwritten. There are no workspace-creation shortcuts:
-- Board threads/tasks own the lifecycle.

local terminal = "com.superlogical.terminal"
local home = os.getenv("HOME")

local function setup(opts)
  local bin = opts.bin or (home .. "/.local/bin/rex-board")
  local ws_home = opts.home or os.getenv("REX_BOARD_HOME") or (home .. "/rex-workspaces")
  local env = {
    REX_BOARD_HOME = ws_home,
    REX_BOARD_REX_CLI = opts.rex,
    REX_BOARD_CONFIG = opts.config or os.getenv("REX_BOARD_CONFIG"),
    REX_BOARD_SUBAGENTS = opts.subagents and "1" or nil,
  }

  local function popup(ctx, sub, arg)
    local view = rex.session.view{}
    local window_id = view and view.active_window_id or ""
    local command = { "env" }
    for k, v in pairs(env) do
      if v then command[#command + 1] = k .. "=" .. v end
    end
    command[#command + 1] = "WS_WINDOW=" .. window_id
    command[#command + 1] = bin
    command[#command + 1] = "ui"
    command[#command + 1] = sub
    if arg then command[#command + 1] = arg end
    local _, err = rex.session.new_layer{
      bounds = { 0.15, 0.15, 0.7, 0.65 },
      focus = true, -- only for an action explicitly chosen by the user
      layout = rex.layout.block{
        flavor = terminal .. ".shell",
        label = "rex-board " .. sub,
        options = { cwd = home, command = command },
      },
    }
    if err ~= nil then error(err, 0) end
  end

  rex.action{
    name = "rex_board_setup",
    title = "Board: Connect",
    description = "Configure an exact Vercel Board, task channels and local repos",
    category = "rex-board",
    keywords = "board vercel connect setup",
    run = function(ctx) popup(ctx, "setup") end,
  }
  rex.action{
    name = "rex_board_replace",
    title = "Board: Replace Connection",
    description = "Replace the local Board connection settings",
    category = "rex-board",
    run = function(ctx) popup(ctx, "setup", "--replace") end,
  }
  rex.action{
    name = "rex_board_status",
    title = "Board: Dispatcher Status",
    description = "Show configured routes and simultaneous agent turns, without contacting the Board",
    category = "rex-board",
    run = function(ctx) popup(ctx, "status") end,
  }
  rex.action{
    name = "rex_board_delete",
    title = "Board: Delete Current Worktree",
    description = "Delete the current Board task checkout after local confirmation; keep its branch and history",
    category = "rex-board",
    keywords = "board cleanup delete worktree",
    run = function(ctx) popup(ctx, "delete") end,
  }

  -- Started only after an explicit local board.json exists. Even then, tails
  -- cover only that file's exact channels.
  if opts.background ~= false then
    rex.exec.start({ bin, "start" }, { detach = true, stdout = false, stderr = false, env = env })
  end
end

local function load_settings()
  local dir = (os.getenv("XDG_CONFIG_HOME") or home .. "/.config") .. "/rex-board/"
  local opts = {}
  for _, name in ipairs({ "install.lua", "settings.lua" }) do
    local f = io.open(dir .. name, "r")
    if f then
      f:close()
      local chunk, err = loadfile(dir .. name) -- Rex runs Lua 5.1
      if not chunk then error("rex-board: " .. err, 0) end
      local t = chunk()
      if type(t) ~= "table" then error("rex-board: " .. dir .. name .. " must return a table", 0) end
      for k, v in pairs(t) do opts[k] = v end
    end
  end
  return opts
end

setup(load_settings())
