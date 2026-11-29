package app_test

import (
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"cosmossdk.io/log"
	"cosmossdk.io/store/changeset"
	"cosmossdk.io/store/changeset/applier"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/test/util"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	tmdb "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/stretchr/testify/require"
)

const (
	changesetChildEnv    = "CELESTIA_CHANGESET_APP_TEST_CHILD"
	changesetChildHashes = "CELESTIA_CHANGESET_APP_TEST_HASHES"
)

// TestChangesetRecordingAcrossUpgrade runs a chain through this binary's
// upgrade handler twice: in a child process with CELESTIA_CHANGESET_OUT set
// (the recorder reads it once per process) and here with it unset. Recording
// must not change any app hash, and the recorded changesets must replay into
// an empty DB with the same app hash at every height, the upgrade height
// included.
func TestChangesetRecordingAcrossUpgrade(t *testing.T) {
	if os.Getenv(changesetChildEnv) == "1" {
		writeRecordedChainHashes(t)
		return
	}
	if os.Getenv(changeset.EnvOut) != "" {
		t.Skipf("%s is set for the whole test process", changeset.EnvOut)
	}
	require.Nil(t, changeset.FromEnv(), "recording must be off unless %s is set", changeset.EnvOut)

	dir := t.TempDir()
	csDir := filepath.Join(dir, "changesets")
	hashFile := filepath.Join(dir, "hashes")
	cmd := exec.Command(os.Args[0], "-test.run=^TestChangesetRecordingAcrossUpgrade$", "-test.count=1")
	cmd.Env = append(os.Environ(),
		changesetChildEnv+"=1",
		changesetChildHashes+"="+hashFile,
		changeset.EnvOut+"="+csDir,
		changeset.EnvBlocksPerFile+"=4", // several files, one boundary inside the upgrade window
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "child process:\n%s", out)

	recorded := readChainHashes(t, hashFile)
	notRecorded := runChainThroughUpgrade(t)
	require.Equal(t, notRecorded, recorded, "recording changed an app hash")

	files, err := filepath.Glob(filepath.Join(csDir, "*"))
	require.NoError(t, err)
	require.Greater(t, len(files), 1, "expected several changeset files")

	expected := func(h int64) ([]byte, bool, error) {
		if h < 1 || h > int64(len(recorded)) {
			return nil, false, nil
		}
		return recorded[h-1], true, nil
	}
	var upgradeOps int
	a, err := applier.Run(tmdb.NewMemDB(), csDir, 0, applier.DefaultOptions(), expected, func(_ *applier.Applier, b *changeset.Block) {
		if b.Height == changesetUpgradeHeight {
			for _, s := range b.Stores {
				if s.Name == upgradetypes.StoreKey {
					upgradeOps += len(s.Ops)
				}
			}
		}
	})
	require.NoError(t, err)
	require.Equal(t, int64(len(recorded)), a.Latest)
	require.Equal(t, int64(len(recorded)), a.CheckedExt, "every height verified against the source chain")
	require.Positive(t, upgradeOps, "the upgrade handler's writes are recorded at the upgrade height")
}

// changesetUpgradeHeight is the height whose PreBlocker runs the upgrade handler.
const changesetUpgradeHeight = 5

// runChainThroughUpgrade commits blocks 1..changesetUpgradeHeight+3 with the
// "v<appconsts.Version>" upgrade plan applied at changesetUpgradeHeight, and
// returns the app hash of every height.
func runChainThroughUpgrade(t *testing.T) [][]byte {
	t.Helper()
	originalHome := app.NodeHome
	app.NodeHome = t.TempDir()
	t.Cleanup(func() { app.NodeHome = originalHome })

	testApp := app.New(log.NewNopLogger(), tmdb.NewMemDB(), nil, 0, 0, util.EmptyAppOptions{}, baseapp.SetChainID(util.ChainID))
	genesisState, _, _ := util.GenesisStateWithSingleValidator(testApp)
	testApp = util.InitialiseTestAppWithGenesis(testApp, app.DefaultConsensusParams(), genesisState)

	name := fmt.Sprintf("v%d", appconsts.Version)
	var hashes [][]byte
	for h := int64(1); h <= changesetUpgradeHeight+3; h++ {
		if h == changesetUpgradeHeight {
			// As the previous binary's EndBlocker does: schedule the plan in
			// committed state before the upgrade height.
			ctx := testApp.NewUncachedContext(false, cmtproto.Header{Height: h - 1, ChainID: util.ChainID, Time: util.GenesisTime})
			require.NoError(t, testApp.UpgradeKeeper.ScheduleUpgrade(ctx, upgradetypes.Plan{Name: name, Height: h}))
		}
		finalizeAndCommit(t, testApp)
		require.Equal(t, h, testApp.LastBlockHeight())
		hashes = append(hashes, testApp.LastCommitID().Hash)
	}
	done, err := testApp.UpgradeKeeper.GetDoneHeight(testApp.NewContext(true), name)
	require.NoError(t, err)
	require.Equal(t, int64(changesetUpgradeHeight), done, "the upgrade handler ran")
	require.NoError(t, testApp.Close())
	return hashes
}

func writeRecordedChainHashes(t *testing.T) {
	require.NotNil(t, changeset.FromEnv(), "recording must be on when %s is set", changeset.EnvOut)
	hashes := runChainThroughUpgrade(t)
	lines := make([]string, len(hashes))
	for i, h := range hashes {
		lines[i] = hex.EncodeToString(h)
	}
	require.NoError(t, os.WriteFile(os.Getenv(changesetChildHashes), []byte(strings.Join(lines, "\n")), 0o600))
}

func readChainHashes(t *testing.T, path string) [][]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	hashes := make([][]byte, 0, strings.Count(string(data), "\n")+1)
	for line := range strings.SplitSeq(string(data), "\n") {
		h, err := hex.DecodeString(line)
		require.NoError(t, err)
		hashes = append(hashes, h)
	}
	return hashes
}
