#!/bin/sh
# Mines blocks on both regtest nodes and funds their wallets.
#
# A chain with no blocks has no filters, so the gateway would serve an empty chain and
# the browser would have nothing to verify. The host's bitcoin-cli does the work; the
# RPC ports are published for exactly this.
set -eu

xbt_cli=${XBT_CLI:-$HOME/s/bitcoin-blake2b/bin/bitcoin-cli}
btc_cli=${BTC_CLI:-$HOME/s/bitcoin-core/bin/bitcoin-cli}
blocks=${BLOCKS:-110}

mine() {
  cli=$1
  port=$2
  name=$3

  call() {
    "$cli" -regtest -rpcconnect=127.0.0.1 -rpcport="$port" \
      -rpcuser=e2e -rpcpassword=e2e "$@"
  }

  # createwallet is idempotent for this purpose: an existing wallet is the state a
  # second run finds, and it is not an error.
  call createwallet e2e >/dev/null 2>&1 || true

  address=$(call -rpcwallet=e2e getnewaddress)

  # 110 blocks is the first height at which a coinbase is spendable, which is what
  # funding a swap needs.
  call -rpcwallet=e2e generatetoaddress "$blocks" "$address" >/dev/null

  height=$(call -rpcwallet=e2e getblockcount)

  echo "$name: height $height, wallet funded"
}

mine "$xbt_cli" 18843 xbt
mine "$btc_cli" 18844 btc
