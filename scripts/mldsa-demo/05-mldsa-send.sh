#!/usr/bin/env bash
# Sends funds from the ML-DSA-65 account now that governance enabled it, and
# shows the signer's key and signature in the committed tx.
source "$(dirname "$0")/env.sh"

PQ=$("$BIN" keys show pq -a "${KR[@]}")
ALICE=$("$BIN" keys show alice -a "${KR[@]}")

say "Balances before"
echo "pq    $("$BIN" query bank balance "$PQ" utia "${NODE[@]}" --output json | jq -r .balance.amount) utia"
echo "alice $("$BIN" query bank balance "$ALICE" utia "${NODE[@]}" --output json | jq -r .balance.amount) utia"

say "Send 1 TIA from the ML-DSA-65 account to alice (gas estimated by simulation)"
OUT=$("$BIN" tx bank send pq "$ALICE" 1000000utia "${KR[@]}" "${NODE[@]}" --chain-id "$CHAIN_ID" \
  --gas auto --gas-adjustment 1.3 --fees 400000utia --yes --output json 2>/dev/null | tail -n 1)
printf '%s$ celestia-appd tx bank send pq %s 1000000utia --gas auto%s\n' "$c_bold" "$ALICE" "$c_off"
LAST_TX=$(echo "$OUT" | jq -r .txhash)
wait_tx "$LAST_TX"

say "What the chain stored for this tx"
TXJ=$("$BIN" query tx "$LAST_TX" "${NODE[@]}" --output json)
echo "signer key type : $(echo "$TXJ" | jq -r '.tx.auth_info.signer_infos[0].public_key["@type"]')"
echo "public key      : $(echo "$TXJ" | jq -r '.tx.auth_info.signer_infos[0].public_key.key' | b64len) bytes (secp256k1: 33)"
echo "signature       : $(echo "$TXJ" | jq -r '.tx.signatures[0]' | b64len) bytes (secp256k1: 64)"
echo "gas used        : $(echo "$TXJ" | jq -r .gas_used)"

say "Balances after"
echo "pq    $("$BIN" query bank balance "$PQ" utia "${NODE[@]}" --output json | jq -r .balance.amount) utia"
echo "alice $("$BIN" query bank balance "$ALICE" utia "${NODE[@]}" --output json | jq -r .balance.amount) utia"
"$BIN" query auth account "$PQ" "${NODE[@]}" --output json | jq '{address: .account.value.address, pub_key: .account.value.public_key.type, sequence: .account.value.sequence}'
