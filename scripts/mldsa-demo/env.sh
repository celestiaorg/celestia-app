#!/usr/bin/env bash
# Shared settings for the ML-DSA-65 devnet demo. Source it; do not run it.
set -euo pipefail

# celestia-appd built from this checkout with `make build-standalone`.
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
BIN="${BIN:-$REPO_ROOT/build/celestia-appd}"
if [ ! -x "$BIN" ]; then
  echo "celestia-appd not found at $BIN" >&2
  echo "Build it first: (cd $REPO_ROOT && make build-standalone)" >&2
  exit 1
fi
DEMO="${DEMO:-$HOME/mldsa-demo}"
CHAIN_ID="mldsa-demo"
VAL_HOME="$DEMO/validator"   # Ed25519 validator node
SBY_HOME="$DEMO/standby"     # standby node that holds the new ML-DSA-65 consensus key
KR=(--keyring-backend test --home "$VAL_HOME")
# Use the original validator's RPC while it runs, else the standby's.
if curl -s -m 1 http://127.0.0.1:26657/status >/dev/null 2>&1; then RPC_PORT=26657; else RPC_PORT=36657; fi
NODE=(--node "tcp://127.0.0.1:$RPC_PORT")
TX=("${KR[@]}" "${NODE[@]}" --chain-id "$CHAIN_ID" --fees 400000utia --gas 400000 --yes --output json)

c_bold=$'\e[1m'; c_green=$'\e[32m'; c_red=$'\e[31m'; c_cyan=$'\e[36m'; c_off=$'\e[0m'
say()  { printf '\n%s==> %s%s\n' "$c_bold$c_cyan" "$*" "$c_off"; }
ok()   { printf '%s✔ %s%s\n' "$c_green" "$*" "$c_off"; }
bad()  { printf '%s✘ %s%s\n' "$c_red" "$*" "$c_off"; }
# run prints a command, then runs it, so the recording shows what was typed.
run()  { printf '%s$ %s%s\n' "$c_bold" "$(basename "$1") ${*:2}" "$c_off" >&2; "$@"; }

height() { curl -s "http://127.0.0.1:${1:-$RPC_PORT}/status" | jq -r .result.sync_info.latest_block_height; }

wait_height() { # wait_height <height> [rpc port]
  until [ "$(height "${2:-$RPC_PORT}" 2>/dev/null || echo 0)" -ge "$1" ] 2>/dev/null; do sleep 0.5; done
}

# wait_tx <txhash>: waits for the tx to be committed, prints the result, and
# fails if the tx failed.
wait_tx() {
  local res
  for _ in $(seq 1 60); do
    if res=$("$BIN" query tx "$1" "${NODE[@]}" --output json 2>/dev/null); then
      echo "$res" | jq '{height, code, gas_used, raw_log}'
      [ "$(echo "$res" | jq -r .code)" = "0" ]
      return
    fi
    sleep 1
  done
  bad "tx $1 not found"; return 1
}

# send_tx <tx args...>: broadcasts, then prints the CheckTx error or the
# committed result. Fails if either fails.
send_tx() {
  local out code shown
  shown=$(printf '%s ' "$@" | sed -E 's/("key":")([A-Za-z0-9+\/]{24})[A-Za-z0-9+\/=]+/\1\2.../')
  printf '%s$ %s tx %s%s\n' "$c_bold" "$(basename "$BIN")" "$shown" "$c_off"
  out=$("$BIN" tx "$@" "${TX[@]}" 2>&1) || true
  code=$(echo "$out" | jq -r '.code // empty' 2>/dev/null || true)
  if [ -z "$code" ]; then echo "$out" | tail -n 3; return 1; fi
  if [ "$code" != "0" ]; then echo "$out" | jq '{code, raw_log}'; return 1; fi
  LAST_TX=$(echo "$out" | jq -r .txhash)
  wait_tx "$LAST_TX"
}

valset() { # prints the active consensus keys at a height
  curl -s "http://127.0.0.1:$RPC_PORT/validators?height=$1" |
    jq -r --arg h "$1" '.result.validators[] | "height \($h): \(.address)  \(.pub_key.type)  power=\(.voting_power)"'
}

b64len() { base64 -d 2>/dev/null | wc -c | tr -d ' '; }  # decoded size of base64 on stdin
