package ante

import (
	"context"
	"errors"
	"testing"

	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	signaltypes "github.com/celestiaorg/celestia-app/v12/x/signal/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	"github.com/cosmos/cosmos-sdk/crypto/keys/multisig"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256r1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// pqPubKey stands in for a post-quantum key type (for example ML-DSA) that
// this package does not know about.
type pqPubKey struct{ cryptotypes.PubKey }

func (pqPubKey) Address() cryptotypes.Address { return make([]byte, 20) }

// freezeTx is a SigVerifiableTx that answers only the methods
// ECDSAFreezeDecorator calls.
type freezeTx struct {
	authsigning.SigVerifiableTx
	msgs    []sdk.Msg
	signers [][]byte
	pubKeys []cryptotypes.PubKey
}

func (tx freezeTx) GetMsgs() []sdk.Msg                        { return tx.msgs }
func (tx freezeTx) GetSigners() ([][]byte, error)             { return tx.signers, nil }
func (tx freezeTx) GetPubKeys() ([]cryptotypes.PubKey, error) { return tx.pubKeys, nil }

// pubKeyAccount is an account whose key the auth codec cannot pack.
type pubKeyAccount struct {
	sdk.AccountI
	pk cryptotypes.PubKey
}

func (a pubKeyAccount) GetPubKey() cryptotypes.PubKey { return a.pk }

type fakeFreezeSwitch struct {
	disabled map[string]bool
	err      error
}

func (f fakeFreezeSwitch) IsAllowed(_ context.Context, typeURL string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return !f.disabled[typeURL], nil
}

type fakeAccountKeeper map[string]sdk.AccountI

func (f fakeAccountKeeper) GetAccount(_ context.Context, addr sdk.AccAddress) sdk.AccountI {
	return f[string(addr)]
}

func freezeCtx(appVersion uint64) sdk.Context {
	return sdk.Context{}.WithConsensusParams(cmtproto.ConsensusParams{
		Version: &cmtproto.VersionParams{App: appVersion},
	})
}

func TestIsECDSAOnly(t *testing.T) {
	k1 := secp256k1.GenPrivKey().PubKey()
	k1b := secp256k1.GenPrivKey().PubKey()
	r1Priv, err := secp256r1.GenPrivKey()
	require.NoError(t, err)
	r1 := r1Priv.PubKey()
	// ed25519 stands in for a non-ECDSA multisig member: the multisig codec
	// cannot hold an unknown key type.
	ed := ed25519.GenPrivKey().PubKey()

	tests := []struct {
		name string
		pk   cryptotypes.PubKey
		want bool
	}{
		{"nil", nil, false},
		{"secp256k1", k1, true},
		{"secp256r1", r1, true},
		{"ed25519", ed, false},
		{"unknown (post-quantum) key", pqPubKey{}, false},
		{"multisig of ECDSA keys", multisig.NewLegacyAminoPubKey(2, []cryptotypes.PubKey{k1, k1b}), true},
		{"2-of-2 hybrid multisig", multisig.NewLegacyAminoPubKey(2, []cryptotypes.PubKey{k1, ed}), false},
		{"1-of-2 hybrid multisig: ECDSA member signs alone", multisig.NewLegacyAminoPubKey(1, []cryptotypes.PubKey{k1, ed}), true},
		{"2-of-3 multisig with two ECDSA members", multisig.NewLegacyAminoPubKey(2, []cryptotypes.PubKey{k1, k1b, ed}), true},
		{
			"nested ECDSA multisig counts as one ECDSA member",
			multisig.NewLegacyAminoPubKey(2, []cryptotypes.PubKey{
				multisig.NewLegacyAminoPubKey(1, []cryptotypes.PubKey{k1, k1b}), ed,
			}),
			false,
		},
		{
			"nested ECDSA multisig meets threshold",
			multisig.NewLegacyAminoPubKey(1, []cryptotypes.PubKey{
				multisig.NewLegacyAminoPubKey(1, []cryptotypes.PubKey{k1, k1b}), ed,
			}),
			true,
		},
		{"nil multisig", (*multisig.LegacyAminoPubKey)(nil), false},
		{"multisig with nil member", &multisig.LegacyAminoPubKey{Threshold: 1, PubKeys: nil}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isECDSAOnly(tc.pk))
		})
	}
}

