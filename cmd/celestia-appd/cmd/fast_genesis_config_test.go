package cmd

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var updateFastGenesisGolden = flag.Bool("update-fast-genesis", false, "regenerate testdata/fast_genesis_sync/*.golden")

// fastGenesisHome returns a home holding testdata/fast_genesis_sync/config_old.toml
// (config.toml of an older build: db_wal_fsync = "catchup", no max_requesters)
// and testdata/app_v3.toml.
func fastGenesisHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, "config"), 0o755))
	for src, dst := range map[string]string{
		"testdata/fast_genesis_sync/config_old.toml": "config.toml",
		"testdata/app_v3.toml":                       "app.toml",
	} {
		data, err := os.ReadFile(src)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(home, "config", dst), data, 0o600))
	}
	return home
}

func checkGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", "fast_genesis_sync", name)
	if *updateFastGenesisGolden {
		require.NoError(t, os.WriteFile(path, got, 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "missing %s; generate it with -update-fast-genesis", path)
	require.Equal(t, string(want), string(got))
}

// TestFastGenesisSyncGolden locks the files and the report the command writes;
// regenerate them with
//
//	go test ./cmd/celestia-appd/cmd -run TestFastGenesisSyncGolden -update-fast-genesis
func TestFastGenesisSyncGolden(t *testing.T) {
	home := fastGenesisHome(t)
	var out bytes.Buffer
	require.NoError(t, runFastGenesisSync(&out, home, false))
	report := regexpBackup(out.String(), home)
	checkGolden(t, "output.txt.golden", []byte(report))
	for _, name := range []string{"config.toml", "app.toml"} {
		got, err := os.ReadFile(filepath.Join(home, "config", name))
		require.NoError(t, err)
		checkGolden(t, name+".golden", got)
	}

	t.Log("the node loads the recommended values")
	sctx := startContext(t, home)
	require.Equal(t, "auto", sctx.Config.Storage.DBWALFsync)
	require.Equal(t, "catchup", sctx.Config.BlockSync.Speedups)
	require.Equal(t, 160, sctx.Config.BlockSync.MaxRequesters)
	require.Equal(t, "null", sctx.Config.TxIndex.Indexer)
	require.True(t, sctx.Config.ParallelCommitVerify)
	for key, want := range map[string]string{
		"pruning":                          "everything",
		"min-retain-blocks":                "0",
		"state-sync.snapshot-interval":     "0",
		"iavl-disable-fastnode":            "true",
		"performance.speedups":             "catchup",
		"performance.deferred-persistence": "sync",
		"performance.inter-block-cache":    "sync-only",
		"performance.delivertx-batch":      "true",
	} {
		require.Equal(t, want, fmt.Sprint(sctx.Viper.Get(key)), key)
	}

	t.Log("a second run changes nothing")
	out.Reset()
	require.NoError(t, runFastGenesisSync(&out, home, false))
	require.Contains(t, out.String(), "config.toml already has the recommended settings")
	require.Contains(t, out.String(), "app.toml already has the recommended settings")
	entries, err := os.ReadDir(filepath.Join(home, "config"))
	require.NoError(t, err)
	require.Len(t, entries, 4, "one backup per file from the first run only")
}

// regexpBackup replaces the random backup paths and the home in a report.
func regexpBackup(report, home string) string {
	lines := make([]string, 0, strings.Count(report, "\n")+1)
	for line := range strings.SplitSeq(report, "\n") {
		if strings.HasPrefix(line, "Backup: ") {
			line = "Backup: <backup>"
		}
		lines = append(lines, strings.ReplaceAll(line, home, "<home>"))
	}
	return strings.Join(lines, "\n")
}

func TestFastGenesisSyncDryRun(t *testing.T) {
	home := fastGenesisHome(t)
	before := readConfigDir(t, home)
	var out bytes.Buffer
	require.NoError(t, runFastGenesisSync(&out, home, true))
	require.Equal(t, before, readConfigDir(t, home), "a dry run writes nothing")
	require.Contains(t, out.String(), "Changes to config.toml (dry run, not written):")
	require.Contains(t, out.String(), `storage.db_wal_fsync: "catchup" -> "auto"`)
	require.NotContains(t, out.String(), "Backup:")
}

// An explicit db_wal_fsync = "always" is kept; operator comments stay.
func TestFastGenesisSyncKeepsAlways(t *testing.T) {
	reference, err := renderConsensusConfig()
	require.NoError(t, err)
	original := []byte("# mine\n[storage]\ndb_wal_fsync = 'always' # keep\n[blocksync]\nmax_requesters = 40\n")
	updated, changes, err := applyFastGenesisSettings(original, reference, fastGenesisConsensus)
	require.NoError(t, err)
	require.Contains(t, changes, `storage.db_wal_fsync = 'always' kept`)
	require.Contains(t, changes, "blocksync.max_requesters: 40 -> 160")
	require.Contains(t, string(updated), "# mine\n")
	require.Contains(t, string(updated), "db_wal_fsync = 'always'  # keep")
	require.Contains(t, string(updated), "max_requesters = 160")
}

// A hand-formatted file that already has every value, or keeps one, is not
// rewritten or backed up.
func TestFastGenesisSyncNoRewriteWithoutChanges(t *testing.T) {
	reference, err := renderConsensusConfig()
	require.NoError(t, err)
	for _, wal := range []string{`"auto"`, `'always'`} {
		original := []byte("parallel_commit_verify=true   # mine\n[blocksync]\nspeedups='catchup'\nmax_requesters   =   160\n" +
			"[tx_index]\nindexer = \"null\"\n[storage]\ndb_wal_fsync=" + wal + "\n")
		updated, changes, err := applyFastGenesisSettings(original, reference, fastGenesisConsensus)
		require.NoError(t, err)
		require.Equal(t, string(original), string(updated))

		home := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(home, "config"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(home, "config", "config.toml"), original, 0o600))
		var out bytes.Buffer
		require.NoError(t, runFastGenesisSync(&out, home, false))
		require.Contains(t, out.String(), "config.toml already has the recommended settings")
		for _, c := range changes {
			require.Contains(t, out.String(), c)
		}
		require.Equal(t, map[string]string{"config.toml": string(original)}, readConfigDir(t, home), "no rewrite and no backup")
	}
}

