package app_test

import (
	"bytes"
	"testing"

	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/pkg/user"
	blobtypes "github.com/celestiaorg/celestia-app/v13/x/blob/types"
	minttypes "github.com/celestiaorg/celestia-app/v13/x/mint/types"
	"github.com/celestiaorg/go-square/v4/share"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/stretchr/testify/require"
)

const (
	blobGasTestBlobSize = 100_000
	blobGasTestFee      = 20_000
)

func blobGasTestBlob(t *testing.T) *share.Blob {
	namespace := share.MustNewV0Namespace(bytes.Repeat([]byte{1}, share.NamespaceVersionZeroIDSize))
	blob, err := share.NewBlob(namespace, bytes.Repeat([]byte{1}, blobGasTestBlobSize), share.ShareVersionZero, nil)
	require.NoError(t, err)
	return blob
}

// blobTx builds a blob tx of sender i with the given gas limit.
func (e *eqEnv) blobTx(i int, seq uint64, gasLimit uint64) []byte {
	require.NoError(e.t, e.signer.SetSequence(e.names[i], seq))
	blobs := []*share.Blob{blobGasTestBlob(e.t)}
	raw, _, err := e.signer.CreatePayForBlobs(e.names[i], blobs, user.SetGasLimit(gasLimit), user.SetFee(blobGasTestFee))
	require.NoError(e.t, err)
	return raw
}

// outsideTx builds a small transfer from the last account to account 0. A
// block with it leaves fees in the fee collector, which a recorded ante pass
// needs.
func (e *eqEnv) outsideTx() []byte {
	last := len(e.names) - 1
	return e.sendTx(last, e.committedSeq(last), 0, math.OneInt(), user.SetGasLimit(200_000), user.SetFee(2_000))
}

// admitExactGasBlobTx admits a blob tx of sender i on both apps with the
// lowest gas limit that CheckTx accepts, and returns it.
func (e *eqEnv) admitExactGasBlobTx(i int) []byte {
	msg, err := blobtypes.NewMsgPayForBlobs(e.addrs[i].String(), appconsts.Version, blobGasTestBlob(e.t))
	require.NoError(e.t, err)
	blobGas := msg.Gas(appconsts.GasPerBlobByte)
	seq := e.checkSeq(i)

	// A gas limit of only the blob gas fails the blob gas check. The response
	// reports the gas the ante used before that check.
	probe := e.checkTx(e.full, e.blobTx(i, seq, blobGas), abci.CheckTxType_New)
	require.Equal(e.t, sdkerrors.ErrInsufficientFee.ABCICode(), probe.Code, probe.Log)
	exactGas := uint64(probe.GasUsed) + blobGas

	tooLow := e.checkTx(e.full, e.blobTx(i, seq, exactGas-1), abci.CheckTxType_New)
	require.Equal(e.t, sdkerrors.ErrInsufficientFee.ABCICode(), tooLow.Code, tooLow.Log)

	exact := e.blobTx(i, seq, exactGas)
	for _, a := range []*app.App{e.full, e.fast} {
		resp := e.checkTx(a, exact, abci.CheckTxType_New)
		require.Equal(e.t, abci.CodeTypeOK, resp.Code, resp.Log)
	}
	return exact
}

// admitEstimatedGasBlobTx admits a blob tx of sender i on both apps with the
// gas limit a client would estimate, and returns it.
func (e *eqEnv) admitEstimatedGasBlobTx(i int) []byte {
	msg, err := blobtypes.NewMsgPayForBlobs(e.addrs[i].String(), appconsts.Version, blobGasTestBlob(e.t))
	require.NoError(e.t, err)
	estimated := e.blobTx(i, e.checkSeq(i), blobtypes.DefaultEstimateGas(msg))
	for _, a := range []*app.App{e.full, e.fast} {
		resp := e.checkTx(a, estimated, abci.CheckTxType_New)
		require.Equal(e.t, abci.CodeTypeOK, resp.Code, resp.Log)
	}
	return estimated
}

