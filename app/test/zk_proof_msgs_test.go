//go:build !benchmarks

package app_test

import (
	"os"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v11/app"
	"github.com/celestiaorg/celestia-app/v11/app/encoding"
	apperr "github.com/celestiaorg/celestia-app/v11/app/errors"
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v11/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v11/test/util"
	"github.com/celestiaorg/celestia-app/v11/test/util/testfactory"
	"github.com/celestiaorg/celestia-app/v11/test/util/testnode"
	fibretypes "github.com/celestiaorg/celestia-app/v11/x/fibre/types"
	zkismtypes "github.com/celestiaorg/celestia-app/v11/x/zkism/types"
	"github.com/celestiaorg/go-square/v4"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// TestZKProofMessageLimit checks that MaxZKProofMessages limits the mempool and
// the proposals this node builds, while blocks above the limit stay valid.
func TestZKProofMessageLimit(t *testing.T) {
	const limit = appconsts.MaxZKProofMessages

	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(limit + 2)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	infos := queryAccountInfo(testApp, accounts, kr)
	vkey, err := os.ReadFile("../../x/zkism/internal/testdata/groth16_vk.bin")
	require.NoError(t, err)

	createISMs := func(creator sdk.AccAddress, count int) []sdk.Msg {
		msgs := make([]sdk.Msg, count)
		for i := range msgs {
			msgs[i] = &zkismtypes.MsgCreateInterchainSecurityModule{
				Creator:             creator.String(),
				State:               make([]byte, 32),
				MerkleTreeAddress:   make([]byte, 32),
				Groth16Vkey:         vkey,
				StateTransitionVkey: make([]byte, 32),
				StateMembershipVkey: make([]byte, 32),
			}
		}
		return msgs
	}
	addr := func(i int) sdk.AccAddress { return testfactory.GetAddress(kr, accounts[i]) }
	createTx := func(i int, gas uint64, msgs ...sdk.Msg) []byte {
		s, err := user.NewSigner(kr, enc.TxConfig, testutil.ChainID, user.NewAccount(accounts[i], infos[i].AccountNum, infos[i].Sequence))
		require.NoError(t, err)
		tx, _, err := s.CreateTx(msgs, user.SetGasLimitAndGasPrice(gas, appconsts.DefaultMinGasPrice))
		require.NoError(t, err)
		return tx
	}

	// Each of the first limit+1 accounts sends one zkism message and the last
	// one sends an unrelated message.
	zkTxs := make([][]byte, limit+1)
	for i := range zkTxs {
		zkTxs[i] = createTx(i, 1e6, createISMs(addr(i), 1)...)
	}
	last := limit + 1
	sendTx := createTx(last, 1e6, banktypes.NewMsgSend(addr(last), testnode.RandomAddress().(sdk.AccAddress), sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 10))))

	t.Run("CheckTx", func(t *testing.T) {
		const gas = 20e6
		wrap := func(grantee sdk.AccAddress, msgs []sdk.Msg) sdk.Msg {
			exec := authz.NewMsgExec(grantee, msgs)
			return &exec
		}
		over := apperr.ErrTxExceedsMaxZKProofMessages.ABCICode()
		for _, tc := range []struct {
			name string
			tx   []byte
			want uint32
		}{
			{"accept direct messages at the limit", createTx(0, gas, createISMs(addr(0), limit)...), abci.CodeTypeOK},
			{"accept MsgExec at the limit", createTx(1, gas, wrap(addr(1), createISMs(addr(1), limit))), abci.CodeTypeOK},
			{"reject direct messages over the limit", createTx(2, gas, createISMs(addr(2), limit+1)...), over},
			{"reject MsgExec over the limit", createTx(2, gas, wrap(addr(2), createISMs(addr(2), limit+1))), over},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resp, err := testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: tc.tx})
				require.NoError(t, err)
				require.Equal(t, tc.want, resp.Code, resp.Log)
			})
		}
		t.Run("reject on recheck", func(t *testing.T) {
			tx := createTx(2, gas, createISMs(addr(2), limit+1)...)
			resp, err := testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_Recheck, Tx: tx})
			require.NoError(t, err)
			require.Equal(t, over, resp.Code, resp.Log)
		})
	})

	t.Run("PrepareProposal stops at the limit and keeps other txs", func(t *testing.T) {
		resp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
			Txs:    append(append([][]byte{}, zkTxs...), sendTx),
			Height: testApp.LastBlockHeight() + 1,
			Time:   time.Now(),
		})
		require.NoError(t, err)
		require.Equal(t, append(append([][]byte{}, zkTxs[:limit]...), sendTx), resp.Txs)
	})

	t.Run("ProcessProposal accepts a block over the limit", func(t *testing.T) {
		classifiedTxs, err := fibretypes.ClassifyTxs(zkTxs)
		require.NoError(t, err)
		dataSquare, err := square.Construct(classifiedTxs, appconsts.SquareSizeUpperBound, appconsts.SubtreeRootThreshold)
		require.NoError(t, err)
		squareSize, err := dataSquare.Size()
		require.NoError(t, err)

		resp, err := testApp.ProcessProposal(&abci.RequestProcessProposal{
			Height:       testApp.LastBlockHeight() + 1,
			Time:         time.Now(),
			Txs:          zkTxs,
			DataRootHash: calculateNewDataHash(t, zkTxs),
			SquareSize:   uint64(squareSize),
		})
		require.NoError(t, err)
		require.Equal(t, abci.ResponseProcessProposal_ACCEPT, resp.Status)
	})
}
