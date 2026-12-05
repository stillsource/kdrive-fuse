package manifest

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Lock takes an exclusive lock for the manifest at path, so two syncs of the
// same pair can't run at once: the last to save would drop the other's
// entries. It fails at once when another process holds it. Call unlock when
// done; the lock also dies with the process.
func Lock(path string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("manifest lock: %w", err)
	}
	f, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("manifest lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("another kdrive sync of this folder pair is running (%s.lock): %w", path, err)
	}
	return func() { _ = f.Close() }, nil
}
