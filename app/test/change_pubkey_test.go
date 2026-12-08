package app_test

import (
	"bytes"
	"encoding/hex"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	fibretypes "github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	square "github.com/celestiaorg/go-square/v4"
	"github.com/celestiaorg/go-square/v4/share"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	clienttx "github.com/cosmos/cosmos-sdk/client/tx"
	"github.com/cosmos/cosmos-sdk/crypto/hd"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// genesisSenderKey is the key of the funded account in
// testutil.GenesisStateWithSingleValidator.
func genesisSenderKey() *secp256k1.PrivKey {
	return secp256k1.GenPrivKeyFromSecret([]byte("09876543210987654321098765432109"))
}

// setupKeyRotationApp returns a test app running appVersion.
func setupKeyRotationApp(t *testing.T, appVersion uint64) *app.App {
	t.Helper()
	cparams := app.DefaultConsensusParams()
	cparams.Version = &cmtproto.VersionParams{App: appVersion}
	testApp, _ := testutil.SetupTestAppWithGenesisValSet(cparams)
	return testApp
}

// signedTxWithKey returns a tx with msgs, signed by priv in direct mode for
// the account at addr. priv need not be the key addr derives from.
func signedTxWithKey(t *testing.T, testApp *app.App, priv cryptotypes.PrivKey, addr sdk.AccAddress, msgs ...sdk.Msg) []byte {
	t.Helper()
	return signedTxWithKeyAt(t, testApp, priv, addr, committedAccount(testApp, addr).GetSequence(), msgs...)
}

// signedTxWithKeyAt is signedTxWithKey at the given sequence.
func signedTxWithKeyAt(t *testing.T, testApp *app.App, priv cryptotypes.PrivKey, addr sdk.AccAddress, sequence uint64, msgs ...sdk.Msg) []byte {
	t.Helper()
	acc := committedAccount(testApp, addr)
	require.NotNil(t, acc)
	require.NoError(t, acc.SetSequence(sequence))
	txConfig := encoding.MakeConfig(app.ModuleEncodingRegisters...).TxConfig

	builder := txConfig.NewTxBuilder()
	require.NoError(t, builder.SetMsgs(msgs...))
	builder.SetGasLimit(200_000)
	builder.SetFeeAmount(sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 200_000)))
	sig := signing.SignatureV2{
		PubKey:   priv.PubKey(),
		Data:     &signing.SingleSignatureData{SignMode: signing.SignMode_SIGN_MODE_DIRECT},
		Sequence: acc.GetSequence(),
	}
	require.NoError(t, builder.SetSignatures(sig))
	signerData := authsigning.SignerData{
		Address:       addr.String(),
		ChainID:       testutil.ChainID,
		AccountNumber: acc.GetAccountNumber(),
		Sequence:      acc.GetSequence(),
		PubKey:        priv.PubKey(),
	}
	sig, err := clienttx.SignWithPrivKey(t.Context(), signing.SignMode_SIGN_MODE_DIRECT, signerData, builder, priv, txConfig, acc.GetSequence())
	require.NoError(t, err)
	require.NoError(t, builder.SetSignatures(sig))

	txBytes, err := txConfig.TxEncoder()(builder.GetTx())
	require.NoError(t, err)
	return txBytes
}

// changePubKeyMsg returns a MsgChangePubKey moving the account at addr to
// newPriv's key, with the proof of possession signed by newPriv.
func changePubKeyMsg(t *testing.T, testApp *app.App, addr sdk.AccAddress, newPriv cryptotypes.PrivKey) *authtypes.MsgChangePubKey {
	t.Helper()
	acc := committedAccount(testApp, addr)
	pop, err := newPriv.Sign(authtypes.ChangePubKeySignBytes(testutil.ChainID, acc.GetAccountNumber(), addr, newPriv.PubKey()))
	require.NoError(t, err)
	msg, err := authtypes.NewMsgChangePubKey(addr.String(), newPriv.PubKey(), pop)
	require.NoError(t, err)
	return msg
}

