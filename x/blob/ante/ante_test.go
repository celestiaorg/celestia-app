package ante_test

import (
	"math"
	"testing"

	"cosmossdk.io/log"
	storetypes "cosmossdk.io/store/types"
	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/app/encoding"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/x/blob/ante"
	blob "github.com/celestiaorg/celestia-app/v13/x/blob/types"
	"github.com/celestiaorg/go-square/v4/share"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cometbft/cometbft/proto/tendermint/version"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/authz"
	"github.com/stretchr/testify/require"
)

const (
	testGasPerBlobByte   = 10
	testGovMaxSquareSize = 64
)

func TestPFBAnteHandler(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)

	testCases := []struct {
		name        string
		pfb         *blob.MsgPayForBlobs
		txGas       func(uint32) uint32
		gasConsumed uint64
		wantErr     bool
	}{
		{
			name: "valid pfb single blob",
			pfb: &blob.MsgPayForBlobs{
				// 1 share = 512 bytes = 5120 gas
				BlobSizes:     []uint32{uint32(share.AvailableBytesFromSparseShares(1))},
				ShareVersions: []uint32{uint32(share.ShareVersionZero)},
			},
			txGas: func(testGasPerBlobByte uint32) uint32 {
				return share.ShareSize * testGasPerBlobByte
			},
			gasConsumed: 0,
			wantErr:     false,
		},
		{
			name: "valid pfb multi blob",
			pfb: &blob.MsgPayForBlobs{
				BlobSizes:     []uint32{uint32(share.AvailableBytesFromSparseShares(1)), uint32(share.AvailableBytesFromSparseShares(2))},
				ShareVersions: []uint32{uint32(share.ShareVersionZero), uint32(share.ShareVersionZero)},
			},
			txGas: func(testGasPerBlobByte uint32) uint32 {
				return 3 * share.ShareSize * testGasPerBlobByte
			},
			gasConsumed: 0,
			wantErr:     false,
		},
		{
			name: "pfb single blob not enough gas",
			pfb: &blob.MsgPayForBlobs{
				// 2 share = 1024 bytes = 10240 gas
				BlobSizes:     []uint32{uint32(share.AvailableBytesFromSparseShares(1) + 1)},
				ShareVersions: []uint32{uint32(share.ShareVersionZero)},
			},
			txGas: func(testGasPerBlobByte uint32) uint32 {
				return 2*share.ShareSize*testGasPerBlobByte - 1
			},
			gasConsumed: 0,
			wantErr:     true,
		},
		{
			name: "pfb multi blob not enough gas",
			pfb: &blob.MsgPayForBlobs{
				BlobSizes:     []uint32{uint32(share.AvailableBytesFromSparseShares(1)), uint32(share.AvailableBytesFromSparseShares(2))},
				ShareVersions: []uint32{uint32(share.ShareVersionZero), uint32(share.ShareVersionZero)},
			},
			txGas: func(testGasPerBlobByte uint32) uint32 {
				return 3*share.ShareSize*testGasPerBlobByte - 1
			},
			gasConsumed: 0,
			wantErr:     true,
		},
		{
			name: "pfb with existing gas consumed",
			pfb: &blob.MsgPayForBlobs{
				// 1 share = 512 bytes = 5120 gas
				BlobSizes:     []uint32{uint32(share.AvailableBytesFromSparseShares(1))},
				ShareVersions: []uint32{uint32(share.ShareVersionZero)},
			},
			txGas: func(testGasPerBlobByte uint32) uint32 {
				return share.ShareSize*testGasPerBlobByte + 10000 - 1
			},
			gasConsumed: 10000,
			wantErr:     true,
		},
		{
			name: "valid pfb with existing gas consumed",
			pfb: &blob.MsgPayForBlobs{
				// 1 share = 512 bytes = 5120 gas
				BlobSizes:     []uint32{uint32(share.AvailableBytesFromSparseShares(10))},
				ShareVersions: []uint32{uint32(share.ShareVersionZero)},
			},
			txGas: func(_ uint32) uint32 {
				return 1000000
			},
			gasConsumed: 10000,
			wantErr:     false,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			anteHandler := ante.NewMinGasPFBDecorator()
			header := tmproto.Header{
				Height: 1,
				Version: version.Consensus{
					App: appconsts.Version,
				},
			}
			ctx := sdk.NewContext(nil, header, true, log.NewNopLogger()).
				WithGasMeter(storetypes.NewGasMeter(uint64(tc.txGas(appconsts.GasPerBlobByte)))).
				WithIsCheckTx(true)

			ctx.GasMeter().ConsumeGas(tc.gasConsumed, "test")
			txBuilder := enc.TxConfig.NewTxBuilder()
			require.NoError(t, txBuilder.SetMsgs(tc.pfb))
			tx := txBuilder.GetTx()
			_, err := anteHandler.AnteHandle(ctx, tx, false, func(ctx sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) { return ctx, nil })
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestMinGasPFBDecoratorWithMsgExec tests that the MinGasPFBDecorator rejects a
// MsgExec that contains a MsgExec with a MsgPayForBlob where the MsgPayForBlob
// gas cost is greater than the tx's gas limit.
func TestMinGasPFBDecoratorWithMsgExec(t *testing.T) {
	anteHandler := ante.NewMinGasPFBDecorator()
	txConfig := encoding.MakeConfig(app.ModuleEncodingRegisters...).TxConfig

	// Create a context with a gas meter with a high gas limit
	gasLimit := uint64(100_000_000)
	ctx := sdk.NewContext(nil, tmproto.Header{
		Version: version.Consensus{
			App: appconsts.Version,
		},
		Height: 1,
	}, true, nil).WithGasMeter(storetypes.NewGasMeter(gasLimit)).WithIsCheckTx(true)

	// Build a tx with a MsgExec containing a MsgPayForBlobs with a huge gas cost
	txBuilder := txConfig.NewTxBuilder()
	msgExec := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{
		&blob.MsgPayForBlobs{
			Signer:        "celestia...",
			BlobSizes:     []uint32{uint32(math.MaxUint32)},
			ShareVersions: []uint32{uint32(share.ShareVersionZero)},
		},
	})
	require.NoError(t, txBuilder.SetMsgs(&msgExec))
	tx := txBuilder.GetTx()

	// Run the ante handler
	_, err := anteHandler.AnteHandle(ctx, tx, false, mockNext)
	require.Error(t, err)
	require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee)

	// Create a MsgExec that wraps a MsgExec that contains a MsgPayForBlobs with a huge gas cost
	nestedMsgExec := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{&msgExec})
	require.NoError(t, txBuilder.SetMsgs(&nestedMsgExec))
	tx = txBuilder.GetTx()

	// Run the ante handler
	_, err = anteHandler.AnteHandle(ctx, tx, false, mockNext)
	require.Error(t, err)
	require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee)
}