// recheckOnBoth rechecks raw on both apps, requires the same verdict, and
// reports whether the fast app answered from its record.
func (e *eqEnv) recheckOnBoth(raw []byte) (code uint32, fastHit bool) {
	hitsBefore, _ := e.fast.FastRecheckStats()
	full := e.checkTx(e.full, raw, abci.CheckTxType_Recheck)
	fast := e.checkTx(e.fast, raw, abci.CheckTxType_Recheck)
	hitsAfter, _ := e.fast.FastRecheckStats()
	require.Equal(e.t, full.Code, fast.Code, "recheck code diverged: %s | %s", full.Log, fast.Log)
	require.Equal(e.t, full.GasUsed, fast.GasUsed, "recheck gas diverged")
	return full.Code, hitsAfter > hitsBefore
}

// TestFastRecheckBlobGas checks that fast recheck only replays a blob tx when
// its blob gas still fits in the gas limit after the recomputed ante gas. A
// blob tx with an exact gas limit has no margin, so it takes the full ante. A
// blob tx with estimated gas is replayed.
func TestFastRecheckBlobGas(t *testing.T) {
	e := newEqEnv(t, 61, 8)
	defer e.full.Close()
	defer e.fast.Close()
	const payer = 1
	e.commit([][]byte{e.outsideTx()})

	exact := e.admitExactGasBlobTx(payer)
	estimated := e.admitEstimatedGasBlobTx(payer)
	e.commit([][]byte{e.outsideTx()})

	code, fastHit := e.recheckOnBoth(exact)
	require.Equal(t, abci.CodeTypeOK, code)
	require.False(t, fastHit, "an exact-gas blob tx must take the full ante")

	code, fastHit = e.recheckOnBoth(estimated)
	require.Equal(t, abci.CodeTypeOK, code)
	require.True(t, fastHit, "an estimated-gas blob tx must be replayed")
}

// TestRecheckRejectsBlobTxShortOfBlobGas checks that recheck rejects a blob tx
// that no longer has its blob gas left after the ante gas, with and without
// fast recheck. The ante gas of a tx grows with the number of digits in its
// fee payer's balance, so a blob tx admitted with an exact gas limit falls
// short once that balance gains a digit.
func TestRecheckRejectsBlobTxShortOfBlobGas(t *testing.T) {
	e := newEqEnv(t, 62, 8)
	defer e.full.Close()
	defer e.fast.Close()
	const payer = 1
	e.commit([][]byte{e.outsideTx()})

	exact := e.admitExactGasBlobTx(payer)
	estimated := e.admitEstimatedGasBlobTx(payer)

	// Control: the payer's balance is unchanged, so both txs stay.
	e.commit([][]byte{e.outsideTx()})
	code, _ := e.recheckOnBoth(exact)
	require.Equal(t, abci.CodeTypeOK, code)
	code, _ = e.recheckOnBoth(estimated)
	require.Equal(t, abci.CodeTypeOK, code)

	// Ten times the balance has one more digit.
	balanceBefore := e.committedBalance(payer)
	topUp := sdk.NewCoins(sdk.NewCoin(appconsts.BondDenom, balanceBefore.MulRaw(9)))
	e.both(func(a *app.App, ctx sdk.Context) {
		require.NoError(t, a.BankKeeper.MintCoins(ctx, minttypes.ModuleName, topUp))
		require.NoError(t, a.BankKeeper.SendCoinsFromModuleToAccount(ctx, minttypes.ModuleName, e.addrs[payer], topUp))
	})
	e.commit([][]byte{e.outsideTx()})
	require.Greater(t, len(e.committedBalance(payer).String()), len(balanceBefore.String()))

	code, _ = e.recheckOnBoth(exact)
	require.Equal(t, sdkerrors.ErrInsufficientFee.ABCICode(), code, "the exact-gas blob tx must be rejected")
	// The next tx of the same signer goes with it: its sequence is now ahead.
	code, _ = e.recheckOnBoth(estimated)
	require.Equal(t, sdkerrors.ErrWrongSequence.ABCICode(), code)
}
