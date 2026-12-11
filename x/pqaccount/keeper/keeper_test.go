package keeper_test

import (
	"testing"

	"github.com/celestiaorg/celestia-app/v13/app"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	"github.com/celestiaorg/celestia-app/v13/x/pqaccount/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	"github.com/stretchr/testify/require"
)

func TestDefaultGenesisDisablesMlDsa65(t *testing.T) {
	testApp, _, _ := testutil.NewTestAppWithGenesisSet(app.DefaultConsensusParams())
	ctx := testApp.NewContext(false)

	require.False(t, testApp.PqAccountKeeper.GetParams(ctx).MlDsa65Enabled)
	resp, err := testApp.PqAccountKeeper.Params(ctx, &types.QueryParamsRequest{})
	require.NoError(t, err)
	require.Equal(t, types.DefaultParams(), resp.Params)
}

func TestUpdateParams(t *testing.T) {
	gov := authtypes.NewModuleAddress(govtypes.ModuleName).String()
	other := authtypes.NewModuleAddress("other").String()
	enabled := types.Params{MlDsa65Enabled: true}

	tests := []struct {
		name      string
		authority string
		wantErr   error
		want      types.Params
	}{
		{name: "gov authority", authority: gov, want: enabled},
		{name: "other authority", authority: other, wantErr: sdkerrors.ErrUnauthorized, want: types.DefaultParams()},
		{name: "empty authority", authority: "", wantErr: sdkerrors.ErrUnauthorized, want: types.DefaultParams()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testApp, _, _ := testutil.NewTestAppWithGenesisSet(app.DefaultConsensusParams())
			ctx := testApp.NewContext(false)

			_, err := testApp.PqAccountKeeper.UpdateParams(ctx, &types.MsgUpdateParams{Authority: tc.authority, Params: enabled})
			require.ErrorIs(t, err, tc.wantErr)
			require.Equal(t, tc.want, testApp.PqAccountKeeper.GetParams(ctx))
		})
	}

	t.Run("gov can disable again", func(t *testing.T) {
		testApp, _, _ := testutil.NewTestAppWithGenesisSet(app.DefaultConsensusParams())
		ctx := testApp.NewContext(false)
		_, err := testApp.PqAccountKeeper.UpdateParams(ctx, &types.MsgUpdateParams{Authority: gov, Params: enabled})
		require.NoError(t, err)
		_, err = testApp.PqAccountKeeper.UpdateParams(ctx, &types.MsgUpdateParams{Authority: gov, Params: types.DefaultParams()})
		require.NoError(t, err)
		require.False(t, testApp.PqAccountKeeper.GetParams(ctx).MlDsa65Enabled)
	})
}

func TestGenesisRoundTrip(t *testing.T) {
	testApp, _, _ := testutil.NewTestAppWithGenesisSet(app.DefaultConsensusParams())
	ctx := testApp.NewContext(false)

	want := types.GenesisState{Params: types.Params{MlDsa65Enabled: true}}
	testApp.PqAccountKeeper.InitGenesis(ctx, want)
	require.Equal(t, want, *testApp.PqAccountKeeper.ExportGenesis(ctx))
}
