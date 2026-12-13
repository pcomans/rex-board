#!/bin/zsh
# Install rex-board: link the built CLI and Rex module, write install.lua,
# require it from init.lua, reload Rex, and install Vercel's Board skill
# globally for all supported agents via skills.sh. No board.json is created.
#
#   ./install.sh [--no-reload]
#
# Environment: REX_BOARD_BIN_DIR (default ~/.local/bin), REX_CONFIG (init.lua).

emulate -L zsh
setopt err_exit no_unset pipe_fail

REPO=${0:A:h}
PROGRAM=$REPO/dist/rex-board
BIN_DIR=${REX_BOARD_BIN_DIR:-$HOME/.local/bin}
if [[ -n ${REX_CONFIG:-} ]]; then INIT=$REX_CONFIG
else INIT=${XDG_CONFIG_HOME:-$HOME/.config}/rex/init.lua; fi
CONFIG_DIR=${INIT:h}
reload=1
for a in "$@"; do
  case $a in
    --no-reload) reload=0 ;;
    -h|--help) sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) print -u2 "install.sh: unknown option $a"; exit 2 ;;
  esac
done

fail() { print -u2 -- "install.sh: $*"; exit 1 }
say() { print -- "$*" }
stop_job() {
  [[ -f $1 ]] || return 0
  local pid=$(<$1)
  if [[ $(ps -o command= -p "$pid" 2>/dev/null) == *"$2" ]]; then kill "$pid" 2>/dev/null || true; fi
}

[[ $(uname) == Darwin ]] || fail "rex-board supports macOS only for now"
missing=()
for c in rex git lsof vercel; do command -v $c >/dev/null || missing+=$c; done
(( ${#missing} )) && fail "missing required commands: ${missing[*]}"
[[ -x $PROGRAM ]] || fail "dist/rex-board is missing; run ./build.sh first"

mkdir -p "$BIN_DIR" "$CONFIG_DIR"
ln -sf "$PROGRAM" "$BIN_DIR/rex-board"
ln -sf "$REPO/rex/rex-board.lua" "$CONFIG_DIR/rex-board.lua"
say "Linked $BIN_DIR/rex-board and $CONFIG_DIR/rex-board.lua"

CONF=${XDG_CONFIG_HOME:-$HOME/.config}/rex-board
mkdir -p "$CONF"
{
  print -r -- "-- Written by rex-board's install.sh. Put local settings in settings.lua."
  print -r -- "return {"
  print -r -- "  bin = \"$BIN_DIR/rex-board\","
  print -r -- "  rex = \"$(command -v rex)\","
  print -r -- "}"
} > "$CONF/install.lua"
if [[ ! -f $CONF/settings.lua ]]; then
  cat > "$CONF/settings.lua" <<'EOF'
-- Your rex-board settings. install.sh never changes this file.
return {
  -- home = os.getenv("HOME") .. "/rex-workspaces",
  -- config = os.getenv("HOME") .. "/.config/rex-board/board.json",
  -- subagents = true,
  -- background = false,
}
EOF
fi

line='require("rex-board")'
if [[ ! -f $INIT ]]; then
  print -l -- '-- Rex configuration.' '' "$line" > "$INIT"
elif ! grep -q 'require("rex-board")' "$INIT"; then
  cp "$INIT" "$INIT.bak-rex-board"
  print -l -- '' "$line" >> "$INIT"
fi
rex config check "$INIT" >/dev/null || fail "rex config check failed for $INIT"

state=${REX_BOARD_HOME:-$HOME/rex-workspaces}/.rex-board
for p in watch subagents; do stop_job "$state/$p.pid" "rex-board $p"; done
if (( reload )); then
  rex config reload >/dev/null && say "Reloaded Rex's config."
fi

# skills add --yes can replace a standalone agent's skill directory.
# Ask skills.sh about its agent paths before creating shared links.
if [[ -f $HOME/.agents/skills/board/SKILL.md ]]; then
  say "Keeping the existing shared Board skill. Agent links unchanged."
else
  say "Checking for an existing Board skill via skills.sh…"
  existing=$(npx --yes skills list --global --json | node -e '
    const skills = JSON.parse(require("fs").readFileSync(0, "utf8"))
    const board = skills.find(s => s.path && (s.name === "board" || s.path.endsWith("/board")))
    if (board) console.log(board.path)
  ') || fail "Rex integration installed. Could not check existing skills. Check npx and network access, then rerun install.sh."
  if [[ -n $existing ]]; then
    say "Keeping the existing Board skill at $existing. Skipping all-agent linking to preserve local changes."
  else
    say "Installing Vercel's Board skill for all supported agents via skills.sh…"
    npx --yes skills add vercel/board --skill board --global --agent '*' --yes ||
      fail "Rex integration installed. Board skill installation failed. See README for the retry command."
  fi
fi

say "Done. Use the Rex action 'Board: Connect'. No Board is contacted before setup."
