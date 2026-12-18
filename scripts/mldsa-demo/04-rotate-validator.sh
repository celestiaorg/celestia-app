#!/usr/bin/env bash
# Rotates the validator from its Ed25519 consensus key to the standby node's
# ML-DSA-65 key (ADR-037 standby handover). The rotation tx executes at H; the
# new key signs from H+2; then the old node is stopped and the chain continues.
source "$(dirname "$0")/env.sh"

OLD_ADDR=$(jq -r .address "$VAL_HOME/config/priv_validator_key.json")
NEW_ADDR=$(jq -r .address "$SBY_HOME/config/priv_validator_key.json")

say "Current validator set"
valset "$(height)"

say "Rotate the consensus key to the standby node's ML-DSA-65 key"
NEWKEY=$("$BIN" comet show-validator --home "$SBY_HOME")
echo "new key: ${NEWKEY:0:70}... ($(echo "$NEWKEY" | jq -r .key | base64 -d | wc -c) bytes)"
send_tx staking rotate-cons-pub-key "$NEWKEY" --from validator
H=$("$BIN" query tx "$LAST_TX" "${NODE[@]}" --output json | jq -r .height)
ok "MsgRotateConsPubKey executed at H=$H"

say "The new key joins the set at H+2 (celestia-core applies validator updates two blocks later)"
wait_height $((H + 4))
for h in $H $((H + 1)) $((H + 2)) $((H + 3)); do valset "$h"; done

say "Who signed each commit?"
for h in $H $((H + 1)) $((H + 2)) $((H + 3)); do
  curl -s "http://127.0.0.1:26657/commit?height=$h" |
    jq -r '.result.signed_header.commit.signatures[] | select(.block_id_flag == 2) | "\(.validator_address) \(.signature)"' |
    while read -r addr sig; do
      who="unknown"; [ "$addr" = "$OLD_ADDR" ] && who="old Ed25519 key"; [ "$addr" = "$NEW_ADDR" ] && who="new ML-DSA-65 key"
      echo "commit $h signed by $who ($(echo "$sig" | b64len)-byte signature)"
    done
done

say "Stop the original (Ed25519) node; the standby keeps the chain going"
pkill -f "$BIN start --home $VAL_HOME" || true
STOPPED=$(height 36657)
wait_height $((STOPPED + 5)) 36657
ok "chain advanced from $STOPPED to $(height 36657) with only the ML-DSA-65 standby signing"
"$BIN" query staking validators --node tcp://127.0.0.1:36657 --output json | jq '.validators[] | {moniker: .description.moniker, consensus_pubkey: (.consensus_pubkey.type // .consensus_pubkey["@type"]), status}'
