package cmd

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/app/encoding"
	"github.com/cosmos/cosmos-sdk/crypto/hd"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	"github.com/cosmos/cosmos-sdk/crypto/keys/mldsa65"
	svrcmd "github.com/cosmos/cosmos-sdk/server/cmd"
	"github.com/stretchr/testify/require"
)

const (
	abandonArt = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon art"
	trezor     = "abandon amount liar amount expire adjust cage candy arch gather drum bullet absurd math era live bid rhythm alien crouch range attend journey unaware"
)

func pubKeySHA256(t *testing.T, seed []byte) string {
	t.Helper()
	priv := MlDsa65.Generate()(seed)
	pub, ok := priv.PubKey().(*mldsa65.PubKey)
	require.True(t, ok)
	sum := sha256.Sum256(pub.Key)
	return hex.EncodeToString(sum[:])
}

// TestMlDsa65PQHDVectors checks the derivation against the scheme-201 vectors
// of the PQHD draft that cosmos/cosmos-sdk#26872 uses, so a key made here is
// the key an upstream wallet derives from the same mnemonic.
func TestMlDsa65PQHDVectors(t *testing.T) {
	testCases := []struct {
		mnemonic, passphrase, path, pubKeySHA256 string
	}{
		{abandonArt, "", "m/83696968'/505153'/0'/201'/0'/0'", "5081640742ee9dbd3d277b107a642979fb8d251e0ceb23419901c08a8bd0710e"},
		{abandonArt, "", "m/83696968'/505153'/60'/201'/1'/7'", "e18897fc498f18b9ceb794f2a7a3b973a15c11875cb1f302defc8ad21b1fe2ca"},
		{trezor, "TREZOR", "m/83696968'/505153'/133'/201'/0'/0'", "63bfb7f23b161a83c380b19e6aa789567f56f4549c30001a2a4c364ad278a474"},
		{trezor, "café", "m/83696968'/505153'/0'/201'/0'/0'", "bb820376bd9a3673ad92b46fa475c8d0dac2bd6bae6773ba5d9d26e18d0e8126"},
	}
	for _, tc := range testCases {
		t.Run(tc.path+"/"+tc.passphrase, func(t *testing.T) {
			seed, err := MlDsa65.Derive()(tc.mnemonic, tc.passphrase, tc.path)
			require.NoError(t, err)
			require.Equal(t, tc.pubKeySHA256, pubKeySHA256(t, seed))
		})
	}
}

// TestMlDsa65BIP44PathMapsToPQHD checks that the BIP44 path `keys add` passes
// by default selects the PQHD path with the same coin type, account and index.
func TestMlDsa65BIP44PathMapsToPQHD(t *testing.T) {
	seed, err := MlDsa65.Derive()(abandonArt, "", hd.CreateHDPath(60, 1, 7).String())
	require.NoError(t, err)
	require.Equal(t, "e18897fc498f18b9ceb794f2a7a3b973a15c11875cb1f302defc8ad21b1fe2ca", pubKeySHA256(t, seed))
}

func TestMlDsa65DeriveRejects(t *testing.T) {
	twelveWords := strings.Join(strings.Fields(abandonArt)[:11], " ") + " about"
	validPath := hd.CreateHDPath(118, 0, 0).String()
	testCases := []struct {
		name, mnemonic, path, wantErr string
	}{
		{"12-word mnemonic", twelveWords, validPath, "24-word mnemonic"},
		// cosmos/go-bip39 reports a bad checksum as a mismatch in byte 32, the
		// checksum byte of a 24-word mnemonic.
		{"invalid checksum", strings.Replace(abandonArt, "art", "abandon", 1), validPath, "Invalid byte at position 32"},
		{"BIP44 change path", abandonArt, "m/44'/118'/0'/1/0", "change path"},
		{"other PQHD scheme", abandonArt, "m/83696968'/505153'/118'/202'/0'/0'", "PQHD path must be"},
		{"unhardened PQHD component", abandonArt, "m/83696968'/505153'/118'/201'/0'/0", "must be hardened"},
		{"other purpose", abandonArt, "m/49'/118'/0'/0/0", "PQHD path or a BIP44 path"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := MlDsa65.Derive()(tc.mnemonic, "", tc.path)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestMlDsa65GenerateRejectsWrongSeedSize(t *testing.T) {
	require.Panics(t, func() { MlDsa65.Generate()(make([]byte, 31)) })
}

// TestMlDsa65Keyring creates an ML-DSA-65 key through a keyring built with the
// CLI's keyring option, and checks that it signs.
func TestMlDsa65Keyring(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	kr := keyring.NewInMemory(enc.Codec, MlDsa65KeyringOption())

	algos, ledgerAlgos := kr.SupportedAlgorithms()
	require.False(t, ledgerAlgos.Contains(MlDsa65), "ledger devices do not support ML-DSA-65")
	require.True(t, algos.Contains(hd.Secp256k1), "secp256k1 must stay supported")
	_, err := kr.NewAccount("pq", abandonArt, "", hd.CreateHDPath(0, 0, 0).String(), MlDsa65)
	require.NoError(t, err)
	record, mnemonic, err := kr.NewMnemonic("pq2", keyring.English, hd.CreateHDPath(118, 0, 0).String(), "", MlDsa65)
	require.NoError(t, err)
	require.Len(t, strings.Fields(mnemonic), 24)

	pub, err := record.GetPubKey()
	require.NoError(t, err)
	require.IsType(t, &mldsa65.PubKey{}, pub)

	msg := []byte("celestia")
	sig, signedPub, err := kr.Sign("pq2", msg, 0)
	require.NoError(t, err)
	require.True(t, signedPub.Equals(pub))
	require.True(t, pub.VerifySignature(msg, sig))

	algo, err := keyring.NewSigningAlgoFromString(string(MlDsa65KeyType), algos)
	require.NoError(t, err)
	require.Equal(t, MlDsa65, algo)
}

// TestKeysAddMlDsa65 runs `keys add --key-type ml_dsa_65` through the root
// command and checks that the stored key is an ML-DSA-65 key.
func TestKeysAddMlDsa65(t *testing.T) {
	rootCmdMu.Lock()
	defer rootCmdMu.Unlock()
	home := t.TempDir()
	rootCmd := NewRootCmd()
	rootCmd.SetArgs([]string{"keys", "add", "pq", "--key-type", "ml_dsa_65", "--keyring-backend", "test", "--home", home, "--output", "json"})
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	require.NoError(t, svrcmd.Execute(rootCmd, "", home))

	var created struct {
		PubKey   string `json:"pubkey"`
		Mnemonic string `json:"mnemonic"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &created))
	require.Contains(t, created.PubKey, "/cosmos.crypto.mldsa65.PubKey")
	require.Len(t, strings.Fields(created.Mnemonic), 24)
}
