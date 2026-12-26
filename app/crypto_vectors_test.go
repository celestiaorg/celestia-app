package app_test

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"testing"

	cmtsecp256k1 "github.com/cometbft/cometbft/crypto/secp256k1"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	ics23 "github.com/cosmos/ics23/go"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/curve25519"
	"golang.org/x/crypto/hkdf"
)

// The tests in this file pin the golang.org/x/crypto output that consensus
// depends on. No expected value comes from a Go library: each is a published
// vector or was computed with OpenSSL or Python. If a dependency bump breaks
// one, do not update the expected value: the bump would fork the chain or cut
// the node off from its peers.

// sequentialBytes returns n bytes that count up from 0 and wrap at 251, so
// that no two hash blocks of the input are equal.
func sequentialBytes(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(i % 251)
	}
	return out
}

// TestSecp256k1AddressVector pins the account address of a secp256k1 key,
// which is RIPEMD160(SHA256(compressed public key)). The key is the curve's
// generator point, whose hash is a test vector of BIP-173.
func TestSecp256k1AddressVector(t *testing.T) {
	pubKey, err := hex.DecodeString("0279be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798")
	require.NoError(t, err)
	const want = "751e76e8199196d454941c45d1b3a323f1433bd6"

	require.Equal(t, want, hex.EncodeToString((&secp256k1.PubKey{Key: pubKey}).Address()))
	require.Equal(t, want, hex.EncodeToString(cmtsecp256k1.PubKey(pubKey).Address()))
}

// TestICS23HashOpVectors pins the hash operations of ICS-23 proofs. The proof
// specs of an IBC client name the operations, so a counterparty chain, not
// celestia-app, chooses which of them run when a packet is verified.
func TestICS23HashOpVectors(t *testing.T) {
	testCases := []struct {
		op ics23.HashOp
		// short is the hash of "abc"; long is the hash of sequentialBytes(1000),
		// which spans several blocks of every hash function.
		short, long string
	}{
		{
			op:    ics23.HashOp_SHA256,
			short: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
			long:  "4e4c294b331f7a2099a379bec34b9f9fc03dc46ab465d998f4d683da53487e6d",
		},
		{
			op:    ics23.HashOp_SHA512,
			short: "ddaf35a193617abacc417349ae20413112e6fa4e89a97ea20a9eeee64b55d39a2192992a274fc1a836ba3c23a3feebbd454d4423643ce80e2a9ac94fa54ca49f",
			long:  "5096498d96f50f9a137c4db5b8b0cd38383ad55350fb5a98805fedc31fa1262f1f0cf4d6f12d7ecd8dedd933a4c9126344fe22e937a8ad35fdeae1e876ae698b",
		},
		{
			op:    ics23.HashOp_SHA512_256,
			short: "53048e2681941ef99b2e29b76b4c7dabe4c2d0c634fc6d46e0e2f13107e7af23",
			long:  "974bc1ca87fcb8f487f65a650d1eeeebdc0cc269381b9eeb708cc4ea6d4954f2",
		},
		{
			op:    ics23.HashOp_RIPEMD160,
			short: "8eb208f7e05d987a9b044a8e98c6b087f15a0bfc",
			long:  "6864b0b9f86a879be2680824c81dbce9c5350281",
		},
		{
			op:    ics23.HashOp_BITCOIN,
			short: "bb1be98c142444d7a56aa3981c3942a978e4dc33",
			long:  "13e1304bed30816fc8e87124897d8165f361fdf3",
		},
		{
			op:    ics23.HashOp_BLAKE2B_512,
			short: "ba80a53f981c4d0d6a2797b69f12f6e94c212f14685ac4b74b12bb6fdbffa2d17d87c5392aab792dc252d5de4533cc9518d38aa8dbf1925ab92386edd4009923",
			long:  "c11e1c0340bd7e5a1b275f1230c962fad215ecb1391486e74e31b960a2f2996381a5fad092da06841d5f26e38f6ecfeaf441acbcd1c2de61aef121e7927175f5",
		},
		{
			op:    ics23.HashOp_BLAKE2S_256,
			short: "508c5e8c327c14e2e1a72ba34eeb452f37458b209ed63a294d999b4c86675982",
			long:  "1c067a5e746fb0f6734efac9a8cdb0e11061f0077f255184365c690115392501",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.op.String(), func(t *testing.T) {
			// An inner op without prefix and suffix hashes the child alone.
			op := &ics23.InnerOp{Hash: tc.op}

			short, err := op.Apply([]byte("abc"))
			require.NoError(t, err)
			require.Equal(t, tc.short, hex.EncodeToString(short))

			long, err := op.Apply(sequentialBytes(1000))
			require.NoError(t, err)
			require.Equal(t, tc.long, hex.EncodeToString(long))
		})
	}
}

