#!/usr/bin/env bash
# Starts a one-validator v13 devnet with Ed25519 keys, plus a standby full
# node whose priv_validator_key.json is a new ML-DSA-65 key.
source "$(dirname "$0")/env.sh"
RPC_PORT=26657; NODE=(--node tcp://127.0.0.1:26657)

pkill -f "$BIN start --home $DEMO" 2>/dev/null || true
rm -rf "$DEMO"; mkdir -p "$DEMO"
"$BIN" version

say "Validator: Ed25519 consensus key, secp256k1 operator account"
"$BIN" init validator --chain-id "$CHAIN_ID" --home "$VAL_HOME" >/dev/null 2>&1
"$BIN" keys add validator "${KR[@]}" >/dev/null 2>&1
"$BIN" keys add alice "${KR[@]}" >/dev/null 2>&1
"$BIN" genesis add-genesis-account validator 1000000000000utia "${KR[@]}"
"$BIN" genesis add-genesis-account alice 1000000000000utia "${KR[@]}"
"$BIN" genesis gentx validator 10000000000utia --chain-id "$CHAIN_ID" "${KR[@]}" --fees 500utia >/dev/null 2>&1
"$BIN" genesis collect-gentxs --home "$VAL_HOME" >/dev/null 2>&1

# Short governance periods so the demo does not wait a week.
G="$VAL_HOME/config/genesis.json"
jq '.app_state.gov.params.voting_period = "20s"
  | .app_state.gov.params.max_deposit_period = "20s"
  | .app_state.gov.params.min_deposit[0].amount = "1000000"' "$G" > "$G.tmp" && mv "$G.tmp" "$G"
sed -i.bak 's#^indexer = .*#indexer = "kv"#; s#^log_level = .*#log_level = "*:error"#' "$VAL_HOME/config/config.toml"

say "Starting the validator"
"$BIN" start --home "$VAL_HOME" --grpc.enable --delayed-precommit-timeout 1s >"$DEMO/validator.log" 2>&1 &
wait_height 2
ok "validator producing blocks (height $(height))"

say "Standby node: a full node with a new ML-DSA-65 consensus key"
printf '%s$ %s%s\n' "$c_bold" "$BIN init standby --consensus-key-type ml_dsa_65 --home $SBY_HOME" "$c_off"
"$BIN" init standby --chain-id "$CHAIN_ID" --home "$SBY_HOME" --consensus-key-type ml_dsa_65 >/dev/null 2>&1
cp "$G" "$SBY_HOME/config/genesis.json"
VAL_ID=$("$BIN" comet show-node-id --home "$VAL_HOME")
C="$SBY_HOME/config/config.toml"
sed -i.bak \
  -e "s#^persistent_peers = .*#persistent_peers = \"$VAL_ID@127.0.0.1:26656\"#" \
  -e 's#tcp://127.0.0.1:26657#tcp://127.0.0.1:36657#' \
  -e 's#tcp://0.0.0.0:26656#tcp://0.0.0.0:36656#' \
  -e 's#tcp://127.0.0.1:9098#tcp://127.0.0.1:39098#' \
  -e 's#127.0.0.1:26669#127.0.0.1:36669#' \
  -e 's#localhost:6060#localhost:36060#' \
  -e 's#^prometheus_listen_addr = .*#prometheus_listen_addr = ":36660"#' \
  -e 's#^log_level = .*#log_level = "*:error"#' \
  -e 's#^indexer = .*#indexer = "kv"#' \
  -e 's#^allow_duplicate_ip = .*#allow_duplicate_ip = true#' "$C"
sed -i.bak -e 's#tcp://localhost:1317#tcp://localhost:31317#' -e 's#localhost:9090#localhost:39090#' "$SBY_HOME/config/app.toml"
"$BIN" start --home "$SBY_HOME" --grpc.enable --delayed-precommit-timeout 1s >"$DEMO/standby.log" 2>&1 &
wait_height "$(height)" 36657
ok "standby synced (height $(height 36657))"
PV="$SBY_HOME/config/priv_validator_key.json"
echo "standby consensus key: $(jq -r .pub_key.type "$PV"), $(jq -r .pub_key.value "$PV" | base64 -d | wc -c) bytes (Ed25519 is 32)"
