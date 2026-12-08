//go:build unix

package host

import "syscall"

// diskFreeMiB is the space an unprivileged user can still write on the filesystem of path; ok false when unknown.
func diskFreeMiB(path string) (int64, bool) {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil {
		return 0, false
	}
	return int64(st.Bavail) * int64(st.Bsize) >> 20, true
}
