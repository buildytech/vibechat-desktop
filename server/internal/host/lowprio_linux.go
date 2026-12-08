package host

import "golang.org/x/sys/unix"

// lowerPriority puts a started process group at nice 15 and the idle I/O class, so a production build (Publish) does
// not starve the server's own requests on a small machine. Best effort: errors are ignored.
func lowerPriority(pgid int) {
	_ = unix.Setpriority(unix.PRIO_PGRP, pgid, 15)
	const whoPgrp, classIdle = 2, 3
	_, _, _ = unix.Syscall(unix.SYS_IOPRIO_SET, whoPgrp, uintptr(pgid), uintptr(classIdle<<13))
}
