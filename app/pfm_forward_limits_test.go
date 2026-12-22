package app

import (
	"encoding/json"
	"testing"

	"cosmossdk.io/log"
	storetypes "cosmossdk.io/store/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	ibctransfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	porttypes "github.com/cosmos/ibc-go/v8/modules/core/05-port/types"
	ibcexported "github.com/cosmos/ibc-go/v8/modules/core/exported"
	"github.com/stretchr/testify/require"
)

// recordingModule records whether OnRecvPacket reached it.
type recordingModule struct {
	porttypes.IBCModule
	called bool
}

func (m *recordingModule) OnRecvPacket(sdk.Context, channeltypes.Packet, sdk.AccAddress) ibcexported.Acknowledgement {
	m.called = true
	return channeltypes.NewResultAcknowledgement([]byte{1})
}

func TestPFMForwardLimits(t *testing.T) {
	const fwd = `"receiver":"cosmos1abc","port":"transfer","channel":"channel-0"`
	tests := []struct {
		name   string
		memo   string
		reject bool
	}{
		{"no memo", ``, false},
		{"not JSON", `hello`, false},
		{"default timeout and retries", `{"forward":{` + fwd + `}}`, false},
		{"limits", `{"forward":{` + fwd + `,"timeout":"24h","retries":10}}`, false},
		{"timeout above limit", `{"forward":{` + fwd + `,"timeout":"24h0m0.000000001s"}}`, true},
		{"maximum timeout", `{"forward":{` + fwd + `,"timeout":"2562047h47m16.854775807s"}}`, true},
		{"numeric timeout above limit", `{"forward":{` + fwd + `,"timeout":86400000000001}}`, true},
		{"retries above limit", `{"forward":{` + fwd + `,"retries":11}}`, true},
		{"maximum retries", `{"forward":{` + fwd + `,"retries":255}}`, true},
		{"null forward", `{"forward":null,"Forward":{` + fwd + `,"retries":255}}`, false},
		{"other case only", `{"Forward":{` + fwd + `,"retries":255}}`, false},
		// The middleware does not forward a memo it cannot decode into a map, such as one with a float64 overflow.
		{"float64 overflow", `{"forward":{` + fwd + `,"retries":255},"x":1e400}`, false},
	}
	key := storetypes.NewKVStoreKey("test")
	ctx := testutil.DefaultContext(key, storetypes.NewTransientStoreKey("transient")).
		WithBlockHeader(cmtproto.Header{}).WithLogger(log.NewNopLogger())
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(ibctransfertypes.FungibleTokenPacketData{
				Denom: "uatom", Amount: "1", Sender: "remote", Receiver: "pfm", Memo: tc.memo,
			})
			require.NoError(t, err)
			packet := channeltypes.Packet{Sequence: 1, DestinationPort: "transfer", DestinationChannel: "channel-1", Data: data}

			inner := &recordingModule{}
			ack := newPFMForwardLimits(inner).OnRecvPacket(ctx, packet, nil)

			require.Equal(t, !tc.reject, inner.called)
			require.Equal(t, !tc.reject, ack.Success())
			if tc.reject {
				require.Equal(t, `{"error":"packet-forward-middleware error: forward failed"}`, string(ack.Acknowledgement()))
			}
		})
	}
}
