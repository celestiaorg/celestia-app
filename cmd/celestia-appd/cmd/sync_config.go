package cmd

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"text/template"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/fibre"
	cmtcfg "github.com/cometbft/cometbft/config"
	"github.com/cosmos/cosmos-sdk/client/flags"
	serverconfig "github.com/cosmos/cosmos-sdk/server/config"
	"github.com/creachadair/tomledit"
	"github.com/creachadair/tomledit/parser"
	"github.com/creachadair/tomledit/transform"
	"github.com/pelletier/go-toml/v2"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// configFile is a config file that sync can extend with the binary's defaults.
type configFile struct {
	path      string
	reference []byte
}

func syncConfigCmd() *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use: "sync", Short: "Add missing config.toml, app.toml and Fibre server_config.toml settings and their documentation", Args: cobra.NoArgs,
		// Skip the root loader, which can create files even for a dry run.
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
		RunE: func(cmd *cobra.Command, _ []string) error {
			home, err := configHome(cmd)
			if err != nil {
				return err
			}
			fibreHome, err := cmd.Flags().GetString(flagFibreHome)
			if err != nil {
				return err
			}
			if !cmd.Flags().Changed(flagFibreHome) && os.Getenv(fibre.EnvHome) != "" {
				fibreHome = os.Getenv(fibre.EnvHome)
			}
			consensus, err := renderConsensusConfig()
			if err != nil {
				return err
			}
			appReference, err := renderAppConfig()
			if err != nil {
				return err
			}
			fibreReference, err := renderFibreConfig()
			if err != nil {
				return err
			}
			files := []configFile{
				{path: filepath.Join(home, "config", "config.toml"), reference: consensus},
				{path: filepath.Join(home, "config", "app.toml"), reference: appReference},
				{path: fibre.DefaultConfigPath(fibreHome), reference: fibreReference},
			}
			// Hosts that run only the node or only Fibre have just one of the files.
			var present []configFile
			for _, file := range files {
				info, err := os.Lstat(file.path)
				if os.IsNotExist(err) {
					cmd.Printf("%s not found at %s, skipping\n", filepath.Base(file.path), file.path)
					continue
				}
				// Dry run every file first, so a broken one leaves the others untouched.
				added, _, err := syncConfigFile(file.path, file.reference, true)
				if err != nil {
					return err
				}
				willWrite := len(added) > 0 && !dryRun
				if willWrite && isReadOnly(info) {
					return fmt.Errorf("config is read-only: %s", file.path)
				}
				present = append(present, file)
			}
			if len(present) == 0 {
				return fmt.Errorf("no config files found")
			}
			for _, file := range present {
				name := filepath.Base(file.path)
				added, backup, err := syncConfigFile(file.path, file.reference, dryRun)
				if err != nil {
					return err
				}
				switch {
				case len(added) == 0:
					cmd.Printf("%s is up to date\n", name)
				case dryRun:
					cmd.Printf("Settings to add to %s: %s\n", name, strings.Join(added, ", "))
				default:
					cmd.Printf("Added settings to %s: %s\nBackup: %s\n", name, strings.Join(added, ", "), backup)
				}
			}
			return nil
		},
	}
	cmd.Flags().String(flags.FlagHome, app.NodeHome, "The application home directory")
	cmd.Flags().String(flagFibreHome, fibre.DefaultHome(), fmt.Sprintf("The Fibre home directory (or set %s)", fibre.EnvHome))
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show missing settings without modifying files")
	return cmd
}

const flagFibreHome = "fibre-home"

// configHome returns the --home flag, or the <binary>_HOME environment
// variable when the flag is not set.
func configHome(cmd *cobra.Command) (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	v := viper.New()
	v.SetEnvPrefix(filepath.Base(executable))
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	v.AutomaticEnv()
	if err := v.BindPFlag(flags.FlagHome, cmd.Flags().Lookup(flags.FlagHome)); err != nil {
		return "", err
	}
	return v.GetString(flags.FlagHome), nil
}

func renderConsensusConfig() ([]byte, error) {
	var reference bytes.Buffer
	err := cmtcfg.RenderConfig(&reference, app.DefaultConsensusConfig())
	return reference.Bytes(), err
}

// renderAppConfig renders app.toml with the SDK defaults. They match the values
// the start command uses for settings missing from the file, so adding a
// setting does not change the node's effective configuration.
func renderAppConfig() ([]byte, error) {
	tmpl, err := template.New("app.toml").Parse(app.AppConfigTemplate)
	if err != nil {
		return nil, err
	}
	var reference bytes.Buffer
	err = tmpl.Execute(&reference, serverconfig.DefaultConfig())
	return reference.Bytes(), err
}

