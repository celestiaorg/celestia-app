package app_test

import (
	"bytes"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"github.com/bcp-innovations/hyperlane-cosmos/util"
	hyperlanetypes "github.com/bcp-innovations/hyperlane-cosmos/x/core/types"
	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/app/encoding"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	"github.com/celestiaorg/celestia-app/v13/test/util/blobfactory"
	"github.com/celestiaorg/celestia-app/v13/test/util/random"
	"github.com/celestiaorg/celestia-app/v13/test/util/testfactory"
	"github.com/celestiaorg/celestia-app/v13/test/util/testnode"
	blobtypes "github.com/celestiaorg/celestia-app/v13/x/blob/types"
	fibretypes "github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	zkismtypes "github.com/celestiaorg/celestia-app/v13/x/zkism/types"
	"github.com/celestiaorg/go-square/v4/share"
	blobtx "github.com/celestiaorg/go-square/v4/tx"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cometbft/cometbft/proto/tendermint/version"
	coretypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/crypto/hd"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	icahosttypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/host/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrepareProposalValidConstruction(t *testing.T) {
	// Reproduces https://github.com/celestiaorg/celestia-app/issues/4961
	t.Run("prepare proposal creates a proposal that process proposal accepts", func(t *testing.T) {
		encConf := encoding.MakeConfig(app.ModuleEncodingRegisters...)
		accounts := testfactory.GenerateAccounts(1)
		testApp, kr := testutil.SetupTestAppWithGenesisValSetAndMaxSquareSize(app.DefaultConsensusParams(), 128, accounts...)
		height := testApp.LastBlockHeight() + 1

		txs := createBlobTxs(t, testApp, encConf, kr, accounts)
		require.Equal(t, 9, len(txs))

		prepareResponse, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
			Txs:    txs,
			Height: height,
			Time:   time.Now(),
		})
		require.NoError(t, err)
		// The filtered builder in prepare proposal should have dropped the last two txs.
		// The filtered builder should have dropped the second to last tx because it was too large to fit in the square.
		// The filtered builder should have dropped the last tx because the nonce for it was invalidated by dropping the second to last tx.
		require.Equal(t, 7, len(prepareResponse.Txs))

		processResponse, err := testApp.ProcessProposal(&abci.RequestProcessProposal{
			Header: &cmtproto.Header{
				Version: version.Consensus{
					Block: 1,
					App:   3,
				},
				ChainID:  testutil.ChainID,
				Height:   height,
				Time:     time.Now(),
				DataHash: prepareResponse.DataRootHash,
			},
			Height:       height,
			Txs:          prepareResponse.Txs,
			SquareSize:   prepareResponse.SquareSize,
			DataRootHash: prepareResponse.DataRootHash,
		})

		require.NoError(t, err)
		require.NotNil(t, processResponse)
		require.Equal(t, abci.ResponseProcessProposal_ACCEPT, processResponse.Status)
	})
}

// createBlobTxs returns 9 blob transactions. The first 8 are 1 MiB each and the last one is 100 bytes.
func createBlobTxs(t *testing.T, testApp *app.App, encConf encoding.Config, keyring keyring.Keyring, accounts []string) (txs [][]byte) {
	accountName := accounts[0]
	address := testfactory.GetAddress(keyring, accountName)
	account := testutil.DirectQueryAccount(testApp, address)
	sequence := account.GetSequence()
	accountNumber := account.GetAccountNumber()

	blobSize := 1 * mebibyte
	blobCount := 1

	for range 8 {
		tx := testutil.BlobTxWithManualSequence(t, encConf.TxConfig, keyring, blobSize, blobCount, testutil.ChainID, accountName, sequence, accountNumber)
		txs = append(txs, tx)
		sequence++
	}

	blobSize = 100 // bytes
	tx := testutil.BlobTxWithManualSequence(t, encConf.TxConfig, keyring, blobSize, blobCount, testutil.ChainID, accountName, sequence, accountNumber)
	txs = append(txs, tx)

	return txs
}

