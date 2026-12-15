package app_test

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"strings"
	"testing"
	"time"

<<<<<<< HEAD
	"github.com/bcp-innovations/hyperlane-cosmos/util"
=======
	ismtypes "github.com/bcp-innovations/hyperlane-cosmos/x/core/01_interchain_security/types"
>>>>>>> f26453a (fix(ante)!: [high] move ISM signature recovery gas to hyperlane-cosmos (#8952))
	hyperlanetypes "github.com/bcp-innovations/hyperlane-cosmos/x/core/types"
	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/ante"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/pkg/da"
	"github.com/celestiaorg/celestia-app/v12/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	"github.com/celestiaorg/celestia-app/v12/test/util/blobfactory"
	"github.com/celestiaorg/celestia-app/v12/test/util/random"
	"github.com/celestiaorg/celestia-app/v12/test/util/testfactory"
	"github.com/celestiaorg/celestia-app/v12/test/util/testnode"
	blobtypes "github.com/celestiaorg/celestia-app/v12/x/blob/types"
	fibretypes "github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	zkismtypes "github.com/celestiaorg/celestia-app/v12/x/zkism/types"
	"github.com/celestiaorg/go-square/v4"
	blobv4 "github.com/celestiaorg/go-square/v4/proto/blob/v4"
	"github.com/celestiaorg/go-square/v4/share"
	"github.com/celestiaorg/go-square/v4/tx"
	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	coretypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/cosmos/gogoproto/proto"
	icahosttypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/host/types"
	icatypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/types"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
	gproto "google.golang.org/protobuf/proto"
)

const (
	// icaChannelID and icaEncoding describe the ICA host channel the test packets
	// arrive on. The encoding has to match how their payloads are serialized,
	// since the counter reads it from the channel.
	icaChannelID = "channel-1"
	icaEncoding  = icatypes.EncodingProtobuf
)

func TestProcessProposal(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(6)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	infos := queryAccountInfo(testApp, accounts, kr)
	signer, err := user.NewSigner(kr, enc.TxConfig, testutil.ChainID, user.NewAccount(accounts[0], infos[0].AccountNum, infos[0].Sequence))
	require.NoError(t, err)

	// create 4 single blob blobTxs that are signed with valid account numbers
	// and sequences
	blobTxs := blobfactory.ManyMultiBlobTx(
		t, enc.TxConfig, kr, testutil.ChainID, accounts[:4], infos[:4],
		blobfactory.NestedBlobs(
			t,
			testfactory.RandomBlobNamespaces(random.New(), 4),
			[][]int{{100}, {1000}, {420}, {300}},
		),
	)

	// create 3 MsgSend transactions that are signed with valid account numbers
	// and sequences
	sendTxs := testutil.SendTxsWithAccounts(
		t, testApp, enc.TxConfig, kr, 1000, accounts[0], accounts[len(accounts)-3:], testutil.ChainID,
	)

	// block with all blobs included
	validData := func() *tmproto.Data {
		return &tmproto.Data{
			Txs: blobTxs[:3],
		}
	}

	mixedData := validData()
	mixedData.Txs = append(coretypes.Txs(sendTxs).ToSliceOfBytes(), mixedData.Txs...)

	// create an invalid block by adding an otherwise valid PFB, but an invalid
	// signature since there's no account
	badSigBlobTx := testutil.RandBlobTxsWithManualSequence(
		t, enc.TxConfig, kr, 1000, 1, false, testutil.ChainID, accounts[:1], 1, 1, true,
	)[0]

	blobTxWithInvalidNonce := testutil.RandBlobTxsWithManualSequence(
		t, enc.TxConfig, kr, 1000, 1, false, testutil.ChainID, accounts[:1], 1, 3, false,
	)[0]

	ns1 := share.MustNewV0Namespace(bytes.Repeat([]byte{1}, share.NamespaceVersionZeroIDSize))
	data := bytes.Repeat([]byte{1}, 13)

	type test struct {
		name           string
		input          *tmproto.Data
		mutator        func(*tmproto.Data)
		expectedResult abci.ResponseProcessProposal_ProposalStatus
	}

	tests := []test{
		{
			name:           "valid untouched data",
			input:          validData(),
			mutator:        func(_ *tmproto.Data) {},
			expectedResult: abci.ResponseProcessProposal_ACCEPT,
		},
		{
			name:  "removed first blob tx",
			input: validData(),
			mutator: func(d *tmproto.Data) {
				d.Txs = d.Txs[1:]
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:  "added an extra blob tx",
			input: validData(),
			mutator: func(d *tmproto.Data) {
				d.Txs = append(d.Txs, blobTxs[3])
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:  "modified a blobTx",
			input: validData(),
			mutator: func(d *tmproto.Data) {
				blobTx, _, err := tx.UnmarshalBlobTx(blobTxs[0])
				require.NoError(t, err)
				newBlob, err := share.NewBlob(ns1, data, share.ShareVersionZero, nil)
				require.NoError(t, err)
				blobTx.Blobs[0] = newBlob
				blobTxBytes, _ := tx.MarshalBlobTx(blobTx.Tx, blobTx.Blobs...)
				d.Txs[0] = blobTxBytes
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:  "invalid namespace TxNamespace",
			input: validData(),
			mutator: func(d *tmproto.Data) {
				// share.NewBlob refuses reserved namespaces, so encode the
				// blob directly to mimic a malicious proposer.
				var pbBlobTx blobv4.BlobTx
				require.NoError(t, gproto.Unmarshal(blobTxs[0], &pbBlobTx))
				pbBlobTx.Blobs[0] = &blobv4.BlobProto{
					NamespaceId:      share.TxNamespace.ID(),
					NamespaceVersion: uint32(share.TxNamespace.Version()),
					Data:             data,
					ShareVersion:     uint32(share.ShareVersionZero),
				}
				blobTxBytes, err := gproto.Marshal(&pbBlobTx)
				require.NoError(t, err)
				d.Txs[0] = blobTxBytes
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:  "invalid namespace in index wrapper tx",
			input: validData(),
			mutator: func(d *tmproto.Data) {
				index := 4
				transaction, b := blobfactory.IndexWrappedTxWithInvalidNamespace(t, random.New(), signer, uint32(index))
				blobTx, err := tx.MarshalBlobTx(transaction, b)
				require.NoError(t, err)

				// Replace the data with new contents
				d.Txs = [][]byte{blobTx}

				// Erasure code the data to update the data root so this doesn't fail on an incorrect data root.
				d.Hash = calculateNewDataHash(t, d.Txs)
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:  "swap blobTxs",
			input: validData(),
			mutator: func(d *tmproto.Data) {
				// swapping the order will cause the data root to be different
				d.Txs[0], d.Txs[1], d.Txs[2] = d.Txs[1], d.Txs[2], d.Txs[0]
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:  "PFB without blobTx",
			input: validData(),
			mutator: func(d *tmproto.Data) {
				innerTx, _ := coretypes.UnwrapBlobTx(blobTxs[3], appconsts.Version)
				d.Txs = append(d.Txs, innerTx)
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:  "incorrectly sorted; send tx after pfb",
			input: mixedData,
			mutator: func(d *tmproto.Data) {
				// swap txs at index 2 and 3 (essentially swapping a PFB with a normal tx)
				d.Txs[3], d.Txs[2] = d.Txs[2], d.Txs[3]
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:  "included pfb with bad signature",
			input: validData(),
			mutator: func(d *tmproto.Data) {
				d.Txs = append(d.Txs, badSigBlobTx)
				d.Hash = calculateNewDataHash(t, d.Txs)
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:  "included pfb with incorrect nonce",
			input: validData(),
			mutator: func(d *tmproto.Data) {
				d.Txs = append(d.Txs, blobTxWithInvalidNonce)
				d.Hash = calculateNewDataHash(t, d.Txs)
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name: "tampered sequence start",
			input: &tmproto.Data{
				Txs: coretypes.Txs(sendTxs).ToSliceOfBytes(),
			},
			mutator: func(d *tmproto.Data) {
				classifiedTxs, err := fibretypes.ClassifyTxs(d.Txs)
				require.NoError(t, err)
				dataSquare, err := square.Construct(classifiedTxs, appconsts.SquareSizeUpperBound, appconsts.SubtreeRootThreshold)
				require.NoError(t, err)

				b := dataSquare[1].ToBytes()
				// flip the sequence start
				b[share.NamespaceSize] ^= 0x01
				updatedShare, err := share.NewShare(b)
				require.NoError(t, err)
				dataSquare[1] = updatedShare

				eds, err := da.ExtendShares(share.ToBytes(dataSquare))
				require.NoError(t, err)

				dah, err := da.NewDataAvailabilityHeader(eds)
				require.NoError(t, err)
				// replace the hash of the prepare proposal response with the hash of a data
				// square with a tampered sequence start indicator
				d.Hash = dah.Hash()
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:  "valid v1 authored blob",
			input: validData(),
			mutator: func(d *tmproto.Data) {
				addr := signer.Account(accounts[0]).Address()
				blob, err := share.NewV1Blob(ns1, data, addr)
				require.NoError(t, err)
				rawTx, _, err := signer.CreatePayForBlobs(accounts[0], []*share.Blob{blob}, user.SetGasLimit(100000), user.SetFee(100000))
				require.NoError(t, err)
				d.Txs[0] = rawTx
				d.Hash = calculateNewDataHash(t, d.Txs)
			},
			expectedResult: abci.ResponseProcessProposal_ACCEPT,
		},
		{
			name:  "v1 authored blob with invalid signer",
			input: validData(),
			mutator: func(d *tmproto.Data) {
				addr := signer.Account(accounts[0]).Address()
				falseAddr := testnode.RandomAddress().(sdk.AccAddress)
				blob, err := share.NewV1Blob(ns1, data, falseAddr)
				require.NoError(t, err)
				msg, err := blobtypes.NewMsgPayForBlobs(falseAddr.String(), appconsts.Version, blob)
				require.NoError(t, err)
				msg.Signer = addr.String()

				rawTx, _, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimit(100000), user.SetFee(100000))
				require.NoError(t, err)

				blobTxBytes, err := tx.MarshalBlobTx(rawTx, blob)
				require.NoError(t, err)
				d.Txs[0] = blobTxBytes
				d.Hash = calculateNewDataHash(t, d.Txs)
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:  "non-canonically encoded blob tx",
			input: validData(),
			mutator: func(d *tmproto.Data) {
				// Append an unknown protobuf field to an otherwise valid blob
				// tx. It decodes to the same tx but is a distinct, larger
				// encoding whose padding never reaches the block.
				d.Txs[0] = appendUnknownProtoField(d.Txs[0], 4096)
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:  "blob tx whose inner tx is an index wrapper",
			input: validData(),
			mutator: func(d *tmproto.Data) {
				blobTx, _, err := tx.UnmarshalBlobTx(d.Txs[0])
				require.NoError(t, err)
				wrapped, err := tx.MarshalIndexWrapper(blobTx.Tx, 12345)
				require.NoError(t, err)
				d.Txs[0], err = tx.MarshalBlobTx(wrapped, blobTx.Blobs...)
				require.NoError(t, err)
				d.Hash = calculateNewDataHash(t, d.Txs)
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:  "blob tx whose inner tx is an index wrapper with a non-UTF-8 type id",
			input: validData(),
			mutator: func(d *tmproto.Data) {
				blobTx, _, err := tx.UnmarshalBlobTx(d.Txs[0])
				require.NoError(t, err)
				d.Txs[0], err = tx.MarshalBlobTx(nonUTF8IndexWrapper(blobTx.Tx), blobTx.Blobs...)
				require.NoError(t, err)
				d.Hash = calculateNewDataHash(t, d.Txs)
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:  "tx size exceeds max tx size limit",
			input: validData(),
			mutator: func(d *tmproto.Data) {
				maxTxSize := appconsts.MaxTxSize // max tx size for the latest version
				// set the blob size to maxTxSize so that the raw transaction size will exceeds the max tx size limit
				blob, err := share.NewBlob(ns1, bytes.Repeat([]byte{1}, maxTxSize), appconsts.DefaultShareVersion, nil)
				require.NoError(t, err)
				rawTx, _, err := signer.CreatePayForBlobs(accounts[0], []*share.Blob{blob}, user.SetGasLimit(100000), user.SetFee(100000))
				require.NoError(t, err)
				// override the last valid blob tx with large one that exceeds the max tx size limit
				// proposal block should be rejected
				d.Txs[2] = rawTx
			},
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			blockTime, height := time.Now(), testApp.LastBlockHeight()+1

			resp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
				Txs:    tc.input.Txs,
				Height: height,
				Time:   blockTime,
			})
			require.NoError(t, err)
			require.Equal(t, len(tc.input.Txs), len(resp.Txs))

			blockData := &tmproto.Data{
				Txs:        resp.Txs,
				Hash:       resp.DataRootHash,
				SquareSize: resp.SquareSize,
			}

			tc.mutator(blockData)

			res, err := testApp.ProcessProposal(&abci.RequestProcessProposal{
				Time:         blockTime,
				Height:       height,
				Txs:          blockData.Txs,
				DataRootHash: blockData.Hash,
				SquareSize:   blockData.SquareSize,
			})
			require.NoError(t, err)
			require.Equal(t, tc.expectedResult, res.Status, fmt.Sprintf("expected %v, got %v", tc.expectedResult, res.Status))
		})
	}
}

func calculateNewDataHash(t testing.TB, txs [][]byte) []byte {
	classifiedTxs, err := fibretypes.ClassifyTxs(txs)
	require.NoError(t, err)
	dataSquare, err := square.Construct(classifiedTxs, appconsts.SquareSizeUpperBound, appconsts.SubtreeRootThreshold)
	require.NoError(t, err)
	eds, err := da.ExtendShares(share.ToBytes(dataSquare))
	require.NoError(t, err)
	dah, err := da.NewDataAvailabilityHeader(eds)
	require.NoError(t, err)
	return dah.Hash()
}

func TestProcessProposal_ProposalWithInconsistentBlobTxFails(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(2)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	infos := queryAccountInfo(testApp, accounts, kr)
	signer, err := user.NewSigner(kr, enc.TxConfig, testutil.ChainID, user.NewAccount(accounts[0], infos[0].AccountNum, infos[0].Sequence))
	require.NoError(t, err)

	ns := share.MustNewV0Namespace(bytes.Repeat([]byte{1}, share.NamespaceVersionZeroIDSize))
	blobTxBytes := blobfactory.RandBlobTxsWithNamespacesAndSigner(signer, []share.Namespace{ns}, []int{100})[0]

	blobTx, isBlobTx, err := tx.UnmarshalBlobTx(blobTxBytes)
	require.NoError(t, err)
	require.True(t, isBlobTx)

	// run CheckTx to populate the cache with the original blob hash
	checkTxResp, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: blobTxBytes, Type: abci.CheckTxType_New})
	require.NoError(t, err)
	require.Equal(t, uint32(0), checkTxResp.Code, "CheckTx should pass: %s", checkTxResp.Log)

	t.Run("Proposal with inconsistent blob tx fails", func(t *testing.T) {
		// replace the blob with a different one (same namespace, different data)
		inconsistentBlob, err := share.NewBlob(ns, bytes.Repeat([]byte{0xDE, 0xAD}, 50), share.ShareVersionZero, nil)
		require.NoError(t, err)
		inconsistentBlobTxBytes, err := tx.MarshalBlobTx(blobTx.Tx, inconsistentBlob)
		require.NoError(t, err)

		res, err := testApp.ProcessProposal(&abci.RequestProcessProposal{
			Time:         time.Now(),
			Height:       testApp.LastBlockHeight() + 1,
			Txs:          [][]byte{inconsistentBlobTxBytes},
			DataRootHash: calculateNewDataHash(t, [][]byte{inconsistentBlobTxBytes}),
			SquareSize:   2,
		})
		require.NoError(t, err)
		require.Equal(t, abci.ResponseProcessProposal_REJECT, res.Status, "ProcessProposal should reject inconsistent blob tx")
	})

	t.Run("Original blob proposal succeeds", func(t *testing.T) {
		res, err := testApp.ProcessProposal(&abci.RequestProcessProposal{
			Time:         time.Now(),
			Height:       testApp.LastBlockHeight() + 1,
			Txs:          [][]byte{blobTxBytes},
			DataRootHash: calculateNewDataHash(t, [][]byte{blobTxBytes}), // original data hash
			SquareSize:   2,
		})
		require.NoError(t, err)
		require.Equal(t, abci.ResponseProcessProposal_ACCEPT, res.Status, "ProcessProposal should accept original blob")
	})
}

func TestProcessProposalCappingNumberOfMessages(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping process proposal capping number of messages test in short mode.")
	}

	// Create enough accounts so each sends exactly one tx (avoids sequence collisions).
	// +2 accounts are grantees for the authz MsgExec txs built below, +4 sign the
	// MsgModuleQuerySafe txs, +4 sign the ICA and tight-gas txs, +3 sign the ZK
	// proof txs, +3 sign the ISM signature txs and +2 sign the SDK gas txs.
	numberOfAccounts := (appconsts.MaxSDKMessages + 1) + (appconsts.MaxPFBMessages + 1) + 18
	accounts := testfactory.GenerateAccounts(numberOfAccounts)
	consensusParams := app.DefaultConsensusParams()
	testApp, kr := testutil.SetupTestAppWithGenesisValSetAndMaxSquareSize(consensusParams, 128, accounts...)
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)

	addrs := make([]sdk.AccAddress, 0, numberOfAccounts)
	signers := make([]*user.Signer, 0, numberOfAccounts)
	accs := make([]sdk.AccountI, 0, numberOfAccounts)
	for index, account := range accounts {
		addr := testfactory.GetAddress(kr, account)
		addrs = append(addrs, addr)
		acc := testutil.DirectQueryAccount(testApp, addrs[index])
		accs = append(accs, acc)
		signer, err := user.NewSigner(kr, enc.TxConfig, testutil.ChainID, user.NewAccount(account, acc.GetAccountNumber(), acc.GetSequence()))
		require.NoError(t, err)
		signers = append(signers, signer)
	}

	accountIndex := 0

	// Generate MaxSDKMessages+1 MsgSend txs.
	numMsgSends := appconsts.MaxSDKMessages + 1
	msgSendTxs := make([][]byte, 0, numMsgSends)
	for range numMsgSends {
		msg := banktypes.NewMsgSend(
			addrs[accountIndex],
			testnode.RandomAddress().(sdk.AccAddress),
			sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 10)),
		)
		rawTx, _, err := signers[accountIndex].CreateTx([]sdk.Msg{msg}, user.SetGasLimit(150_000), user.SetFee(10))
		require.NoError(t, err)
		msgSendTxs = append(msgSendTxs, rawTx)
		accountIndex++
	}

	// Generate MaxPFBMessages+1 PFB blob txs.
	numPFBs := appconsts.MaxPFBMessages + 1
	pfbTxs := make([][]byte, 0, numPFBs)
	randomBytes := make([]byte, 2000)
	_, err := rand.Read(randomBytes)
	require.NoError(t, err)
	for range numPFBs {
		blob, err := share.NewBlob(share.RandomNamespace(), randomBytes, 1, accs[accountIndex].GetAddress().Bytes())
		require.NoError(t, err)
		blobTx, _, err := signers[accountIndex].CreatePayForBlobs(accounts[accountIndex], []*share.Blob{blob}, user.SetGasLimit(2549760000), user.SetFee(10000))
		require.NoError(t, err)
		pfbTxs = append(pfbTxs, blobTx)
		accountIndex++
	}

	// Build a tx whose messages weigh totalWeight in total, spread across authz
	// MsgExec wrappers. Each wrapper holds at most 99 inner messages to stay under
	// the tx decoder's per-message unpack limit (MaxUnpackAnySubCalls), and weighs
	// one more than it holds. Plain sends make up any remainder. Only the wrappers
	// are top-level messages, so a naive top-level count would let these bypass
	// MaxSDKMessages.
	buildMsgExecTx := func(accIdx, totalWeight int) []byte {
		const perExec = 99
		send := func() sdk.Msg {
			return banktypes.NewMsgSend(
				addrs[accIdx],
				testnode.RandomAddress().(sdk.AccAddress),
				sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 10)),
			)
		}
		var msgs []sdk.Msg
		remaining := totalWeight
		for remaining >= perExec+1 {
			inner := make([]sdk.Msg, perExec)
			for i := range inner {
				inner[i] = send()
			}
			exec := authz.NewMsgExec(addrs[accIdx], inner)
			msgs = append(msgs, &exec)
			remaining -= perExec + 1
		}
		for ; remaining > 0; remaining-- {
			msgs = append(msgs, send())
		}
		rawTx, _, err := signers[accIdx].CreateTx(msgs, user.SetGasLimit(10000000), user.SetFee(10000))
		require.NoError(t, err)
		return rawTx
	}

	msgExecExceedsTx := buildMsgExecTx(accountIndex, appconsts.MaxSDKMessages+1)
	accountIndex++
	msgExecAtLimitTx := buildMsgExecTx(accountIndex, appconsts.MaxSDKMessages)
	accountIndex++

	buildZKProofTx := func(accIdx, count int) []byte {
		msgs := make([]sdk.Msg, count)
		for i := range msgs {
			msgs[i] = &zkismtypes.MsgUpdateInterchainSecurityModule{
				Id:     util.CreateMockHexAddress("ism", int64(i+1)),
				Proof:  make([]byte, zkismtypes.ProofBytesLen),
				Signer: addrs[accIdx].String(),
			}
		}
		rawTx, _, err := signers[accIdx].CreateTx(msgs, user.SetGasLimit(10000000), user.SetFee(10000))
		require.NoError(t, err)
		return rawTx
	}

	zkProofsExceedTx := buildZKProofTx(accountIndex, appconsts.MaxZKProofMessages+1)
	accountIndex++
	zkProofsAtLimitTx := buildZKProofTx(accountIndex, appconsts.MaxZKProofMessages)
	accountIndex++
	zkProofsOneTx := buildZKProofTx(accountIndex, 1)
	accountIndex++

	// Build a tx with one MsgProcessMessage whose metadata carries sigs
	// multisig signatures. Verification never runs here, only the ante handler,
	// so the metadata only needs the right length.
	buildISMSignatureTx := func(accIdx, sigs int) []byte {
		msg := &hyperlanetypes.MsgProcessMessage{
			Relayer:  addrs[accIdx].String(),
			Metadata: ismMetadataHex(sigs),
			Message:  "0x",
		}
		rawTx, _, err := signers[accIdx].CreateTx([]sdk.Msg{msg}, user.SetGasLimit(ismGasLimit(sigs)), user.SetFee(10000))
		require.NoError(t, err)
		return rawTx
	}

	ismSigsExceedTx := buildISMSignatureTx(accountIndex, appconsts.MaxISMSignatures+1)
	accountIndex++
	ismSigsAtLimitTx := buildISMSignatureTx(accountIndex, appconsts.MaxISMSignatures)
	accountIndex++
	ismSigsOneTx := buildISMSignatureTx(accountIndex, 1)
	accountIndex++

	// Build a MsgSend tx that declares gas, to test MaxSDKGas.
	buildGasTx := func(accIdx int, gas uint64) []byte {
		msg := banktypes.NewMsgSend(addrs[accIdx], testnode.RandomAddress().(sdk.AccAddress), sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 10)))
		rawTx, _, err := signers[accIdx].CreateTx([]sdk.Msg{msg}, user.SetGasLimit(gas), user.SetFee(10000))
		require.NoError(t, err)
		return rawTx
	}

	gasExceedsTx := buildGasTx(accountIndex, appconsts.MaxSDKGas+1)
	accountIndex++
	gasAtLimitTx := buildGasTx(accountIndex, appconsts.MaxSDKGas)
	accountIndex++

	// Build a tx with a single MsgModuleQuerySafe weighing totalWeight. The
	// message server dispatches one query per request and the message itself
	// weighs one, so a naive count of one message per MsgModuleQuerySafe would
	// let these bypass MaxSDKMessages.
	buildModuleQuerySafeTx := func(accIdx, totalWeight int) []byte {
		requests := make([]*icahosttypes.QueryRequest, totalWeight-1)
		for i := range requests {
			requests[i] = &icahosttypes.QueryRequest{Path: "/cosmos.bank.v1beta1.Query/TotalSupply"}
		}
		msg := icahosttypes.NewMsgModuleQuerySafe(addrs[accIdx].String(), requests)
		rawTx, _, err := signers[accIdx].CreateTx([]sdk.Msg{msg}, user.SetGasLimit(10000000), user.SetFee(10000))
		require.NoError(t, err)
		return rawTx
	}

	// Build a tx carrying a single MsgRecvPacket weighing totalWeight. Only the
	// packet is a top-level message, so a naive top-level count would let these
	// bypass MaxSDKMessages. The packet itself weighs one, hence totalWeight-1
	// messages in its payload.
	// The counter reads the payload encoding from the channel, so the channel the
	// packets arrive on has to exist.
	seedICAHostChannel(t, testApp)

	buildICATx := func(accIdx, totalWeight int) []byte {
		msg := icaHostRecvPacket(t, enc.Codec, addrs[accIdx], totalWeight-1)
		rawTx, _, err := signers[accIdx].CreateTx([]sdk.Msg{msg}, user.SetGasLimit(10000000), user.SetFee(10000))
		require.NoError(t, err)
		return rawTx
	}

	querySafeExceedsTx := buildModuleQuerySafeTx(accountIndex, appconsts.MaxSDKMessages+1)
	accountIndex++
	querySafeAtLimitTx := buildModuleQuerySafeTx(accountIndex, appconsts.MaxSDKMessages)
	accountIndex++
	querySafeOneRequestTx := buildModuleQuerySafeTx(accountIndex, 1+appconsts.MaxModuleQuerySafeRequests)
	accountIndex++

	// A MsgModuleQuerySafe with no queries dispatches nothing, but the tx still
	// costs a full ante pass, so it must not be weightless. Per-message
	// ValidateBasic, which rejects an empty request list, does not run in the
	// ante chain ProcessProposal uses.
	emptyQuerySafeTx := func() []byte {
		msgs := make([]sdk.Msg, appconsts.MaxSDKMessages+1)
		for i := range msgs {
			msgs[i] = icahosttypes.NewMsgModuleQuerySafe(addrs[accountIndex].String(), nil)
		}
		rawTx, _, err := signers[accountIndex].CreateTx(msgs, user.SetGasLimit(10000000), user.SetFee(10000))
		require.NoError(t, err)
		return rawTx
	}()
	accountIndex++

	icaExceedsTx := buildICATx(accountIndex, appconsts.MaxSDKMessages+1)
	accountIndex++
	icaAtLimitTx := buildICATx(accountIndex, appconsts.MaxSDKMessages)
	accountIndex++

	// A tx with a tight gas limit ahead of an ICA tx: counting reads the channel,
	// which must not draw on the gas this tx leaves on the meter.
	icaSmallTx := buildICATx(accountIndex, 10)
	accountIndex++

	tightGasTx, _, tightErr := signers[accountIndex].CreateTx(
		[]sdk.Msg{banktypes.NewMsgSend(addrs[accountIndex], testnode.RandomAddress().(sdk.AccAddress), sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 10)))},
		user.SetGasLimit(63000), user.SetFee(10000))
	require.NoError(t, tightErr)

	type testCase struct {
		name           string
		txs            [][]byte
		expectedResult abci.ResponseProcessProposal_ProposalStatus
		// validSquare computes the real data root/size so the block is well-formed
		// and only a message-count rule can reject it.
		validSquare bool
	}

	testCases := []testCase{
		{
			name:           "reject block exceeding MaxSDKMessages",
			txs:            msgSendTxs[:appconsts.MaxSDKMessages+1],
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:           "reject block exceeding MaxPFBMessages",
			txs:            pfbTxs[:appconsts.MaxPFBMessages+1],
			expectedResult: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:           "accept block at exactly MaxSDKMessages",
			txs:            msgSendTxs[:appconsts.MaxSDKMessages],
			expectedResult: abci.ResponseProcessProposal_ACCEPT,
			validSquare:    true,
		},
		{
			name:           "accept block at exactly MaxPFBMessages",
			txs:            pfbTxs[:appconsts.MaxPFBMessages],
			expectedResult: abci.ResponseProcessProposal_ACCEPT,
			validSquare:    true,
		},
		{
			// The block is well-formed; only the flattened count rejects it. Before
			// flattening, the single MsgExec counted as one message and was accepted.
			name:           "reject authz MsgExec flattening beyond MaxSDKMessages",
			txs:            [][]byte{msgExecExceedsTx},
			expectedResult: abci.ResponseProcessProposal_REJECT,
			validSquare:    true,
		},
		{
			name:           "reject block exceeding MaxSDKMessages across txs",
			txs:            [][]byte{msgExecAtLimitTx, msgSendTxs[0]},
			expectedResult: abci.ResponseProcessProposal_REJECT,
			validSquare:    true,
		},
		{
			name:           "accept authz MsgExec flattening to exactly MaxSDKMessages",
			txs:            [][]byte{msgExecAtLimitTx},
			expectedResult: abci.ResponseProcessProposal_ACCEPT,
			validSquare:    true,
		},
		{
			name:           "reject block exceeding MaxZKProofMessages",
			txs:            [][]byte{zkProofsExceedTx},
			expectedResult: abci.ResponseProcessProposal_REJECT,
			validSquare:    true,
		},
		{
			name:           "reject block exceeding MaxZKProofMessages across txs",
			txs:            [][]byte{zkProofsAtLimitTx, zkProofsOneTx},
			expectedResult: abci.ResponseProcessProposal_REJECT,
			validSquare:    true,
		},
		{
			name:           "accept block at exactly MaxZKProofMessages",
			txs:            [][]byte{zkProofsAtLimitTx},
			expectedResult: abci.ResponseProcessProposal_ACCEPT,
			validSquare:    true,
		},
		{
			name:           "reject block exceeding MaxISMSignatures in one tx",
			txs:            [][]byte{ismSigsExceedTx},
			expectedResult: abci.ResponseProcessProposal_REJECT,
			validSquare:    true,
		},
		{
			name:           "reject block exceeding MaxISMSignatures across txs",
			txs:            [][]byte{ismSigsAtLimitTx, ismSigsOneTx},
			expectedResult: abci.ResponseProcessProposal_REJECT,
			validSquare:    true,
		},
		{
			name:           "accept block at exactly MaxISMSignatures",
			txs:            [][]byte{ismSigsAtLimitTx},
			expectedResult: abci.ResponseProcessProposal_ACCEPT,
			validSquare:    true,
		},
		{
			name:           "reject block exceeding MaxSDKGas in one tx",
			txs:            [][]byte{gasExceedsTx},
			expectedResult: abci.ResponseProcessProposal_REJECT,
			validSquare:    true,
		},
		{
			name:           "reject block exceeding MaxSDKGas across txs",
			txs:            [][]byte{gasAtLimitTx, msgSendTxs[0]},
			expectedResult: abci.ResponseProcessProposal_REJECT,
			validSquare:    true,
		},
		{
			name:           "accept block at exactly MaxSDKGas",
			txs:            [][]byte{gasAtLimitTx},
			expectedResult: abci.ResponseProcessProposal_ACCEPT,
			validSquare:    true,
		},
		{
			// Blob txs are bounded by MaxPFBMessages and priced per byte, so their
			// gas does not count against MaxSDKGas.
			name:           "accept blob txs alongside a block at exactly MaxSDKGas",
			txs:            [][]byte{gasAtLimitTx, pfbTxs[0]},
			expectedResult: abci.ResponseProcessProposal_ACCEPT,
			validSquare:    true,
		},
		{
			name:           "reject MsgModuleQuerySafe queries beyond MaxSDKMessages",
			txs:            [][]byte{querySafeExceedsTx},
			expectedResult: abci.ResponseProcessProposal_REJECT,
			validSquare:    true,
		},
		{
			// The ICA host dispatches every message in the packet payload, so
			// they must count against MaxSDKMessages like any other message.
			name:           "reject ICA packet flattening beyond MaxSDKMessages",
			txs:            [][]byte{icaExceedsTx},
			expectedResult: abci.ResponseProcessProposal_REJECT,
			validSquare:    true,
		},
		{
			// The count admits it, but MaxModuleQuerySafeRequests does not, so
			// one tx cannot take a whole block's SDK message budget.
			name:           "reject MsgModuleQuerySafe queries at exactly MaxSDKMessages",
			txs:            [][]byte{querySafeAtLimitTx},
			expectedResult: abci.ResponseProcessProposal_REJECT,
			validSquare:    true,
		},
		{
			name:           "accept MsgModuleQuerySafe with MaxModuleQuerySafeRequests requests",
			txs:            [][]byte{querySafeOneRequestTx},
			expectedResult: abci.ResponseProcessProposal_ACCEPT,
			validSquare:    true,
		},
		{
			name:           "accept ICA packet flattening to exactly MaxSDKMessages",
			txs:            [][]byte{icaAtLimitTx},
			expectedResult: abci.ResponseProcessProposal_ACCEPT,
			validSquare:    true,
		},
		{
			name:           "reject MsgModuleQuerySafe with no queries beyond MaxSDKMessages",
			txs:            [][]byte{emptyQuerySafeTx},
			expectedResult: abci.ResponseProcessProposal_REJECT,
			validSquare:    true,
		},
		{
			// Counting must not consume the gas the preceding tx left, otherwise
			// the channel read runs out of gas and panics.
			name:           "accept ICA packet after a tx with a tight gas limit",
			txs:            [][]byte{tightGasTx, icaSmallTx},
			expectedResult: abci.ResponseProcessProposal_ACCEPT,
			validSquare:    true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var dataRootHash []byte
			var squareSize uint64
			if tc.validSquare {
				classifiedTxs, err := fibretypes.ClassifyTxs(tc.txs)
				require.NoError(t, err)
				dataSquare, err := square.Construct(classifiedTxs, appconsts.SquareSizeUpperBound, appconsts.SubtreeRootThreshold)
				require.NoError(t, err)
				dataRootHash = calculateNewDataHash(t, tc.txs)
				ss, err := dataSquare.Size()
				require.NoError(t, err)
				squareSize = uint64(ss)
			}

			// ProcessProposal runs on a branched context that is discarded, so
			// state changes (like sequence increments) do not persist between sub-tests.
			resp, err := testApp.ProcessProposal(&abci.RequestProcessProposal{
				Height:       testApp.LastBlockHeight() + 1,
				Time:         time.Now(),
				Txs:          tc.txs,
				DataRootHash: dataRootHash,
				SquareSize:   squareSize,
			})
			require.NoError(t, err)
			require.Equal(t, tc.expectedResult, resp.Status)
		})
	}
}