// renderFibreConfig renders server_config.toml as the Fibre server saves it.
func renderFibreConfig() ([]byte, error) {
	return toml.Marshal(fibre.DefaultServerConfig())
}

// mergeConfig adds missing documented settings while preserving existing values and comments.
func mergeConfig(original, reference []byte) ([]byte, []string, error) {
	var before map[string]any
	if err := toml.Unmarshal(original, &before); err != nil {
		return nil, nil, err
	}
	current, err := tomledit.Parse(bytes.NewReader(original))
	if err != nil {
		return nil, nil, err
	}
	template, err := tomledit.Parse(bytes.NewReader(reference))
	if err != nil {
		return nil, nil, err
	}
	present := make(map[string]bool)
	current.Scan(func(key parser.Key, _ *tomledit.Entry) bool {
		present[strings.ToLower(key.String())] = true
		return true
	})
	var added []string
	for _, section := range append([]*tomledit.Section{template.Global}, template.Sections...) {
		if section == nil {
			continue
		}
		if section.Heading != nil && section.IsArray {
			return nil, nil, fmt.Errorf("unsupported template section %s", section.TableName())
		}
		name := section.TableName()
		actual, err := existingTable(before, name)
		if err != nil {
			return nil, nil, err
		}
		destination := current.Global
		var prefix parser.Key
		if len(actual) == len(name) {
			// Add to the closest existing table, as dotted keys if its own heading is absent.
			depth := len(actual)
			for ; depth > 0; depth-- {
				if table := transform.FindTable(current, actual[:depth]...); table != nil {
					destination = table.Section
					break
				}
			}
			prefix = actual[depth:]
		} else {
			heading := *section.Heading
			heading.Name = append(append(parser.Key(nil), actual...), name[len(actual):]...)
			destination = &tomledit.Section{Heading: &heading}
			current.Sections = append(current.Sections, destination)
		}
		for _, item := range section.Items {
			kv, ok := item.(*parser.KeyValue)
			if !ok {
				continue
			}
			full := append(append(parser.Key(nil), name...), kv.Name...)
			if present[strings.ToLower(full.String())] {
				continue
			}
			added = append(added, strings.Join(full, "."))
			copyKV := *kv
			copyKV.Name = append(append(parser.Key(nil), prefix...), kv.Name...)
			transform.InsertMapping(destination, &copyKV, false)
		}
	}
	if len(added) == 0 {
		return original, nil, nil
	}
	var result bytes.Buffer
	if err := tomledit.Format(&result, current); err != nil {
		return nil, nil, err
	}
	var actual map[string]any
	if err := toml.Unmarshal(result.Bytes(), &actual); err != nil {
		return nil, nil, fmt.Errorf("cannot safely extend config: %w", err)
	}
	if !configValuesPreserved(before, actual) {
		return nil, nil, fmt.Errorf("config update would change existing values")
	}
	return result.Bytes(), added, nil
}

// configValuesPreserved allows additions but rejects changes to existing values.
func configValuesPreserved(before, after map[string]any) bool {
	for key, value := range before {
		if table, ok := value.(map[string]any); ok {
			updated, ok := after[key].(map[string]any)
			if !ok || !configValuesPreserved(table, updated) {
				return false
			}
		} else if !reflect.DeepEqual(value, after[key]) {
			return false
		}
	}
	return true
}

// existingTable returns the longest prefix of name that the config defines, in the config's spelling.
// It reads the original values, so a table added during the merge relies on the template listing parents first.
func existingTable(values map[string]any, name parser.Key) (parser.Key, error) {
	var actual parser.Key
	for _, key := range name {
		actualKey, exists, err := configKey(values, key)
		if err != nil || !exists {
			return actual, err
		}
		actual = append(actual, actualKey)
		table, ok := values[actualKey].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("config key %s is not a table", strings.Join(actual, "."))
		}
		values = table
	}
	return actual, nil
}

// Match the SDK's case-insensitive keys without introducing ambiguous duplicates.
func configKey(values map[string]any, key string) (string, bool, error) {
	var actual string
	var found bool
	for candidate := range values {
		if strings.EqualFold(candidate, key) {
			if found {
				return "", false, fmt.Errorf("ambiguous config key %s", key)
			}
			actual, found = candidate, true
		}
	}
	return actual, found, nil
}

