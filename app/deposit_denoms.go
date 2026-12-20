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

// checkProtoDeposits walks a proto3 encoded CosmosTx and checks each MsgFundCommunityPool in it.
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
	// The host rejects a payload that is not proto3, so it deposits nothing.
	if errors.Is(err, errMalformedProto) {
		return nil
	}
	return err
}

// errMalformedProto stops a walk over bytes that are not valid proto3.
var errMalformedProto = errors.New("malformed protobuf")

// walkProtoBytesFields calls fn for each length-delimited field in bz. It returns errMalformedProto if bz is not
// valid proto3, and the first error fn returns.
func walkProtoBytesFields(bz []byte, fn func(protowire.Number, []byte) error) error {
	for len(bz) > 0 {
		num, typ, n := protowire.ConsumeTag(bz)
		if n < 0 {
			return errMalformedProto
		}
		bz = bz[n:]
		// proto3 has no groups, and walking them would recurse as deep as the input is long.
		if typ == protowire.StartGroupType || typ == protowire.EndGroupType {
			return errMalformedProto
		}
		if typ == protowire.BytesType {
			v, n := protowire.ConsumeBytes(bz)
			if n < 0 {
				return errMalformedProto
			}
			if err := fn(num, v); err != nil {
				return err
			}
			bz = bz[n:]
			continue
		}
		if n = protowire.ConsumeFieldValue(num, typ, bz); n < 0 {
			return errMalformedProto
		}
		bz = bz[n:]
	}
	return nil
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
