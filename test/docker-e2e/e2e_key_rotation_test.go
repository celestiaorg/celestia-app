package docker_e2e

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v13/pkg/user"
	"github.com/celestiaorg/tastora/framework/docker/cosmos"
	"github.com/celestiaorg/tastora/framework/testutil/config"
	tastoratypes "github.com/celestiaorg/tastora/framework/types"
	"github.com/cometbft/cometbft/crypto/mldsa65"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/privval"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	rpcclient "github.com/cometbft/cometbft/rpc/client"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	servercfg "github.com/cosmos/cosmos-sdk/server/config"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	consensustypes "github.com/cosmos/cosmos-sdk/x/consensus/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"celestiaorg/celestia-app/test/docker-e2e/dockerchain"
	"celestiaorg/celestia-app/test/docker-e2e/internal"
)

// TestConsKeyRotationStandbyHandover follows the operator procedure for moving
// a validator to an ML-DSA-65 consensus key. Governance adds ML-DSA-65 to the
// key allowlist, then a synced standby node holding the new key takes over
// signing at H+2 after a rotation at H, and the original node is stopped.
func (s *CelestiaTestSuite) TestConsKeyRotationStandbyHandover() {
	t := s.T()
	if testing.Short() {
		t.Skip("skipping key rotation test in short mode")
	}
	ctx := context.Background()

	cfg := dockerchain.DefaultConfig(s.client, s.network)
	cfg.Genesis = cfg.Genesis.WithModifiers(fastGov(exportCodec()))
	chain, err := dockerchain.NewCelestiaChainBuilder(t, cfg).Build(ctx)
	s.Require().NoError(err)
	s.Require().NoError(chain.Start(ctx))
	t.Cleanup(func() {
		if err := chain.Remove(ctx); err != nil {
			t.Logf("Error removing chain: %v", err)
		}
	})

	// The three validators have equal power, so the chain halts unless the
	// rotated validator keeps signing.
	original, peer := chain.Validators[0], chain.Validators[1]
	rpc, err := peer.GetRPCClient()
	s.Require().NoError(err)
	txClient, err := dockerchain.SetupTxClient(ctx, peer, cfg)
	s.Require().NoError(err)

	records, err := cfg.Genesis.Keyring().List()
	s.Require().NoError(err)
	operator, err := records[0].GetAddress()
	s.Require().NoError(err)
	genesisVal, ok := cfg.Genesis.Validator(0)
	s.Require().True(ok)
	oldAddr := genesisVal.PrivateKey().Address

	newKey := s.addMlDsaStandby(ctx, chain, rpc)
	newAddr := newKey.PubKey().Address()

	newPub, err := cryptocodec.FromCmtPubKeyInterface(newKey.PubKey())
	s.Require().NoError(err)
	rotate, err := stakingtypes.NewMsgRotateConsPubKey(sdk.ValAddress(operator).String(), newPub)
	s.Require().NoError(err)
	opts := []user.TxOption{user.SetGasLimit(500_000), user.SetFee(50_000)}

	_, err = txClient.SubmitTx(ctx, []sdk.Msg{rotate}, opts...)
	s.Require().ErrorContains(err, stakingtypes.ErrValidatorPubKeyTypeNotSupported.Error(), "rotation to ML-DSA-65 accepted before governance enabled it")

	s.enableMlDsa(ctx, txClient, peer, operator)

	resp, err := txClient.SubmitTx(ctx, []sdk.Msg{rotate}, opts...)
	s.Require().NoError(err, "rotation failed")
	h := resp.Height
	t.Logf("MsgRotateConsPubKey included at height %d", h)
	s.waitForHeight(ctx, cosmos.ChainNodes{peer}, h+7)

	s.Require().True(s.inValidatorSet(ctx, rpc, h+1, oldAddr), "old key left the set before H+2")
	s.Require().False(s.inValidatorSet(ctx, rpc, h+1, newAddr), "new key joined the set before H+2")
	s.Require().False(s.inValidatorSet(ctx, rpc, h+2, oldAddr), "old key still in the set at H+2")
	s.Require().True(s.inValidatorSet(ctx, rpc, h+2, newAddr), "new key not in the set at H+2")
	s.requireSigned(ctx, rpc, h-2, h+1, oldAddr)
	s.requireSigned(ctx, rpc, h+2, h+6, newAddr)

	s.Require().NoError(original.Stop(ctx))
	stopped, err := s.GetLatestBlockHeight(ctx, rpc)
	s.Require().NoError(err)
	s.waitForHeight(ctx, cosmos.ChainNodes{peer}, stopped+9)
	s.requireSigned(ctx, rpc, stopped+1, stopped+8, newAddr)
}

