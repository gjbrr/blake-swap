#!/bin/sh
# Builds the browser app into web/, which is the directory the relay serves.
#
# It has to be web/ and not a second copy: the compose file mounts web/ into the relay as its
# static directory (APP_DIR), so a build written anywhere else is a build the browser never
# loads — and a harness that serves a stale app is worse than no harness, because the flow
# passes against code that is not the code under test.
#
# The wasm is a build artifact and is not committed, so a checkout has to make it. The
# toolchain is the project's own TinyGo, which is what the deployed bundle uses; a
# different TinyGo produces a different binary and the harness would be testing that one.
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
out="$root/web"

tinygo=${TINYGO:-$HOME/.local/lib/tinygo/bin/tinygo}

if [ ! -x "$tinygo" ]; then
  echo "build-app: no tinygo at $tinygo (set TINYGO)" >&2
  exit 1
fi

mkdir -p "$out"

cd "$root"
"$tinygo" build -target=wasm -o "$out/page.wasm" ./cmd/webpage
"$tinygo" build -target=wasm -o "$out/worker.wasm" ./cmd/webworker

ls -l "$out"/page.wasm "$out"/worker.wasm