// committedAccount returns the account at addr in the last committed state.
func committedAccount(testApp *app.App, addr sdk.AccAddress) sdk.AccountI {
	return testApp.AccountKeeper.GetAccount(testApp.NewUncachedContext(false, cmtproto.Header{}), addr)
}

func sendMsg(from sdk.AccAddress) sdk.Msg {
	to := sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address())
	return banktypes.NewMsgSend(from, to, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
}

func TestChangePubKey(t *testing.T) {
	for name, newPriv := range map[string]cryptotypes.PrivKey{
		"secp256k1": secp256k1.GenPrivKey(),
		"ed25519":   ed25519.GenPrivKey(),
	} {
		t.Run(name, func(t *testing.T) {
			testApp := setupKeyRotationApp(t, appconsts.KeyRotationAppVersion)
			oldPriv := genesisSenderKey()
			addr := sdk.AccAddress(oldPriv.PubKey().Address())

			// The change and a later tx signed by the old key both enter the
			// mempool; the later one stays pending.
			changeTx := signedTxWithKey(t, testApp, oldPriv, addr, changePubKeyMsg(t, testApp, addr, newPriv))
			pendingOldTx := signedTxWithKeyAt(t, testApp, oldPriv, addr, 1, sendMsg(addr))
			for _, txBytes := range [][]byte{changeTx, pendingOldTx} {
				checkResp, err := testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: txBytes})
				require.NoError(t, err)
				require.Equal(t, abci.CodeTypeOK, checkResp.Code, checkResp.Log)
			}
			resp := commitBlock(t, testApp, changeTx)
			require.Equal(t, abci.CodeTypeOK, resp.TxResults[0].Code, resp.TxResults[0].Log)
			require.True(t, newPriv.PubKey().Equals(committedAccount(testApp, addr).GetPubKey()))

			// Recheck evicts the pending old-key tx.
			checkResp, err := testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_Recheck, Tx: pendingOldTx})
			require.NoError(t, err)
			require.Equal(t, sdkerrors.ErrInvalidPubKey.ABCICode(), checkResp.Code, checkResp.Log)

			// The old key no longer signs for the account.
			oldTx := signedTxWithKey(t, testApp, oldPriv, addr, sendMsg(addr))
			checkResp, err = testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: oldTx})
			require.NoError(t, err)
			require.Equal(t, sdkerrors.ErrInvalidPubKey.ABCICode(), checkResp.Code, checkResp.Log)
			resp = commitBlock(t, testApp, oldTx)
			require.Equal(t, sdkerrors.ErrInvalidPubKey.ABCICode(), resp.TxResults[0].Code, resp.TxResults[0].Log)

			// The new key does, and CheckTx reports the account, not the
			// address of the new key, to the mempool.
			newTx := signedTxWithKey(t, testApp, newPriv, addr, sendMsg(addr))
			checkResp, err = testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: newTx})
			require.NoError(t, err)
			require.Equal(t, abci.CodeTypeOK, checkResp.Code, checkResp.Log)
			require.Equal(t, addr.Bytes(), checkResp.Address)
			seq := committedAccount(testApp, addr).GetSequence()
			require.Equal(t, seq, checkResp.Sequence)
			resp = commitBlock(t, testApp, newTx)
			require.Equal(t, abci.CodeTypeOK, resp.TxResults[0].Code, resp.TxResults[0].Log)
			require.Equal(t, seq+1, committedAccount(testApp, addr).GetSequence())

			// The exported auth genesis, which holds the changed account,
			// passes validation.
			authGenesis := testApp.AccountKeeper.ExportGenesis(testApp.NewUncachedContext(false, cmtproto.Header{}))
			require.NoError(t, authtypes.ValidateGenesis(*authGenesis))
		})
	}
}

