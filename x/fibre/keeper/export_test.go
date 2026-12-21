package keeper

import (
	"github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	core "github.com/cometbft/cometbft/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// DecodePayForFibreWithoutCertificates exposes FinalizeBlock's decode to tests.
func DecodePayForFibreWithoutCertificates(raw []byte) *types.DecodedPayForFibre {
	return decodePayForFibre(raw, false)
}

// CertificateValidators exposes the positional validators used by Fibre.
func (k Keeper) CertificateValidators(ctx sdk.Context, height int64) ([]*core.Validator, error) {
	set, err := k.certificateValidatorSet(ctx, height)
	if err != nil {
		return nil, err
	}
	return set.validators, nil
}
