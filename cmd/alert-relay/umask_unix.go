//go:build linux || darwin || freebsd || netbsd || openbsd

package main

import "syscall"

// init restricts the file creation mask to the owner before anything is opened:
// the SQLite database and its -wal and -shm files, the log file and any other
// file the process creates get mode 0600 (directories 0700), whatever the
// caller's umask. The image has no shell to do this in an entrypoint, and the
// WhatsApp device keys live in the database file.
func init() {
	syscall.Umask(0o077)
}
