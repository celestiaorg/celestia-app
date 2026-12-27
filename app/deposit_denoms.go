package app

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	icatypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/types"
	"google.golang.org/protobuf/encoding/protowire"
)

// checkDepositDenoms returns an error if msg, which deposits coins into the community pool or a validator's rewards
// pool, holds a denom other than the bond denom. Every denom deposited there adds an entry to records that later
// operations read and rewrite in full, so other denoms only add cost. It is mempool and proposal policy only, not a
// block validity rule.
func checkDepositDenoms(msg sdk.Msg, coins sdk.Coins) error {
	for _, coin := range coins {
		if coin.Denom != appconsts.BondDenom {
			return sdkerrors.ErrInvalidRequest.Wrapf("%s accepts only %s", sdk.MsgTypeURL(msg), appconsts.BondDenom)
		}
	}
	return nil
}

// fundCommunityPoolTypeURL is the type URL of MsgFundCommunityPool, the only deposit the ICA host allows.
var fundCommunityPoolTypeURL = sdk.MsgTypeURL(&distrtypes.MsgFundCommunityPool{})

// checkICAPacketDeposits applies checkDepositDenoms to each MsgFundCommunityPool in ICA host packet data. It reads the
// payload as both encodings the host supports, and decodes only the deposits, so its memory does not grow with the
// number of other messages.
func checkICAPacketDeposits(packetData []byte) error {
	var data icatypes.InterchainAccountPacketData
	if err := data.UnmarshalJSON(packetData); err != nil || data.Type != icatypes.EXECUTE_TX {
		return nil
	}
	// Neither encoding can name the deposit without its type URL, unless JSON escapes spell it.
	if !bytes.Contains(data.Data, []byte(fundCommunityPoolTypeURL)) && bytes.IndexByte(data.Data, '\\') < 0 {
		return nil
	}
	if err := checkProtoDeposits(data.Data); err != nil {
		return err
	}
	return checkJSONDeposits(data.Data)
}

// checkProtoDeposits walks a protobuf encoded CosmosTx and checks each MsgFundCommunityPool in it.
func checkProtoDeposits(bz []byte) error {
	var msg distrtypes.MsgFundCommunityPool
	err := walkProtoBytesFields(bz, func(num protowire.Number, entry []byte) error {
		if num != cosmosTxMsgsField {
			return nil
		}
		var typeURL, value []byte
		// The last occurrence of a field wins, as in the decoder.
		if err := walkProtoBytesFields(entry, func(num protowire.Number, v []byte) error {
			switch num {
			case 1:
				typeURL = v
			case 2:
				value = v
			}
			return nil
		}); err != nil || string(typeURL) != fundCommunityPoolTypeURL {
			return nil
		}
		msg.Reset()
		if err := msg.Unmarshal(value); err != nil {
			return nil
		}
		return checkDepositDenoms(&msg, msg.Amount)
	})
	// The walk accepts all bytes that the host's decoder accepts. The host rejects the rest, so it deposits nothing.
	if errors.Is(err, errMalformedProto) {
		return nil
	}
	return err
}

// errMalformedProto stops a walk over bytes that the host's decoder rejects.
var errMalformedProto = errors.New("malformed protobuf")

// walkProtoBytesFields calls fn for each length-delimited field of the message in bz, the way the host's generated
// decoder reads them: it skips groups, keeps the low 32 bits of a field number, and keeps the low 64 bits of a
// varint. A stricter walk would miss fields that the host reads. It returns errMalformedProto for bytes that the
// host rejects, and the first error fn returns.
func walkProtoBytesFields(bz []byte, fn func(protowire.Number, []byte) error) error {
	// groups is the number of open groups. The decoder skips the fields in them.
	groups := 0
	for len(bz) > 0 {
		tag, n := consumeLenientVarint(bz)
		if n < 0 {
			return errMalformedProto
		}
		bz = bz[n:]
		switch protowire.Type(tag & 7) {
		case protowire.VarintType:
			_, n = consumeLenientVarint(bz)
		case protowire.Fixed64Type:
			n = 8
		case protowire.Fixed32Type:
			n = 4
		case protowire.StartGroupType:
			groups++
			n = 0
		case protowire.EndGroupType:
			if groups == 0 {
				return errMalformedProto
			}
			groups--
			n = 0
		case protowire.BytesType:
			length, m := consumeLenientVarint(bz)
			if m < 0 || length > uint64(len(bz)-m) {
				return errMalformedProto
			}
			n = m + int(length)
			if groups == 0 {
				if err := fn(protowire.Number(int32(tag>>3)), bz[m:n]); err != nil {
					return err
				}
			}
		default:
			return errMalformedProto
		}
		if n < 0 || n > len(bz) {
			return errMalformedProto
		}
		bz = bz[n:]
	}
	if groups != 0 {
		return errMalformedProto
	}
	return nil
}

// consumeLenientVarint reads a varint of at most ten bytes from the start of bz and returns its low 64 bits and its
// length, or a negative length if bz does not start with one. Unlike protowire.ConsumeVarint, it ignores the bits
// above 64, as the generated decoders do.
func consumeLenientVarint(bz []byte) (uint64, int) {
	var v uint64
	for i := 0; i < len(bz) && i < 10; i++ {
		v |= uint64(bz[i]&0x7f) << (7 * i)
		if bz[i] < 0x80 {
			return v, i + 1
		}
	}
	return 0, -1
}

// checkJSONDeposits reads a proto3json encoded CosmosTx one message at a time and checks each MsgFundCommunityPool.
func checkJSONDeposits(bz []byte) error {
	dec := json.NewDecoder(bytes.NewReader(bz))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil
		}
		if key != "messages" {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil
			}
			continue
		}
		if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
			return nil
		}
		for dec.More() {
			// Other messages shape amount differently, so decode it only for a deposit.
			var entry struct {
				Type   string          `json:"@type"`
				Amount json.RawMessage `json:"amount"`
			}
			if err := dec.Decode(&entry); err != nil {
				return nil
			}
			if entry.Type != fundCommunityPoolTypeURL {
				continue
			}
			var coins []struct {
				Denom string `json:"denom"`
			}
			if err := json.Unmarshal(entry.Amount, &coins); err != nil {
				continue
			}
			for _, coin := range coins {
				if coin.Denom != appconsts.BondDenom {
					return sdkerrors.ErrInvalidRequest.Wrapf("%s accepts only %s", fundCommunityPoolTypeURL, appconsts.BondDenom)
				}
			}
		}
		if _, err := dec.Token(); err != nil {
			return nil
		}
	}
	return nil
}
