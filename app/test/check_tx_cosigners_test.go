package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	"github.com/celestiaorg/celestia-app/v12/test/util/blobfactory"
	"github.com/celestiaorg/celestia-app/v12/test/util/testfactory"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// TestCheckTxCosigners checks that CheckTx reports the signers of a tx other
// than the first, each with its sequence, so the mempool can order the txs of
// a signer that are in the sets of different senders.
func TestCheckTxCosigners(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(3)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	commitBlock(t, testApp)
	infos := queryAccountInfo(testApp, accounts, kr)
	newSigner := newSignerFactory(t, kr, enc.TxConfig, accounts, infos)

	const sender, feePayer, other = 0, 1, 2
	feePayerAddr := testfactory.GetAddress(kr, accounts[feePayer])

	t.Run("a tx with one signer reports no cosigners", func(t *testing.T) {
		addr := testfactory.GetAddress(kr, accounts[other])
		msg := banktypes.NewMsgSend(addr, addr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
		rawTx, _, err := newSigner(other).CreateTx([]sdk.Msg{msg}, user.SetGasLimit(200_000), user.SetFee(200_000))
		require.NoError(t, err)

		res, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: rawTx, Type: abci.CheckTxType_New})
		require.NoError(t, err)
		require.Equal(t, abci.CodeTypeOK, res.Code, res.Log)
		require.Empty(t, res.Cosigners)
	})

	t.Run("a tx that a fee payer also signed reports the fee payer", func(t *testing.T) {
		rawTx := newSendWithFeePayer(t, kr, enc.TxConfig, accounts[sender], accounts[feePayer], infos[sender], infos[feePayer], 200_000)

		res, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: rawTx, Type: abci.CheckTxType_New})
		require.NoError(t, err)
		require.Equal(t, abci.CodeTypeOK, res.Code, res.Log)
		require.Equal(t, testfactory.GetAddress(kr, accounts[sender]).Bytes(), res.Address)
		require.Equal(t, infos[sender].Sequence, res.Sequence)
		wantCosigners := []abci.TxSigner{{Address: feePayerAddr.Bytes(), Sequence: infos[feePayer].Sequence}}
		require.Equal(t, wantCosigners, res.Cosigners)

		// The fee payer's own next tx is accepted, as it was before. Its
		// address is the one the cosigned tx reported, so the mempool can tell
		// that both txs have the same signer.
		msg := banktypes.NewMsgSend(feePayerAddr, feePayerAddr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
		feePayerSigner := newSigner(feePayer)
		require.NoError(t, feePayerSigner.SetSequence(accounts[feePayer], infos[feePayer].Sequence+1))
		ownTx, _, err := feePayerSigner.CreateTx([]sdk.Msg{msg}, user.SetGasLimit(200_000), user.SetFee(200_000))
		require.NoError(t, err)
		ownRes, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: ownTx, Type: abci.CheckTxType_New})
		require.NoError(t, err)
		require.Equal(t, abci.CodeTypeOK, ownRes.Code, ownRes.Log)
		require.Equal(t, res.Cosigners[0].Address, ownRes.Address)
		require.Equal(t, res.Cosigners[0].Sequence+1, ownRes.Sequence)
		require.Empty(t, ownRes.Cosigners)
	})
}

