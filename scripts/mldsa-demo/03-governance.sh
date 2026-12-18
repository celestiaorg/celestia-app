#!/usr/bin/env bash
# One governance proposal turns on both halves of ML-DSA-65 support:
#   1. x/pqaccount MsgUpdateParams  ml_dsa65_enabled = true   (user accounts, ADR-035)
#   2. x/consensus MsgUpdateParams  validator.pub_key_types += ml_dsa_65   (validators, ADR-037)
source "$(dirname "$0")/env.sh"

GOV=$("$BIN" query auth module-account gov "${NODE[@]}" --output json | jq -r '.account.value.address // .account.base_account.address')
CP=$("$BIN" query consensus params "${NODE[@]}" --output json | jq .params)

say "Before: ML-DSA-65 is off"
run "$BIN" query pqaccount params "${NODE[@]}" --output json | jq -c .
echo "$CP" | jq -c '{validator}'

say "Proposal: enable ML-DSA-65 for user accounts and validator consensus keys"
# x/consensus MsgUpdateParams replaces block, evidence, validator and abci params
# together, so the proposal restates the current block, evidence and abci params.
jq -n --arg gov "$GOV" --argjson cp "$CP" '{
  messages: [
    {"@type": "/celestia.pqaccount.v1.MsgUpdateParams", authority: $gov,
     params: {ml_dsa65_enabled: true}},
    {"@type": "/cosmos.consensus.v1.MsgUpdateParams", authority: $gov,
     block: $cp.block, evidence: $cp.evidence, abci: $cp.abci,
     validator: {pub_key_types: ["ed25519", "ml_dsa_65"]}}
  ],
  metadata: "", deposit: "1000000utia",
  title: "Enable ML-DSA-65",
  summary: "Allow ML-DSA-65 user accounts (x/pqaccount) and ML-DSA-65 validator consensus keys."
}' > "$DEMO/proposal.json"
jq '.messages[] | del(.block, .evidence, .abci)' "$DEMO/proposal.json"

send_tx gov submit-proposal "$DEMO/proposal.json" --from validator
ID=$("$BIN" query gov proposals "${NODE[@]}" --output json | jq -r '.proposals[-1].id')

say "Validator votes yes on proposal $ID"
send_tx gov vote "$ID" yes --from validator

say "Waiting for the 20s voting period..."
while :; do
  STATUS=$("$BIN" query gov proposal "$ID" "${NODE[@]}" --output json | jq -r .proposal.status)
  printf '\r  status: %-30s' "$STATUS"
  case "$STATUS" in PROPOSAL_STATUS_PASSED) echo; break ;; PROPOSAL_STATUS_REJECTED|PROPOSAL_STATUS_FAILED) echo; bad "$STATUS"; exit 1 ;; esac
  sleep 2
done
ok "proposal $ID passed"

say "After: ML-DSA-65 is on"
run "$BIN" query pqaccount params "${NODE[@]}" --output json | jq -c .
"$BIN" query consensus params "${NODE[@]}" --output json | jq -c '{validator: .params.validator}'
