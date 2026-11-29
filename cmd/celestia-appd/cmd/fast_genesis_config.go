package cmd

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/creachadair/tomledit"
	"github.com/creachadair/tomledit/parser"
	"github.com/pelletier/go-toml/v2"
	"github.com/spf13/cobra"
)

// fastGenesisSetting is one setting recommended for a sync from genesis.
type fastGenesisSetting struct {
	key   string // dotted key
	value string // TOML literal
	// doc documents a key the binary's template lacks (read by embedded apps).
	doc string
	// keep lists current values (TOML literals) that are left alone.
	keep []string
	// note explains a change from a value in replaces (TOML literals).
	note     string
	replaces []string
}

// fastGenesisConsensus are the config.toml settings for a sync from genesis.
var fastGenesisConsensus = []fastGenesisSetting{
	{key: "parallel_commit_verify", value: "true"},
	{key: "blocksync.speedups", value: `"catchup"`},
	{key: "blocksync.max_requesters", value: "160"},
	{key: "tx_index.indexer", value: `"null"`},
	{
		key: "storage.db_wal_fsync", value: `"auto"`, keep: []string{`"always"`}, replaces: []string{`"catchup"`},
		note: `replaces the default of older builds; "auto" fsyncs on validators and skips fsyncs only while a non-validator catches up`,
	},
}

// fastGenesisApp are the app.toml settings for a sync from genesis.
var fastGenesisApp = []fastGenesisSetting{
	{key: "pruning", value: `"everything"`},
	{key: "min-retain-blocks", value: "0"},
	{key: "iavl-disable-fastnode", value: "true"},
	{key: "state-sync.snapshot-interval", value: "0"},
	{key: "performance.speedups", value: `"catchup"`},
	{key: "performance.execution-caches", value: "true"},
	{key: "performance.parallel-commit", value: "true"},
	{key: "performance.async-pruning", value: "true"},
	{key: "performance.deferred-persistence", value: `"sync"`},
	{key: "performance.signature-preverify", value: "true", doc: "Verify the signatures of a v1-v3 block in parallel before executing it (read by the v3 app)."},
	{key: "performance.delivertx-batch", value: "true", doc: "Send all transactions of a v1-v3 block to the v3 app in one call (read by the multiplexer)."},
	{key: "performance.inter-block-cache", value: `"sync-only"`, doc: `Inter-block cache of the v4-v8 apps: "sync-only" turns it on and refuses transactions and queries while they run; "off" keeps it off.`},
}

// fastGenesisRestore lists settings to restore once the node has caught up.
const fastGenesisRestore = "pruning, min-retain-blocks, state-sync.snapshot-interval and tx_index.indexer"

func fastGenesisSyncCmd() *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "fast-genesis-sync",
		Short: "Write the recommended settings for a sync from genesis into config.toml and app.toml",
		Long: `Write the recommended settings for a sync from genesis into config.toml and app.toml.
Comments and other settings are kept, and each changed file is backed up first.
Restore ` + fastGenesisRestore + ` after the node has caught up.`,
		Args: cobra.NoArgs,
		// Skip the root loader, which can create files even for a dry run.
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
		RunE: func(cmd *cobra.Command, _ []string) error {
			home, err := configHome(cmd)
			if err != nil {
				return err
			}
			return runFastGenesisSync(cmd.OutOrStdout(), home, dryRun)
		},
	}
	cmd.Flags().String(flags.FlagHome, app.NodeHome, "The application home directory")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show the changes without modifying files")
	return cmd
}

