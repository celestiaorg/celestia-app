package keeper_test

import (
	"testing"

	"github.com/celestiaorg/celestia-app/v13/app"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	"github.com/celestiaorg/celestia-app/v13/x/valaddr/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

func TestFibreProviderInfoFollowsConsKeyRotation(t *testing.T) {
	testApp, _ := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams())
	ctx := testApp.NewContext(true)

	validators, err := testApp.StakingKeeper.GetBondedValidatorsByPower(ctx)
	require.NoError(t, err)
	validator := validators[0]
	oldConsAddr, err := validator.GetConsAddr()
	require.NoError(t, err)
	valAddr, err := sdk.ValAddressFromBech32(validator.OperatorAddress)
	require.NoError(t, err)

	info := types.FibreProviderInfo{Host: "validator.fibre.example.com:443"}
	require.NoError(t, testApp.ValAddrKeeper.SetFibreProviderInfo(ctx, oldConsAddr, info))

	newPubKey := ed25519.GenPrivKey().PubKey()
	require.NoError(t, testApp.StakingKeeper.ApplyConsKeyRotation(ctx, valAddr, newPubKey))
	require.NoError(t, testApp.ValAddrKeeper.RemoveStaleFibreProviders(ctx))

	_, found := testApp.ValAddrKeeper.GetFibreProviderInfo(ctx, oldConsAddr)
	require.False(t, found)
	got, found := testApp.ValAddrKeeper.GetFibreProviderInfo(ctx, sdk.ConsAddress(newPubKey.Address()))
	require.True(t, found)
	require.Equal(t, info, got)
}
