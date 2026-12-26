package readiness

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"time"

	storecache "cosmossdk.io/store/cache"
	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/fibre"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	"github.com/celestiaorg/celestia-app/v13/test/util/testfactory"
	fibretypes "github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	"github.com/celestiaorg/go-square/v4/share"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/crypto"
	"github.com/cometbft/cometbft/crypto/mldsa65"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	core "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	"golang.org/x/sync/errgroup"
)

const (
	benchValidators = 100
	benchQuorum     = benchValidators*2/3 + 1
)

// blockCheck is the PFF app processing time of a block under local Fibre load.
type blockCheck struct {
	Blocks    int     `json:"blocks"`
	Expected  int     `json:"expected_blocks"`
	P95       float64 `json:"p95_seconds"`
	Target    float64 `json:"target_seconds"`
	NoVerdict string  `json:"no_verdict,omitempty"` // why ok means nothing
	OK        bool    `json:"ok"`
}

// Blocks are executed once: a replay would hit the signature cache.
type consensusBench struct {
	app        *app.App
	blocks     [][][]byte
	lastCommit abci.CommitInfo
}

func newConsensusBench(ctx context.Context, blocks int, w workload) (*consensusBench, error) {
	// Model an equal-power set independently of the local store's stake.
	b := &consensusBench{blocks: make([][][]byte, blocks)}
	keys := slices.Clone(w.keys)
	// Certificate signatures are positional: at equal power, by address.
	slices.SortFunc(keys, func(x, y crypto.PrivKey) int { return bytes.Compare(x.PubKey().Address(), y.PubKey().Address()) })
	validators := make([]*core.Validator, benchValidators)
	for i, key := range keys {
		validators[i] = core.NewValidator(key.PubKey(), 1)
		b.lastCommit.Votes = append(b.lastCommit.Votes, abci.VoteInfo{
			Validator:   abci.Validator{Address: validators[i].Address, Power: 1},
			BlockIdFlag: cmtproto.BlockIDFlagCommit,
		})
	}
	valSet := core.NewValidatorSet(validators)

	names := testfactory.GenerateAccounts(w.pffsPerBlock)
	a := testutil.NewTestApp(baseapp.SetInterBlockCache(storecache.NewCommitKVStoreCacheManager(20_000)))
	genesis, kr := testutil.GenesisStateWithValidatorSet(a, valSet, names...)
	params := app.DefaultConsensusParams()
	if keys[0].Type() == mldsa65.KeyType {
		params.Validator.PubKeyTypes = append(params.Validator.PubKeyTypes, mldsa65.KeyType)
	}
	b.app = testutil.InitialiseTestAppWithGenesis(a, params, genesis)
	if _, err := a.FinalizeBlock(&abci.RequestFinalizeBlock{Time: time.Now(), Height: 1, NextValidatorsHash: valSet.Hash()}); err != nil {
		return nil, err
	}
	if _, err := a.Commit(); err != nil {
		return nil, err
	}

	quorum := keys[:benchQuorum]
	sdkCtx := a.NewUncachedContext(false, cmtproto.Header{ChainID: testutil.ChainID, Height: 1, Time: time.Now()})
	// The test genesis has no signing infos, which a block with votes needs.
	for _, v := range validators {
		addr := sdk.ConsAddress(v.Address)
		if err := a.SlashingKeeper.SetValidatorSigningInfo(sdkCtx, addr, slashingtypes.NewValidatorSigningInfo(addr, 1, 0, time.Unix(0, 0), false, 0)); err != nil {
			return nil, err
		}
	}
	escrow := sdk.NewInt64Coin(appconsts.BondDenom, 1_000_000_000)
	accounts := make([]*user.Account, len(names))
	for i, name := range names {
		addr := testfactory.GetAddress(kr, name)
		acc := a.AccountKeeper.GetAccount(sdkCtx, addr)
		accounts[i] = user.NewAccount(name, acc.GetAccountNumber(), acc.GetSequence())
		if err := a.BankKeeper.SendCoinsFromAccountToModule(sdkCtx, addr, fibretypes.ModuleName, sdk.NewCoins(escrow)); err != nil {
			return nil, err
		}
		a.FibreKeeper.SetEscrowAccount(sdkCtx, fibretypes.EscrowAccount{Signer: addr.String(), Balance: escrow, AvailableBalance: escrow})
	}
	// Shared by the goroutines below: each only writes its own account's sequence.
	signer, err := user.NewSigner(kr, a.GetTxConfig(), testutil.ChainID, accounts...)
	if err != nil {
		return nil, err
	}
	for i := range b.blocks {
		b.blocks[i] = make([][]byte, len(names))
	}
	g, ctx := errgroup.WithContext(ctx)
	for i, name := range names {
		g.Go(func() error {
			for j, block := range b.blocks {
				if err := ctx.Err(); err != nil {
					return err
				}
				// Block j is executed at height j+2; its promises are from the block before.
				tx, err := signedPayForFibre(signer, name, int64(j+1), quorum)
				if err != nil {
					return err
				}
				block[i] = tx
				_ = signer.IncrementSequence(name)
			}
			return nil
		})
	}
	return b, g.Wait()
}