func TestPrepareProposalPutsPFBsAtEnd(t *testing.T) {
	numBlobTxs, numNormalTxs := 3, 3
	accounts := testfactory.GenerateAccounts(numBlobTxs + numNormalTxs)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	infos := queryAccountInfo(testApp, accounts, kr)

	protoBlob, err := share.NewBlob(share.RandomBlobNamespace(), []byte{1}, appconsts.DefaultShareVersion, nil)
	require.NoError(t, err)
	blobTxs := blobfactory.ManyMultiBlobTx(
		t,
		enc.TxConfig,
		kr,
		testutil.ChainID,
		accounts[:numBlobTxs],
		infos[:numBlobTxs],
		testfactory.Repeat([]*share.Blob{protoBlob}, numBlobTxs),
	)

	normalTxs := testutil.SendTxsWithAccounts(
		t,
		testApp,
		enc.TxConfig,
		kr,
		1000,
		accounts[0],
		accounts[numBlobTxs:],
		testutil.ChainID,
	)
	txs := blobTxs
	txs = append(txs, coretypes.Txs(normalTxs).ToSliceOfBytes()...)

	height := testApp.LastBlockHeight() + 1
	blockTime := time.Now()

	resp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
		Txs:    txs,
		Height: height,
		Time:   blockTime,
	})
	require.NoError(t, err)
	require.Len(t, resp.Txs, numBlobTxs+numNormalTxs)
	for idx, txBytes := range resp.Txs {
		_, isBlobTx := coretypes.UnwrapBlobTx(txBytes, appconsts.Version)
		if idx < numNormalTxs {
			require.False(t, isBlobTx)
		} else {
			require.True(t, isBlobTx)
		}
	}
}

func TestPrepareProposalFiltering(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(6)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	infos := queryAccountInfo(testApp, accounts, kr)

	// create 3 single blob blobTxs that are signed with valid account numbers
	// and sequences
	blobTxs := blobfactory.ManyMultiBlobTx(
		t,
		enc.TxConfig,
		kr,
		testutil.ChainID,
		accounts[:3],
		infos[:3],
		blobfactory.NestedBlobs(
			t,
			testfactory.RandomBlobNamespaces(random.New(), 3),
			[][]int{{100}, {1000}, {420}},
		),
	)

	// create 3 MsgSend transactions that are signed with valid account numbers
	// and sequences
	sendTxs := coretypes.Txs(testutil.SendTxsWithAccounts(
		t,
		testApp,
		enc.TxConfig,
		kr,
		1000,
		accounts[0],
		accounts[len(accounts)-3:],
		testutil.ChainID,
	)).ToSliceOfBytes()

	validTxs := func() [][]byte {
		txs := make([][]byte, 0, len(sendTxs)+len(blobTxs))
		txs = append(txs, blobTxs...)
		txs = append(txs, sendTxs...)
		return txs
	}

	// create 3 MsgSend transactions that are using the same sequence as the
	// first three blob transactions above
	duplicateSeqSendTxs := coretypes.Txs(testutil.SendTxsWithAccounts(
		t,
		testApp,
		enc.TxConfig,
		kr,
		1000,
		accounts[0],
		accounts[:3],
		testutil.ChainID,
	)).ToSliceOfBytes()

	// create a transaction with an account that doesn't exist. This will cause the increment nonce
	nilAccount := "carmon san diego"
	_, _, err := kr.NewMnemonic(nilAccount, keyring.English, "", "", hd.Secp256k1)
	require.NoError(t, err)
	noAccountTx := []byte(testutil.SendTxWithManualSequence(t, enc.TxConfig, kr, nilAccount, accounts[0], 1000, "", 0, 6))

	// create a tx that can't be included in a 256 x 256 when accounting for the
	// pfb along with the shares
	tooManyShares := appconsts.DefaultGovMaxSquareSize * appconsts.DefaultGovMaxSquareSize
	tooManyShareBtx := blobfactory.ManyMultiBlobTx(
		t,
		enc.TxConfig,
		kr,
		testutil.ChainID,
		accounts[3:4],
		infos[3:4],
		blobfactory.NestedBlobs(
			t,
			testfactory.RandomBlobNamespaces(random.New(), tooManyShares),
			[][]int{repeat(tooManyShares, 1)},
		),
	)[0]

	// memo is 2 MiB resulting in the transaction being over limit
	largeString := strings.Repeat("a", 2*1024*1024)

	// 3 transactions over MaxTxSize limit
	largeTxs := coretypes.Txs(testutil.SendTxsWithAccounts(t, testApp, enc.TxConfig, kr, 1000, accounts[0], accounts[:3], testutil.ChainID, user.SetMemo(largeString))).ToSliceOfBytes()

	// a valid blob tx padded with an unknown protobuf field, making its
	// encoding non-canonical
	nonCanonicalBlobTx := appendUnknownProtoField(blobTxs[0], 4096)

	type test struct {
		name      string
		txs       func() [][]byte
		prunedTxs [][]byte
	}

	tests := []test{
		{
			name:      "all valid txs, none are pruned",
			txs:       func() [][]byte { return validTxs() },
			prunedTxs: [][]byte{},
		},
		{
			// even though duplicateSeqSendTxs are getting appended to the end of the
			// block, and we do not check the signatures of the standard txs,
			// the blob txs still get pruned because we are separating the
			// normal and blob txs, and checking/executing the normal txs first.
			name: "duplicate sequence appended to the end of the block",
			txs: func() [][]byte {
				return append(validTxs(), duplicateSeqSendTxs...)
			},
			prunedTxs: blobTxs,
		},
		{
			name: "duplicate sequence txs",
			txs: func() [][]byte {
				txs := make([][]byte, 0, len(sendTxs)+len(blobTxs)+len(duplicateSeqSendTxs))
				// these should increment the nonce of the accounts that are
				// signing the blobtxs, which should make those signatures
				// invalid.
				txs = append(txs, duplicateSeqSendTxs...)
				txs = append(txs, blobTxs...)
				txs = append(txs, sendTxs...)
				return txs
			},
			prunedTxs: blobTxs,
		},
		{
			name: "nil account panic catch",
			txs: func() [][]byte {
				return [][]byte{noAccountTx}
			},
			prunedTxs: [][]byte{noAccountTx},
		},
		{
			name: "blob tx with too many shares",
			txs: func() [][]byte {
				return [][]byte{tooManyShareBtx}
			},
			prunedTxs: [][]byte{tooManyShareBtx},
		},
		{
			name: "blobTxs and sendTxs that exceed MaxTxSize limit",
			txs: func() [][]byte {
				return largeTxs // All txs are over MaxTxSize limit
			},
			prunedTxs: largeTxs,
		},
		{
			name: "non-canonically encoded blob tx",
			txs: func() [][]byte {
				return [][]byte{nonCanonicalBlobTx}
			},
			prunedTxs: [][]byte{nonCanonicalBlobTx},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			height := testApp.LastBlockHeight() + 1
			blockTime := time.Now()

			resp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
				Txs:    tt.txs(),
				Height: height,
				Time:   blockTime,
			})
			require.NoError(t, err)
			// check that we have the expected number of transactions
			require.Equal(t, len(tt.txs())-len(tt.prunedTxs), len(resp.Txs))
			// check that the expected txs were removed
			for _, ptx := range tt.prunedTxs {
				require.NotContains(t, resp.Txs, ptx)
			}
		})
	}
}

