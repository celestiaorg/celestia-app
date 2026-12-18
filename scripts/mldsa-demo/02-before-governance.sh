#!/usr/bin/env bash
# Shows that v13 ships with ML-DSA-65 off: both the user account and the
# validator key rotation are rejected until governance turns them on.
source "$(dirname "$0")/env.sh"

say "Create an ML-DSA-65 account key (PQHD derivation, 24-word mnemonic)"
"$BIN" keys delete pq "${KR[@]}" --yes >/dev/null 2>&1 || true
run "$BIN" keys add pq --key-type ml_dsa_65 "${KR[@]}" --output json | jq '{name, type, address, pubkey: (.pubkey | fromjson | .["@type"])}'
PQ=$("$BIN" keys show pq -a "${KR[@]}")
ALICE=$("$BIN" keys show alice -a "${KR[@]}")

say "Fund it from alice (a classic secp256k1 account)"
send_tx bank send alice "$PQ" 50000000utia

say "Try to spend from the ML-DSA-65 account: rejected, x/pqaccount gate is off"
send_tx bank send pq "$ALICE" 1000000utia && bad "unexpectedly accepted" || ok "rejected as expected"

say "Try to rotate the validator to the standby's ML-DSA-65 key: rejected, not in validator.pub_key_types"
NEWKEY=$("$BIN" comet show-validator --home "$SBY_HOME")
echo "new key: ${NEWKEY:0:70}..."
send_tx staking rotate-cons-pub-key "$NEWKEY" --from validator && bad "unexpectedly accepted" || ok "rejected as expected"