// addMlDsaStandby starts a full node holding a new ML-DSA-65 consensus key and
// waits until it has caught up with rpc, so it can sign from the first block
// after a rotation to that key.
func (s *CelestiaTestSuite) addMlDsaStandby(ctx context.Context, chain *cosmos.Chain, rpc rpcclient.Client) mldsa65.PrivKey {
	newKey, err := mldsa65.GenPrivKey()
	s.Require().NoError(err)
	pvKey, err := cmtjson.MarshalIndent(privval.NewFilePV(newKey, "", "").Key, "", "  ")
	s.Require().NoError(err)
	s.Require().NoError(chain.AddNode(ctx, cosmos.NewChainNodeConfigBuilder().
		WithNodeType(tastoratypes.NodeTypeConsensusFull).
		WithPostInit(func(ctx context.Context, node *cosmos.ChainNode) error {
			if err := node.WriteFile(ctx, "config/priv_validator_key.json", pvKey); err != nil {
				return err
			}
			// Tastora enables REST, which requires the Cosmos SDK gRPC server.
			return config.Modify(ctx, node, "config/app.toml", func(cfg *servercfg.Config) {
				cfg.GRPC.Enable = true
			})
		}).
		Build()))
	nodes := chain.GetNodes()
	standbyRPC, err := nodes[len(nodes)-1].GetRPCClient()
	s.Require().NoError(err)
	height, err := s.GetLatestBlockHeight(ctx, rpc)
	s.Require().NoError(err)
	s.Require().NoError(s.WaitForSync(ctx, standbyRPC, 3*time.Minute, func(info coretypes.SyncInfo) bool {
		return !info.CatchingUp && info.LatestBlockHeight >= height
	}), "standby did not sync")
	return newKey
}

// enableMlDsa passes a governance proposal that adds ML-DSA-65 to the
// validator key allowlist, keeping the other consensus params.
func (s *CelestiaTestSuite) enableMlDsa(ctx context.Context, txClient *user.TxClient, node *cosmos.ChainNode, proposer sdk.AccAddress) {
	current, err := consensustypes.NewQueryClient(node.GrpcConn).Params(ctx, &consensustypes.QueryParamsRequest{})
	s.Require().NoError(err)
	update := &consensustypes.MsgUpdateParams{
		Authority: authtypes.NewModuleAddress(govtypes.ModuleName).String(),
		Block:     current.Params.Block,
		Evidence:  current.Params.Evidence,
		Validator: &cmtproto.ValidatorParams{PubKeyTypes: []string{cmttypes.ABCIPubKeyTypeEd25519, cmttypes.ABCIPubKeyTypeMlDsa65}},
		Abci:      current.Params.Abci,
	}
	deposit := sdk.NewCoins(sdk.NewInt64Coin("utia", 1))
	submit, err := govv1.NewMsgSubmitProposal([]sdk.Msg{update}, deposit, proposer.String(), "", "Enable ML-DSA-65", "Allow ML-DSA-65 validator consensus keys.", false)
	s.Require().NoError(err)
	_, err = txClient.SubmitTx(ctx, []sdk.Msg{submit}, user.SetGasLimit(500_000), user.SetFee(50_000))
	s.Require().NoError(err, "failed to submit the proposal")

	gov := govv1.NewQueryClient(node.GrpcConn)
	proposals, err := gov.Proposals(ctx, &govv1.QueryProposalsRequest{})
	s.Require().NoError(err)
	s.Require().NotEmpty(proposals.Proposals)
	id := proposals.Proposals[len(proposals.Proposals)-1].Id
	// fastGov's quorum is tiny, so the proposer's vote alone passes it.
	_, err = txClient.SubmitTx(ctx, []sdk.Msg{govv1.NewMsgVote(proposer, id, govv1.OptionYes, "")}, user.SetGasLimit(200_000), user.SetFee(5_000))
	s.Require().NoError(err, "failed to vote")

	s.Require().NoError(internal.WaitFor(ctx, 2*time.Minute, 2*time.Second, func(ctx context.Context) (bool, error) {
		p, err := gov.Proposal(ctx, &govv1.QueryProposalRequest{ProposalId: id})
		if err != nil {
			return false, nil
		}
		s.Require().NotContains([]govv1.ProposalStatus{govv1.StatusRejected, govv1.StatusFailed}, p.Proposal.Status, p.Proposal.FailedReason)
		return p.Proposal.Status == govv1.StatusPassed, nil
	}), "proposal did not pass")
}

func (s *CelestiaTestSuite) inValidatorSet(ctx context.Context, rpc rpcclient.Client, height int64, addr []byte) bool {
	vals, err := rpc.Validators(ctx, &height, nil, nil)
	s.Require().NoError(err)
	for _, v := range vals.Validators {
		if bytes.Equal(v.Address, addr) {
			return true
		}
	}
	return false
}

// requireSigned checks that addr's precommit is in the commit of every height
// from first to last.
func (s *CelestiaTestSuite) requireSigned(ctx context.Context, rpc rpcclient.Client, first, last int64, addr []byte) {
	for h := first; h <= last; h++ {
		commit, err := rpc.Commit(ctx, &h)
		s.Require().NoError(err)
		signed := false
		for _, sig := range commit.Commit.Signatures {
			if bytes.Equal(sig.ValidatorAddress, addr) && sig.BlockIDFlag == cmttypes.BlockIDFlagCommit {
				signed = true
			}
		}
		s.Require().True(signed, "%X did not sign height %d", addr, h)
	}
}