// runFastGenesisSync applies the recommended settings to the config files in home.
func runFastGenesisSync(out io.Writer, home string, dryRun bool) error {
	consensus, err := renderConsensusConfig()
	if err != nil {
		return err
	}
	appReference, err := renderAppConfig()
	if err != nil {
		return err
	}
	files := []struct {
		path      string
		reference []byte
		settings  []fastGenesisSetting
	}{
		{filepath.Join(home, "config", "config.toml"), consensus, fastGenesisConsensus},
		{filepath.Join(home, "config", "app.toml"), appReference, fastGenesisApp},
	}
	type result struct {
		path     string
		original []byte
		updated  []byte
		changes  []string
		info     os.FileInfo
	}
	// Prepare every file first, so a broken one leaves the others untouched.
	var results []result
	for _, f := range files {
		info, original, err := readConfigFile(f.path)
		if os.IsNotExist(err) {
			fmt.Fprintf(out, "%s not found at %s, skipping\n", filepath.Base(f.path), f.path)
			continue
		} else if err != nil {
			return err
		}
		updated, changes, err := applyFastGenesisSettings(original, f.reference, f.settings)
		if err != nil {
			return fmt.Errorf("%s: %w", f.path, err)
		}
		if !dryRun && !bytes.Equal(original, updated) && isReadOnly(info) {
			return fmt.Errorf("config is read-only: %s", f.path)
		}
		results = append(results, result{f.path, original, updated, changes, info})
	}
	if len(results) == 0 {
		return fmt.Errorf("no config files found")
	}
	// Write every new file and backup, then check that neither file changed
	// before renaming either into place.
	var updates []*configUpdate
	defer func() {
		for _, u := range updates {
			u.discard()
		}
	}()
	backups := make(map[string]string)
	for _, r := range results {
		if dryRun || bytes.Equal(r.original, r.updated) {
			continue
		}
		u, err := prepareConfigUpdate(r.path, r.original, r.updated, r.info)
		if err != nil {
			return err
		}
		updates = append(updates, u)
		backups[r.path] = u.backup
	}
	if err := commitConfigUpdates(updates); err != nil {
		return err
	}
	for _, r := range results {
		name := filepath.Base(r.path)
		switch {
		case bytes.Equal(r.original, r.updated):
			fmt.Fprintf(out, "%s already has the recommended settings\n", name)
		case dryRun:
			fmt.Fprintf(out, "Changes to %s (dry run, not written):\n", name)
		default:
			fmt.Fprintf(out, "Changed %s:\n", name)
		}
		for _, c := range r.changes {
			fmt.Fprintf(out, "  %s\n", c)
		}
		if backup, ok := backups[r.path]; ok {
			fmt.Fprintf(out, "Backup: %s\n", backup)
		}
	}
	fmt.Fprintf(out, "Restore %s after the node has caught up.\n", fastGenesisRestore)
	return nil
}

// applyFastGenesisSettings sets settings in original, adding missing keys with
// the reference's documentation, and returns the result and one line per
// setting that changed or was kept. If no setting was added or changed it
// returns original unchanged.
func applyFastGenesisSettings(original, reference []byte, settings []fastGenesisSetting) ([]byte, []string, error) {
	documented, err := tomledit.Parse(bytes.NewReader(reference))
	if err != nil {
		return nil, nil, err
	}
	var changes []string
	modified := false
	// Add missing keys, with their recommended values, through the sync merge.
	merged, added, err := mergeConfig(original, fastGenesisReference(documented, settings))
	if err != nil {
		return nil, nil, err
	}
	wasAdded := make(map[string]bool)
	for _, k := range added {
		wasAdded[strings.ToLower(k)] = true
	}
	doc, err := tomledit.Parse(bytes.NewReader(merged))
	if err != nil {
		return nil, nil, err
	}
	for _, s := range settings {
		if wasAdded[strings.ToLower(s.key)] {
			changes = append(changes, fmt.Sprintf("%s = %s (added)", s.key, s.value))
			modified = true
			continue
		}
		entry := findEntry(doc, s.key)
		if entry == nil {
			return nil, nil, fmt.Errorf("cannot find %s", s.key)
		}
		current := entry.Value.X.String()
		if sameTOMLValue(current, s.value) {
			continue
		}
		if anyTOMLValue(current, s.keep) {
			changes = append(changes, fmt.Sprintf("%s = %s kept", s.key, current))
			continue
		}
		value, err := parser.ParseValue(s.value)
		if err != nil {
			return nil, nil, err
		}
		entry.Value.X = value.X
		change := fmt.Sprintf("%s: %s -> %s", s.key, current, s.value)
		if s.note != "" && anyTOMLValue(current, s.replaces) {
			change += " (" + s.note + ")"
		}
		changes = append(changes, change)
		modified = true
	}
	if !modified {
		return original, changes, nil
	}
	var result bytes.Buffer
	if err := tomledit.Format(&result, doc); err != nil {
		return nil, nil, err
	}
	if err := checkFastGenesisResult(original, result.Bytes(), settings); err != nil {
		return nil, nil, err
	}
	return result.Bytes(), changes, nil
}

