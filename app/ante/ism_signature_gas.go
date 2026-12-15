package ante

import (
	"strings"

	storetypes "cosmossdk.io/store/types"
	ismtypes "github.com/bcp-innovations/hyperlane-cosmos/x/core/01_interchain_security/types"
	hyperlanetypes "github.com/bcp-innovations/hyperlane-cosmos/x/core/types"
<<<<<<< HEAD
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
=======
>>>>>>> f26453a (fix(ante)!: [high] move ISM signature recovery gas to hyperlane-cosmos (#8952))
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/authz"
)

var _ sdk.AnteDecorator = ISMSignatureGasDecorator{}

// Multisig ISM metadata is a header followed by whole 65-byte signatures; any
// other length is rejected before a key is recovered.
const (
	MessageIDMultisigHeaderLen  = 68
	MerkleRootMultisigHeaderLen = 1096
	ISMSignatureLen             = 65
)

// ProcessMessageSignatures bounds the keys a multisig ISM recovers for a
<<<<<<< HEAD
// MsgProcessMessage from its hex metadata length alone. Metadata that fits
// neither multisig layout, such as a ZK ISM merkle proof, weighs zero.
=======
// MsgProcessMessage from its hex metadata length alone, for the per-block
// MaxISMSignatures count. Metadata that fits neither multisig layout, such as
// aggregation ISM metadata, weighs zero. Execution gas, charged by
// hyperlane-cosmos before every recovery, bounds those.
>>>>>>> f26453a (fix(ante)!: [high] move ISM signature recovery gas to hyperlane-cosmos (#8952))
func ProcessMessageSignatures(metadata string) int {
	hexLen := len(strings.TrimPrefix(metadata, "0x"))
	if hexLen%2 != 0 {
		return 0
	}
	metadataLen := hexLen / 2
	for _, headerLen := range []int{MessageIDMultisigHeaderLen, MerkleRootMultisigHeaderLen} {
		if metadataLen >= headerLen && (metadataLen-headerLen)%ISMSignatureLen == 0 {
			return (metadataLen - headerLen) / ISMSignatureLen
		}
	}
	return 0
}

// ISMSignatureGasDecorator rejects a tx whose gas limit does not cover
// GasPerSignatureRecovery for every signature its MsgProcessMessages carry.
// The per-block MaxISMSignatures budget counts those signatures before the tx
// executes, so without this check a tx with a small gas limit could take the
// whole budget for a minimal fee. It consumes no gas: hyperlane-cosmos charges
// for each recovery when the message executes.
type ISMSignatureGasDecorator struct{}

func NewISMSignatureGasDecorator() ISMSignatureGasDecorator {
	return ISMSignatureGasDecorator{}
}

func (ISMSignatureGasDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	sigs := ismSignatureCount(tx.GetMsgs())
	if sigs == 0 {
		return next(ctx, tx, simulate)
	}
	// The tx size bounds sigs, so the product cannot overflow.
	required := uint64(sigs) * ismtypes.GasPerSignatureRecovery
	if simulate {
		// A simulated tx has no gas limit to check. A multisig ISM recovers only
		// its threshold of the carried signatures, so the gas the simulation
		// uses can be below required. Report at least required, so that a gas
		// limit set from the estimate passes this check.
		return next(ctx.WithGasMeter(gasFloorMeter{GasMeter: ctx.GasMeter(), floor: required}), tx, simulate)
	}
	feeTx, ok := tx.(sdk.FeeTx)
	if !ok {
		return ctx, sdkerrors.ErrTxDecode.Wrap("tx must be a FeeTx")
	}
	if gasLimit := feeTx.GetGas(); gasLimit < required {
		return ctx, sdkerrors.ErrOutOfGas.Wrapf("gas limit %d is below the %d required for %d ISM signatures", gasLimit, required, sigs)
	}
	return next(ctx, tx, simulate)
}

// gasFloorMeter reports at least floor gas consumed. It only raises what a
// simulation reports: consuming, refunding and the limit are those of the
// wrapped meter.
type gasFloorMeter struct {
	storetypes.GasMeter
	floor storetypes.Gas
}

func (m gasFloorMeter) GasConsumed() storetypes.Gas {
	return max(m.GasMeter.GasConsumed(), m.floor)
}

func (m gasFloorMeter) GasConsumedToLimit() storetypes.Gas {
	return max(m.GasMeter.GasConsumedToLimit(), m.floor)
}

// ismSignatureCount sums ProcessMessageSignatures over msgs and one level of
// MsgExec, like the MaxISMSignatures count. NestedMsgDecorator rejects a nested
// MsgExec, and a MsgProcessMessage in an ICA packet always exceeds
// MaxISMSignatures.
func ismSignatureCount(msgs []sdk.Msg) int {
	count := 0
	for _, msg := range msgs {
		switch msg := msg.(type) {
		case *hyperlanetypes.MsgProcessMessage:
			count += ProcessMessageSignatures(msg.Metadata)
		case *authz.MsgExec:
			nested, err := msg.GetMessages()
			if err != nil {
				continue
			}
			for _, nestedMsg := range nested {
				if process, ok := nestedMsg.(*hyperlanetypes.MsgProcessMessage); ok {
					count += ProcessMessageSignatures(process.Metadata)
				}
			}
		}
	}
	return count
}
