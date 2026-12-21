package app

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/ibc-apps/middleware/packet-forward-middleware/v8/packetforward"
	pfmtypes "github.com/cosmos/ibc-apps/middleware/packet-forward-middleware/v8/packetforward/types"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	porttypes "github.com/cosmos/ibc-go/v8/modules/core/05-port/types"
	ibcexported "github.com/cosmos/ibc-go/v8/modules/core/exported"
)

const (
	// maxPFMForwardTimeout is the longest forward.timeout accepted. The middleware's default is 10 minutes.
	maxPFMForwardTimeout = 24 * time.Hour
	// maxPFMForwardRetries is the most forward.retries accepted.
	maxPFMForwardRetries = 10
)

// pfmForwardLimits rejects a forward memo whose timeout or retries are above the limits, before the
// packet-forward middleware below it moves funds or stores the packet.
type pfmForwardLimits struct {
	porttypes.IBCModule
}

func newPFMForwardLimits(app porttypes.IBCModule) pfmForwardLimits {
	return pfmForwardLimits{IBCModule: app}
}

// OnRecvPacket returns the packet-forward middleware's error acknowledgement for a forward memo above the limits.
func (m pfmForwardLimits) OnRecvPacket(ctx sdk.Context, packet channeltypes.Packet, relayer sdk.AccAddress) ibcexported.Acknowledgement {
	if err := checkForwardLimits(packet.GetData()); err != nil {
		ctx.EventManager().EmitEvent(sdk.NewEvent(
			pfmtypes.EventTypeForwardError,
			sdk.NewAttribute(pfmtypes.AttributeKeyError, err.Error()),
			sdk.NewAttribute(channeltypes.AttributeKeySequence, strconv.FormatUint(packet.Sequence, 10)),
			sdk.NewAttribute(channeltypes.AttributeKeyDstPort, packet.DestinationPort),
			sdk.NewAttribute(channeltypes.AttributeKeyDstChannel, packet.DestinationChannel),
		))
		return channeltypes.Acknowledgement{
			Response: &channeltypes.Acknowledgement_Error{Error: packetforward.ErrorAcknowledgementMessage},
		}
	}
	return m.IBCModule.OnRecvPacket(ctx, packet, relayer)
}

// checkForwardLimits returns an error if data is a packet the middleware would forward with a timeout or
// retries above the limits. It decodes data as the middleware does and ignores packets it would not forward.
func checkForwardLimits(data []byte) error {
	var ftpd transfertypes.FungibleTokenPacketData
	if err := transfertypes.ModuleCdc.UnmarshalJSON(data, &ftpd); err != nil {
		return nil
	}
	// The middleware handles a memo longer than the maximum memo length itself.
	if len(ftpd.Memo) > transfertypes.MaximumMemoLength {
		return nil
	}
	// The middleware forwards only a memo that decodes into this map with a non-null "forward" key.
	keys := make(map[string]any)
	if err := json.Unmarshal([]byte(ftpd.Memo), &keys); err != nil || keys["forward"] == nil {
		return nil
	}
	var metadata pfmtypes.PacketMetadata
	if err := json.Unmarshal([]byte(ftpd.Memo), &metadata); err != nil || metadata.Forward == nil {
		return nil
	}
	if timeout := time.Duration(metadata.Forward.Timeout); timeout > maxPFMForwardTimeout {
		return fmt.Errorf("forward timeout %s is longer than %s", timeout, maxPFMForwardTimeout)
	}
	if r := metadata.Forward.Retries; r != nil && *r > maxPFMForwardRetries {
		return fmt.Errorf("forward retries %d are more than %d", *r, maxPFMForwardRetries)
	}
	return nil
}
