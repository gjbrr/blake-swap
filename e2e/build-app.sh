#!/bin/sh
# Builds the browser app into e2e/app, which is the static directory the relay serves.
#
# The wasm is a build artifact and is not committed, so a checkout has to make it. The
# toolchain is the project's own TinyGo, which is what the deployed bundle uses; a
# different TinyGo produces a different binary and the harness would be testing that one.
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
out="$root/e2e/app"

tinygo=${TINYGO:-$HOME/.local/lib/tinygo/bin/tinygo}

if [ ! -x "$tinygo" ]; then
  echo "build-app: no tinygo at $tinygo (set TINYGO)" >&2
  exit 1
fi

mkdir -p "$out"

cp "$root"/web/index.html "$out"/
cp "$root"/web/manifest.webmanifest "$out"/
cp "$root"/web/*.png "$out"/
cp "$root"/web/*.svg "$out"/ 2>/dev/null || true
cp "$root"/web/*.json "$out"/ 2>/dev/null || true

cd "$root"
"$tinygo" build -target=wasm -o "$out/page.wasm" ./cmd/webpage
"$tinygo" build -target=wasm -o "$out/worker.wasm" ./cmd/webworker

ls -l "$out"