func TestPrepareProposalRespectsCoreProtoByteBudget(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(6)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)

	// several valid MsgSend txs, each from a distinct account.
	sendTxs := coretypes.Txs(testutil.SendTxsWithAccounts(
		t, testApp, enc.TxConfig, kr, 1000, accounts[0], accounts[1:], testutil.ChainID,
	)).ToSliceOfBytes()

	framedSize := func(txs [][]byte) int64 {
		return coretypes.ComputeProtoSizeForTxs(coretypes.ToTxs(txs))
	}

	// Give the proposer a budget equal to the raw byte total of all candidates.
	// This is the trap: raw len(tx) accounting sees the whole list fitting
	// exactly, but the framed size is larger, so the full list does NOT fit and
	// the proposer must drop at least one tx.
	budget := int64(0)
	for _, tx := range sendTxs {
		budget += int64(len(tx))
	}
	require.Greater(t, framedSize(sendTxs), budget, "framed size of all txs should exceed the raw budget")

	resp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
		Txs:        sendTxs,
		Height:     testApp.LastBlockHeight() + 1,
		Time:       time.Now(),
		MaxTxBytes: budget,
	})
	require.NoError(t, err)
	require.NotEmpty(t, resp.Txs)

	// The observable effect of the fix: the proposer dropped at least one tx to
	// stay within the framed budget. Raw-byte accounting kept the whole list.
	require.Less(t, len(resp.Txs), len(sendTxs), "proposer should drop a tx to fit the framed budget")

	// And what it did return fits the framed budget, so Core accepts it instead
	// of rejecting with "transaction data size exceeds maximum".
	require.LessOrEqual(t, framedSize(resp.Txs), budget)
}

