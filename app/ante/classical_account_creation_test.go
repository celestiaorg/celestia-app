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

// fixedCutoff is a ClassicalAccountCutoffGetter that returns a fixed cutoff.
type fixedCutoff struct {
	number uint64
	found  bool
}

func (c fixedCutoff) GetClassicalAccountCutoff(sdk.Context) (uint64, bool) { return c.number, c.found }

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
	weakHybridMultisig := &multisig.LegacyAminoPubKey{Threshold: 1, PubKeys: []*codectypes.Any{mustAny(t, secp), anyWithCachedValue(pq)}}
	strongNestedHybridMultisig := &multisig.LegacyAminoPubKey{Threshold: 2, PubKeys: []*codectypes.Any{mustAny(t, ed), anyWithCachedValue(hybridMultisig)}}
	emptyMultisig := &multisig.LegacyAminoPubKey{Threshold: 1}
	nilMemberMultisig := &multisig.LegacyAminoPubKey{Threshold: 1, PubKeys: []*codectypes.Any{nil}}
	notKeyMemberMultisig := &multisig.LegacyAminoPubKey{Threshold: 1, PubKeys: []*codectypes.Any{{}}}

	newAddr := sdk.AccAddress("new_account_________")
	newAddr2 := sdk.AccAddress("new_account_2_______")
	existingAddr := sdk.AccAddress("existing_account____")
	missingAddr := sdk.AccAddress("missing_account_____")
	oldAddr := sdk.AccAddress("old_account_________")
	lastOldAddr := sdk.AccAddress("last_old_account____")

	// Accounts numbered below cutoff existed before the gate.
	const cutoff = 100
	newAccount := func(addr sdk.AccAddress, number uint64) *authtypes.BaseAccount {
		acc := authtypes.NewBaseAccountWithAddress(addr)
		require.NoError(t, acc.SetAccountNumber(number))
		return acc
	}
	existing := newAccount(existingAddr, cutoff+2)
	require.NoError(t, existing.SetPubKey(secp))
	accounts := mapAccountGetter{
		string(newAddr):      newAccount(newAddr, cutoff),
		string(newAddr2):     newAccount(newAddr2, cutoff+1),
		string(existingAddr): existing,
		string(oldAddr):      newAccount(oldAddr, 0),
		string(lastOldAddr):  newAccount(lastOldAddr, cutoff-1),
	}
	recorded := fixedCutoff{number: cutoff, found: true}

	const active = appconsts.RejectNewClassicalAccountsVersion
	const inactive = active - 1

	testCases := []struct {
		name       string
		appVersion uint64
		height     int64
		simulate   bool
		pubKeys    []cryptotypes.PubKey
		signers    [][]byte
		// cutoff defaults to recorded.
		cutoff  *fixedCutoff
		wantErr bool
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
		{name: "nested 1-of-2 with ECDSA key rejected", appVersion: active, pubKeys: []cryptotypes.PubKey{nestedHybridMultisig}, signers: [][]byte{newAddr}, wantErr: true},
		{name: "1-of-2 ECDSA and non-classical multisig rejected", appVersion: active, pubKeys: []cryptotypes.PubKey{weakHybridMultisig}, signers: [][]byte{newAddr}, wantErr: true},
		{name: "nested 2-of-2 hybrid inside 2-of-2 allowed", appVersion: active, pubKeys: []cryptotypes.PubKey{strongNestedHybridMultisig}, signers: [][]byte{newAddr}},
		{name: "old account without key allowed", appVersion: active, pubKeys: []cryptotypes.PubKey{secp}, signers: [][]byte{oldAddr}},
		{name: "last old account without key allowed", appVersion: active, pubKeys: []cryptotypes.PubKey{classicalMultisig}, signers: [][]byte{lastOldAddr}},
		{name: "first new account at cutoff rejected", appVersion: active, pubKeys: []cryptotypes.PubKey{secp}, signers: [][]byte{newAddr}, wantErr: true},
		{name: "old account allowed before cutoff is recorded", appVersion: active, cutoff: &fixedCutoff{}, pubKeys: []cryptotypes.PubKey{secp}, signers: [][]byte{newAddr}},
		{name: "missing account rejected before cutoff is recorded", appVersion: active, cutoff: &fixedCutoff{}, pubKeys: []cryptotypes.PubKey{secp}, signers: [][]byte{missingAddr}, wantErr: true},
		{name: "missing account rejected with cutoff above zero", appVersion: active, cutoff: &fixedCutoff{number: 1 << 62, found: true}, pubKeys: []cryptotypes.PubKey{secp}, signers: [][]byte{missingAddr}, wantErr: true},
		{name: "old and new signers, new rejected", appVersion: active, pubKeys: []cryptotypes.PubKey{secp, secp}, signers: [][]byte{oldAddr, newAddr2}, wantErr: true},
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
			c := recorded
			if tc.cutoff != nil {
				c = *tc.cutoff
			}
			var err error
			require.NotPanics(t, func() {
				_, err = NewClassicalAccountCreationDecorator(accounts, c).AnteHandle(ctx, tx, tc.simulate, next)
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

func TestIsClassicalOnly(t *testing.T) {
	secp := secp256k1.GenPrivKey().PubKey()
	secp2 := secp256k1.GenPrivKey().PubKey()
	ed := ed25519.GenPrivKey().PubKey()
	r1Priv, err := secp256r1.GenPrivKey()
	require.NoError(t, err)
	r1 := r1Priv.PubKey()
	pq := nonClassicalPubKey{PubKey: secp256k1.GenPrivKey().PubKey().(*secp256k1.PubKey)}
	pq2 := nonClassicalPubKey{PubKey: secp256k1.GenPrivKey().PubKey().(*secp256k1.PubKey)}

	ms := func(threshold uint32, members ...*codectypes.Any) *multisig.LegacyAminoPubKey {
		return &multisig.LegacyAminoPubKey{Threshold: threshold, PubKeys: members}
	}
	k := anyWithCachedValue
	hybrid := ms(2, k(secp), k(pq))
	weak := ms(1, k(secp), k(pq))

	testCases := []struct {
		name string
		pk   cryptotypes.PubKey
		want bool
	}{
		{"secp256k1", secp, true},
		{"secp256r1", r1, true},
		{"ed25519", ed, true},
		{"non-classical", pq, false},
		{"untyped nil", nil, false},
		{"2-of-2 hybrid", hybrid, false},
		{"1-of-2 hybrid", weak, true},
		{"1-of-1 non-classical", ms(1, k(pq)), false},
		{"2-of-3 with two classical", ms(2, k(secp), k(secp2), k(pq)), true},
		{"2-of-3 with one classical", ms(2, k(secp), k(pq), k(pq2)), false},
		{"3-of-3 with two classical", ms(3, k(secp), k(ed), k(pq)), false},
		{"all classical", ms(2, k(secp), k(r1)), true},
		{"nested 2-of-2 hybrid in 1-of-2 with classical", ms(1, k(secp), k(hybrid)), true},
		{"nested 2-of-2 hybrid in 2-of-2 with classical", ms(2, k(ed), k(hybrid)), false},
		{"nested 1-of-2 hybrid in 2-of-2 with classical", ms(2, k(ed), k(weak)), true},
		{"nested 1-of-2 hybrid in 1-of-1", ms(1, k(weak)), true},
		{"nested 2-of-2 hybrid in 1-of-1", ms(1, k(hybrid)), false},
		{"nested two levels, classical", ms(1, k(ms(1, k(ms(1, k(secp), k(pq)))))), true},
		{"nested two levels, post-quantum", ms(1, k(ms(1, k(ms(2, k(secp), k(pq)))))), false},
		// A malformed multisig is never treated as post-quantum.
		{"nil multisig", (*multisig.LegacyAminoPubKey)(nil), true},
		{"threshold zero", ms(0, k(pq)), true},
		{"threshold above member count", ms(3, k(secp), k(pq)), true},
		{"threshold above member count, all non-classical", ms(2, k(pq)), true},
		{"no members", ms(1), true},
		{"nil member", ms(1, k(pq), nil), true},
		{"empty Any member", ms(1, k(pq), &codectypes.Any{}), true},
		{"nil member among enough non-classical", ms(2, k(pq), k(pq2), nil), true},
		{"non-pubkey member", ms(1, k(pq), k("not a key")), true},
		{"nested malformed member", ms(2, k(pq), k(ms(0, k(pq2)))), false},
		{"nested malformed only member", ms(1, k(ms(0, k(pq)))), true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var got bool
			require.NotPanics(t, func() { got = isClassicalOnly(tc.pk) })
			require.Equal(t, tc.want, got)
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
