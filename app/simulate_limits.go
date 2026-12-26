package app

import (
	"cosmossdk.io/errors"
	apperr "github.com/celestiaorg/celestia-app/v12/app/errors"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
)

// maxSimulateTxDepth is the maximum depth of nested protobuf messages in a tx
// to simulate. A tx that the chain can use nests far fewer.
const maxSimulateTxDepth = 100

// simulateWithLimits wraps a simulate function and rejects a tx that
// checkSimulateTx rejects before it runs.
func (app *App) simulateWithLimits(next simulateFn) simulateFn {
	return func(txBytes []byte) (sdk.GasInfo, *sdk.Result, error) {
		if err := app.checkSimulateTx(txBytes); err != nil {
			return sdk.GasInfo{}, nil, err
		}
		return next(txBytes)
	}
}

// checkSimulateTx returns an error if txBytes nests messages too deeply or if
// its messages exceed the limits that CheckTx applies. It runs before the
// simulation. SimulateGasLimitDecorator limits the gas of the simulation itself.
func (app *App) checkSimulateTx(txBytes []byte) error {
	if exceedsDepth(txBytes, maxSimulateTxDepth) {
		return errors.Wrapf(sdkerrors.ErrTxDecode, "tx nests messages deeper than %d levels", maxSimulateTxDepth)
	}
	tx, err := app.checkTxDecoder()(txBytes)
	if err != nil {
		return err
	}
	msgs := tx.GetMsgs()
	if count := countExecutableMsgs(msgs); count > appconsts.MaxSDKMessages {
		return errors.Wrapf(apperr.ErrTxExceedsMaxSDKMessages, "tx contains %d messages, limit is %d", count, appconsts.MaxSDKMessages)
	}
	if count := countZKProofMsgs(msgs); count > appconsts.MaxZKProofMessages {
		return errors.Wrapf(apperr.ErrTxExceedsMaxZKProofMessages, "tx contains %d proof-work messages, limit is %d", count, appconsts.MaxZKProofMessages)
	}
	if count := countISMSignatures(msgs); count > appconsts.MaxISMSignatures {
		return errors.Wrapf(apperr.ErrTxExceedsMaxISMSignatures, "tx carries %d ISM signatures, limit is %d", count, appconsts.MaxISMSignatures)
	}
	return nil
}

// exceedsDepth reports whether bz can nest protobuf messages deeper than depth
// levels. It counts every length-delimited field as a level.
func exceedsDepth(bz []byte, depth int) bool {
	if depth < 0 {
		return true
	}
	for len(bz) > 0 {
		tag, n := decodeVarint(bz)
		if n == 0 {
			return false
		}
		bz = bz[n:]
		size := uint64(0)
		switch tag & 7 {
		case 0: // varint
			if _, n = decodeVarint(bz); n == 0 {
				return false
			}
			size = uint64(n)
		case 1: // 64-bit
			size = 8
		case 2: // length-delimited
			if size, n = decodeVarint(bz); n == 0 {
				return false
			}
			bz = bz[n:]
			if size > uint64(len(bz)) {
				return false
			}
			if exceedsDepth(bz[:size], depth-1) {
				return true
			}
		case 3, 4: // group start and end have no content of their own
		case 5: // 32-bit
			size = 4
		default:
			return false
		}
		if size > uint64(len(bz)) {
			return false
		}
		bz = bz[size:]
	}
	return false
}

// decodeVarint returns the varint at the start of bz and its size, or a size of
// zero if there is none. Like the generated decoders, and unlike
// encoding/binary, it ignores the bits of a tenth byte that do not fit.
func decodeVarint(bz []byte) (value uint64, size int) {
	for i := 0; i < len(bz) && i < 10; i++ {
		value |= uint64(bz[i]&0x7f) << (7 * i)
		if bz[i] < 0x80 {
			return value, i + 1
		}
	}
	return 0, 0
}
