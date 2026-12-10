package cmd

import (
	"testing"

	"github.com/celestiaorg/celestia-app/v13/multiplexer/abci"
	"github.com/celestiaorg/celestia-app/v13/multiplexer/appd"
	"github.com/stretchr/testify/require"
)

func TestBinariesToKeep(t *testing.T) {
	binary := func(tag string) *appd.Appd {
		a, err := appd.New(tag, []byte("compressed"))
		require.NoError(t, err)
		return a
	}
	v3, v4, v10, v11 := binary("v3.13.0"), binary("v4.1.0"), binary("v10.6.0"), binary("v11.0.0")
	versions := abci.Versions{
		newVersion(1, v3), newVersion(2, v3), newVersion(3, v3),
		newVersion(4, v4), newVersion(10, v10), newVersion(11, v11),
		newVersion(12, nil), // the native app has no extracted binary
	}

	tests := []struct {
		name       string
		appVersion uint64
		want       []string
	}{
		{"no state keeps every binary", 0, []string{"v3.13.0", "v3.13.0", "v3.13.0", "v4.1.0", "v10.6.0", "v11.0.0"}},
		{"genesis app version keeps every binary", 1, []string{"v3.13.0", "v3.13.0", "v3.13.0", "v4.1.0", "v10.6.0", "v11.0.0"}},
		{"a binary shared with a current version is kept", 2, []string{"v3.13.0", "v3.13.0", "v4.1.0", "v10.6.0", "v11.0.0"}},
		{"older binaries are dropped", 10, []string{"v10.6.0", "v11.0.0"}},
		{"only the current binary at its version", 11, []string{"v11.0.0"}},
		{"the native app keeps no binary", 12, []string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.ElementsMatch(t, tc.want, binariesToKeep(versions, tc.appVersion))
		})
	}
}