// Both files are checked for concurrent edits before either is replaced.
func TestCommitConfigUpdatesChecksAllFirst(t *testing.T) {
	dir := t.TempDir()
	updates := make([]*configUpdate, 0, 2)
	for _, name := range []string{"config.toml", "app.toml"} {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte("a = 1\n"), 0o600))
		info, original, err := readConfigFile(path)
		require.NoError(t, err)
		u, err := prepareConfigUpdate(path, original, []byte("a = 2\n"), info)
		require.NoError(t, err)
		updates = append(updates, u)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "app.toml"), []byte("a = 3\n"), 0o600))
	require.ErrorContains(t, commitConfigUpdates(updates), "config changed while preparing update")
	for _, u := range updates {
		u.discard()
	}
	files := make(map[string]string)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		require.NoError(t, err)
		files[e.Name()] = string(data)
	}
	require.Equal(t, map[string]string{"config.toml": "a = 1\n", "app.toml": "a = 3\n"}, files, "neither file replaced, no leftovers")
}

func TestFastGenesisSyncErrors(t *testing.T) {
	var out bytes.Buffer
	require.ErrorContains(t, runFastGenesisSync(&out, t.TempDir(), false), "no config files found")

	home := fastGenesisHome(t)
	require.NoError(t, os.WriteFile(filepath.Join(home, "config", "app.toml"), []byte("[performance\n"), 0o600))
	before := readConfigDir(t, home)
	require.Error(t, runFastGenesisSync(&out, home, false))
	require.Equal(t, before, readConfigDir(t, home), "a broken file leaves the others untouched")
}

func readConfigDir(t *testing.T, home string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	entries, err := os.ReadDir(filepath.Join(home, "config"))
	require.NoError(t, err)
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(home, "config", e.Name()))
		require.NoError(t, err)
		files[e.Name()] = string(data)
	}
	return files
}

// A failed second rename reports the file already replaced and its backup.
func TestCommitConfigUpdatesReportsReplaced(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "config")
	require.NoError(t, os.Mkdir(dir, 0o700))
	updates := make([]*configUpdate, 0, 2)
	for _, name := range []string{"config.toml", "app.toml"} {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte("a = 1\n"), 0o600))
		info, original, err := readConfigFile(path)
		require.NoError(t, err)
		u, err := prepareConfigUpdate(path, original, []byte("a = 2\n"), info)
		require.NoError(t, err)
		updates = append(updates, u)
	}
	calls := 0
	renameFile = func(from, to string) error {
		if calls++; calls == 2 {
			return errors.New("rename failed")
		}
		return os.Rename(from, to)
	}
	t.Cleanup(func() { renameFile = os.Rename })
	err := commitConfigUpdates(updates)
	require.ErrorContains(t, err, "rename failed")
	require.ErrorContains(t, err, updates[0].path+" (backup: "+updates[0].backup+")")
	require.NotContains(t, err.Error(), updates[1].path)
	for _, u := range updates {
		u.discard()
	}
	backup, err := os.ReadFile(updates[0].backup)
	require.NoError(t, err)
	require.Equal(t, "a = 1\n", string(backup))
	require.Equal(t, map[string]string{"config.toml": "a = 2\n", "app.toml": "a = 1\n", filepath.Base(updates[0].backup): "a = 1\n"}, readConfigDir(t, home))
}
