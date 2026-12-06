package watcher

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/fsnotify/fsnotify"
)

// addDirectoryWatch retries only a child that vanished during directory
// enumeration. Kqueue registers the directory before listing its children, so
// the partial watch must be removed before retrying; Add alone skips the scan.
func addDirectoryWatch(path string, add, remove func(string) error) error {
	for attempt := 0; attempt < 3; attempt++ {
		errAdd := add(path)
		if errAdd == nil {
			return nil
		}
		var pathErr *os.PathError
		if !errors.Is(errAdd, os.ErrNotExist) || !errors.As(errAdd, &pathErr) {
			return errAdd
		}
		directory, errAbsDir := filepath.Abs(path)
		missing, errAbsMissing := filepath.Abs(pathErr.Path)
		if errAbsDir != nil || errAbsMissing != nil || filepath.Dir(missing) != directory {
			return errAdd
		}
		info, errStat := os.Stat(path)
		if errStat != nil {
			return errStat
		}
		if !info.IsDir() {
			return errAdd
		}
		if errRemove := remove(path); errRemove != nil && !errors.Is(errRemove, fsnotify.ErrNonExistentWatch) {
			return errors.Join(errAdd, fmt.Errorf("remove incomplete directory watch: %w", errRemove))
		}
		if attempt == 2 {
			return errAdd
		}
	}
	return nil
}
