package user_test

import (
	"testing"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	"github.com/celestiaorg/celestia-app/v12/pkg/user"
	"github.com/cosmos/cosmos-sdk/crypto/hd"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	sdktypes "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// A key that is on the keyring but whose account was not passed to NewSigner
// must produce an error from SignTx and CreateTx, not a nil pointer panic.
func TestSignerUnloadedAccountReturnsError(t *testing.T) {
	encCfg := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	kr := keyring.NewInMemory(encCfg.Codec)
	addrs := make([]sdktypes.AccAddress, 2)
	for i, name := range []string{"a", "b"} {
		path := hd.CreateHDPath(sdktypes.CoinType, 0, uint32(i)).String()
		rec, _, err := kr.NewMnemonic(name, keyring.English, path, keyring.DefaultBIP39Passphrase, hd.Secp256k1)
		require.NoError(t, err)
		addrs[i], err = rec.GetAddress()
		require.NoError(t, err)
	}

	signer, err := user.NewSigner(kr, encCfg.TxConfig, "test-chain", user.NewAccount("a", 1, 0))
	require.NoError(t, err)

	msg := banktypes.NewMsgSend(addrs[1], addrs[0], sdktypes.NewCoins(sdktypes.NewInt64Coin("utia", 1)))

	require.NotPanics(t, func() {
		_, _, _, err = signer.SignTx([]sdktypes.Msg{msg})
	})
	require.ErrorContains(t, err, "not loaded")

	require.NotPanics(t, func() {
		_, _, err = signer.CreateTx([]sdktypes.Msg{msg})
	})
	require.ErrorContains(t, err, "not loaded")
}