func TestPrepareProposalCappingNumberOfMessages(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping prepare proposal capping number of transactions test in short mode.")
	}
	// creating a big number of accounts so that every account
	// only creates a single transaction. This is for transactions
	// to be skipped without worrying about the sequence number being
	// sequential.
	numberOfAccounts := 8000
	accounts := testfactory.GenerateAccounts(numberOfAccounts)
	consensusParams := app.DefaultConsensusParams()
	testApp, kr := testutil.SetupTestAppWithGenesisValSetAndMaxSquareSize(consensusParams, 128, accounts...)
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)

	// A single signer holds every account. Creating one signer per account
	// lists the whole keyring each time, which is quadratic in the number of
	// accounts and needs over 11 GiB for 8000 accounts.
	addrs := make([]sdk.AccAddress, 0, numberOfAccounts)
	accs := make([]sdk.AccountI, 0, numberOfAccounts)
	signerAccounts := make([]*user.Account, 0, numberOfAccounts)
	for index, account := range accounts {
		addr := testfactory.GetAddress(kr, account)
		addrs = append(addrs, addr)
		acc := testutil.DirectQueryAccount(testApp, addrs[index])
		accs = append(accs, acc)
		signerAccounts = append(signerAccounts, user.NewAccount(account, acc.GetAccountNumber(), acc.GetSequence()))
	}
	signer, err := user.NewSigner(kr, enc.TxConfig, testutil.ChainID, signerAccounts...)
	require.NoError(t, err)

	numberOfPFBs := appconsts.MaxPFBMessages + 500
	pfbTxs := make([][]byte, 0, numberOfPFBs)
	randomBytes := make([]byte, 2000)
	_, err = rand.Read(randomBytes)
	require.NoError(t, err)
	accountIndex := 0
	for range numberOfPFBs {
		blob, err := share.NewBlob(share.RandomNamespace(), randomBytes, 1, accs[accountIndex].GetAddress().Bytes())
		require.NoError(t, err)
		tx, _, err := signer.CreatePayForBlobs(accounts[accountIndex], []*share.Blob{blob}, user.SetGasLimit(2549760000), user.SetFee(10000))
		require.NoError(t, err)
		pfbTxs = append(pfbTxs, tx)
		accountIndex++
	}

	multiPFBsPerTxs := make([][]byte, 0, numberOfPFBs)
	numberOfMsgsPerTx := 10
	for range numberOfPFBs {
		msgs := make([]sdk.Msg, 0, numberOfMsgsPerTx)
		blobs := make([]*share.Blob, 0, numberOfMsgsPerTx)
		for range numberOfMsgsPerTx {
			blob, err := share.NewBlob(share.RandomNamespace(), randomBytes, 1, accs[accountIndex].GetAddress().Bytes())
			require.NoError(t, err)
			msg, err := blobtypes.NewMsgPayForBlobs(addrs[accountIndex].String(), appconsts.Version, blob)
			require.NoError(t, err)
			msgs = append(msgs, msg)
			blobs = append(blobs, blob)
		}
		txBytes, _, err := signer.CreateTx(msgs, user.SetGasLimit(2549760000), user.SetFee(10000))
		require.NoError(t, err)
		blobTx, err := blobtx.MarshalBlobTx(txBytes, blobs...)
		require.NoError(t, err)
		multiPFBsPerTxs = append(multiPFBsPerTxs, blobTx)
		accountIndex++
	}

	numberOfMsgSends := appconsts.MaxSDKMessages + 500
	msgSendTxs := make([][]byte, 0, numberOfMsgSends)
	for range numberOfMsgSends {
		msg := banktypes.NewMsgSend(
			addrs[accountIndex],
			testnode.RandomAddress().(sdk.AccAddress),
			sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 10)),
		)
		rawTx, _, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimit(150_000), user.SetFee(10))
		require.NoError(t, err)
		msgSendTxs = append(msgSendTxs, rawTx)
		accountIndex++
	}

	numberOfZKProofs := appconsts.MaxZKProofMessages + 1
	zkProofTxs := make([][]byte, 0, numberOfZKProofs)
	for i := range numberOfZKProofs {
		msg := &zkismtypes.MsgUpdateInterchainSecurityModule{
			Id:     util.CreateMockHexAddress("ism", int64(i+1)),
			Proof:  make([]byte, zkismtypes.ProofBytesLen),
			Signer: addrs[accountIndex].String(),
		}
		rawTx, _, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimit(1000000), user.SetFee(10000))
		require.NoError(t, err)
		zkProofTxs = append(zkProofTxs, rawTx)
		accountIndex++
	}

	// Two txs that each carry a full block's ISM signature budget, and one
	// that exceeds it on its own.
	ismSigTxs := make([][]byte, 0, 2)
	for range 2 {
		msg := &hyperlanetypes.MsgProcessMessage{
			Relayer:  addrs[accountIndex].String(),
			Metadata: ismMetadataHex(appconsts.MaxISMSignatures),
			Message:  "0x",
		}
		rawTx, _, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimit(ismGasLimit(appconsts.MaxISMSignatures)), user.SetFee(10000))
		require.NoError(t, err)
		ismSigTxs = append(ismSigTxs, rawTx)
		accountIndex++
	}
	ismSigOverTx, _, err := signer.CreateTx([]sdk.Msg{&hyperlanetypes.MsgProcessMessage{
		Relayer:  addrs[accountIndex].String(),
		Metadata: ismMetadataHex(appconsts.MaxISMSignatures + 1),
		Message:  "0x",
	}}, user.SetGasLimit(ismGasLimit(appconsts.MaxISMSignatures+1)), user.SetFee(10000))
	require.NoError(t, err)
	accountIndex++
	// Claims the whole ISM signature budget with a gas limit that pays for the
	// tx bytes but not for the signatures.
	ismSigLowGasTx, _, err := signer.CreateTx([]sdk.Msg{&hyperlanetypes.MsgProcessMessage{
		Relayer:  addrs[accountIndex].String(),
		Metadata: ismMetadataHex(appconsts.MaxISMSignatures),
		Message:  "0x",
	}}, user.SetGasLimit(ismGasLimit(0)), user.SetFee(10000))
	require.NoError(t, err)
	accountIndex++

	// Each declares half of MaxSDKGas, so only two fit a block.
	halfGasTxs := make([][]byte, 0, 3)
	for range 3 {
		msg := banktypes.NewMsgSend(addrs[accountIndex], testnode.RandomAddress().(sdk.AccAddress), sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 10)))
		rawTx, _, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimit(appconsts.MaxSDKGas/2), user.SetFee(10000))
		require.NoError(t, err)
		halfGasTxs = append(halfGasTxs, rawTx)
		accountIndex++
	}
	gasOverMsg := banktypes.NewMsgSend(addrs[accountIndex], testnode.RandomAddress().(sdk.AccAddress), sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 10)))
	gasOverTx, _, err := signer.CreateTx([]sdk.Msg{gasOverMsg}, user.SetGasLimit(appconsts.MaxSDKGas+1), user.SetFee(10000))
	require.NoError(t, err)
	accountIndex++

	// A single MsgModuleQuerySafe weighing exactly MaxSDKMessages.
	querySafeRequests := make([]*icahosttypes.QueryRequest, appconsts.MaxSDKMessages-1)
	for i := range querySafeRequests {
		querySafeRequests[i] = &icahosttypes.QueryRequest{Path: "/x"}
	}
	querySafeTx, _, err := signer.CreateTx([]sdk.Msg{icahosttypes.NewMsgModuleQuerySafe(addrs[accountIndex].String(), querySafeRequests)}, user.SetGasLimit(1_000_000), user.SetFee(10000))
	require.NoError(t, err)

	testCases := []struct {
		name                 string
		inputTransactions    [][]byte
		expectedTransactions [][]byte
	}{
		{
			name:                 "capping only PFB transactions",
			inputTransactions:    pfbTxs[:appconsts.MaxPFBMessages+50],
			expectedTransactions: pfbTxs[:appconsts.MaxPFBMessages],
		},
		{
			// A blob tx must contain exactly one PFB, so these are all dropped.
			name:                 "drops blob transactions with multiple PFB messages",
			inputTransactions:    multiPFBsPerTxs[:appconsts.MaxPFBMessages],
			expectedTransactions: [][]byte{},
		},
		{
			name:                 "capping only msg send transactions",
			inputTransactions:    msgSendTxs[:appconsts.MaxSDKMessages+50],
			expectedTransactions: msgSendTxs[:appconsts.MaxSDKMessages],
		},
		{
			name:                 "capping ZK proof transactions",
			inputTransactions:    zkProofTxs,
			expectedTransactions: zkProofTxs[:appconsts.MaxZKProofMessages],
		},
		{
			name:                 "capping ISM signature transactions",
			inputTransactions:    ismSigTxs,
			expectedTransactions: ismSigTxs[:1],
		},
		{
			name:                 "dropping a transaction over the ISM signature budget on its own",
			inputTransactions:    [][]byte{ismSigOverTx, ismSigTxs[0]},
			expectedTransactions: ismSigTxs[:1],
		},
		{
			name:                 "dropping a transaction whose gas limit does not cover its ISM signatures",
			inputTransactions:    [][]byte{ismSigLowGasTx, ismSigTxs[0]},
			expectedTransactions: ismSigTxs[:1],
		},
		{
			name:                 "capping transactions by SDK gas",
			inputTransactions:    halfGasTxs,
			expectedTransactions: halfGasTxs[:2],
		},
		{
			name:                 "dropping a transaction over the SDK gas budget on its own",
			inputTransactions:    [][]byte{gasOverTx, halfGasTxs[0]},
			expectedTransactions: halfGasTxs[:1],
		},
		{
			// A tx whose requests weigh the whole SDK message budget must not
			// keep the other SDK txs out of the block.
			name:                 "dropping a MsgModuleQuerySafe over MaxModuleQuerySafeRequests",
			inputTransactions:    append([][]byte{querySafeTx}, msgSendTxs[:5]...),
			expectedTransactions: msgSendTxs[:5],
		},
		{
			// Blob txs do not count against MaxSDKGas.
			name:                 "keeping blob transactions after the SDK gas budget is full",
			inputTransactions:    append(append([][]byte{}, halfGasTxs...), pfbTxs[0]),
			expectedTransactions: append(append([][]byte{}, halfGasTxs[:2]...), pfbTxs[0]),
		},
		{
			name: "capping msg send after pfb transactions",
			inputTransactions: func() [][]byte {
				input := make([][]byte, 0, len(msgSendTxs)+100)
				input = append(input, pfbTxs[:100]...)
				input = append(input, msgSendTxs...)
				return input
			}(),
			expectedTransactions: func() [][]byte {
				expected := make([][]byte, 0, appconsts.MaxSDKMessages+100)
				expected = append(expected, msgSendTxs[:appconsts.MaxSDKMessages]...)
				expected = append(expected, pfbTxs[:100]...)
				return expected
			}(),
		},
		{
			name: "capping pfb after msg send transactions",
			inputTransactions: func() [][]byte {
				input := make([][]byte, 0, len(pfbTxs)+100)
				input = append(input, msgSendTxs[:100]...)
				input = append(input, pfbTxs...)
				return input
			}(),
			expectedTransactions: func() [][]byte {
				expected := make([][]byte, 0, appconsts.MaxPFBMessages+100)
				expected = append(expected, msgSendTxs[:100]...)
				expected = append(expected, pfbTxs[:appconsts.MaxPFBMessages]...)
				return expected
			}(),
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			resp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
				Txs:    testCase.inputTransactions,
				Height: 10,
			})
			require.NoError(t, err)
			assert.Equal(t, testCase.expectedTransactions, resp.Txs)
		})
	}
}