func signedPayForFibre(signer *user.Signer, name string, height int64, quorum []crypto.PrivKey) ([]byte, error) {
	pubKey := signer.Account(name).PubKey().(*secp256k1.PubKey)
	commitment := make([]byte, share.FibreCommitmentSize)
	_, _ = rand.Read(commitment)
	msg := &fibretypes.MsgPayForFibre{
		Signer: sdk.AccAddress(pubKey.Address()).String(),
		PaymentPromise: fibretypes.PaymentPromise{
			ChainId:           testutil.ChainID,
			Height:            height,
			Namespace:         share.MustNewV0Namespace(bytes.Repeat([]byte{1}, share.NamespaceVersionZeroIDSize)).Bytes(),
			BlobSize:          100,
			BlobVersion:       fibretypes.BlobVersionZero,
			Commitment:        commitment,
			CreationTimestamp: time.Now().Truncate(time.Second),
			SignerPublicKey:   *pubKey,
		},
	}
	var pp fibre.PaymentPromise
	if err := pp.FromProto(&msg.PaymentPromise); err != nil {
		return nil, err
	}
	signBytes, err := pp.SignBytes()
	if err != nil {
		return nil, err
	}
	if msg.PaymentPromise.Signature, _, err = signer.Keyring().Sign(name, signBytes, signing.SignMode_SIGN_MODE_DIRECT); err != nil {
		return nil, err
	}
	// As the client sends it: an entry per validator, empty for those absent.
	msg.ValidatorSignatures = make([][]byte, benchValidators)
	for i, key := range quorum {
		msg.ValidatorSignatures[i], err = key.Sign(signBytes)
		if err != nil {
			return nil, err
		}
	}
	gas := uint64(1_000_000)
	if quorum[0].Type() == mldsa65.KeyType {
		// Account for the larger signed transaction in the SDK byte gas charge.
		gas = 3_000_000
	}
	tx, _, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimit(gas), user.SetFee(gas/250))
	return tx, err
}

// run executes one prepared block in each block-interval slot from now. A slot
// that an earlier block ran through is skipped, so a stall shows as missing blocks.
func (b *consensusBench) run(ctx context.Context, c *blockCheck) (err error) {
	interval, start, n := blockInterval(), time.Now(), len(b.blocks)
	var times []float64
	defer func() {
		if err != nil {
			c.NoVerdict = "unfinished"
		}
		c.Blocks, c.Expected = len(times), n
		if len(times) > 0 {
			slices.Sort(times)
			c.P95 = times[(len(times)*95+99)/100-1]
		}
	}()
	for k := range n {
		slot := start.Add(time.Duration(k) * interval)
		if time.Now().After(slot.Add(interval)) {
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Until(slot)):
		}
		took, err := b.execute(b.blocks[0])
		if err != nil {
			return fmt.Errorf("consensus block: %w", err)
		}
		b.blocks[0], b.blocks = nil, b.blocks[1:]
		if time.Since(start) > time.Duration(n)*interval {
			break
		}
		times = append(times, took.Seconds())
	}
	return nil
}

func (b *consensusBench) execute(txs [][]byte) (time.Duration, error) {
	height, now := b.app.LastBlockHeight()+1, time.Now()
	finalize := testutil.WithBlockHash(&abci.RequestFinalizeBlock{Txs: txs, Height: height, Time: now, DecidedLastCommit: b.lastCommit})

	start := time.Now()
	prepared, err := b.app.PrepareProposal(&abci.RequestPrepareProposal{
		Txs: txs, Height: height, Time: now, MaxTxBytes: core.MaxDataBytes(appconsts.BlockMaxBytes, 0, benchValidators),
	})
	if err != nil {
		return 0, err
	}
	if len(prepared.Txs) != len(txs) {
		return 0, fmt.Errorf("PrepareProposal kept %d of %d transactions", len(prepared.Txs), len(txs))
	}
	processed, err := b.app.ProcessProposal(&abci.RequestProcessProposal{
		Txs: prepared.Txs, Height: height, Time: now, Hash: finalize.Hash, ProposedLastCommit: b.lastCommit,
		DataRootHash: prepared.DataRootHash, SquareSize: prepared.SquareSize,
	})
	if err != nil {
		return 0, err
	}
	if processed.Status != abci.ResponseProcessProposal_ACCEPT {
		return 0, fmt.Errorf("ProcessProposal rejected the block")
	}
	finalized, err := b.app.FinalizeBlock(finalize)
	if err != nil {
		return 0, err
	}
	if _, err := b.app.Commit(); err != nil {
		return 0, err
	}
	took := time.Since(start)
	for _, res := range finalized.TxResults {
		if res.Code != abci.CodeTypeOK {
			return 0, fmt.Errorf("transaction failed: %s", res.Log)
		}
	}
	return took, nil
}
