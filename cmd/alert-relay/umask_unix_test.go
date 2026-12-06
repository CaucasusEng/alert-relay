//go:build linux || darwin || freebsd || netbsd || openbsd

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProcessUmaskIsOwnerOnly(t *testing.T) {
	// The init in umask_unix.go ran before the test: new files carry no group
	// or world bits even when created with a permissive mode.
	p := filepath.Join(t.TempDir(), "f")
	require.NoError(t, os.WriteFile(p, []byte("x"), 0o666))
	st, err := os.Stat(p)
	require.NoError(t, err)
	require.Zero(t, st.Mode().Perm()&0o077, "mode %v", st.Mode().Perm())
}
