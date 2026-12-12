#!/bin/zsh
# Uninstall rex-board's Rex integration. Board config, agents, workspaces,
# branches and Board history stay untouched; use explicit cleanup for worktrees.
emulate -L zsh
setopt err_exit no_unset pipe_fail

BIN_DIR=${REX_BOARD_BIN_DIR:-$HOME/.local/bin}
INIT=${REX_CONFIG:-${XDG_CONFIG_HOME:-$HOME/.config}/rex/init.lua}
CONFIG_DIR=${INIT:h}
STATE_DIR=${REX_BOARD_HOME:-$HOME/rex-workspaces}/.rex-board
say() { print -- "$*" }

for p in watch subagents; do
  f=$STATE_DIR/$p.pid
  [[ -f $f && $(ps -o command= -p "$(<$f)" 2>/dev/null) == *"rex-board $p"* ]] && kill "$(<$f)" 2>/dev/null && say "Stopped rex-board $p"
  command rm -f -- "$f"
done

if [[ -f $INIT ]] && grep -q 'require("rex-board")' "$INIT"; then
  cp "$INIT" "$INIT.bak-rex-board"
  tmp=$(mktemp)
  grep -v 'require("rex-board")' "$INIT" > "$tmp"; cat "$tmp" > "$INIT"; command rm -f -- "$tmp"
  say "Removed rex-board from $INIT; previous file is init.lua.bak-rex-board"
fi
for link in "$BIN_DIR/rex-board" "$CONFIG_DIR/rex-board.lua"; do
  [[ -L $link ]] && command rm -f -- "$link" && say "Removed $link"
done

say "Uninstalled. Board config, worktrees and branches were left untouched."
