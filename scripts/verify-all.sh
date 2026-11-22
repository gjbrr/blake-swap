#!/usr/bin/env bash
#
# Run every browser proof, in the order that leaves the rig usable.
#
# The two heads are served by scripts/two-head-sim (origins 8787/8788) over the
# chain-data rig from scripts/nostrino-two-head (relays 7777/7778, one gateway
# per regtest node). This script does not start those: it checks that they are
# up and fails with the command that would.
#
#   scripts/verify-all.sh                 # everything
#   scripts/verify-all.sh heads swap      # named checks only
#   scripts/verify-all.sh --list
#
# The relay-failure check is last on purpose: it kills a relay and restarts it.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

# The Go on PATH can be paired with a GOROOT that does not exist (a host that
# installed a toolchain elsewhere). The project's own toolchain wins when it is
# there, and the environment is corrected for it.
GO="${GO:-}"

if [ -z "$GO" ]; then
  if [ -x "$HOME/.local/goroot/bin/go" ]; then
    GO="$HOME/.local/goroot/bin/go"
    export GOROOT="$HOME/.local/goroot"
    export PATH="$GOROOT/bin:$PATH"
  else
    GO=go
  fi
fi

CHECKS=(heads swap persist durable refund market reverse recovery provenance snapshot mixed fork relay-failure)

usage() {
  sed -n '3,15p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
}

case "${1:-}" in
  -h|--help) usage; exit 0 ;;
  --list) printf '%s\n' "${CHECKS[@]}"; exit 0 ;;
esac

if [ "$#" -gt 0 ]; then
  WANTED=("$@")
else
  WANTED=("${CHECKS[@]}")
fi

need_port() {
  local port="$1" what="$2"
  if ! ss -ltn 2>/dev/null | grep -q "127.0.0.1:$port "; then
    echo "verify-all: nothing is listening on $port ($what)" >&2
    echo "            start it with scripts/two-head-sim and scripts/nostrino-two-head" >&2
    exit 1
  fi
}

need_port 7777 "rendezvous relay 1"
need_port 7778 "rendezvous relay 2"

failed=()
passed=()

for name in "${WANTED[@]}"; do
  case "$name" in
    heads|swap|persist|durable|refund|market|reverse|recovery|provenance|snapshot|mixed|fork|relay-failure) ;;
    *) echo "verify-all: unknown check $name" >&2; usage >&2; exit 2 ;;
  esac

  echo
  echo "=============================================================="
  echo "  $name"
  echo "=============================================================="

  if [ "$name" = provenance ]; then
    # The native provenance check: two concurrent chain heads, two real
    # isolated UTXOs, and each chain refusing the other's spend.
    if NOSTRINO_RIG=1 "$GO" test ./pkg/localwallet \
        -run TestConcurrentHeadsKeepTheUTXOSpacesApart -v -count=1 -timeout 5m; then
      passed+=("$name")
    else
      failed+=("$name")
    fi

    continue
  fi

  if [ "$name" = snapshot ]; then
    script="scripts/verify-chain-snapshot.py"
  else
    script="scripts/verify-$name.py"
  fi

  if [ ! -f "$script" ]; then
    echo "verify-all: $script does not exist" >&2
    exit 2
  fi

  if python3 -u "$script"; then
    passed+=("$name")
  else
    failed+=("$name")
  fi
done

echo
echo "=============================================================="
echo "  summary"
echo "=============================================================="

for name in "${passed[@]}"; do echo "  PASS  $name"; done
for name in "${failed[@]}"; do echo "  FAIL  $name"; done

if [ "${#failed[@]}" -gt 0 ]; then
  exit 1
fi
