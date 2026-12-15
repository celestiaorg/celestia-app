# Hyperlane hook integration test

This branch pins the app and Docker E2E modules to Hyperlane commit
`ef6dc70310a1a8850915fd5c11c630f03ebc44d4`, containing the aggregation,
rate-limited, and pausable hook PRs.

Build the local app image from the repository root:

```sh
docker build -t ghcr.io/celestiaorg/celestia-app:hyperlane-hooks-ef6dc703 \
  -f docker/standalone.Dockerfile .
```

Then run the test twice to check repeatability:

```sh
cd test/docker-e2e
CELESTIA_TAG=hyperlane-hooks-ef6dc703 go test -v -count=2 \
  -run '^TestHyperlaneTestSuite/TestHyperlaneRequiredHooks$' -timeout 60m .
```

The test reuses the suite's Celestia, bridge node, Evolve/Reth, Hyperlane
relayer, and validator containers. It needs Docker and the Go version in
`go.mod`; the first run downloads service images. Test containers are removed
by the existing suite cleanup.

On an ARM Mac, pre-pull the amd64-only Hyperlane images for Docker emulation:

```sh
docker pull --platform linux/amd64 gcr.io/abacus-labs-dev/hyperlane-agent:agents-v1.7.0
docker pull --platform linux/amd64 ghcr.io/celestiaorg/hyperlane-init@sha256:04d570e31e8e459a8e7aa90d81bfe28df513201b98d027e37bed1bc861a2bbb1
```

It checks:

- Transfers in both directions before installing the new hooks.
- Required aggregation of a Merkle-tree hook, a paid IGP, a rate limiter,
  and a pause control.
- Delivery to an EVM mailbox that verifies real 1-of-1 validator signatures.
- Rate-limit rejection, time-based refill, and pause/unpause recovery.
- A custom noop hook cannot bypass the required controls.
- Rejected on-chain transfers preserve the mailbox, Merkle tree, stored rate
  limit, IGP fees, token state, and escrow balance, without emitting dispatches.
- Return transfers still release collateral after the hooks have run.

The Celestia inbound ISM remains the existing test noop ISM. This test does
not cover production multisig thresholds, relayer fee-policy enforcement,
or upgrades of an existing network.
