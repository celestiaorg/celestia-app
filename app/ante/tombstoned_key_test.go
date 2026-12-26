package ante_test

import (
	"context"
	"testing"

	"github.com/celestiaorg/celestia-app/v11/app/ante"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

type tombstones map[string]bool

func (s tombstones) IsTombstoned(_ context.Context, consAddr sdk.ConsAddress) bool {
	return s[string(consAddr)]
}

type msgsTx []sdk.Msg

func (tx msgsTx) GetMsgs() []sdk.Msg                  { return tx }
func (tx msgsTx) GetMsgsV2() ([]proto.Message, error) { return nil, nil }

func TestTombstonedKeyDecorator(t *testing.T) {
	tombstoned, unused := ed25519.GenPrivKey().PubKey(), ed25519.GenPrivKey().PubKey()
	decorator := ante.NewTombstonedKeyDecorator(tombstones{string(tombstoned.Address()): true})

	create := func(value codectypes.Any) sdk.Msg { return &stakingtypes.MsgCreateValidator{Pubkey: &value} }
	pack := func(key *ed25519.PubKey) codectypes.Any {
		value, err := codectypes.NewAnyWithValue(key)
		require.NoError(t, err)
		return *value
	}
	createTombstoned := create(pack(tombstoned.(*ed25519.PubKey)))
	createUnused := create(pack(unused.(*ed25519.PubKey)))
	exec := authz.NewMsgExec(sdk.AccAddress("grantee"), []sdk.Msg{createTombstoned})

	tests := []struct {
		name    string
		msgs    []sdk.Msg
		wantErr bool
	}{
		{name: "tombstoned key", msgs: []sdk.Msg{createTombstoned}, wantErr: true},
		{name: "tombstoned key in second message", msgs: []sdk.Msg{createUnused, createTombstoned}, wantErr: true},
		{name: "tombstoned key in MsgExec", msgs: []sdk.Msg{&exec}, wantErr: true},
		{name: "key that is not tombstoned", msgs: []sdk.Msg{createUnused}},
		{name: "other message", msgs: []sdk.Msg{&banktypes.MsgSend{}}},
		{name: "no key", msgs: []sdk.Msg{&stakingtypes.MsgCreateValidator{}}},
		{name: "key without a cached value", msgs: []sdk.Msg{create(codectypes.Any{})}},
		{name: "key of an invalid length", msgs: []sdk.Msg{create(pack(&ed25519.PubKey{Key: []byte{1}}))}},
	}
	policyModes := []sdk.ExecMode{sdk.ExecModeCheck, sdk.ExecModeReCheck, sdk.ExecModeSimulate, sdk.ExecModePrepareProposal}
	consensusModes := []sdk.ExecMode{sdk.ExecModeProcessProposal, sdk.ExecModeFinalize}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range policyModes {
				_, err := decorator.AnteHandle(sdk.Context{}.WithExecMode(mode), msgsTx(tc.msgs), mode == sdk.ExecModeSimulate, terminalAnteHandler)
				if tc.wantErr {
					require.ErrorIs(t, err, slashingtypes.ErrValidatorTombstoned)
				} else {
					require.NoError(t, err)
				}
			}
			for _, mode := range consensusModes {
				_, err := decorator.AnteHandle(sdk.Context{}.WithExecMode(mode), msgsTx(tc.msgs), false, terminalAnteHandler)
				require.NoError(t, err)
			}
		})
	}
}
