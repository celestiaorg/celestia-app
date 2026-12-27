#!/usr/bin/env bash
set -euo pipefail

# Exercise mainnet.sh, mocha.sh and corto.sh with stub curl and celestia-appd
# binaries: a node starts only from a trust hash that two RPCs agree on and
# from a genesis file with the known hash.
SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
FIXTURE_DIR=$(mktemp -d)
trap 'rm -rf "$FIXTURE_DIR"' EXIT
mkdir "$FIXTURE_DIR/bin"

cat >"$FIXTURE_DIR/bin/curl" <<'STUB'
#!/usr/bin/env bash
out="" url=""
while [ $# -gt 0 ]; do
  case $1 in
    -o) out=$2; shift 2 ;;
    -H) shift 2 ;;
    -*) shift ;;
    *) url=$1; shift ;;
  esac
done
case $url in
  *genesis.json) cp "$STUB_GENESIS" "$out" ;;
  */net_info) echo '{"result":{"peers":[]}}' ;;
  */block) echo '{"result":{"block":{"header":{"height":"5000"}}}}' ;;
  */block?height=3000)
    hash=AAAA chain=$STUB_CHAIN
    case $url in
      *"$STUB_BAD_HOST"*) hash=$STUB_BAD_HASH chain=$STUB_BAD_CHAIN ;;
    esac
    [ -z "$hash" ] || echo "{\"result\":{\"block_id\":{\"hash\":\"$hash\"},\"block\":{\"header\":{\"chain_id\":\"$chain\",\"height\":\"3000\"}}}}"
    ;;
  *) exit 22 ;;
esac
STUB
cat >"$FIXTURE_DIR/bin/celestia-appd" <<'STUB'
#!/usr/bin/env bash
case $1 in
  init)
    mkdir -p "$HOME/.celestia-app/config"
    printf '[p2p]\nseeds = ""\npersistent_peers = ""\n[statesync]\nenable = false\nrpc_servers = ""\ntrust_height = 0\ntrust_hash = ""\n' >"$HOME/.celestia-app/config/config.toml"
    ;;
  download-genesis) [ "$STUB_DOWNLOAD_GENESIS" = ok ] ;;
  start) touch "$HOME/started" ;;
esac
STUB
chmod +x "$FIXTURE_DIR"/bin/*

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

# run <script> runs a script with an empty home and confirms its prompt.
run() {
  export HOME="$FIXTURE_DIR/home"
  rm -rf "$HOME"
  mkdir -p "$HOME/.celestia-app"
  touch "$HOME/.celestia-app/old-data"
  echo y | PATH="$FIXTURE_DIR/bin:$PATH" "$SCRIPT_DIR/$1" >"$FIXTURE_DIR/log" 2>&1
}

started() { [ -e "$FIXTURE_DIR/home/started" ]; }

export STUB_DOWNLOAD_GENESIS=ok STUB_GENESIS=/dev/null
for script in mainnet.sh:celestia:pops.one mocha.sh:mocha-5:itrocket; do
  IFS=: read -r name chain second <<<"$script"
  export STUB_CHAIN=$chain STUB_BAD_HOST=none STUB_BAD_HASH=AAAA STUB_BAD_CHAIN=$chain
  run "$name" || fail "$name must succeed when both RPCs agree: $(cat "$FIXTURE_DIR/log")"
  started || fail "$name must start the node when both RPCs agree"
  servers=$(sed -n 's/^rpc_servers = "\(.*\)"$/\1/p' "$FIXTURE_DIR/home/.celestia-app/config/config.toml")
  [ "${servers%,*}" != "${servers#*,}" ] || fail "$name must configure two different RPC servers, got $servers"
  grep -q '^trust_height = 3000$' "$FIXTURE_DIR/home/.celestia-app/config/config.toml" || fail "$name did not set trust_height"
  grep -q '^trust_hash = "AAAA"$' "$FIXTURE_DIR/home/.celestia-app/config/config.toml" || fail "$name did not set trust_hash"

  for bad in "BBBB:$chain" ":$chain" "null:$chain" "AAAA:other"; do
    export STUB_BAD_HOST=$second STUB_BAD_HASH=${bad%%:*} STUB_BAD_CHAIN=${bad#*:}
    if run "$name" || started; then
      fail "$name must stop when the second RPC answers '$bad'"
    fi
    [ -e "$FIXTURE_DIR/home/.celestia-app/old-data" ] || fail "$name must check the trusted block before it deletes the home directory"
  done

  # Two identical answers without a block hash are not agreement.
  export STUB_BAD_HOST=block STUB_BAD_HASH=null STUB_BAD_CHAIN=$chain
  if run "$name" || started; then
    fail "$name must stop when no RPC returns a block hash"
  fi
done

export CORTO_RPC=https://rpc.example:443 STUB_CHAIN=corto-1 STUB_BAD_HOST=none
run corto.sh || fail "corto.sh must succeed when download-genesis does: $(cat "$FIXTURE_DIR/log")"
started || fail "corto.sh must start the node"

export STUB_DOWNLOAD_GENESIS=fail STUB_GENESIS="$FIXTURE_DIR/other-genesis.json"
echo '{}' >"$STUB_GENESIS"
if run corto.sh || started; then
  fail "corto.sh must stop when the downloaded genesis has another hash"
fi
[ ! -e "$FIXTURE_DIR/home/.celestia-app/config/genesis.json" ] || fail "corto.sh must not install a genesis with another hash"

# The script's hash must be the one that download-genesis checks.
want=$(sed -n 's/.*appconsts\.CortoChainID: *"\([0-9a-f]\{64\}\)".*/\1/p' "$SCRIPT_DIR/../cmd/celestia-appd/cmd/download_genesis.go")
[ -n "$want" ] || fail "no Corto genesis hash in download_genesis.go"
grep -q "^GENESIS_SHA256=\"$want\"$" "$SCRIPT_DIR/corto.sh" || fail "corto.sh must use the genesis hash $want"

echo "PASS: bootstrap scripts"
