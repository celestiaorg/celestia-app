package cmd

import (
	"crypto/hmac"
	"crypto/sha3"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"

	cmtmldsa65 "github.com/cometbft/cometbft/crypto/mldsa65"
	"github.com/cosmos/cosmos-sdk/crypto/hd"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	"github.com/cosmos/cosmos-sdk/crypto/keys/mldsa65"
	"github.com/cosmos/cosmos-sdk/crypto/types"
	"github.com/cosmos/go-bip39"
	secp "github.com/decred/dcrd/dcrec/secp256k1/v4"
	"golang.org/x/text/unicode/norm"
)

// This file lets the keyring of celestia-appd create ML-DSA-65 account keys:
//
//	celestia-appd keys add <name> --key-type ml_dsa_65
//
// It derives keys with the draft PQHD scheme of cosmos/cosmos-sdk#26872
// (BIP39 -> hardened BIP32 -> BIP85 -> SHAKE256), so the same mnemonic gives
// the same key as an upstream wallet. Remove it once celestiaorg/cosmos-sdk
// has the PQHD port (PROTOCO-4158). PQHD is a pre-v1 draft: keys derived now
// may not be recoverable by a wallet that implements a later version.

// MlDsa65KeyType is the --key-type value for ML-DSA-65 keys. It matches the
// celestia-core key type and the upstream keyring algorithm name.
const MlDsa65KeyType = hd.PubKeyType(cmtmldsa65.KeyType)

// MlDsa65 is the keyring algorithm for ML-DSA-65 account keys.
var MlDsa65 = mldsa65Algo{}

const (
	// pqhdPrefix is the BIP85 purpose and the PQHD application number.
	pqhdPrefix = "m/83696968'/505153'"
	// pqhdMlDsa65Scheme is ML-DSA-65's ID in the PQHD scheme registry.
	pqhdMlDsa65Scheme = "201'"
	// pqhdMnemonicWords is the only mnemonic length PQHD accepts.
	pqhdMnemonicWords = 24
)

// MlDsa65KeyringOption adds ML-DSA-65 to the algorithms a keyring can create
// keys with. Ledger devices do not support it.
func MlDsa65KeyringOption() keyring.Option {
	return func(options *keyring.Options) {
		if !options.SupportedAlgos.Contains(MlDsa65) {
			options.SupportedAlgos = append(options.SupportedAlgos, MlDsa65)
		}
	}
}

type mldsa65Algo struct{}

func (mldsa65Algo) Name() hd.PubKeyType {
	return MlDsa65KeyType
}

// Derive returns the 32-byte ML-DSA-65 seed for the mnemonic, passphrase and
// path. The path is either a PQHD ML-DSA-65 path,
// m/83696968'/505153'/coin_type'/201'/account'/index', or a BIP44 path,
// m/44'/coin_type'/account'/0/index, which selects the PQHD path with the
// same coin type, account and index. `keys add` passes a BIP44 path unless
// --hd-path is set.
func (mldsa65Algo) Derive() hd.DeriveFn {
	return func(mnemonic, bip39Passphrase, path string) ([]byte, error) {
		mnemonic = strings.Join(strings.Fields(norm.NFKD.String(mnemonic)), " ")
		if len(strings.Fields(mnemonic)) != pqhdMnemonicWords {
			return nil, fmt.Errorf("ML-DSA-65 keys need a %d-word mnemonic", pqhdMnemonicWords)
		}
		pqhdPath, err := toPQHDPath(path)
		if err != nil {
			return nil, err
		}
		// PQHD normalizes the passphrase but does not trim whitespace.
		seed, err := bip39.NewSeedWithErrorChecking(mnemonic, norm.NFKD.String(bip39Passphrase))
		if err != nil {
			return nil, err
		}
		defer clear(seed)
		master, chainCode := hd.ComputeMastersFromSeed(seed)
		entropy, err := deriveBIP85Entropy(master, chainCode, pqhdPath)
		if err != nil {
			return nil, err
		}
		defer clear(entropy)
		// PQHD expands the whole 64-byte BIP85 entropy.
		return sha3.SumSHAKE256(entropy, cmtmldsa65.SeedSize), nil
	}
}

