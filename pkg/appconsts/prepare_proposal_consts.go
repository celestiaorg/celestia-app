//go:build !benchmarks

package appconsts

// ProcessProposal enforces these caps, so changing one needs an app version.
// They keep block processing under ~0.25s, except MaxISMSignatures (gas-priced; see its comment).
// The benchmarks behind them are in `app/benchmarks`.
const (
	// MaxPFBMessages is the maximum number of PFB messages that a block can contain.
	MaxPFBMessages = 200

	// MaxSDKMessages is the maximum number of SDK messages, aside from PFBs, that a block can contain.
	MaxSDKMessages = 300

<<<<<<< HEAD
	// MaxZKProofMessages bounds messages that verify a ZK proof or parse a verifying key in a block.
	MaxZKProofMessages = 64

	// MaxISMSignatures bounds Hyperlane multisig ISM signatures in a block, about
	// 90 ms of secp256k1 recovery with cgo or 350 ms in pure Go.
=======
	// MaxISMSignatures bounds the signatures that MsgProcessMessage metadata in
	// a multisig ISM layout carries in a block, about 90 ms of secp256k1
	// recovery with cgo or 350 ms in pure Go. It does not count recoveries by
	// the sub-ISMs of an aggregation ISM, whose metadata has another layout.
	// hyperlane-cosmos charges gas before every recovery, so MaxSDKGas bounds
	// those.
>>>>>>> f26453a (fix(ante)!: [high] move ISM signature recovery gas to hyperlane-cosmos (#8952))
	MaxISMSignatures = 2048

	// MaxSDKGas bounds the summed gas limits of the txs MaxSDKMessages counts,
	// so per-block execution is bounded by work as well as by message count.
	MaxSDKGas = 100_000_000
)
