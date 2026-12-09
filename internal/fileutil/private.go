// Package fileutil writes files that hold credentials.
package fileutil

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// WritePrivate writes data to path at mode 600, whether or not the file
// existed: os.WriteFile applies its mode only to new files. The data goes to a
// temporary file that is renamed over path, so a symlink there is replaced,
// not followed.
func WritePrivate(path string, data []byte) (err error) {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file; give a file path", path)
	}
	// CreateTemp creates the file at mode 600.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".private-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	_, werr := tmp.Write(data)
	if err := errors.Join(werr, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
