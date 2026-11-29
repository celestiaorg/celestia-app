package abci

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cometbft/cometbft/crypto"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/cometbft/cometbft/libs/walfsync"
	cmttypes "github.com/cometbft/cometbft/types"
)

const (
	typeMsgCreateValidator = "/cosmos.staking.v1beta1.MsgCreateValidator"
	typeEd25519PubKey      = "/cosmos.crypto.ed25519.PubKey"
)

// freshGenesisDBWALFsync refines CometBFT's "always" for a node with no saved
// state whose genesis lists no consensus validators, as Celestia's genesis
// does: the validators come from gentxs (or exported staking validators) in
// InitChain, so CometBFT sees an empty set and fsyncs. If the local key is in
// neither list the node does not sign while it replays history: a key that
// joins the set in a later block signs only at the tip, where the embedded
// app's block-age rule fsyncs every write. A restart re-resolves from the
// stored state, and a later app switch asks the running node. Anything
// unexpected keeps "always".
func freshGenesisDBWALFsync(mode string, genDoc *cmttypes.GenesisDoc, pubKey func() (crypto.PubKey, error)) string {
	if mode != walfsync.ModeAlways || genDoc == nil || len(genDoc.Validators) > 0 {
		return mode
	}
	pub, err := pubKey()
	if err != nil || pub == nil || pub.Type() != ed25519.KeyType {
		return mode
	}
	keys, err := genesisValidatorKeys(genDoc.AppState)
	if err != nil {
		return mode
	}
	for _, k := range keys {
		if bytes.Equal(k, pub.Bytes()) {
			return mode
		}
	}
	return walfsync.ModeCatchup
}

// jsonObject is a decoded JSON object whose fields are read with field.
type jsonObject map[string]json.RawMessage

// decodeObject decodes a JSON object; null or a missing value is an error.
func decodeObject(raw json.RawMessage, what string) (jsonObject, error) {
	var obj jsonObject
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if obj == nil {
		return nil, fmt.Errorf("%s: missing", what)
	}
	return obj, nil
}

// field returns the value of name, or nil if absent. Key spellings the SDK
// may read differently (other case, or the proto camelCase alias) are an
// error, so a field the SDK sees is never silently skipped here.
func (o jsonObject) field(name, alias string) (json.RawMessage, error) {
	for k := range o {
		if k != name && (strings.EqualFold(k, name) || (alias != "" && strings.EqualFold(k, alias))) {
			return nil, fmt.Errorf("non-canonical field %q", k)
		}
	}
	return o[name], nil
}

// objectField returns field name of o as an object.
func (o jsonObject) objectField(name, alias string) (jsonObject, error) {
	raw, err := o.field(name, alias)
	if err != nil {
		return nil, err
	}
	return decodeObject(raw, name)
}

// arrayField returns field name of o as an array; absent or null is empty.
func (o jsonObject) arrayField(name, alias string) ([]json.RawMessage, error) {
	raw, err := o.field(name, alias)
	if err != nil || raw == nil {
		return nil, err
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return arr, nil
}

// stringField returns field name of o as a string; absent is empty.
func (o jsonObject) stringField(name string) (string, error) {
	raw, err := o.field(name, "")
	if err != nil || raw == nil {
		return "", err
	}
	var str string
	if err := json.Unmarshal(raw, &str); err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return str, nil
}

// ed25519Key returns the bytes of the proto JSON public key in field name of
// o, or an error for any other key.
func (o jsonObject) ed25519Key(name, alias string) ([]byte, error) {
	k, err := o.objectField(name, alias)
	if err != nil {
		return nil, err
	}
	typ, err := k.stringField("@type")
	if err != nil {
		return nil, err
	}
	if typ != typeEd25519PubKey {
		return nil, errors.New("not an ed25519 key")
	}
	key, err := k.stringField("key")
	if err != nil {
		return nil, err
	}
	b, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(b) != ed25519.PubKeySize {
		return nil, errors.New("invalid ed25519 key")
	}
	return b, nil
}

// genesisValidatorKeys returns the consensus keys of the genesis gentxs and
// staking validators. It reads only those fields and fails on anything it
// does not recognise, including non-canonical spellings of them.
func genesisValidatorKeys(appState json.RawMessage) ([][]byte, error) {
	state, err := decodeObject(appState, "app_state")
	if err != nil {
		return nil, err
	}
	genutil, err := state.objectField("genutil", "")
	if err != nil {
		return nil, err
	}
	staking, err := state.objectField("staking", "")
	if err != nil {
		return nil, err
	}
	for k := range genutil {
		if k != "gen_txs" {
			return nil, fmt.Errorf("genutil: unexpected field %q", k)
		}
	}
	txs, err := genutil.arrayField("gen_txs", "")
	if err != nil {
		return nil, err
	}
	var keys [][]byte
	for i, raw := range txs {
		tx, err := decodeObject(raw, "gentx")
		if err != nil {
			return nil, fmt.Errorf("gentx %d: %w", i, err)
		}
		body, err := tx.objectField("body", "")
		if err != nil {
			return nil, fmt.Errorf("gentx %d: %w", i, err)
		}
		msgs, err := body.arrayField("messages", "")
		if err != nil {
			return nil, fmt.Errorf("gentx %d: %w", i, err)
		}
		for _, raw := range msgs {
			msg, err := decodeObject(raw, "message")
			if err != nil {
				return nil, fmt.Errorf("gentx %d: %w", i, err)
			}
			if typ, err := msg.stringField("@type"); err != nil || typ != typeMsgCreateValidator {
				return nil, fmt.Errorf("gentx %d: unexpected message %q", i, typ)
			}
			k, err := msg.ed25519Key("pubkey", "")
			if err != nil {
				return nil, fmt.Errorf("gentx %d: %w", i, err)
			}
			keys = append(keys, k)
		}
	}
	vals, err := staking.arrayField("validators", "")
	if err != nil {
		return nil, err
	}
	for i, raw := range vals {
		v, err := decodeObject(raw, "validator")
		if err != nil {
			return nil, fmt.Errorf("staking validator %d: %w", i, err)
		}
		k, err := v.ed25519Key("consensus_pubkey", "consensusPubkey")
		if err != nil {
			return nil, fmt.Errorf("staking validator %d: %w", i, err)
		}
		keys = append(keys, k)
	}
	return keys, nil
}