type mockBlobKeeper struct{}

func (mockBlobKeeper) GetParams(sdk.Context) blob.Params {
	return blob.Params{
		GasPerBlobByte:   testGasPerBlobByte,
		GovMaxSquareSize: testGovMaxSquareSize,
	}
}

// TestMaxBlobGas checks that MaxBlobGas returns the largest blob gas of the
// MsgPayForBlobs in a tx, including ones nested in MsgExec.
func TestMaxBlobGas(t *testing.T) {
	newPFB := func(shares int) *blob.MsgPayForBlobs {
		return &blob.MsgPayForBlobs{
			BlobSizes:     []uint32{uint32(share.AvailableBytesFromSparseShares(shares))},
			ShareVersions: []uint32{uint32(share.ShareVersionZero)},
		}
	}
	gasOfShares := func(shares uint64) uint64 {
		return shares * share.ShareSize * uint64(appconsts.GasPerBlobByte)
	}
	small, large := newPFB(1), newPFB(3)
	execWithLarge := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{large})
	nestedExecWithLarge := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{&execWithLarge})
	shortShareVersions := &blob.MsgPayForBlobs{BlobSizes: []uint32{1}}

	testCases := []struct {
		name    string
		msgs    []sdk.Msg
		want    uint64
		wantErr bool
	}{
		{name: "no msgs", msgs: nil, want: 0},
		{name: "no pfb", msgs: []sdk.Msg{&authz.MsgRevoke{}}, want: 0},
		{name: "one pfb", msgs: []sdk.Msg{small}, want: gasOfShares(1)},
		{name: "largest of two pfbs", msgs: []sdk.Msg{small, large}, want: gasOfShares(3)},
		{name: "pfb in MsgExec", msgs: []sdk.Msg{small, &execWithLarge}, want: gasOfShares(3)},
		{name: "pfb in nested MsgExec", msgs: []sdk.Msg{&nestedExecWithLarge}, want: gasOfShares(3)},
		{name: "fewer share versions than blob sizes", msgs: []sdk.Msg{shortShareVersions}, wantErr: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ante.MaxBlobGas(tc.msgs)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

// TestMinGasPFBDecoratorOnRecheck checks that the decorator also rejects a PFB
// without enough gas for its blobs when a tx is rechecked.
func TestMinGasPFBDecoratorOnRecheck(t *testing.T) {
	txConfig := encoding.MakeConfig(app.ModuleEncodingRegisters...).TxConfig
	pfb := &blob.MsgPayForBlobs{
		BlobSizes:     []uint32{uint32(share.AvailableBytesFromSparseShares(1))},
		ShareVersions: []uint32{uint32(share.ShareVersionZero)},
	}
	blobGas := pfb.Gas(appconsts.GasPerBlobByte)
	txBuilder := txConfig.NewTxBuilder()
	require.NoError(t, txBuilder.SetMsgs(pfb))
	tx := txBuilder.GetTx()

	testCases := []struct {
		name     string
		gasLimit uint64
		wantErr  bool
	}{
		{name: "enough gas", gasLimit: blobGas, wantErr: false},
		{name: "not enough gas", gasLimit: blobGas - 1, wantErr: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			header := tmproto.Header{Height: 1, Version: version.Consensus{App: appconsts.Version}}
			ctx := sdk.NewContext(nil, header, true, log.NewNopLogger()).
				WithGasMeter(storetypes.NewGasMeter(tc.gasLimit)).
				WithIsReCheckTx(true)
			require.True(t, ctx.IsReCheckTx())

			_, err := ante.NewMinGasPFBDecorator().AnteHandle(ctx, tx, false, mockNext)
			if tc.wantErr {
				require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