// Generate returns the ML-DSA-65 key for a 32-byte seed. hd.GenerateFn cannot
// return an error, so it panics on a seed of another size, as the upstream
// implementation does. Derive always returns 32 bytes.
func (mldsa65Algo) Generate() hd.GenerateFn {
	return func(seed []byte) types.PrivKey {
		priv, err := mldsa65.GenPrivKeyFromSeed(seed)
		if err != nil {
			panic(err)
		}
		return &priv
	}
}

// toPQHDPath returns the PQHD ML-DSA-65 path for path.
func toPQHDPath(path string) (string, error) {
	if strings.HasPrefix(path, pqhdPrefix+"/") {
		parts := strings.Split(path, "/")
		if len(parts) != 7 || parts[4] != pqhdMlDsa65Scheme {
			return "", fmt.Errorf("ML-DSA-65 PQHD path must be %s/coin_type'/201'/account'/index', got %s", pqhdPrefix, path)
		}
		return path, nil
	}
	params, err := hd.NewParamsFromPath(path)
	if err != nil {
		return "", fmt.Errorf("ML-DSA-65 keys need a PQHD path or a BIP44 path: %w", err)
	}
	if params.Change {
		return "", errors.New("ML-DSA-65 keys cannot use a BIP44 change path")
	}
	if params.CoinType >= 1<<31 || params.Account >= 1<<31 || params.AddressIndex >= 1<<31 {
		return "", errors.New("coin type, account and index must be less than 2^31")
	}
	return fmt.Sprintf("%s/%d'/201'/%d'/%d'", pqhdPrefix, params.CoinType, params.Account, params.AddressIndex), nil
}

// deriveBIP85Entropy returns the 64-byte BIP85 entropy for a path whose
// components are all hardened: hardened BIP32 child derivation from the
// master key, then HMAC-SHA512 keyed with "bip-entropy-from-k".
func deriveBIP85Entropy(masterPriv, chainCode [32]byte, path string) ([]byte, error) {
	defer clear(masterPriv[:])
	defer clear(chainCode[:])
	parts := strings.Split(path, "/")
	if len(parts) < 2 || parts[0] != "m" {
		return nil, fmt.Errorf("invalid BIP85 path %s", path)
	}

	var key, offset secp.ModNScalar
	defer key.Zero()
	defer offset.Zero()
	if overflow := key.SetBytes(&masterPriv); overflow != 0 || key.IsZero() {
		return nil, errors.New("invalid BIP32 master private key")
	}
	var data [37]byte // 0x00 || ser256(k) || ser32(i)
	defer clear(data[:])
	for i, part := range parts[1:] {
		if !strings.HasSuffix(part, "'") {
			return nil, fmt.Errorf("BIP85 path component %d must be hardened", i+1)
		}
		index, err := strconv.ParseUint(strings.TrimSuffix(part, "'"), 10, 31)
		if err != nil {
			return nil, fmt.Errorf("invalid BIP85 path component %d: %w", i+1, err)
		}
		copy(data[1:33], masterPriv[:])
		binary.BigEndian.PutUint32(data[33:], uint32(index)|0x80000000)
		mac := hmac.New(sha512.New, chainCode[:])
		_, _ = mac.Write(data[:])
		digest := mac.Sum(nil)
		overflow := offset.SetByteSlice(digest[:32])
		key.Add(&offset)
		copy(chainCode[:], digest[32:])
		clear(digest)
		if overflow || key.IsZero() {
			return nil, fmt.Errorf("invalid BIP32 child at path component %d", i+1)
		}
		masterPriv = key.Bytes()
	}

	mac := hmac.New(sha512.New, []byte("bip-entropy-from-k"))
	_, _ = mac.Write(masterPriv[:])
	return mac.Sum(nil), nil
}
