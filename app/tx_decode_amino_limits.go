package app

import (
	"context"

	"cosmossdk.io/errors"
	apperr "github.com/celestiaorg/celestia-app/v13/app/errors"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"google.golang.org/protobuf/encoding/protowire"
)

// maxAminoNestingDepth is the deepest nesting of prefixed amino values that
// TxDecodeAmino accepts. Valid txs stay far below it.
const maxAminoNestingDepth = 16

// maxAminoNestingLevels is the deepest nesting of all length-delimited values
// that the nesting depth check reads. It bounds the recursion of the check.
const maxAminoNestingLevels = 4 * maxAminoNestingDepth

// stdTxMsgsField and stdTxSignaturesField are the amino field numbers of
// StdTx.Msgs and StdTx.Signatures, the only StdTx fields that hold values
// with a type prefix.
const (
	stdTxMsgsField       = 1
	stdTxSignaturesField = 3
)

// maxAminoJSONNestingDepth is the deepest nesting of JSON objects and arrays
// that TxEncodeAmino accepts. A message inside a message adds three levels,
// so this allows more nested messages than maxAminoNestingDepth does.
const maxAminoJSONNestingDepth = 64

// aminoPrefixLen is the length of the type prefix that amino writes before a
// registered concrete value. A prefix never starts with 0x00.
const aminoPrefixLen = 4

// aminoDisambPrefixLen is the length of a type prefix that amino writes after
// 0x00 and three disambiguation bytes.
const aminoDisambPrefixLen = 1 + 3 + aminoPrefixLen

// aminoDepthCheckWorkPerByte and aminoDepthCheckWorkBase set how many fields
// the nesting depth check reads for a tx before it rejects the tx. Valid txs
// read less than one field for each four bytes. The base lets a small tx
// with many levels read the same fields more than one time.
const (
	aminoDepthCheckWorkPerByte = 2
	aminoDepthCheckWorkBase    = 1 << 16
)

// txServiceWithAminoLimits wraps the tx service and checks TxDecodeAmino and
// TxEncodeAmino requests before amino decodes them.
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

// TxEncodeAmino rejects amino JSON that is larger than MaxTxSize or nests
// deeper than maxAminoJSONNestingDepth, for the same reason as TxDecodeAmino.
func (s txServiceWithAminoLimits) TxEncodeAmino(ctx context.Context, req *txtypes.TxEncodeAminoRequest) (*txtypes.TxEncodeAminoResponse, error) {
	if req != nil {
		if err := checkTxEncodeAminoLimits(req.AminoJson); err != nil {
			return nil, err
		}
	}
	return s.ServiceServer.TxEncodeAmino(ctx, req)
}

// checkTxEncodeAminoLimits returns an error if aminoJSON is larger than
// MaxTxSize or nests objects and arrays deeper than maxAminoJSONNestingDepth.
func checkTxEncodeAminoLimits(aminoJSON string) error {
	if len(aminoJSON) > appconsts.MaxTxSize {
		return errors.Wrapf(apperr.ErrTxExceedsMaxSize, "tx size %d bytes is larger than the application's configured MaxTxSize of %d bytes", len(aminoJSON), appconsts.MaxTxSize)
	}
	depth, inString, escaped := 0, false, false
	for i := 0; i < len(aminoJSON); i++ {
		c := aminoJSON[i]
		switch {
		case escaped:
			escaped = false
		case inString:
			escaped = c == '\\'
			inString = c != '"'
		case c == '"':
			inString = true
		case c == '{' || c == '[':
			depth++
			if depth > maxAminoJSONNestingDepth {
				return errors.Wrapf(sdkerrors.ErrInvalidRequest, "amino JSON nesting depth exceeds %d", maxAminoJSONNestingDepth)
			}
		case c == '}' || c == ']':
			depth--
		}
	}
	return nil
}

// checkTxDecodeAminoLimits returns an error if aminoBinary is larger than
// MaxTxSize or nests amino values deeper than maxAminoNestingDepth.
func checkTxDecodeAminoLimits(aminoBinary []byte) error {
	if len(aminoBinary) > appconsts.MaxTxSize {
		return errors.Wrapf(apperr.ErrTxExceedsMaxSize, "tx size %d bytes is larger than the application's configured MaxTxSize of %d bytes", len(aminoBinary), appconsts.MaxTxSize)
	}
	if len(aminoBinary) == 0 {
		return nil
	}
	c := aminoDepthChecker{work: aminoDepthCheckWorkPerByte*len(aminoBinary) + aminoDepthCheckWorkBase}
	return c.check(aminoBinary, 0, 1)
}

// aminoDepthChecker checks how deep amino values nest. work is the number of
// fields that it may still read, which bounds the time of a check.
type aminoDepthChecker struct {
	work int
}

// check returns an error when value nests amino values with a type prefix
// deeper than maxAminoNestingDepth, or when the check needs more work than is
// allowed. depth is the number of values with a type prefix around value, and
// level is the number of all values around it plus one. value must not be
// empty.
//
// Amino recurses without a limit only through values with a type prefix. The
// bytes do not say if a value has one, so check reads the fields of value
// both with no prefix, and after the prefix that the first byte allows. Only
// the fields after a prefix are one level deeper. It stops quietly at wire
// bytes that amino rejects.
func (c *aminoDepthChecker) check(value []byte, depth, level int) error {
	if depth > maxAminoNestingDepth || level > maxAminoNestingLevels {
		return errors.Wrapf(sdkerrors.ErrInvalidRequest, "amino nesting depth exceeds %d", maxAminoNestingDepth)
	}
	prefixLen := aminoPrefixLen
	if value[0] == 0x00 {
		prefixLen = aminoDisambPrefixLen
	}
	// The two readers advance in step. When they reach the same offset they
	// read the same fields from there, so the reader with no prefix stops.
	plain, prefixed := 0, prefixLen
	for plain < len(value) || prefixed < len(value) {
		if plain == prefixed {
			plain = len(value)
		}
		offset, nestedDepth := &plain, depth
		if prefixed < plain {
			offset, nestedDepth = &prefixed, depth+1
		}
		c.work--
		if c.work < 0 {
			return errors.Wrap(sdkerrors.ErrInvalidRequest, "amino tx has too many fields to check its nesting depth")
		}
		num, nested, n := consumeAminoField(value[*offset:])
		if n < 0 {
			*offset = len(value)
			continue
		}
		*offset += n
		// Amino does not decode the bytes of the other StdTx fields.
		if level == 1 && num != stdTxMsgsField && num != stdTxSignaturesField {
			continue
		}
		if len(nested) == 0 {
			continue
		}
		if err := c.check(nested, nestedDepth, level+1); err != nil {
			return err
		}
	}
	return nil
}

// consumeAminoField reads one field from the start of body. It returns the
// field number, the value of a length-delimited field or nil for other
// fields, and the length of the field. The length is negative if amino
// rejects the field.
func consumeAminoField(body []byte) (num protowire.Number, nested []byte, n int) {
	num, wireType, tagLen := protowire.ConsumeTag(body)
	if tagLen < 0 {
		return 0, nil, tagLen
	}
	switch wireType {
	case protowire.BytesType:
		nested, n = protowire.ConsumeBytes(body[tagLen:])
	case protowire.VarintType, protowire.Fixed32Type, protowire.Fixed64Type:
		n = protowire.ConsumeFieldValue(0, wireType, body[tagLen:])
	default:
		// Amino has no group fields.
		return 0, nil, -1
	}
	if n < 0 {
		return 0, nil, n
	}
	return num, nested, tagLen + n
}