// icaHostRecvPacket builds a MsgRecvPacket bound for the ICA host whose payload
// holds numMsgs bank sends, i.e. a packet the host would dispatch numMsgs
// messages from.
func icaHostRecvPacket(t *testing.T, cdc codec.Codec, addr sdk.AccAddress, numMsgs int) sdk.Msg {
	inner := make([]proto.Message, numMsgs)
	for i := range inner {
		inner[i] = banktypes.NewMsgSend(addr, addr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
	}
	payload, err := icatypes.SerializeCosmosTx(cdc, inner, icaEncoding)
	require.NoError(t, err)

	data := icatypes.InterchainAccountPacketData{Type: icatypes.EXECUTE_TX, Data: payload}
	packet := channeltypes.NewPacket(data.GetBytes(), 1, "icacontroller-test", "channel-0", icatypes.HostPortID, icaChannelID, clienttypes.NewHeight(1, 1000000), 0)
	return channeltypes.NewMsgRecvPacket(packet, []byte("proof"), clienttypes.NewHeight(1, 1), addr.String())
}

// ismMetadataHex returns hex metadata in the Hyperlane message-id multisig
// layout carrying sigs signatures.
func ismMetadataHex(sigs int) string {
	return "0x" + strings.Repeat("00", ante.MessageIDMultisigHeaderLen+sigs*ante.ISMSignatureLen)
}

// ismGasLimit returns a gas limit that pays for sigs ISM signatures and still
// fits MaxSDKGas.
func ismGasLimit(sigs int) uint64 {
	return uint64(sigs)*ismtypes.GasPerSignatureRecovery + 5_000_000
}

// seedICAHostChannel writes the ICA host channel the test packets arrive on, so
// the message counter can read the encoding their payloads use.
func seedICAHostChannel(t *testing.T, testApp *app.App) {
	t.Helper()
	metadata := icatypes.Metadata{Version: icatypes.Version, Encoding: icaEncoding, TxType: icatypes.TxTypeSDKMultiMsg}
	testApp.IBCKeeper.ChannelKeeper.SetChannel(testApp.NewUncachedContext(false, tmproto.Header{}), icatypes.HostPortID, icaChannelID, channeltypes.Channel{
		State:   channeltypes.OPEN,
		Version: string(icatypes.ModuleCdc.MustMarshalJSON(&metadata)),
	})
}

// nonUTF8IndexWrapper encodes an IndexWrapper whose first type_id is invalid
// UTF-8. gogoproto keeps the last type_id ("INDX"); protobuf-go rejects it.
func nonUTF8IndexWrapper(inner []byte) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	b = protowire.AppendBytes(b, inner)
	b = protowire.AppendTag(b, 2, protowire.BytesType)
	b = protowire.AppendBytes(b, protowire.AppendVarint(nil, 12345))
	b = protowire.AppendTag(b, 3, protowire.BytesType)
	b = protowire.AppendBytes(b, []byte{0xff})
	b = protowire.AppendTag(b, 3, protowire.BytesType)
	return protowire.AppendBytes(b, []byte("INDX"))
}
