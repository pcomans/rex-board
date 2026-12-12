#!/bin/zsh
# Build rex-board into dist/rex-board. Go and Xcode's command line tools required.
emulate -L zsh
setopt err_exit no_unset pipe_fail
cd "${0:A:h}"
command -v go >/dev/null || { print -u2 "build.sh: Go is required (https://go.dev/dl/)"; exit 1 }
CGO_ENABLED=1 go build -o dist/rex-board ./cmd/rex-board
print "Built dist/rex-board. Next: ./install.sh"
