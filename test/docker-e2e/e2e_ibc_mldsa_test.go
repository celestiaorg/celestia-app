package docker_e2e

import (
	"context"
	"testing"

	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/app/encoding"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/pkg/user"
	"github.com/celestiaorg/celestia-app/v13/test/util/genesis"
	tastoracontainertypes "github.com/celestiaorg/tastora/framework/docker/container"
	"github.com/celestiaorg/tastora/framework/docker/cosmos"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	rpcclient "github.com/cometbft/cometbft/rpc/client"
	cmttypes "github.com/cometbft/cometbft/types"
	sdktx "github.com/cosmos/cosmos-sdk/client/tx"
	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	ibcexported "github.com/cosmos/ibc-go/v8/modules/core/exported"
	ibctm "github.com/cosmos/ibc-go/v8/modules/light-clients/07-tendermint"

	"celestiaorg/celestia-app/test/docker-e2e/dockerchain"
)

// mlDsaSimappImage is ibc-go v8.5.0's simd built against CometBFT v0.38.26,
// the first v0.38 release that decodes ML-DSA-65 validator keys. Stock v8.5.0
// (CometBFT v0.38.11) rejects a header carrying one with an unknown protobuf
// field.
var mlDsaSimappImage = tastoracontainertypes.NewImage("ghcr.io/damiannolan/ibc-go-simd", "v8.5.0-cometbft-v0.38.26", "0:0")

// TestIBCClientUpdateWithMlDsa65 checks that a counterparty whose
// CometBFT supports ML-DSA-65 keeps following Celestia after a validator
// rotates to an ML-DSA-65 consensus key. It builds MsgUpdateClient itself
// because Hermes does not support ML-DSA-65 validator sets yet.
func (s *IBCTestSuite) TestIBCClientUpdateWithMlDsa65() {
	t := s.T()
	if testing.Short() {
		t.Skip("skipping IBC ML-DSA-65 rotation test in short mode")
	}
	ctx := context.Background()

	t.Cleanup(func() { s.celestiaModifiers, s.simappImage = nil, nil })
	s.celestiaModifiers = []genesis.Modifier{fastGov(exportCodec())}
	s.simappImage = &mlDsaSimappImage
	s.setupIBCInfrastructure(appconsts.Version, false)

	// The three validators have equal power, so every commit from H+2 needs the
	// rotated validator's ML-DSA-65 signature to pass the 2/3 check.
	celestia := s.chainA
	peer := celestia.Validators[1]
	rpc, err := peer.GetRPCClient()
	s.Require().NoError(err)
	txClient, err := dockerchain.SetupTxClient(ctx, peer, s.celestiaCfg)
	s.Require().NoError(err)
	records, err := s.celestiaCfg.Genesis.Keyring().List()
	s.Require().NoError(err)
	operator, err := records[0].GetAddress()
	s.Require().NoError(err)

	// Control: the same update path with an Ed25519-only validator set.
	height, err := s.GetLatestBlockHeight(ctx, rpc)
	s.Require().NoError(err)
	s.updateCelestiaClient(ctx, rpc, height)

	newKey := s.addMlDsaStandby(ctx, celestia, rpc)
	s.enableMlDsa(ctx, txClient, peer, operator)
	newPub, err := cryptocodec.FromCmtPubKeyInterface(newKey.PubKey())
	s.Require().NoError(err)
	rotate, err := stakingtypes.NewMsgRotateConsPubKey(sdk.ValAddress(operator).String(), newPub)
	s.Require().NoError(err)
	resp, err := txClient.SubmitTx(ctx, []sdk.Msg{rotate}, user.SetGasLimit(500_000), user.SetFee(50_000))
	s.Require().NoError(err, "rotation failed")
	h := resp.Height
	s.waitForHeight(ctx, cosmos.ChainNodes{peer}, h+4)
	s.Require().True(s.inValidatorSet(ctx, rpc, h+3, newKey.PubKey().Address()), "ML-DSA-65 key not in the set at H+3")

	s.updateCelestiaClient(ctx, rpc, h+3)
}

// updateCelestiaClient updates simapp's client of Celestia to height, trusting
// the client's latest height as a relayer would, and checks that it advanced.
func (s *IBCTestSuite) updateCelestiaClient(ctx context.Context, rpc rpcclient.Client, height int64) {
	clientID, cs := s.celestiaClientOnSimapp(ctx)
	trusted := cs.LatestHeight
	commit, err := rpc.Commit(ctx, &height)
	s.Require().NoError(err)
	header := &ibctm.Header{
		SignedHeader:      commit.SignedHeader.ToProto(),
		ValidatorSet:      s.validatorSetProto(ctx, rpc, height),
		TrustedHeight:     trusted,
		TrustedValidators: s.validatorSetProto(ctx, rpc, int64(trusted.RevisionHeight)+1),
	}
	msg, err := clienttypes.NewMsgUpdateClient(clientID, header, s.chainB.GetFaucetWallet().GetFormattedAddress())
	s.Require().NoError(err)
	broadcaster := cosmos.NewBroadcaster(s.chainB)
	broadcaster.ConfigureFactoryOptions(func(factory sdktx.Factory) sdktx.Factory {
		return factory.WithGas(2_000_000)
	})
	resp, err := broadcaster.BroadcastMessages(ctx, s.chainB.GetFaucetWallet(), msg)
	s.Require().NoError(err, "MsgUpdateClient to height %d", height)
	s.Require().Zero(resp.Code, "MsgUpdateClient to height %d: %s", height, resp.RawLog)

	_, cs = s.celestiaClientOnSimapp(ctx)
	s.Require().Equal(uint64(height), cs.LatestHeight.GetRevisionHeight())
}

// celestiaClientOnSimapp returns the ID and state of simapp's client of Celestia.
func (s *IBCTestSuite) celestiaClientOnSimapp(ctx context.Context) (string, *ibctm.ClientState) {
	registry := encoding.MakeConfig(app.ModuleEncodingRegisters...).InterfaceRegistry
	res, err := clienttypes.NewQueryClient(s.chainB.GetNode().GrpcConn).ClientStates(ctx, &clienttypes.QueryClientStatesRequest{})
	s.Require().NoError(err)
	for _, identified := range res.ClientStates {
		var cs ibcexported.ClientState
		if err := registry.UnpackAny(identified.ClientState, &cs); err != nil {
			continue
		}
		if tm, ok := cs.(*ibctm.ClientState); ok && tm.ChainId == s.chainA.GetChainID() {
			return identified.ClientId, tm
		}
	}
	s.FailNow("no client of Celestia on simapp")
	return "", nil
}

func (s *IBCTestSuite) validatorSetProto(ctx context.Context, rpc rpcclient.Client, height int64) *cmtproto.ValidatorSet {
	perPage := 100
	vals, err := rpc.Validators(ctx, &height, nil, &perPage)
	s.Require().NoError(err)
	set, err := cmttypes.NewValidatorSet(vals.Validators).ToProto()
	s.Require().NoError(err)
	return set
}
