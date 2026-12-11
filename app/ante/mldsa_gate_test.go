package ante

import (
	"context"
	"testing"

	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/codec"
	codectestutil "github.com/cosmos/cosmos-sdk/codec/testutil"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	"github.com/cosmos/cosmos-sdk/crypto/keys/mldsa65"
	"github.com/cosmos/cosmos-sdk/crypto/keys/multisig"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	moduletestutil "github.com/cosmos/cosmos-sdk/types/module/testutil"
	"github.com/cosmos/cosmos-sdk/x/auth/ante"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	authzmodule "github.com/cosmos/cosmos-sdk/x/authz/module"
	"github.com/cosmos/cosmos-sdk/x/bank"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// signerTx is a SigVerifiableTx that answers the methods MlDsaGateDecorator
// calls.
type signerTx struct {
	pubKeyTx
	signers    [][]byte
	msgs       []sdk.Msg
	feeGranter []byte
}

func (tx signerTx) GetSigners() ([][]byte, error) { return tx.signers, nil }
func (tx signerTx) GetMsgs() []sdk.Msg            { return tx.msgs }
func (tx signerTx) FeeGranter() []byte            { return tx.feeGranter }
func (tx signerTx) FeePayer() []byte              { return tx.signers[0] }
func (tx signerTx) GetGas() uint64                { return 0 }
func (tx signerTx) GetFee() sdk.Coins             { return nil }

// gateTestCodec resolves MsgExec inner-message signers with the app's address
// prefix.
func gateTestCodec() codec.Codec {
	opts := codectestutil.CodecOptions{
		AccAddressPrefix: sdk.GetConfig().GetBech32AccountAddrPrefix(),
		ValAddressPrefix: sdk.GetConfig().GetBech32ValidatorAddrPrefix(),
	}
	return moduletestutil.MakeTestEncodingConfigWithOpts(opts, bank.AppModuleBasic{}, authzmodule.AppModuleBasic{}).Codec
}

type fakeAccountKeeper struct {
	ante.AccountKeeper
	accounts map[string]sdk.AccountI
}

func (k fakeAccountKeeper) GetAccount(ctx context.Context, addr sdk.AccAddress) sdk.AccountI {
	sdk.UnwrapSDKContext(ctx).GasMeter().ConsumeGas(1000, "read account")
	return k.accounts[string(addr)]
}

type fakeMlDsaParams bool

func (p fakeMlDsaParams) IsMlDsa65Enabled(ctx sdk.Context) bool {
	ctx.GasMeter().ConsumeGas(1000, "read params")
	return bool(p)
}

func TestMlDsaGateDecorator(t *testing.T) {
	secp := secp256k1.GenPrivKey().PubKey()
	mlDsaPriv, err := mldsa65.GenPrivKey()
	require.NoError(t, err)
	mlDsa := mlDsaPriv.PubKey()
	hybrid := multisig.NewLegacyAminoPubKey(2, []cryptotypes.PubKey{secp, mlDsa})
	nestedHybrid := multisig.NewLegacyAminoPubKey(1, []cryptotypes.PubKey{ed25519.GenPrivKey().PubKey(), hybrid})
	classicMultisig := multisig.NewLegacyAminoPubKey(2, []cryptotypes.PubKey{secp, secp256k1.GenPrivKey().PubKey()})
	brokenMultisig := &multisig.LegacyAminoPubKey{Threshold: 1, PubKeys: []*codectypes.Any{nil, {}}}

	addr := sdk.AccAddress("signer______________")
	other := sdk.AccAddress("other_______________")
	accountWith := func(pk cryptotypes.PubKey) map[string]sdk.AccountI {
		acc := authtypes.NewBaseAccountWithAddress(addr)
		if pk != nil {
			require.NoError(t, acc.SetPubKey(pk))
		}
		return map[string]sdk.AccountI{string(addr): acc}
	}
	// execFrom is a MsgExec that other signs to send addr's funds under an
	// authz grant from addr.
	execFrom := func() []sdk.Msg {
		send := banktypes.NewMsgSend(addr, other, sdk.NewCoins(sdk.NewInt64Coin("utia", 1)))
		exec := authz.NewMsgExec(other, []sdk.Msg{send})
		return []sdk.Msg{&exec}
	}

	testCases := []struct {
		name       string
		enabled    bool
		signers    [][]byte
		pubKeys    []cryptotypes.PubKey
		accounts   map[string]sdk.AccountI
		msgs       []sdk.Msg
		feeGranter []byte
		wantErr    bool
	}{
		{name: "secp256k1", signers: [][]byte{addr}, pubKeys: []cryptotypes.PubKey{secp}},
		{name: "classic multisig", signers: [][]byte{addr}, pubKeys: []cryptotypes.PubKey{classicMultisig}},
		{name: "new account, key omitted", signers: [][]byte{addr}, pubKeys: []cryptotypes.PubKey{nil}},
		{name: "secp256k1 in account state", signers: [][]byte{addr}, pubKeys: []cryptotypes.PubKey{nil}, accounts: accountWith(secp)},
		{name: "broken multisig is left to PubKeySizeDecorator", signers: [][]byte{addr}, pubKeys: []cryptotypes.PubKey{brokenMultisig}},
		{name: "ml-dsa-65", signers: [][]byte{addr}, pubKeys: []cryptotypes.PubKey{mlDsa}, wantErr: true},
		{name: "hybrid", signers: [][]byte{addr}, pubKeys: []cryptotypes.PubKey{hybrid}, wantErr: true},
		{name: "nested hybrid", signers: [][]byte{addr}, pubKeys: []cryptotypes.PubKey{nestedHybrid}, wantErr: true},
		{name: "second signer ml-dsa-65", signers: [][]byte{other, addr}, pubKeys: []cryptotypes.PubKey{secp, mlDsa}, wantErr: true},
		{name: "ml-dsa-65 in account state, key omitted", signers: [][]byte{addr}, pubKeys: []cryptotypes.PubKey{nil}, accounts: accountWith(mlDsa), wantErr: true},
		{name: "hybrid in account state, secp256k1 in signer info", signers: [][]byte{addr}, pubKeys: []cryptotypes.PubKey{secp}, accounts: accountWith(hybrid), wantErr: true},
		{name: "authz grant from secp256k1 account", signers: [][]byte{other}, pubKeys: []cryptotypes.PubKey{secp}, accounts: accountWith(secp), msgs: execFrom()},
		{name: "fee grant from secp256k1 account", signers: [][]byte{other}, pubKeys: []cryptotypes.PubKey{secp}, accounts: accountWith(secp), feeGranter: addr},
		{name: "authz grant from ml-dsa-65 account", signers: [][]byte{other}, pubKeys: []cryptotypes.PubKey{secp}, accounts: accountWith(mlDsa), msgs: execFrom(), wantErr: true},
		{name: "authz grant from hybrid account", signers: [][]byte{other}, pubKeys: []cryptotypes.PubKey{secp}, accounts: accountWith(hybrid), msgs: execFrom(), wantErr: true},
		{name: "fee grant from ml-dsa-65 account", signers: [][]byte{other}, pubKeys: []cryptotypes.PubKey{secp}, accounts: accountWith(mlDsa), feeGranter: addr, wantErr: true},
		{name: "enabled: authz grant from ml-dsa-65 account", enabled: true, signers: [][]byte{other}, pubKeys: []cryptotypes.PubKey{secp}, accounts: accountWith(mlDsa), msgs: execFrom()},
		{name: "enabled: ml-dsa-65", enabled: true, signers: [][]byte{addr}, pubKeys: []cryptotypes.PubKey{mlDsa}},
		{name: "enabled: hybrid in account state", enabled: true, signers: [][]byte{addr}, pubKeys: []cryptotypes.PubKey{nil}, accounts: accountWith(hybrid)},
	}
	for _, tc := range testCases {
		for _, simulate := range []bool{false, true} {
			t.Run(tc.name, func(t *testing.T) {
				decorator := NewMlDsaGateDecorator(fakeAccountKeeper{accounts: tc.accounts}, fakeMlDsaParams(tc.enabled), gateTestCodec())
				tx := signerTx{pubKeyTx: pubKeyTx{pubKeys: tc.pubKeys}, signers: tc.signers, msgs: tc.msgs, feeGranter: tc.feeGranter}
				ctx := sdk.Context{}.WithGasMeter(storetypes.NewGasMeter(1_000_000))
				called := false
				next := func(ctx sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) {
					called = true
					return ctx, nil
				}

				var err error
				require.NotPanics(t, func() { _, err = decorator.AnteHandle(ctx, tx, simulate, next) })
				// The gate reads state without charging gas, so it does not
				// change the gas of any tx.
				require.Zero(t, ctx.GasMeter().GasConsumed())
				if tc.wantErr {
					require.ErrorIs(t, err, sdkerrors.ErrInvalidPubKey)
					require.False(t, called)
					return
				}
				require.NoError(t, err)
				require.True(t, called)
			})
		}
	}
}
