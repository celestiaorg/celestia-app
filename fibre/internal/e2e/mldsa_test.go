package e2e_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v13/fibre"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/pkg/user"
	"github.com/celestiaorg/celestia-app/v13/test/util/genesis"
	"github.com/celestiaorg/celestia-app/v13/test/util/testnode"
	fibretypes "github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	valtypes "github.com/celestiaorg/celestia-app/v13/x/valaddr/types"
	"github.com/celestiaorg/go-square/v4/share"
	"github.com/cometbft/cometbft/crypto"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/cometbft/cometbft/crypto/mldsa65"
	"github.com/cometbft/cometbft/p2p"
	"github.com/cometbft/cometbft/privval"
	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
)

// Settle a mixed certificate after its Ed25519 signer has rotated, then
// use the same Fibre client and registered endpoints on the all-ML-DSA set.
func TestMLDSAFibreNetwork(t *testing.T) {
	if testing.Short() {
		t.Skip("starts four validators and a standby")
	}
	const validators = 4
	const rotating = validators - 1
	params := testnode.DefaultConsensusParams()
	params.Validator.PubKeyTypes = []string{ed25519.KeyType, mldsa65.KeyType}
	g := genesis.NewDefaultGenesis().WithConsensusParams(params)
	g.WithKeyringAccounts(genesis.NewKeyringAccounts(genesis.DefaultInitialBalance, fibre.DefaultKeyName)...)

	for i := range validators {
		val := genesis.NewDefaultValidator(fmt.Sprintf("val%d", i))
		if i != rotating {
			key, err := mldsa65.GenPrivKey()
			require.NoError(t, err)
			val.ConsensusKey = key
		} else {
			// Give the rotating validator over a third of the voting power so
			// both consensus and Fibre quorums require it before and after rotation.
			val.Stake = val.InitialTokens * 4 / 5
		}
		require.NoError(t, g.NewValidator(val))
	}

	newKey, err := mldsa65.GenPrivKey()
	require.NoError(t, err)
	cctx, grpcAddr, configs := startRotationNodes(t, g, newKey)
	ctx := cctx.GoContext()
	var servers [validators]*fibre.Server
	var rotatingOperator *user.TxClient
	for i, val := range g.Validators() {
		servers[i] = startRotationProvider(t, ctx, grpcAddr, configs[i], "127.0.0.1:0")
		t.Cleanup(func() {
			if servers[i] != nil {
				require.NoError(t, servers[i].Stop(ctx))
			}
		})
		operator, err := user.SetupTxClient(ctx, cctx.Keyring, cctx.GRPCClient, g.EncodingConfig(), user.WithDefaultAccount(val.Name))
		require.NoError(t, err)
		if i == rotating {
			rotatingOperator = operator
		}
		msg := &valtypes.MsgSetFibreProviderInfo{
			Signer: sdk.ValAddress(operator.DefaultAddress()).String(),
			Host:   servers[i].ListenAddress(),
		}
		resp, err := operator.SubmitTx(ctx, []sdk.Msg{msg}, user.SetGasLimit(200_000), user.SetFee(5_000))
		require.NoError(t, err)
		require.Zero(t, resp.Code)
	}
	tx, err := user.SetupTxClient(ctx, cctx.Keyring, cctx.GRPCClient, g.EncodingConfig(), user.WithDefaultAccount(fibre.DefaultKeyName))
	require.NoError(t, err)
	fundEscrow(t, cctx, tx, sdk.NewInt64Coin(appconsts.BondDenom, 50_000_000))
	require.NoError(t, cctx.WaitForNextBlock())

	cfg := fibre.DefaultClientConfig()
	cfg.StateAddress = grpcAddr
	cfg.ForceTLS = true // Exercise consensus-key endorsement of the TLS identity on every connection.
	client, err := fibre.NewClient(cctx.Keyring, cfg)
	require.NoError(t, err)
	require.NoError(t, client.Start(ctx))
	t.Cleanup(func() { require.NoError(t, client.Stop(ctx)) })
	ns := share.MustNewV0Namespace([]byte{0xbe, 0xef})
	oldBlob, err := fibre.NewBlob([]byte("before rotation"), fibre.DefaultBlobConfigV0())
	require.NoError(t, err)
	defer oldBlob.Free()
	signed, err := client.Upload(ctx, ns, oldBlob, fibre.WithAwaitAllSignatures())
	require.NoError(t, err)
	require.Len(t, signed.ValidatorSignatures, validators)
	require.Len(t, signed.ValidatorSignatures[0], ed25519.SignatureSize)
	for _, sig := range signed.ValidatorSignatures[1:] {
		require.Len(t, sig, mldsa65.SignatureSize)
	}

	newPub, err := cryptocodec.FromCmtPubKeyInterface(newKey.PubKey())
	require.NoError(t, err)
	rotate, err := stakingtypes.NewMsgRotateConsPubKey(sdk.ValAddress(rotatingOperator.DefaultAddress()).String(), newPub)
	require.NoError(t, err)
	rotation, err := rotatingOperator.SubmitTx(ctx, []sdk.Msg{rotate}, user.SetGasLimit(500_000), user.SetFee(50_000))
	require.NoError(t, err)
	require.Zero(t, rotation.Code)
	require.Less(t, signed.Height, uint64(rotation.Height))
	// Comet applies the new key at H+2. Leave one more block for the
	// historical set lookup, which uses the height before the promise.
	_, err = cctx.WaitForHeightWithTimeout(rotation.Height+3, 45*time.Second)
	require.NoError(t, err)

	oldPromise, err := signed.ToProto()
	require.NoError(t, err)
	settle := &fibretypes.MsgPayForFibre{
		Signer:              tx.DefaultAddress().String(),
		PaymentPromise:      *oldPromise,
		ValidatorSignatures: signed.ValidatorSignatures,
	}
	settled, err := tx.SubmitTx(ctx, []sdk.Msg{settle})
	require.NoError(t, err)
	require.Zero(t, settled.Code)
	require.Greater(t, settled.Height, rotation.Height+2)

	// Keep the registered host. The staking hook must move its provider
	// record to the new consensus address.
	host := servers[rotating].ListenAddress()
	require.NoError(t, servers[rotating].Stop(ctx))
	servers[rotating] = nil
	servers[rotating] = startRotationProvider(t, ctx, grpcAddr, configs[validators], host)

	data := make([]byte, 4096)
	_, err = rand.Read(data)
	require.NoError(t, err)
	result, err := fibre.Put(ctx, client, tx, ns, data)
	require.NoError(t, err)
	require.Len(t, result.ValidatorSignatures, validators)
	require.Len(t, result.ValidatorSignatures[0], mldsa65.SignatureSize)
	count := 0
	for _, sig := range result.ValidatorSignatures {
		if len(sig) > 0 {
			require.Len(t, sig, mldsa65.SignatureSize)
			count++
		}
	}
	require.GreaterOrEqual(t, count, 3)
	included, err := cctx.WaitForTx(result.TxHash, 5)
	require.NoError(t, err)
	require.Zero(t, included.TxResult.Code)
	require.Equal(t, result.Height, uint64(included.Height))
	got, err := client.Download(ctx, result.BlobID, fibre.WithHeight(result.Height))
	require.NoError(t, err)
	defer got.Free()
	require.Equal(t, data, got.Data())
	t.Logf("PFF %s included at height %d with %d ML-DSA-65 signatures, retrieved %d bytes", result.TxHash, result.Height, count, len(data))
}

