// Package filelock serialises a read-change-write of one file across
// processes. gadak's small JSON documents (config.json, pairing.json) are
// written by a long-running serve and by CLI verbs beside it: rename keeps a
// reader from seeing half a file, and nothing but a lock keeps the second
// writer from saving a copy it read before the first one wrote.
package filelock

import (
	"errors"
	"fmt"
	"os"
	"time"
)

// waitLimit bounds the wait for another holder. Holders do file IO only, so a
// longer wait means a stopped process, and an error names it where a hang
// would not.
var waitLimit = 10 * time.Second

const retryEvery = 5 * time.Millisecond

// errHeld is lockFile's "somebody else has it".
var errHeld = errors.New("filelock: held")

// errUnsupported is lockFile's answer on a filesystem without locks.
var errUnsupported = errors.New("filelock: not supported here")

// Lock takes the exclusive lock beside path (path + ".lock") and returns its
// release. The directory must exist. The lock file stays: removing it would
// let a waiter hold a lock on a name nobody else opens. It also excludes two
// goroutines of one process, and it is not reentrant.
//
// A filesystem that cannot lock (some network mounts) gets no lock and no
// error: such a home worked before there was one.
func Lock(path string) (unlock func(), err error) {
	name := path + ".lock"
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(waitLimit)
	for {
		err := lockFile(f)
		switch {
		case err == nil:
			return func() {
				_ = unlockFile(f)
				_ = f.Close()
			}, nil
		case errors.Is(err, errUnsupported):
			_ = f.Close()
			return func() {}, nil
		case !errors.Is(err, errHeld):
			_ = f.Close()
			return nil, fmt.Errorf("lock %s: %w", name, err)
		case time.Now().After(deadline):
			_ = f.Close()
			return nil, fmt.Errorf("lock %s: another gadak process has held it for %s", name, waitLimit)
		}
		time.Sleep(retryEvery)
	}
}