// fastGenesisReference returns a config holding settings with their
// recommended values and the documentation of the binary's template.
func fastGenesisReference(documented *tomledit.Document, settings []fastGenesisSetting) []byte {
	var global, tables bytes.Buffer
	var order []string
	byTable := make(map[string][]string)
	for _, s := range settings {
		comment := "# " + s.doc + "\n"
		if e := findEntry(documented, s.key); e != nil {
			comment = ""
			for _, line := range e.Block.Clean() {
				comment += line + "\n"
			}
		}
		table, name := "", s.key
		if i := strings.LastIndex(s.key, "."); i >= 0 {
			table, name = s.key[:i], s.key[i+1:]
		}
		line := comment + name + " = " + s.value + "\n"
		if table == "" {
			global.WriteString(line)
			continue
		}
		if _, ok := byTable[table]; !ok {
			order = append(order, table)
		}
		byTable[table] = append(byTable[table], line)
	}
	for _, table := range order {
		fmt.Fprintf(&tables, "[%s]\n%s", table, strings.Join(byTable[table], ""))
	}
	return append(global.Bytes(), tables.Bytes()...)
}

// findEntry returns the mapping for a dotted key, matched case-insensitively
// like the SDK's config loader, or nil.
func findEntry(doc *tomledit.Document, key string) *tomledit.Entry {
	var found *tomledit.Entry
	doc.Scan(func(k parser.Key, e *tomledit.Entry) bool {
		if e.IsMapping() && strings.EqualFold(k.String(), key) {
			found = e
			return false
		}
		return true
	})
	return found
}

// decodeTOMLValue decodes a TOML literal; strings are lowercased, as the
// settings here are read case-insensitively.
func decodeTOMLValue(literal string) (any, bool) {
	var m map[string]any
	if err := toml.Unmarshal([]byte("v = "+literal), &m); err != nil {
		return nil, false
	}
	if s, ok := m["v"].(string); ok {
		return strings.ToLower(strings.TrimSpace(s)), true
	}
	return m["v"], true
}

func sameTOMLValue(a, b string) bool {
	x, okX := decodeTOMLValue(a)
	y, okY := decodeTOMLValue(b)
	return okX && okY && reflect.DeepEqual(x, y)
}

// anyTOMLValue reports whether current equals one of the literals.
func anyTOMLValue(current string, literals []string) bool {
	for _, k := range literals {
		if sameTOMLValue(current, k) {
			return true
		}
	}
	return false
}

// checkFastGenesisResult checks that each setting has its recommended (or
// kept) value in updated and that no other value changed.
func checkFastGenesisResult(original, updated []byte, settings []fastGenesisSetting) error {
	var before, after map[string]any
	if err := toml.Unmarshal(original, &before); err != nil {
		return err
	}
	if err := toml.Unmarshal(updated, &after); err != nil {
		return fmt.Errorf("cannot safely update config: %w", err)
	}
	for _, s := range settings {
		path := strings.Split(s.key, ".")
		if !hasValue(after, path, append([]string{s.value}, s.keep...)) {
			return fmt.Errorf("config update did not set %s", s.key)
		}
		deleteKey(before, path)
		deleteKey(after, path)
	}
	if !configValuesPreserved(before, after) {
		return fmt.Errorf("config update would change other values")
	}
	return nil
}

// hasValue reports whether a dotted key, matched case-insensitively, has one
// of the values (TOML literals).
func hasValue(values map[string]any, path []string, literals []string) bool {
	for k, v := range values {
		if !strings.EqualFold(k, path[0]) {
			continue
		}
		if len(path) > 1 {
			table, ok := v.(map[string]any)
			return ok && hasValue(table, path[1:], literals)
		}
		if s, ok := v.(string); ok {
			v = strings.ToLower(strings.TrimSpace(s))
		}
		for _, l := range literals {
			if want, ok := decodeTOMLValue(l); ok && reflect.DeepEqual(v, want) {
				return true
			}
		}
		return false
	}
	return false
}

// deleteKey removes a dotted key from decoded TOML, matching case-insensitively.
func deleteKey(values map[string]any, path []string) {
	for k, v := range values {
		if !strings.EqualFold(k, path[0]) {
			continue
		}
		if len(path) == 1 {
			delete(values, k)
		} else if table, ok := v.(map[string]any); ok {
			deleteKey(table, path[1:])
		}
	}
}
