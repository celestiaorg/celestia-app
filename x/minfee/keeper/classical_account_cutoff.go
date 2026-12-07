package keeper

import (
	"encoding/binary"

	"github.com/celestiaorg/celestia-app/v12/x/minfee/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// GetClassicalAccountCutoff returns the first account number that must not
// register a classical-only key, and false if it is not recorded.
func (k Keeper) GetClassicalAccountCutoff(ctx sdk.Context) (uint64, bool) {
	bz := ctx.KVStore(k.storeKey).Get([]byte(types.ClassicalAccountCutoffKey))
	if len(bz) != 8 {
		return 0, false
	}
	return binary.BigEndian.Uint64(bz), true
}

// SetClassicalAccountCutoff records the first account number that must not
// register a classical-only key.
func (k Keeper) SetClassicalAccountCutoff(ctx sdk.Context, number uint64) {
	ctx.KVStore(k.storeKey).Set([]byte(types.ClassicalAccountCutoffKey), binary.BigEndian.AppendUint64(nil, number))
}
