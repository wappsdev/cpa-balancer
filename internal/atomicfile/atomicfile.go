// Package atomicfile replaces a file so that a reader, and a crash, see either the old content or
// the new one, whole.
package atomicfile

import (
	"os"
	"path/filepath"
)

// Replace writes data to path, readable by its owner alone, through a temporary file in the same
// directory. The temporary file is new (mode 0600, never an existing file or a link's target) and
// is on disk before it takes the path's name.
func Replace(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".write-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}
