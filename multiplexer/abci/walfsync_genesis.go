package abci

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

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

// anyPubKey is a public key in proto JSON.
type anyPubKey struct {
	Type string `json:"@type"`
	Key  string `json:"key"`
}

// ed25519Key returns the key bytes, or an error for any other key.
func (k *anyPubKey) ed25519Key() ([]byte, error) {
	if k == nil || k.Type != typeEd25519PubKey {
		return nil, errors.New("not an ed25519 key")
	}
	b, err := base64.StdEncoding.DecodeString(k.Key)
	if err != nil || len(b) != ed25519.PubKeySize {
		return nil, errors.New("invalid ed25519 key")
	}
	return b, nil
}

// genesisValidatorKeys returns the consensus keys of the genesis gentxs and
// staking validators. It decodes only those fields and fails on anything it
// does not recognise.
func genesisValidatorKeys(appState json.RawMessage) ([][]byte, error) {
	var state struct {
		Genutil *struct {
			GenTxs []struct {
				Body *struct {
					Messages []struct {
						Type   string     `json:"@type"`
						Pubkey *anyPubKey `json:"pubkey"`
					} `json:"messages"`
				} `json:"body"`
			} `json:"gen_txs"`
		} `json:"genutil"`
		Staking *struct {
			Validators []struct {
				ConsensusPubkey *anyPubKey `json:"consensus_pubkey"`
			} `json:"validators"`
		} `json:"staking"`
	}
	if err := json.Unmarshal(appState, &state); err != nil {
		return nil, err
	}
	if state.Genutil == nil || state.Staking == nil {
		return nil, errors.New("genesis has no genutil or staking state")
	}
	var keys [][]byte
	for i, tx := range state.Genutil.GenTxs {
		if tx.Body == nil {
			return nil, fmt.Errorf("gentx %d has no body", i)
		}
		for _, msg := range tx.Body.Messages {
			if msg.Type != typeMsgCreateValidator {
				return nil, fmt.Errorf("gentx %d: unexpected message %q", i, msg.Type)
			}
			k, err := msg.Pubkey.ed25519Key()
			if err != nil {
				return nil, fmt.Errorf("gentx %d: %w", i, err)
			}
			keys = append(keys, k)
		}
	}
	for i, v := range state.Staking.Validators {
		k, err := v.ConsensusPubkey.ed25519Key()
		if err != nil {
			return nil, fmt.Errorf("staking validator %d: %w", i, err)
		}
		keys = append(keys, k)
	}
	return keys, nil
}
