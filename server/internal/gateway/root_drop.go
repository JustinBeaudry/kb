package gateway

import (
	"os"
	"syscall"
)

// SocketOwnerForRoot names the user root should become to reach a protected
// host socket: its owner, when the private directory holding it belongs to
// that same user and no one else can write there. A Railway SSH shell opens as
// root, and kb's host sockets answer only the runtime user, so this spares the
// operator setpriv. Root only ever gives privileges up this way.
func SocketOwnerForRoot(euid int, dir os.FileInfo, sock *syscall.Stat_t) (uid, gid int, ok bool) {
	d, isStat := dir.Sys().(*syscall.Stat_t)
	if euid != 0 || !isStat || !dir.IsDir() || sock.Uid == 0 || d.Uid != sock.Uid || dir.Mode().Perm()&0022 != 0 {
		return 0, 0, false
	}
	return int(sock.Uid), int(sock.Gid), true
}

// BecomeUser drops every supplementary group, then the group, then the user,
// for the whole process.
func BecomeUser(uid, gid int) error {
	if err := syscall.Setgroups(nil); err != nil {
		return err
	}
	if err := syscall.Setgid(gid); err != nil {
		return err
	}
	return syscall.Setuid(uid)
}
