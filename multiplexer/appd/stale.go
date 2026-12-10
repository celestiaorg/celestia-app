package appd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// staleSuffix marks a hidden directory that is being removed.
const staleSuffix = ".stale"

// abandonedStagingAge is how long an extraction staging directory must go
// unmodified before it is treated as abandoned.
const abandonedStagingAge = time.Hour

// stagingInfix appears in the names of the staging directories that
// ensureBinaryDecompressed extracts into (.v<version>.tmp-<random>).
const stagingInfix = ".tmp-"

// PruneStaleBinaries removes extracted binary directories (named v<version>)
// whose version is not in keep and returns the removed paths. It also removes
// extraction staging directories that were abandoned, for example because the
// process was killed mid-extraction. Other entries and symlinks are skipped.
// Each directory is renamed to a hidden path before removal so a partial removal
// never looks like a complete extraction.
func PruneStaleBinaries(keep []string) ([]string, error) {
	dir := getDirectoryForCelestiaAppBinaries()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	cutoff := time.Now().Add(-abandonedStagingAge)
	var removed []string
	var cleanupErr error
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, name)
		staged := path
		if strings.HasPrefix(name, ".") {
			switch {
			case !strings.HasPrefix(name, ".v"):
				continue
			case strings.HasSuffix(name, staleSuffix):
			case strings.Contains(name, stagingInfix):
				abandoned, err := isAbandonedStaging(path, cutoff)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					cleanupErr = errors.Join(cleanupErr, fmt.Errorf("inspect %s: %w", path, err))
				}
				if !abandoned {
					continue
				}
				staged = path + staleSuffix
				if err := os.Rename(path, staged); err != nil {
					if !errors.Is(err, os.ErrNotExist) {
						cleanupErr = errors.Join(cleanupErr, fmt.Errorf("rename %s: %w", path, err))
					}
					continue
				}
			default:
				continue
			}
		} else {
			if !strings.HasPrefix(name, "v") || slices.Contains(keep, name) {
				continue
			}
			staged = filepath.Join(dir, "."+name+staleSuffix)
			if err := os.Rename(path, staged); err != nil {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("rename %s: %w", path, err))
				continue
			}
		}
		if err := os.RemoveAll(staged); err != nil {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove %s: %w", staged, err))
			continue
		}
		removed = append(removed, path)
	}
	return removed, cleanupErr
}

// isAbandonedStaging reports whether the staging directory at path and every
// entry under it were last modified before cutoff. A live extraction keeps
// writing files, so it always has a recent modification time. Symlinks are not
// followed.
func isAbandonedStaging(path string, cutoff time.Time) (bool, error) {
	abandoned := true
	err := filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.ModTime().Before(cutoff) {
			abandoned = false
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return abandoned, nil
}