func TestECDSAFreezeDecorator(t *testing.T) {
	ecdsaPub := secp256k1.GenPrivKey().PubKey()
	ecdsaAddr := ecdsaPub.Address().Bytes()
	ed := ed25519.GenPrivKey().PubKey()
	hybridPub := multisig.NewLegacyAminoPubKey(2, []cryptotypes.PubKey{secp256k1.GenPrivKey().PubKey(), ed})
	hybridAddr := hybridPub.Address().Bytes()
	pqAddr := []byte("pq-signer-address-01")
	noKeyAddr := []byte("account-without-key1")

	accounts := fakeAccountKeeper{
		string(ecdsaAddr):  authtypes.NewBaseAccount(ecdsaAddr, ecdsaPub, 1, 0),
		string(hybridAddr): authtypes.NewBaseAccount(hybridAddr, hybridPub, 2, 0),
		string(pqAddr):     pubKeyAccount{AccountI: authtypes.NewBaseAccount(pqAddr, nil, 3, 0), pk: pqPubKey{}},
		string(noKeyAddr):  authtypes.NewBaseAccount(noKeyAddr, nil, 4, 0),
	}
	frozen := fakeFreezeSwitch{disabled: map[string]bool{ECDSAFreezeKey: true}}
	notFrozen := fakeFreezeSwitch{}
	send := &banktypes.MsgSend{}

	tests := []struct {
		name       string
		appVersion uint64
		freeze     fakeFreezeSwitch
		tx         freezeTx
		wantErr    error
	}{
		{
			name:       "freeze off: ECDSA signer passes",
			appVersion: appconsts.ECDSAFreezeAppVersion,
			freeze:     notFrozen,
			tx:         freezeTx{msgs: []sdk.Msg{send}, signers: [][]byte{ecdsaAddr}},
		},
		{
			name:       "freeze on before the activation version: ECDSA signer passes",
			appVersion: appconsts.ECDSAFreezeAppVersion - 1,
			freeze:     frozen,
			tx:         freezeTx{msgs: []sdk.Msg{send}, signers: [][]byte{ecdsaAddr}},
		},
		{
			name:       "freeze on: ECDSA signer rejected",
			appVersion: appconsts.ECDSAFreezeAppVersion,
			freeze:     frozen,
			tx:         freezeTx{msgs: []sdk.Msg{send}, signers: [][]byte{ecdsaAddr}},
			wantErr:    sdkerrors.ErrUnauthorized,
		},
		{
			name:       "freeze on: ECDSA signer rejected after the activation version",
			appVersion: appconsts.ECDSAFreezeAppVersion + 1,
			freeze:     frozen,
			tx:         freezeTx{msgs: []sdk.Msg{send}, signers: [][]byte{ecdsaAddr}},
			wantErr:    sdkerrors.ErrUnauthorized,
		},
		{
			name:       "freeze on: hybrid multisig signer passes",
			appVersion: appconsts.ECDSAFreezeAppVersion,
			freeze:     frozen,
			tx:         freezeTx{msgs: []sdk.Msg{send}, signers: [][]byte{hybridAddr}},
		},
		{
			name:       "freeze on: post-quantum signer passes",
			appVersion: appconsts.ECDSAFreezeAppVersion,
			freeze:     frozen,
			tx:         freezeTx{msgs: []sdk.Msg{send}, signers: [][]byte{pqAddr}},
		},
		{
			name:       "freeze on: post-quantum signer with an ECDSA co-signer rejected",
			appVersion: appconsts.ECDSAFreezeAppVersion,
			freeze:     frozen,
			tx:         freezeTx{msgs: []sdk.Msg{send, send}, signers: [][]byte{pqAddr, ecdsaAddr}},
			wantErr:    sdkerrors.ErrUnauthorized,
		},
		{
			name:       "freeze on: post-quantum grantee executing for an ECDSA granter passes",
			appVersion: appconsts.ECDSAFreezeAppVersion,
			freeze:     frozen,
			tx:         freezeTx{msgs: []sdk.Msg{&authz.MsgExec{}}, signers: [][]byte{pqAddr}},
		},
		{
			name:       "freeze on: ECDSA signer of x/signal messages rejected",
			appVersion: appconsts.ECDSAFreezeAppVersion,
			freeze:     frozen,
			tx: freezeTx{
				msgs:    []sdk.Msg{&signaltypes.MsgSignalVersion{}, &signaltypes.MsgTryUpgrade{}},
				signers: [][]byte{ecdsaAddr},
			},
			wantErr: sdkerrors.ErrUnauthorized,
		},
		{
			name:       "freeze on: account without a key falls back to the signer info key",
			appVersion: appconsts.ECDSAFreezeAppVersion,
			freeze:     frozen,
			tx: freezeTx{
				msgs:    []sdk.Msg{send},
				signers: [][]byte{noKeyAddr},
				pubKeys: []cryptotypes.PubKey{secp256k1.GenPrivKey().PubKey()},
			},
			wantErr: sdkerrors.ErrUnauthorized,
		},
		{
			name:       "freeze on: unknown account with no key passes to later checks",
			appVersion: appconsts.ECDSAFreezeAppVersion,
			freeze:     frozen,
			tx:         freezeTx{msgs: []sdk.Msg{send}, signers: [][]byte{[]byte("unknown-account-addr")}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			decorator := NewECDSAFreezeDecorator(tc.freeze, accounts)
			called := false
			next := func(ctx sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) {
				called = true
				return ctx, nil
			}
			_, err := decorator.AnteHandle(freezeCtx(tc.appVersion), tc.tx, false, next)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				require.False(t, called)
				return
			}
			require.NoError(t, err)
			require.True(t, called)
		})
	}
}

func TestECDSAFreezeDecoratorSwitchError(t *testing.T) {
	ecdsaPub := secp256k1.GenPrivKey().PubKey()
	tx := freezeTx{msgs: []sdk.Msg{&banktypes.MsgSend{}}, signers: [][]byte{ecdsaPub.Address().Bytes()}}
	wantErr := errors.New("store error")
	decorator := NewECDSAFreezeDecorator(fakeFreezeSwitch{err: wantErr}, fakeAccountKeeper{})
	_, err := decorator.AnteHandle(freezeCtx(appconsts.ECDSAFreezeAppVersion), tx, false, nextAnteHandlerNoop)
	require.ErrorIs(t, err, wantErr)
}

func nextAnteHandlerNoop(ctx sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) { return ctx, nil }