func TestChangePubKeyRejectedBeforeKeyRotationAppVersion(t *testing.T) {
	testApp := setupKeyRotationApp(t, appconsts.KeyRotationAppVersion-1)
	oldPriv := genesisSenderKey()
	addr := sdk.AccAddress(oldPriv.PubKey().Address())
	txBytes := signedTxWithKey(t, testApp, oldPriv, addr, changePubKeyMsg(t, testApp, addr, secp256k1.GenPrivKey()))

	checkResp, err := testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: txBytes})
	require.NoError(t, err)
	require.Equal(t, sdkerrors.ErrNotSupported.ABCICode(), checkResp.Code, checkResp.Log)

	resp := commitBlock(t, testApp, txBytes)
	require.Equal(t, sdkerrors.ErrNotSupported.ABCICode(), resp.TxResults[0].Code, resp.TxResults[0].Log)
	require.True(t, oldPriv.PubKey().Equals(committedAccount(testApp, addr).GetPubKey()))
}

// FinalizeBlock runs every tx's ante handler before any message, so a key
// change applies from the next block: a later tx in the same block is still
// checked against the old key.
func TestChangePubKeyAppliesFromNextBlock(t *testing.T) {
	testApp := setupKeyRotationApp(t, appconsts.KeyRotationAppVersion)
	oldPriv, newPriv := genesisSenderKey(), secp256k1.GenPrivKey()
	addr := sdk.AccAddress(oldPriv.PubKey().Address())
	seq := committedAccount(testApp, addr).GetSequence()

	changeTx := signedTxWithKeyAt(t, testApp, oldPriv, addr, seq, changePubKeyMsg(t, testApp, addr, newPriv))
	oldKeyTx := signedTxWithKeyAt(t, testApp, oldPriv, addr, seq+1, sendMsg(addr))
	resp := commitBlock(t, testApp, changeTx, oldKeyTx)
	for i, res := range resp.TxResults {
		require.Equal(t, abci.CodeTypeOK, res.Code, "tx %d: %s", i, res.Log)
	}

	resp = commitBlock(t, testApp, signedTxWithKey(t, testApp, oldPriv, addr, sendMsg(addr)))
	require.Equal(t, sdkerrors.ErrInvalidPubKey.ABCICode(), resp.TxResults[0].Code, resp.TxResults[0].Log)
}

// Proposals run the messages of some txs right after their ante handler, so
// a key change must not share a tx with other messages.
func TestChangePubKeyMustBeAlone(t *testing.T) {
	testApp := setupKeyRotationApp(t, appconsts.KeyRotationAppVersion)
	oldPriv := genesisSenderKey()
	addr := sdk.AccAddress(oldPriv.PubKey().Address())

	txBytes := signedTxWithKey(t, testApp, oldPriv, addr, changePubKeyMsg(t, testApp, addr, secp256k1.GenPrivKey()), sendMsg(addr))
	checkResp, err := testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: txBytes})
	require.NoError(t, err)
	require.Equal(t, sdkerrors.ErrInvalidRequest.ABCICode(), checkResp.Code, checkResp.Log)
	require.Contains(t, checkResp.Log, "only message")
}

// No authz grant can be made for MsgChangePubKey; it fails as it did before
// the message existed.
func TestChangePubKeyGrantRejected(t *testing.T) {
	for _, appVersion := range []uint64{appconsts.KeyRotationAppVersion - 1, appconsts.KeyRotationAppVersion} {
		testApp := setupKeyRotationApp(t, appVersion)
		priv := genesisSenderKey()
		granter := sdk.AccAddress(priv.PubKey().Address())
		grantee := sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address())
		grant, err := authz.NewMsgGrant(granter, grantee, authz.NewGenericAuthorization(sdk.MsgTypeURL(&authtypes.MsgChangePubKey{})), nil)
		require.NoError(t, err)

		resp := commitBlock(t, testApp, signedTxWithKey(t, testApp, priv, granter, grant))
		require.Equal(t, sdkerrors.ErrInvalidType.ABCICode(), resp.TxResults[0].Code, "app version %d: %s", appVersion, resp.TxResults[0].Log)
		require.Contains(t, resp.TxResults[0].Log, "doesn't exist")
	}
}

