#!/bin/sh

# This script starts a consensus node on Mainnet Beta and state syncs to the tip
# of the chain.

# Stop script execution if an error is encountered
set -o errexit
# Stop script execution if an undefined variable is used
set -o nounset

CHAIN_ID="celestia"
NODE_NAME="node-name"
SEEDS="975237ec35350f0643bce6618654cd1c76bf1dc0@consensus-full-seed-1.celestia-bootstrap.net:26656,12ad7c73c7e1f2460941326937a039139aa78884@celestia-mainnet-seed.itrocket.net:40656,400f3d9e30b69e78a7fb891f60d76fa3c73f0ecc@celestia.rpc.kjnodes.com:12059,59df4b3832446cd0f9c369da01f2aa5fe9647248@135.181.220.61:11756,86bd5cb6e762f673f1706e5889e039d5406b4b90@seed.celestia.node75.org:20356,ebc272824924ea1a27ea3183dd0b9ba713494f83@celestia-mainnet-seed.autostake.com:27206,9b1d22c3a78487d1a664a4b6a331fce527d14fb4@seed.celestia.mainnet.dteam.tech:27656,9aa8a73ea9364aa3cf7806d4dd25b6aed88d8152@celestia.seed.mzonder.com:13156,6f6a3a908634b79b6fe7c4988efec2553f188234@celestia.seed.nodeshub.online:11656,e8657b97bcfcf7e522f2481f17358c4273ee0d55@185.144.99.12:26656,2030b8d022cd3c65b6f267943df82d69c3e6ba64@celestia-rpc.tienthuattoan.com:26656,20e1000e88125698264454a884812746c2eb4807@seeds.lavenderfive.com:11656,0c8ec01f1c37734274e7ac2f91021a55194bb0bb@65.109.26.242:11656,edc6bc6ee3c37a698225e17bd4b8c687ee05f977@celestia-seed.easy2stake.com:26756"
CELESTIA_APP_HOME="${HOME}/.celestia-app"
CELESTIA_APP_VERSION=$(celestia-appd version 2>&1)
RPC="https://celestia-rpc.polkachu.com:443"
# RPC_2 must have another operator than RPC.
RPC_2="https://rpc.celestia.pops.one:443"

# Prints "<chain-id> <height> <block hash>" for a height, as an RPC reports it.
get_block() {
    curl -s "$1/block?height=$2" | jq -r '.result | "\(.block.header.chain_id) \(.block.header.height) \(.block_id.hash)"'
}

# Exits unless $1 is a decimal number. The shell must not do arithmetic on
# other text from an RPC, because it evaluates that text as an expression.
require_height() {
    case $1 in
        '' | *[!0-9]*)
            echo "The RPC returned a height that is not a number."
            exit 1
            ;;
    esac
}

# Returns success if $1 is a block hash: 64 hex characters.
is_block_hash() {
    case $1 in
        *[!0-9A-Fa-f]*) return 1 ;;
    esac
    [ ${#1} -eq 64 ]
}

# Sets LATEST_HEIGHT, BLOCK_HEIGHT and TRUST_HASH. Exits unless both RPCs report
# the same block, so that one RPC alone can't choose the trusted block.
set_trusted_block() {
    LATEST_HEIGHT=$(curl -s $RPC/block | jq -r .result.block.header.height)
    require_height "$LATEST_HEIGHT"
    BLOCK_HEIGHT=$((LATEST_HEIGHT - 2000))
    BLOCK=$(get_block "$RPC" "$BLOCK_HEIGHT")
    BLOCK_2=$(get_block "$RPC_2" "$BLOCK_HEIGHT")
    TRUST_HASH=${BLOCK##* }
    if ! is_block_hash "$TRUST_HASH" ||
        [ "$BLOCK" != "$CHAIN_ID $BLOCK_HEIGHT $TRUST_HASH" ] || [ "$BLOCK_2" != "$BLOCK" ]; then
        echo "The RPCs do not agree on block $BLOCK_HEIGHT of $CHAIN_ID:"
        echo "  $RPC: $BLOCK"
        echo "  $RPC_2: $BLOCK_2"
        exit 1
    fi
}

echo "celestia-app home: ${CELESTIA_APP_HOME}"
echo "celestia-app version: ${CELESTIA_APP_VERSION}"
echo ""

# Ask the user for confirmation before deleting the existing celestia-app home
# directory.
read -p "Are you sure you want to delete: $CELESTIA_APP_HOME? [y/n] " response

# Check the user's response
if [ "$response" != "y" ]; then
    # Exit if the user did not respond with "y"
    echo "You must delete $CELESTIA_APP_HOME to continue."
    exit 1
fi

# Check the trusted block first, so that a failure keeps the existing home directory.
set_trusted_block

echo "Deleting $CELESTIA_APP_HOME..."
rm -rf "$CELESTIA_APP_HOME"

echo "Initializing config files..."
celestia-appd init ${NODE_NAME} --chain-id ${CHAIN_ID} > /dev/null 2>&1 # Hide output to reduce terminal noise

echo "Setting seeds in config.toml..."
sed -i.bak -e "s/^seeds *=.*/seeds = \"$SEEDS\"/" $CELESTIA_APP_HOME/config/config.toml

echo "Block height: $BLOCK_HEIGHT"
echo "Trust hash: $TRUST_HASH"
echo "Enabling state sync in config.toml..."
sed -i.bak -E "s|^(enable[[:space:]]+=[[:space:]]+).*$|\1true| ; \
s|^(rpc_servers[[:space:]]+=[[:space:]]+).*$|\1\"$RPC,$RPC_2\"| ; \
s|^(trust_height[[:space:]]+=[[:space:]]+).*$|\1$BLOCK_HEIGHT| ; \
s|^(trust_hash[[:space:]]+=[[:space:]]+).*$|\1\"$TRUST_HASH\"|" $CELESTIA_APP_HOME/config/config.toml

echo "Downloading genesis file..."
celestia-appd download-genesis ${CHAIN_ID} > /dev/null 2>&1 # Hide output to reduce terminal noise

echo "Starting celestia-appd..."
celestia-appd start
