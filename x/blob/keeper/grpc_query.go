package keeper

import (
	"github.com/celestiaorg/celestia-app/v13/x/blob/types"
)

var _ types.QueryServer = Keeper{}
