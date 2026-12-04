package ante

import (
	"context"
	"testing"

	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	"github.com/cosmos/cosmos-sdk/crypto/keys/multisig"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256r1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"
)

// signerTx is a SigVerifiableTx that only answers GetPubKeys and GetSigners.
type signerTx struct {
	authsigning.SigVerifiableTx
	pubKeys []cryptotypes.PubKey
	signers [][]byte
}

func (tx signerTx) GetPubKeys() ([]cryptotypes.PubKey, error) { return tx.pubKeys, nil }
func (tx signerTx) GetSigners() ([][]byte, error)             { return tx.signers, nil }

// mapAccountGetter returns the accounts in the map, keyed by address string.
type mapAccountGetter map[string]sdk.AccountI

func (m mapAccountGetter) GetAccount(_ context.Context, addr sdk.AccAddress) sdk.AccountI {
	acc, ok := m[string(addr)]
	if !ok {
		return nil
	}
	return acc
}

// nonClassicalPubKey stands in for a post-quantum key type such as ML-DSA,
// which this branch of the SDK does not have yet. It borrows the secp256k1
// encoding but is a distinct type.
type nonClassicalPubKey struct {
	*secp256k1.PubKey
}

func TestClassicalAccountCreationDecorator(t *testing.T) {
	secp := secp256k1.GenPrivKey().PubKey()
	ed := ed25519.GenPrivKey().PubKey()
	r1Priv, err := secp256r1.GenPrivKey()
	require.NoError(t, err)
	r1 := r1Priv.PubKey()
	pq := nonClassicalPubKey{PubKey: secp256k1.GenPrivKey().PubKey().(*secp256k1.PubKey)}

	classicalMultisig := multisig.NewLegacyAminoPubKey(1, []cryptotypes.PubKey{secp, secp256k1.GenPrivKey().PubKey()})
	classicalEdMultisig := multisig.NewLegacyAminoPubKey(1, []cryptotypes.PubKey{secp, ed})
	nestedClassicalMultisig := multisig.NewLegacyAminoPubKey(1, []cryptotypes.PubKey{classicalMultisig, ed})
	hybridMultisig := &multisig.LegacyAminoPubKey{Threshold: 2, PubKeys: []*codectypes.Any{mustAny(t, secp), anyWithCachedValue(pq)}}
	nestedHybridMultisig := &multisig.LegacyAminoPubKey{Threshold: 1, PubKeys: []*codectypes.Any{mustAny(t, secp), anyWithCachedValue(hybridMultisig)}}
	emptyMultisig := &multisig.LegacyAminoPubKey{Threshold: 1}
	nilMemberMultisig := &multisig.LegacyAminoPubKey{Threshold: 1, PubKeys: []*codectypes.Any{nil}}
	notKeyMemberMultisig := &multisig.LegacyAminoPubKey{Threshold: 1, PubKeys: []*codectypes.Any{{}}}

	newAddr := sdk.AccAddress("new_account_________")
	newAddr2 := sdk.AccAddress("new_account_2_______")
	existingAddr := sdk.AccAddress("existing_account____")
	missingAddr := sdk.AccAddress("missing_account_____")

	existing := authtypes.NewBaseAccountWithAddress(existingAddr)
	require.NoError(t, existing.SetPubKey(secp))
	accounts := mapAccountGetter{
		string(newAddr):      authtypes.NewBaseAccountWithAddress(newAddr),
		string(newAddr2):     authtypes.NewBaseAccountWithAddress(newAddr2),
		string(existingAddr): existing,
	}

	const active = appconsts.RejectNewClassicalAccountsVersion
	const inactive = active - 1

	testCases := []struct {
		name       string
		appVersion uint64
		height     int64
		simulate   bool
		pubKeys    []cryptotypes.PubKey
		signers    [][]byte
		wantErr    bool
	}{
		{name: "new secp256k1 account rejected", appVersion: active, pubKeys: []cryptotypes.PubKey{secp}, signers: [][]byte{newAddr}, wantErr: true},
		{name: "new secp256k1 account allowed before gate", appVersion: inactive, pubKeys: []cryptotypes.PubKey{secp}, signers: [][]byte{newAddr}},
		{name: "new secp256k1 account allowed without version", appVersion: 0, pubKeys: []cryptotypes.PubKey{secp}, signers: [][]byte{newAddr}},
		{name: "new secp256k1 account rejected after gate", appVersion: active + 1, pubKeys: []cryptotypes.PubKey{secp}, signers: [][]byte{newAddr}, wantErr: true},
		{name: "new secp256r1 account rejected", appVersion: active, pubKeys: []cryptotypes.PubKey{r1}, signers: [][]byte{newAddr}, wantErr: true},
		{name: "new secp256r1 account allowed before gate", appVersion: inactive, pubKeys: []cryptotypes.PubKey{r1}, signers: [][]byte{newAddr}},
		{name: "new ed25519 account rejected", appVersion: active, pubKeys: []cryptotypes.PubKey{ed}, signers: [][]byte{newAddr}, wantErr: true},
		{name: "new non-classical account allowed", appVersion: active, pubKeys: []cryptotypes.PubKey{pq}, signers: [][]byte{newAddr}},
		{name: "existing account with key allowed", appVersion: active, pubKeys: []cryptotypes.PubKey{secp}, signers: [][]byte{existingAddr}},
		{name: "existing account with omitted key allowed", appVersion: active, pubKeys: []cryptotypes.PubKey{nil}, signers: [][]byte{existingAddr}},
		{name: "new account with omitted key passed on", appVersion: active, pubKeys: []cryptotypes.PubKey{nil}, signers: [][]byte{newAddr}},
		{name: "missing account secp256k1 rejected", appVersion: active, pubKeys: []cryptotypes.PubKey{secp}, signers: [][]byte{missingAddr}, wantErr: true},
		{name: "hybrid multisig with one ECDSA key allowed", appVersion: active, pubKeys: []cryptotypes.PubKey{hybridMultisig}, signers: [][]byte{newAddr}},
		{name: "nested hybrid multisig allowed", appVersion: active, pubKeys: []cryptotypes.PubKey{nestedHybridMultisig}, signers: [][]byte{newAddr}},
		{name: "all-ECDSA multisig rejected", appVersion: active, pubKeys: []cryptotypes.PubKey{classicalMultisig}, signers: [][]byte{newAddr}, wantErr: true},
		{name: "ECDSA and ed25519 multisig rejected", appVersion: active, pubKeys: []cryptotypes.PubKey{classicalEdMultisig}, signers: [][]byte{newAddr}, wantErr: true},
		{name: "nested classical multisig rejected", appVersion: active, pubKeys: []cryptotypes.PubKey{nestedClassicalMultisig}, signers: [][]byte{newAddr}, wantErr: true},
		{name: "empty multisig rejected", appVersion: active, pubKeys: []cryptotypes.PubKey{emptyMultisig}, signers: [][]byte{newAddr}, wantErr: true},
		{name: "multisig with nil member rejected", appVersion: active, pubKeys: []cryptotypes.PubKey{nilMemberMultisig}, signers: [][]byte{newAddr}, wantErr: true},
		{name: "multisig with non-key member rejected", appVersion: active, pubKeys: []cryptotypes.PubKey{notKeyMemberMultisig}, signers: [][]byte{newAddr}, wantErr: true},
		{name: "classical multisig allowed before gate", appVersion: inactive, pubKeys: []cryptotypes.PubKey{classicalMultisig}, signers: [][]byte{newAddr}},
		{name: "second signer new secp256k1 rejected", appVersion: active, pubKeys: []cryptotypes.PubKey{secp, secp}, signers: [][]byte{existingAddr, newAddr}, wantErr: true},
		{name: "two new non-classical signers allowed", appVersion: active, pubKeys: []cryptotypes.PubKey{pq, hybridMultisig}, signers: [][]byte{newAddr, newAddr2}},
		{name: "genesis tx allowed", appVersion: active, height: 0, pubKeys: []cryptotypes.PubKey{secp}, signers: [][]byte{newAddr}},
		{name: "simulate new secp256k1 rejected", appVersion: active, simulate: true, pubKeys: []cryptotypes.PubKey{secp}, signers: [][]byte{newAddr}, wantErr: true},
		{name: "simulate empty secp256k1 placeholder passed on", appVersion: active, simulate: true, pubKeys: []cryptotypes.PubKey{&secp256k1.PubKey{}}, signers: [][]byte{newAddr}},
		{name: "simulate omitted key passed on", appVersion: active, simulate: true, pubKeys: []cryptotypes.PubKey{nil}, signers: [][]byte{newAddr}},
		{name: "simulate existing account allowed", appVersion: active, simulate: true, pubKeys: []cryptotypes.PubKey{secp}, signers: [][]byte{existingAddr}},
		{name: "fewer pubkeys than signers passed on", appVersion: active, pubKeys: []cryptotypes.PubKey{}, signers: [][]byte{newAddr}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			height := tc.height
			if height == 0 && tc.name != "genesis tx allowed" {
				height = 1
			}
			ctx := sdk.Context{}.
				WithBlockHeight(height).
				WithConsensusParams(cmtproto.ConsensusParams{Version: &cmtproto.VersionParams{App: tc.appVersion}})
			called := false
			next := func(ctx sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) {
				called = true
				return ctx, nil
			}
			tx := signerTx{pubKeys: tc.pubKeys, signers: tc.signers}
			var err error
			require.NotPanics(t, func() {
				_, err = NewClassicalAccountCreationDecorator(accounts).AnteHandle(ctx, tx, tc.simulate, next)
			})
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

func mustAny(t *testing.T, pk cryptotypes.PubKey) *codectypes.Any {
	t.Helper()
	a, err := codectypes.NewAnyWithValue(pk)
	require.NoError(t, err)
	return a
}

// anyWithCachedValue wraps a key type the interface registry does not know,
// as it would hold a future key type after unpacking.
func anyWithCachedValue(v any) *codectypes.Any {
	return codectypes.UnsafePackAny(v)
}