func TestPrepareProposalDropsNonPFBIndexWrappedTxs(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(1)
	testApp, _ := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)

	wrappedPFF, err := coretypes.MarshalIndexWrapper(
		newUnsignedMultiMsgTx(t, enc.TxConfig, newMsgPayForFibre(t)), 0)
	require.NoError(t, err)

	addr := testnode.RandomAddress().(sdk.AccAddress)
	sendMsg := banktypes.NewMsgSend(addr, addr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
	wrappedSend, err := coretypes.MarshalIndexWrapper(
		newUnsignedMultiMsgTx(t, enc.TxConfig, sendMsg), 0)
	require.NoError(t, err)

	resp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
		Txs:    [][]byte{wrappedPFF, wrappedSend},
		Height: testApp.LastBlockHeight() + 1,
		Time:   time.Now(),
	})
	require.NoError(t, err)
	require.Empty(t, resp.Txs)
}

func queryAccountInfo(capp *app.App, accs []string, kr keyring.Keyring) []blobfactory.AccountInfo {
	infos := make([]blobfactory.AccountInfo, len(accs))
	for i, acc := range accs {
		addr := testfactory.GetAddress(kr, acc)
		accI := testutil.DirectQueryAccount(capp, addr)
		infos[i] = blobfactory.AccountInfo{
			AccountNum: accI.GetAccountNumber(),
			Sequence:   accI.GetSequence(),
		}
	}
	return infos
}

