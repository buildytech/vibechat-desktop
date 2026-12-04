//go:build unix

package main

import (
	"os"
	"syscall"
)

// chownLikeDir gives file the owner of dir (root writing update-status.json in the service user's folder).
func chownLikeDir(file, dir string) {
	st, err := os.Stat(dir)
	if err != nil {
		return
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || os.Geteuid() != 0 {
		return
	}
	_ = os.Chown(file, int(sys.Uid), int(sys.Gid))
}
