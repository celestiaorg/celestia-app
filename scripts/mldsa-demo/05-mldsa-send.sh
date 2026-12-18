#!/usr/bin/env bash
# Sends funds from the ML-DSA-65 account now that governance enabled it, and
# shows the signer's key and signature in the committed tx.
source "$(dirname "$0")/env.sh"

PQ=$("$BIN" keys show pq -a "${KR[@]}")
ALICE=$("$BIN" keys show alice -a "${KR[@]}")

AMOUNT=10000000 # utia (10 TIA)
FEE=400000     # utia (0.4 TIA)

# tia formats a utia amount as TIA, e.g. 10400000 -> 10.4 TIA.
tia() {
  local u=$1 sign=""
  if [ "$u" -lt 0 ]; then sign="-"; u=$((-u)); elif [ "${2:-}" = "+" ]; then sign="+"; fi
  local frac; frac=$(printf '%06d' $((u % 1000000)) | sed 's/0*$//')
  printf '%s%d%s TIA' "$sign" $((u / 1000000)) "${frac:+.$frac}"
}
bal() { "$BIN" query bank balance "$1" utia "${NODE[@]}" --output json | jq -r .balance.amount; }

PQ_BEFORE=$(bal "$PQ"); ALICE_BEFORE=$(bal "$ALICE")
say "Balances before"
printf 'pq    %16s\n' "$(tia "$PQ_BEFORE")"
printf 'alice %16s\n' "$(tia "$ALICE_BEFORE")"

say "Send $(tia $AMOUNT) from the ML-DSA-65 account to alice (fee $(tia $FEE), gas estimated by simulation)"
OUT=$("$BIN" tx bank send pq "$ALICE" "${AMOUNT}utia" "${KR[@]}" "${NODE[@]}" --chain-id "$CHAIN_ID" \
  --gas auto --gas-adjustment 1.3 --fees "${FEE}utia" --yes --output json 2>/dev/null | tail -n 1)
printf '%s$ celestia-appd tx bank send pq %s %sutia --fees %sutia --gas auto%s\n' "$c_bold" "$ALICE" "$AMOUNT" "$FEE" "$c_off"
LAST_TX=$(echo "$OUT" | jq -r .txhash)
wait_tx "$LAST_TX"

say "What the chain stored for this tx"
TXJ=$("$BIN" query tx "$LAST_TX" "${NODE[@]}" --output json)
echo "signer key type : $(echo "$TXJ" | jq -r '.tx.auth_info.signer_infos[0].public_key["@type"]')"
echo "public key      : $(echo "$TXJ" | jq -r '.tx.auth_info.signer_infos[0].public_key.key' | b64len) bytes (secp256k1: 33)"
echo "signature       : $(echo "$TXJ" | jq -r '.tx.signatures[0]' | b64len) bytes (secp256k1: 64)"
echo "gas used        : $(echo "$TXJ" | jq -r .gas_used)"

PQ_AFTER=$(bal "$PQ"); ALICE_AFTER=$(bal "$ALICE")
say "Balances after"
printf 'pq    %16s   change %14s  (%s sent + %s fee)\n' "$(tia "$PQ_AFTER")" "$(tia $((PQ_AFTER - PQ_BEFORE)) +)" "$(tia $AMOUNT)" "$(tia $FEE)"
printf 'alice %16s   change %14s\n' "$(tia "$ALICE_AFTER")" "$(tia $((ALICE_AFTER - ALICE_BEFORE)) +)"
"$BIN" query auth account "$PQ" "${NODE[@]}" --output json | jq '{address: .account.value.address, pub_key: .account.value.public_key.type, sequence: .account.value.sequence}'