// newSignerFactory returns signers for the indexed test accounts.
func newSignerFactory(t *testing.T, kr keyring.Keyring, txConfig client.TxConfig, accounts []string, infos []blobfactory.AccountInfo) func(int) *user.Signer {
	return func(index int) *user.Signer {
		t.Helper()
		signer, err := user.NewSigner(kr, txConfig, testutil.ChainID,
			user.NewAccount(accounts[index], infos[index].AccountNum, infos[index].Sequence))
		require.NoError(t, err)
		return signer
	}
}

// repeat returns a slice of length n with each element set to val.
func repeat[T any](n int, val T) []T {
	result := make([]T, n)
	for i := range result {
		result[i] = val
	}
	return result
}

// TestPrepareProposalFiltersPayForFibre checks invalid signatures and low gas.
func TestPrepareProposalFiltersPayForFibre(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(3)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	infos := queryAccountInfo(testApp, accounts, kr)

	newSigner := newSignerFactory(t, kr, enc.TxConfig, accounts, infos)
	signers := make([]*user.Signer, len(accounts))
	for i, account := range accounts {
		signers[i] = newSigner(i)
		seedFibreEscrow(t, testApp, testfactory.GetAddress(kr, account), 1_000_000)
	}

	validTx := newSignedPayForFibreTx(t, signers[0], accounts[0], true)
	invalidSigTx := newSignedPayForFibreTx(t, signers[1], accounts[1], false)
	// Below the fixed verification gas, the tx must be filtered.
	lowGasLimit := fibretypes.EstimateGasForPayForFibreSignatureVerification(1) - 1
	lowGasTx := newSignedPayForFibreTxWithOpts(t, signers[2], accounts[2], true,
		user.SetGasLimit(lowGasLimit), user.SetFee(4_000))

	resp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
		Txs:    [][]byte{validTx, invalidSigTx, lowGasTx},
		Height: testApp.LastBlockHeight() + 1,
		Time:   time.Now(),
	})
	require.NoError(t, err)
	require.Len(t, resp.Txs, 1)
	require.True(t, bytes.Equal(validTx, resp.Txs[0]))
}

