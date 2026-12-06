package postgres

import (
	"os"
	"testing"
	"time"
)

// tempDir is t.TempDir with a patient cleanup: on Windows the file system
// (indexer, antivirus) can hold a just-closed database file for a moment, which
// makes the stock TempDir RemoveAll fail with "directory not empty".
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "alert-relay-pgparity-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		deadline := time.Now().Add(10 * time.Second)
		for {
			err := os.RemoveAll(dir)
			if err == nil || time.Now().After(deadline) {
				if err != nil {
					t.Logf("temp dir cleanup: %v", err)
				}
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	return dir
}