// An account must empty its fibre escrow before changing its key, so the
// promises it signed with the old key can still be settled.
func TestChangePubKeyRejectedWithFibreEscrow(t *testing.T) {
	testApp := setupKeyRotationApp(t, appconsts.KeyRotationAppVersion)
	oldPriv := genesisSenderKey()
	addr := sdk.AccAddress(oldPriv.PubKey().Address())

	deposit := &fibretypes.MsgDepositToEscrow{Signer: addr.String(), Amount: sdk.NewInt64Coin(appconsts.BondDenom, 1_000)}
	resp := commitBlock(t, testApp, signedTxWithKey(t, testApp, oldPriv, addr, deposit))
	require.Equal(t, abci.CodeTypeOK, resp.TxResults[0].Code, resp.TxResults[0].Log)

	txBytes := signedTxWithKey(t, testApp, oldPriv, addr, changePubKeyMsg(t, testApp, addr, secp256k1.GenPrivKey()))
	checkResp, err := testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: txBytes})
	require.NoError(t, err)
	require.Equal(t, sdkerrors.ErrInvalidRequest.ABCICode(), checkResp.Code, checkResp.Log)
	require.Contains(t, checkResp.Log, "fibre escrow")

	resp = commitBlock(t, testApp, txBytes)
	require.Equal(t, sdkerrors.ErrInvalidRequest.ABCICode(), resp.TxResults[0].Code, resp.TxResults[0].Log)
	require.True(t, oldPriv.PubKey().Equals(committedAccount(testApp, addr).GetPubKey()))
}

// Before key rotation exists, a payment promise with a signer address is
// rejected in ante, so no proposal can include one.
func TestPromiseSignerAddressRejectedBeforeKeyRotationAppVersion(t *testing.T) {
	testApp := setupKeyRotationApp(t, appconsts.KeyRotationAppVersion-1)
	priv := genesisSenderKey()
	addr := sdk.AccAddress(priv.PubKey().Address())
	// A promise that passes ValidateBasic, so only the key rotation check
	// can reject it.
	promise := fibretypes.PaymentPromise{
		ChainId:           testutil.ChainID,
		Height:            1,
		Namespace:         share.MustNewV0Namespace(bytes.Repeat([]byte{1}, share.NamespaceVersionZeroIDSize)).Bytes(),
		BlobSize:          1000,
		Commitment:        make([]byte, 32),
		CreationTimestamp: time.Now().UTC().Truncate(time.Second),
		SignerPublicKey:   *secp256k1.GenPrivKey().PubKey().(*secp256k1.PubKey),
		Signature:         make([]byte, 64),
		SignerAddress:     sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address()).String(),
	}

	for _, msg := range []sdk.Msg{
		&fibretypes.MsgPaymentPromiseTimeout{Signer: addr.String(), PaymentPromise: promise},
		&fibretypes.MsgPayForFibre{Signer: addr.String(), PaymentPromise: promise},
	} {
		txBytes := signedTxWithKey(t, testApp, priv, addr, msg)
		checkResp, err := testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: txBytes})
		require.NoError(t, err)
		require.NotEqual(t, abci.CodeTypeOK, checkResp.Code, "%T", msg)

		status := processTxs(t, testApp, testApp.LastBlockHeight()+1, time.Now(), txBytes)
		require.Equal(t, abci.ResponseProcessProposal_REJECT, status, "%T", msg)
	}

	// The timeout is rejected by the key rotation check itself.
	timeout := signedTxWithKey(t, testApp, priv, addr, &fibretypes.MsgPaymentPromiseTimeout{Signer: addr.String(), PaymentPromise: promise})
	checkResp, err := testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: timeout})
	require.NoError(t, err)
	require.Equal(t, sdkerrors.ErrNotSupported.ABCICode(), checkResp.Code, checkResp.Log)
	require.Contains(t, checkResp.Log, "signer_address is not supported")
}

// processTxs runs ProcessProposal on a block of txs with a matching data root.
func processTxs(t *testing.T, testApp *app.App, height int64, blockTime time.Time, txs ...[]byte) abci.ResponseProcessProposal_ProposalStatus {
	t.Helper()
	classified, err := fibretypes.ClassifyTxs(txs)
	require.NoError(t, err)
	dataSquare, err := square.Construct(classified, appconsts.SquareSizeUpperBound, appconsts.SubtreeRootThreshold)
	require.NoError(t, err)
	squareSize, err := dataSquare.Size()
	require.NoError(t, err)
	resp, err := testApp.ProcessProposal(testutil.WithProposalBlockHash(&abci.RequestProcessProposal{
		Height:       height,
		Time:         blockTime,
		Txs:          txs,
		DataRootHash: calculateNewDataHash(t, txs),
		SquareSize:   uint64(squareSize),
	}))
	require.NoError(t, err)
	return resp.Status
}

