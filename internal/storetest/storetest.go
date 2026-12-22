// Package storetest opens empty mirrors for tests without paying for the
// schema each time.
//
// store.Open on a new path walks every migration since version 1, which under
// the race detector is most of a second. internal/server opens one per test,
// so that walk was about 70 % of its race tier (GDK-2109). Here the first call
// in a process walks it once, and every later one starts from a copy of what
// that left.
package storetest

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/midagedev/gadak/internal/store"
)

// template is an empty mirror and the local.db that Open makes beside it.
var template = sync.OnceValues(func() (files [2][]byte, err error) {
	dir, err := os.MkdirTemp("", "gadak-storetest-")
	if err != nil {
		return files, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "mirror.db")
	db, err := store.Open(path)
	if err != nil {
		return files, err
	}
	// The last connection to close moves the WAL into the file.
	if err := db.Close(); err != nil {
		return files, err
	}
	for i, p := range []string{path, store.LocalPath(path)} {
		if left, err := os.Stat(p + "-wal"); err == nil && left.Size() > 0 {
			return files, fmt.Errorf("%s still has a WAL of %d bytes", p, left.Size())
		}
		if files[i], err = os.ReadFile(p); err != nil {
			return files, err
		}
	}
	return files, nil
})

// Seed puts an empty mirror at path, and its local.db beside it, for a store.Open
// that comes later. A file that is already there is left as it is.
func Seed(path string) error {
	files, err := template()
	if err != nil {
		return fmt.Errorf("storetest: the template: %w", err)
	}
	for i, p := range []string{path, store.LocalPath(path)} {
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		_, err = f.Write(files[i])
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Open is store.Open for a path where a test wants a new mirror.
func Open(path string) (*store.DB, error) {
	if err := Seed(path); err != nil {
		return nil, err
	}
	return store.Open(path)
}