// Share the first node's app gRPC endpoint. Each provider signs through its
// own Comet node. The last config belongs to the standby.
func startRotationNodes(t *testing.T, g *genesis.Genesis, newKey crypto.PrivKey) (testnode.Context, string, []*testnode.Config) {
	t.Helper()
	vals := g.Validators()
	configs := make([]*testnode.Config, len(vals)+1)
	for i := range configs {
		cfg := testnode.DefaultConfig().WithGenesis(g)
		cfg.TmConfig.P2P.AllowDuplicateIP = true
		cfg.TmConfig.P2P.AddrBookStrict = false
		configs[i] = cfg
	}
	cctx, _, grpcAddr := testnode.NewNetwork(t, configs[0])
	peers := make([]string, 0, len(vals))
	for i := 1; i < len(configs); i++ {
		cfg := configs[i]
		id := p2p.PubKeyToID(vals[i-1].NetworkKey.PubKey())
		addr := strings.TrimPrefix(configs[i-1].TmConfig.P2P.ListenAddress, "tcp://")
		peers = append(peers, fmt.Sprintf("%s@%s", id, addr))
		cfg.TmConfig.P2P.PersistentPeers = strings.Join(peers, ",")
		dir := t.TempDir()
		require.NoError(t, genesis.InitFiles(dir, cfg.TmConfig, cfg.AppConfig, g, min(i, len(vals)-1)))
		if i == len(vals) {
			// The standby starts with the same genesis and its own unique
			// consensus and P2P keys, before the rotation takes effect.
			tm := cfg.TmConfig
			privval.NewFilePV(newKey, tm.PrivValidatorKeyFile(), tm.PrivValidatorStateFile()).Save()
			nodeKey := &p2p.NodeKey{PrivKey: ed25519.GenPrivKey()}
			require.NoError(t, nodeKey.SaveAs(tm.NodeKeyFile()))
		}
		n, _, err := testnode.NewCometNode(dir, &cfg.UniversalTestingConfig)
		require.NoError(t, err)
		require.NoError(t, n.Start())
		t.Cleanup(func() {
			require.NoError(t, n.Stop())
			n.Wait()
		})
	}
	_, err := cctx.WaitForHeightWithTimeout(2, 45*time.Second)
	require.NoError(t, err)
	return cctx, grpcAddr, configs
}

func startRotationProvider(t *testing.T, ctx context.Context, grpcAddr string, node *testnode.Config, addr string) *fibre.Server {
	t.Helper()
	cfg := fibre.DefaultServerConfig()
	cfg.AppGRPCAddress = grpcAddr
	cfg.Health.CheckInterval = "1s"
	cfg.SignerGRPCAddress = node.TmConfig.PrivValidatorGRPCListenAddr
	cfg.ServerListenAddress = addr
	cfg.StoreFn = func(_ context.Context, scfg fibre.StoreConfig) (*fibre.Store, error) {
		return fibre.NewMemoryStore(scfg), nil
	}
	srv, err := fibre.NewServer(cfg)
	require.NoError(t, err)
	require.NoError(t, srv.Start(ctx))
	return srv
}
