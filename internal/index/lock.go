package index

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// lockFileName serializes writers on one index directory.
const lockFileName = "open.lock"

// ErrLocked reports that another process holds the index writer lock.
var ErrLocked = errors.New("index: locked by another writer")

// staleLockAge is how old a lock file must be before it is assumed to belong to
// a crashed writer. It is deliberately independent of the caller's wait
// timeout so a short timeout never reclaims a live lock.
const staleLockAge = 30 * time.Second

// acquireLock takes an exclusive advisory lock on the index directory using an
// O_EXCL lock file. A stale lock older than staleLockAge is taken over, which
// keeps recovery working after a crash without a live holder.
func acquireLock(dir string, timeout time.Duration) (func(), error) {
	path := filepath.Join(dir, lockFileName)
	deadline := time.Now().Add(timeout)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintf(f, "%d\n", os.Getpid())
			f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("index lock: %w", err)
		}
		info, statErr := os.Stat(path)
		if statErr == nil && time.Since(info.ModTime()) > staleLockAge {
			// Stale lock from a crashed writer: remove and retry once.
			_ = os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return nil, ErrLocked
		}
		time.Sleep(10 * time.Millisecond)
	}
}
