package app

import (
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
)

// checkDepositDenoms returns an error if msg, which deposits coins into the community pool or a validator's rewards
// pool, holds a denom other than the bond denom. Every denom deposited there adds an entry to records that later
// operations read and rewrite in full, so other denoms only add cost. It is mempool and proposal policy only, not a
// block validity rule.
func checkDepositDenoms(msg sdk.Msg, coins sdk.Coins) error {
	for _, coin := range coins {
		if coin.Denom != appconsts.BondDenom {
			return sdkerrors.ErrInvalidRequest.Wrapf("%s accepts only %s", sdk.MsgTypeURL(msg), appconsts.BondDenom)
		}
	}
	return nil
}