// A block may not both change an account's key and use its fibre escrow:
// proposals and FinalizeBlock would disagree on which txs succeed.
func TestKeyChangeAndEscrowUseInOneBlock(t *testing.T) {
	testApp := setupKeyRotationApp(t, appconsts.KeyRotationAppVersion)
	priv := genesisSenderKey()
	addr := sdk.AccAddress(priv.PubKey().Address())
	seq := committedAccount(testApp, addr).GetSequence()

	changeTx := signedTxWithKeyAt(t, testApp, priv, addr, seq, changePubKeyMsg(t, testApp, addr, secp256k1.GenPrivKey()))
	depositTx := signedTxWithKeyAt(t, testApp, priv, addr, seq+1, &fibretypes.MsgDepositToEscrow{Signer: addr.String(), Amount: sdk.NewInt64Coin(appconsts.BondDenom, 1_000)})
	height := testApp.LastBlockHeight() + 1
	blockTime := time.Now()

	require.Equal(t, abci.ResponseProcessProposal_REJECT, processTxs(t, testApp, height, blockTime, changeTx, depositTx))

	prepareResp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{Height: height, Time: blockTime, Txs: [][]byte{changeTx, depositTx}})
	require.NoError(t, err)
	require.Equal(t, [][]byte{changeTx}, prepareResp.Txs)
	require.Equal(t, abci.ResponseProcessProposal_ACCEPT, processTxs(t, testApp, height, blockTime, changeTx))
}

// TestChangePubKeyWithUserSigner changes the key of an account with
// pkg/user and keeps sending from the account with the new key.
func TestChangePubKeyWithUserSigner(t *testing.T) {
	testApp := setupKeyRotationApp(t, appconsts.KeyRotationAppVersion)
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	kr := keyring.NewInMemory(enc.Codec)
	oldPriv := genesisSenderKey()
	require.NoError(t, kr.ImportPrivKeyHex("old", hex.EncodeToString(oldPriv.Key), "secp256k1"))
	_, _, err := kr.NewMnemonic("new", keyring.English, sdk.FullFundraiserPath, keyring.DefaultBIP39Passphrase, hd.Secp256k1)
	require.NoError(t, err)

	addr := sdk.AccAddress(oldPriv.PubKey().Address())
	acc := committedAccount(testApp, addr)
	signer, err := user.NewSigner(kr, enc.TxConfig, testutil.ChainID, user.NewAccount("old", acc.GetAccountNumber(), acc.GetSequence()))
	require.NoError(t, err)

	msg, err := signer.NewMsgChangePubKey("old", "new")
	require.NoError(t, err)
	txBytes, _, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimitAndGasPrice(200_000, 1))
	require.NoError(t, err)
	resp := commitBlock(t, testApp, txBytes)
	require.Equal(t, abci.CodeTypeOK, resp.TxResults[0].Code, resp.TxResults[0].Log)

	// Sign for the account with the new key.
	acc = committedAccount(testApp, addr)
	require.NoError(t, signer.AddAccount(user.NewAccountWithAddress("new", addr, acc.GetAccountNumber(), acc.GetSequence())))
	require.Equal(t, addr, signer.Account("new").Address())
	require.Equal(t, signer.Account("new"), signer.AccountByAddress(addr))

	txBytes, _, err = signer.CreateTx([]sdk.Msg{sendMsg(addr)}, user.SetGasLimitAndGasPrice(200_000, 1))
	require.NoError(t, err)
	resp = commitBlock(t, testApp, txBytes)
	require.Equal(t, abci.CodeTypeOK, resp.TxResults[0].Code, resp.TxResults[0].Log)
	require.Equal(t, acc.GetSequence()+1, committedAccount(testApp, addr).GetSequence())
}
