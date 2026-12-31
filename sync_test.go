package main

import (
	"errors"
	"os"
	"syscall"
	"testing"
)

// A folder that could not be written to disk is no saved file; a file system
// that cannot sync folders at all is let pass.
func TestFolderSyncErrorIsTold(t *testing.T) {
	old := syncDir
	t.Cleanup(func() { syncDir = old })
	for errno, fails := range map[syscall.Errno]bool{syscall.EIO: true, syscall.ENOSPC: true, syscall.EINVAL: false, syscall.ENOTSUP: false} {
		syncDir = func(*os.File) error { return &os.PathError{Op: "sync", Path: "x", Err: errno} }
		err := writeJSON(t.TempDir()+"/a.json", 1)
		if fails != errors.Is(err, errno) || !fails && err != nil {
			t.Error(errno, err)
		}
	}
}
