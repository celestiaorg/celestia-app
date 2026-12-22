package app

import (
	"context"

	"cosmossdk.io/errors"
	apperr "github.com/celestiaorg/celestia-app/v12/app/errors"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"google.golang.org/protobuf/encoding/protowire"
)

// maxAminoNestingDepth is the deepest nesting of prefixed amino values that
// TxDecodeAmino accepts. Valid txs stay far below it.
const maxAminoNestingDepth = 16

// aminoPrefixLen is the length of the type prefix that amino writes before a
// registered concrete value. A prefix never starts with 0x00.
const aminoPrefixLen = 4

// aminoDisambPrefixLen is the length of a type prefix that amino writes after
// 0x00 and three disambiguation bytes.
const aminoDisambPrefixLen = 1 + 3 + aminoPrefixLen

// txServiceWithAminoLimits wraps the tx service and checks TxDecodeAmino
// requests before amino decodes them.
type txServiceWithAminoLimits struct {
	txtypes.ServiceServer
}

// TxDecodeAmino rejects a tx that is larger than MaxTxSize or nests amino
// values deeper than maxAminoNestingDepth. Amino copies the remaining bytes
// at each nesting level, so the memory it uses grows with depth times size.
func (s txServiceWithAminoLimits) TxDecodeAmino(ctx context.Context, req *txtypes.TxDecodeAminoRequest) (*txtypes.TxDecodeAminoResponse, error) {
	if req != nil {
		if err := checkTxDecodeAminoLimits(req.AminoBinary); err != nil {
			return nil, err
		}
	}
	return s.ServiceServer.TxDecodeAmino(ctx, req)
}

// checkTxDecodeAminoLimits returns an error if aminoBinary is larger than
// MaxTxSize or nests amino values deeper than maxAminoNestingDepth.
func checkTxDecodeAminoLimits(aminoBinary []byte) error {
	if len(aminoBinary) > appconsts.MaxTxSize {
		return errors.Wrapf(apperr.ErrTxExceedsMaxSize, "tx size %d bytes is larger than the application's configured MaxTxSize of %d bytes", len(aminoBinary), appconsts.MaxTxSize)
	}
	return checkAminoNestingDepth(aminoPrefixedBody(aminoBinary), 1)
}

// aminoPrefixedBody returns the fields of value after its amino type prefix,
// or nil if value is too short to hold a prefix.
func aminoPrefixedBody(value []byte) []byte {
	if len(value) > 0 && value[0] == 0x00 {
		if len(value) < aminoDisambPrefixLen {
			return nil
		}
		return value[aminoDisambPrefixLen:]
	}
	if len(value) < aminoPrefixLen {
		return nil
	}
	return value[aminoPrefixLen:]
}

// checkAminoNestingDepth returns an error when body nests prefixed amino
// values deeper than maxAminoNestingDepth. It stops quietly at invalid wire
// bytes, which amino then rejects.
func checkAminoNestingDepth(body []byte, depth int) error {
	if depth > maxAminoNestingDepth {
		return errors.Wrapf(sdkerrors.ErrInvalidRequest, "amino nesting depth exceeds %d", maxAminoNestingDepth)
	}
	for len(body) > 0 {
		_, wireType, n := protowire.ConsumeTag(body)
		if n < 0 {
			return nil
		}
		body = body[n:]
		if wireType != protowire.BytesType {
			n = protowire.ConsumeFieldValue(0, wireType, body)
			if n < 0 {
				return nil
			}
			body = body[n:]
			continue
		}
		value, n := protowire.ConsumeBytes(body)
		if n < 0 {
			return nil
		}
		body = body[n:]
		if inner := aminoPrefixedBody(value); inner != nil {
			if err := checkAminoNestingDepth(inner, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}