// TestReapOrdersTxsOfCosigner drives the app with a real CAT pool. A fee payer
// signs a tx of another sender and then sends its own tx with its next
// sequence. The pool has the two txs in the sets of different senders, so it
// needs the cosigners that CheckTx reports to reap them in sequence order.
// Every tx it reaps must then make it into the proposal.
func TestReapOrdersTxsOfCosigner(t *testing.T) {
	const sender, feePayer, other = 0, 1, 2
	h := newRecheckHarness(t, 3, true)
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	kr := h.signer.Keyring()
	infos := queryAccountInfo(h.app, h.names, kr)

	infoRes, err := h.app.Info(&abci.RequestInfo{})
	require.NoError(t, err)
	h.pool.SetBlockLimits(infoRes.BlockLimits)

	// The cosigned tx has the lowest gas price and the fee payer's own tx the
	// highest, so the pool visits the fee payer's set first. The own tx asks
	// for all the SDK gas of a block.
	cosignedTx := newSendWithFeePayer(t, kr, enc.TxConfig, h.names[sender], h.names[feePayer], infos[sender], infos[feePayer], 2_000)
	require.NoError(t, h.addTx(cosignedTx))
	feePayerTx := h.sendTx(feePayer, infos[feePayer].Sequence+1, user.SetGasLimit(appconsts.MaxSDKGas), user.SetFee(4*appconsts.MaxSDKGas/100))
	require.NoError(t, h.addTx(feePayerTx))
	otherTx := h.sendTx(other, infos[other].Sequence, user.SetGasLimit(200_000), user.SetFee(4_000))
	require.NoError(t, h.addTx(otherTx))

	reaped := h.pool.ReapMaxBytesMaxGas(-1, -1)
	reapedTxs := make([][]byte, 0, len(reaped))
	for _, tx := range reaped {
		reapedTxs = append(reapedTxs, tx.Tx)
	}
	// The fee payer's own tx waits for the cosigned tx, which the pool reaches
	// last. It is reaped at a later height.
	require.Equal(t, [][]byte{otherTx, cosignedTx}, reapedTxs)

	proposal, err := h.app.PrepareProposal(&abci.RequestPrepareProposal{
		Txs:    reapedTxs,
		Height: h.app.LastBlockHeight() + 1,
		Time:   time.Now(),
	})
	require.NoError(t, err)
	require.Equal(t, reapedTxs, proposal.Txs)

	// Once the cosigned tx is committed, the fee payer's own tx is reaped.
	require.NoError(t, h.commit(nil, proposal.Txs...))
	reaped = h.pool.ReapMaxBytesMaxGas(-1, -1)
	require.Len(t, reaped, 1)
	require.Equal(t, feePayerTx, []byte(reaped[0].Tx))
}

// newSendWithFeePayer returns a MsgSend tx from the sender whose fee the fee
// payer pays. Both sign it, the sender first.
func newSendWithFeePayer(
	t *testing.T,
	kr keyring.Keyring,
	txConfig client.TxConfig,
	sender, feePayer string,
	senderInfo, feePayerInfo blobfactory.AccountInfo,
	fee int64,
) []byte {
	t.Helper()
	const gasLimit = 200_000
	senderAddr := testfactory.GetAddress(kr, sender)
	feePayerAddr := testfactory.GetAddress(kr, feePayer)

	builder := txConfig.NewTxBuilder()
	msg := banktypes.NewMsgSend(senderAddr, senderAddr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
	require.NoError(t, builder.SetMsgs(msg))
	builder.SetGasLimit(gasLimit)
	builder.SetFeeAmount(sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, fee)))
	builder.SetFeePayer(feePayerAddr)

	type txSigner struct {
		name string
		info blobfactory.AccountInfo
	}
	signers := []txSigner{{name: sender, info: senderInfo}, {name: feePayer, info: feePayerInfo}}
	signMode := signing.SignMode_SIGN_MODE_DIRECT

	// Every signature covers the signer infos of all signers, so set them
	// before signing.
	signatures := make([]signing.SignatureV2, len(signers))
	for i, signer := range signers {
		record, err := kr.Key(signer.name)
		require.NoError(t, err)
		pubKey, err := record.GetPubKey()
		require.NoError(t, err)
		signatures[i] = signing.SignatureV2{
			PubKey:   pubKey,
			Data:     &signing.SingleSignatureData{SignMode: signMode},
			Sequence: signer.info.Sequence,
		}
	}
	require.NoError(t, builder.SetSignatures(signatures...))

	for i, signer := range signers {
		signerData := authsigning.SignerData{
			Address:       testfactory.GetAddress(kr, signer.name).String(),
			ChainID:       testutil.ChainID,
			AccountNumber: signer.info.AccountNum,
			Sequence:      signer.info.Sequence,
			PubKey:        signatures[i].PubKey,
		}
		signBytes, err := authsigning.GetSignBytesAdapter(context.Background(), txConfig.SignModeHandler(), signMode, signerData, builder.GetTx())
		require.NoError(t, err)
		signature, _, err := kr.Sign(signer.name, signBytes, signMode)
		require.NoError(t, err)
		signatures[i].Data = &signing.SingleSignatureData{SignMode: signMode, Signature: signature}
	}
	require.NoError(t, builder.SetSignatures(signatures...))

	rawTx, err := txConfig.TxEncoder()(builder.GetTx())
	require.NoError(t, err)
	return rawTx
}