func TestPrepareProposalPayForFibreDoubleSpend(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(3)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	infos := queryAccountInfo(testApp, accounts, kr)
	newSigner := newSignerFactory(t, kr, enc.TxConfig, accounts, infos)

	payment := fibretypes.PaymentAmount(100).Amount.Int64()

	// accounts[0] affords one payment, accounts[1] and accounts[2] afford two.
	// Funding the duplicate pair's account for both payments makes its second
	// tx fail on the processed-payment record rather than the balance.
	seedFibreEscrow(t, testApp, testfactory.GetAddress(kr, accounts[0]), payment)
	seedFibreEscrow(t, testApp, testfactory.GetAddress(kr, accounts[1]), 2*payment)
	seedFibreEscrow(t, testApp, testfactory.GetAddress(kr, accounts[2]), 2*payment)

	base := time.Now()
	tests := []struct {
		name     string
		txs      [][]byte
		wantKept int
	}{
		{
			name:     "drops second promise that would overdraw the escrow",
			txs:      newPayForFibreTxPair(t, newSigner(0), accounts[0], base.Add(-2*time.Second), base.Add(-time.Second)),
			wantKept: 1,
		},
		{
			name:     "drops second tx carrying a duplicate promise",
			txs:      newPayForFibreTxPair(t, newSigner(1), accounts[1], base, base),
			wantKept: 1,
		},
		{
			name:     "keeps both promises the escrow can cover",
			txs:      newPayForFibreTxPair(t, newSigner(2), accounts[2], base.Add(-2*time.Second), base.Add(-time.Second)),
			wantKept: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Prepare and process must see the same block time: promise
			// freshness and expiry are judged against it.
			now := time.Now()
			height := testApp.LastBlockHeight() + 1

			prepareResp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
				Txs:    tc.txs,
				Height: height,
				Time:   now,
			})
			require.NoError(t, err)
			require.Equal(t, tc.txs[:tc.wantKept], prepareResp.Txs)

			processResp, err := testApp.ProcessProposal(&abci.RequestProcessProposal{
				Height:       height,
				Time:         now,
				Txs:          prepareResp.Txs,
				DataRootHash: prepareResp.DataRootHash,
				SquareSize:   prepareResp.SquareSize,
			})
			require.NoError(t, err)
			require.Equal(t, abci.ResponseProcessProposal_ACCEPT, processResp.Status, "prepared block must pass process")
		})
	}
}

