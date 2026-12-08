//go:build darwin

package engine

import "syscall"

// mntLocal is MNT_LOCAL from <sys/mount.h>: the filesystem is stored locally.
// The syscall package does not export it.
const mntLocal = 0x00001000

// onNetworkFS reports whether path lives on a filesystem that is not stored
// locally (NFS, SMB, AFP, WebDAV...). An unreadable path counts as remote,
// which keeps the conservative behaviour.
func onNetworkFS(path string) bool {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return true
	}
	return st.Flags&mntLocal == 0
}