// TestSecretConnectionPrimitiveVectors pins the primitives of the CometBFT p2p
// handshake and transport. Two nodes on the same version agree even when a
// primitive is wrong, so a test that connects two local nodes does not notice
// a change that cuts a new version off from the rest of the network.
func TestSecretConnectionPrimitiveVectors(t *testing.T) {
	keyA, keyB := sequentialBytes(64)[:32], sequentialBytes(64)[32:]

	t.Run("X25519", func(t *testing.T) {
		pubA, err := curve25519.X25519(keyA, curve25519.Basepoint)
		require.NoError(t, err)
		require.Equal(t, "8f40c5adb68f25624ae5b214ea767a6ec94d829d3d7b5e1ad1ba6f3e2138285f", hex.EncodeToString(pubA))
		pubB, err := curve25519.X25519(keyB, curve25519.Basepoint)
		require.NoError(t, err)
		require.Equal(t, "358072d6365880d1aeea329adf9121383851ed21a28e3b75e965d0d2cd166254", hex.EncodeToString(pubB))

		const wantShared = "9663aa1da97e848a914a436d04163dfbb89178f107f1b5b77ed3854203382854"
		sharedA, err := curve25519.X25519(keyA, pubB)
		require.NoError(t, err)
		require.Equal(t, wantShared, hex.EncodeToString(sharedA))
		sharedB, err := curve25519.X25519(keyB, pubA)
		require.NoError(t, err)
		require.Equal(t, wantShared, hex.EncodeToString(sharedB))
	})

	t.Run("HKDF-SHA256", func(t *testing.T) {
		// The info string and the length are those of the p2p handshake.
		okm := make([]byte, 96)
		_, err := io.ReadFull(hkdf.New(sha256.New, keyA, nil, []byte("TENDERMINT_SECRET_CONNECTION_KEY_AND_CHALLENGE_GEN")), okm)
		require.NoError(t, err)
		require.Equal(t, "a780af6ec59555888a367147aa0a04e63fa4fe36e482d6f2bb44b430a02ada92"+
			"9afd8e227434b443265069990ea1f43fad6483f4ba8382bff3fcd7c7b56263a9"+
			"c416030041e5ff720eb3336522239dd7d5de700ee41fa4eadda775dbad37930d", hex.EncodeToString(okm))
	})

	t.Run("ChaCha20-Poly1305", func(t *testing.T) {
		aead, err := chacha20poly1305.New(keyA)
		require.NoError(t, err)
		// One p2p frame: 4 length bytes and 1024 data bytes, with nonce 1.
		frame := sequentialBytes(1028)
		nonce := make([]byte, chacha20poly1305.NonceSize)
		nonce[4] = 1

		sealed := aead.Seal(nil, nonce, frame, nil)
		require.Len(t, sealed, 1044)
		sum := sha256.Sum256(sealed)
		require.Equal(t, "7b22ad81c48cefb57c588fc16f85ac08118d7e0a28bd3b7e1c7e23c9926b9966", hex.EncodeToString(sum[:]))

		opened, err := aead.Open(nil, nonce, sealed, nil)
		require.NoError(t, err)
		require.Equal(t, frame, opened)
		sealed[0] ^= 1
		_, err = aead.Open(nil, nonce, sealed, nil)
		require.Error(t, err, "a modified frame must not authenticate")
	})
}