// TestPrepareProposalDropsTxsProcessProposalRejects checks that PrepareProposal
// drops a non-blob tx with a PFB and a blob tx whose blobs don't match its PFB.
func TestPrepareProposalDropsTxsProcessProposalRejects(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(3)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	infos := queryAccountInfo(testApp, accounts, kr)
	newSigner := newSignerFactory(t, kr, enc.TxConfig, accounts, infos)
	ns := share.RandomBlobNamespace()

	// A normal (non-BlobTx) signed tx containing a MsgPayForBlobs.
	pfbSigner := newSigner(0)
	pfb, _ := blobfactory.RandMsgPayForBlobsWithNamespaceAndSigner(pfbSigner.Accounts()[0].Address().String(), ns, 100)
	pfbNormalTx, _, err := pfbSigner.CreateTx([]sdk.Msg{pfb}, blobfactory.DefaultTxOpts()...)
	require.NoError(t, err)

	// A blob tx whose PFB declares a 100 byte blob but wraps a 101 byte blob.
	validBlobTx := blobfactory.RandBlobTxsWithNamespacesAndSigner(newSigner(1), []share.Namespace{ns}, []int{100})[0]
	btx, _, err := blobtx.UnmarshalBlobTx(validBlobTx)
	require.NoError(t, err)
	wrongBlob, err := share.NewBlob(ns, bytes.Repeat([]byte{1}, 101), share.ShareVersionZero, nil)
	require.NoError(t, err)
	mismatchedBlobTx, err := blobtx.MarshalBlobTx(btx.Tx, wrongBlob)
	require.NoError(t, err)

	keptBlobTx := blobfactory.RandBlobTxsWithNamespacesAndSigner(newSigner(2), []share.Namespace{ns}, []int{100})[0]

	height := testApp.LastBlockHeight() + 1
	now := time.Now()
	prepareResp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
		Txs:    [][]byte{pfbNormalTx, mismatchedBlobTx, keptBlobTx},
		Height: height,
		Time:   now,
	})
	require.NoError(t, err)
	require.Equal(t, [][]byte{keptBlobTx}, prepareResp.Txs)

	processResp, err := testApp.ProcessProposal(&abci.RequestProcessProposal{
		Height:       height,
		Time:         now,
		Txs:          prepareResp.Txs,
		DataRootHash: prepareResp.DataRootHash,
		SquareSize:   prepareResp.SquareSize,
	})
	require.NoError(t, err)
	require.Equal(t, abci.ResponseProcessProposal_ACCEPT, processResp.Status)
}

// TestProcessProposalReusesOwnProposal runs ProcessProposal on the block this node
// just prepared and checks the reuse changes neither the verdict nor the root check.
func TestProcessProposalReusesOwnProposal(t *testing.T) {
	encConf := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(1)
	testApp, kr := testutil.SetupTestAppWithGenesisValSetAndMaxSquareSize(app.DefaultConsensusParams(), 128, accounts...)
	height := testApp.LastBlockHeight() + 1
	txs := createBlobTxs(t, testApp, encConf, kr, accounts)

	prepare := func() *abci.ResponsePrepareProposal {
		resp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{Txs: txs, Height: height, Time: time.Now()})
		require.NoError(t, err)
		return resp
	}
	process := func(prepared *abci.ResponsePrepareProposal, dataRoot []byte) abci.ResponseProcessProposal_ProposalStatus {
		resp, err := testApp.ProcessProposal(&abci.RequestProcessProposal{
			Header: &cmtproto.Header{
				Version:  version.Consensus{Block: 1, App: 3},
				ChainID:  testutil.ChainID,
				Height:   height,
				Time:     time.Now(),
				DataHash: dataRoot,
			},
			Height:       height,
			Txs:          prepared.Txs,
			SquareSize:   prepared.SquareSize,
			DataRootHash: dataRoot,
		})
		require.NoError(t, err)
		return resp.Status
	}

	// First ProcessProposal after PrepareProposal reuses the artifacts; the
	// second recomputes them (the entry is taken once). Both accept.
	prepared := prepare()
	require.Equal(t, abci.ResponseProcessProposal_ACCEPT, process(prepared, prepared.DataRootHash))
	require.Equal(t, abci.ResponseProcessProposal_ACCEPT, process(prepared, prepared.DataRootHash))

	// A wrong data root is rejected on the reuse path too.
	prepared = prepare()
	wrongRoot := bytes.Clone(prepared.DataRootHash)
	wrongRoot[0] ^= 0xff
	require.Equal(t, abci.ResponseProcessProposal_REJECT, process(prepared, wrongRoot))

	// A changed tx list misses the entry and is validated from scratch.
	prepared = prepare()
	prepared.Txs = prepared.Txs[:len(prepared.Txs)-1]
	require.Equal(t, abci.ResponseProcessProposal_REJECT, process(prepared, prepared.DataRootHash))
}