// readConfigFile reads a config file that must be a regular file without
// other links. A missing file gives an error satisfying os.IsNotExist.
func readConfigFile(path string) (os.FileInfo, []byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || stat.Nlink != 1 {
		return nil, nil, fmt.Errorf("config must be a regular file without links: %s", path)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	return info, contents, nil
}

func syncConfigFile(path string, reference []byte, dryRun bool) ([]string, string, error) {
	info, original, err := readConfigFile(path)
	if err != nil {
		return nil, "", err
	}
	updated, added, err := mergeConfig(original, reference)
	if err != nil || len(added) == 0 || dryRun {
		return added, "", err
	}
	backup, err := replaceConfigFile(path, original, updated, info)
	return added, backup, err
}

func isReadOnly(info os.FileInfo) bool {
	return info.Mode().Perm()&0o222 == 0
}

// configUpdate is a config rewrite whose new contents and backup are written
// next to the file, ready to be checked and renamed into place.
type configUpdate struct {
	path, temp, backup string
	original           []byte
	info               os.FileInfo
	committed          bool
}

func prepareConfigUpdate(path string, original, updated []byte, info os.FileInfo) (*configUpdate, error) {
	if isReadOnly(info) {
		return nil, fmt.Errorf("config is read-only: %s", path)
	}
	temp, err := writeConfigTemp(path, ".tmp-*", updated, info)
	if err != nil {
		return nil, err
	}
	backup, err := writeConfigTemp(path, ".backup-*", original, info)
	if err != nil {
		os.Remove(temp)
		return nil, err
	}
	return &configUpdate{path: path, temp: temp, backup: backup, original: original, info: info}, nil
}

// checkUnchanged rejects the update if the file changed since it was read, so
// an operator edit made while preparing the update is not overwritten.
func (u *configUpdate) checkUnchanged() error {
	stat := u.info.Sys().(*syscall.Stat_t)
	current, err := os.Lstat(u.path)
	if err != nil {
		return err
	}
	contents, err := os.ReadFile(u.path)
	if err != nil {
		return err
	}
	currentStat, ok := current.Sys().(*syscall.Stat_t)
	if !ok || currentStat.Nlink != 1 || currentStat.Uid != stat.Uid || currentStat.Gid != stat.Gid ||
		!os.SameFile(u.info, current) || u.info.Mode() != current.Mode() || !u.info.ModTime().Equal(current.ModTime()) || !bytes.Equal(u.original, contents) {
		return fmt.Errorf("config changed while preparing update: %s", u.path)
	}
	return nil
}

// discard removes the files of an update that was not renamed into place.
func (u *configUpdate) discard() {
	if !u.committed {
		os.Remove(u.temp)
		os.Remove(u.backup)
	}
}

// renameFile is os.Rename, replaceable in tests.
var renameFile = os.Rename

// commitConfigUpdates checks that no file changed, then renames each new file
// into place and syncs its directory. On failure the error lists the files
// already replaced and their backups.
func commitConfigUpdates(updates []*configUpdate) error {
	for _, u := range updates {
		if err := u.checkUnchanged(); err != nil {
			return err
		}
	}
	for _, u := range updates {
		err := renameFile(u.temp, u.path)
		if err == nil {
			u.committed = true
			err = syncDir(filepath.Dir(u.path))
		}
		if err != nil {
			return withReplacedFiles(err, updates)
		}
	}
	return nil
}

// withReplacedFiles adds the replaced files and their backups to err.
func withReplacedFiles(err error, updates []*configUpdate) error {
	var replaced []string
	for _, u := range updates {
		if u.committed {
			replaced = append(replaced, fmt.Sprintf("%s (backup: %s)", u.path, u.backup))
		}
	}
	if len(replaced) == 0 {
		return err
	}
	return fmt.Errorf("%w; already replaced, restore from backup if needed: %s", err, strings.Join(replaced, ", "))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// replaceConfigFile replaces path with updated and returns the backup of original.
func replaceConfigFile(path string, original, updated []byte, info os.FileInfo) (string, error) {
	u, err := prepareConfigUpdate(path, original, updated, info)
	if err != nil {
		return "", err
	}
	defer u.discard()
	if err := commitConfigUpdates([]*configUpdate{u}); err != nil {
		return "", err
	}
	return u.backup, nil
}

func writeConfigTemp(path, suffix string, contents []byte, info os.FileInfo) (name string, err error) {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+suffix)
	if err != nil {
		return "", err
	}
	name = f.Name()
	defer func() {
		if err != nil {
			os.Remove(name)
		}
	}()
	defer f.Close()
	stat := info.Sys().(*syscall.Stat_t)
	if err = f.Chown(int(stat.Uid), int(stat.Gid)); err != nil {
		return name, err
	}
	if err = f.Chmod(info.Mode().Perm()); err != nil {
		return name, err
	}
	if _, err = f.Write(contents); err != nil {
		return name, err
	}
	if err = f.Sync(); err != nil {
		return name, err
	}
	return name, f.Close()
}
