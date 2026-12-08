//go:build linux

package engine

import "syscall"

// Filesystem magic numbers (statfs(2)) of the network and FUSE filesystems a
// shared home directory can live on.
var networkFSMagic = map[int64]bool{
	0x6969:     true, // NFS
	0x517B:     true, // SMB
	0xFF534D42: true, // CIFS
	0xFE534D42: true, // SMB2
	0x65735546: true, // FUSE (sshfs and the like)
	0x564c:     true, // NCP
	0x01021997: true, // 9P (v9fs)
	0x73757245: true, // Coda
	0x5346414F: true, // AFS
}

// onNetworkFS reports whether path lives on a network filesystem. An
// unreadable path counts as remote, which keeps the conservative behaviour.
func onNetworkFS(path string) bool {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return true
	}
	return networkFSMagic[int64(st.Type)]
}
