package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func protectedSocket(t *testing.T, dirMode os.FileMode) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	dir := filepath.Join(root, "control")
	require.NoError(t, os.Mkdir(dir, 0700))
	require.NoError(t, os.Chmod(dir, dirMode))
	path := filepath.Join(dir, "admin.sock")
	listener, err := net.Listen("unix", path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	require.NoError(t, os.Chmod(path, 0600))
	return path
}

func fakeRoot(t *testing.T, euid int) *int {
	t.Helper()
	became := -1
	previousUID, previousBecome := adminEUID, becomeAdminUser
	t.Cleanup(func() { adminEUID, becomeAdminUser = previousUID, previousBecome })
	adminEUID = func() int { return euid }
	becomeAdminUser = func(uid, _ int) error { became = uid; return nil }
	return &became
}

func TestKbAdminRunAsRootBecomesTheSocketOwner(t *testing.T) {
	owner := os.Geteuid()
	if owner == 0 {
		t.Skip("needs a non-root test user to own the socket")
	}
	path := protectedSocket(t, 0700)
	became := fakeRoot(t, 0)
	require.NoError(t, dropRootForSocket(path))
	assert.Equal(t, owner, *became)
}

func TestKbAdminKeepsItsUserUnlessRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a non-root test user to own the socket")
	}
	path := protectedSocket(t, 0700)
	became := fakeRoot(t, 1000)
	require.NoError(t, dropRootForSocket(path))
	assert.Equal(t, -1, *became)
}

func TestKbAdminRootStaysRootForAnUnsafeSocketDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a non-root test user to own the socket")
	}
	path := protectedSocket(t, 0722)
	became := fakeRoot(t, 0)
	require.NoError(t, dropRootForSocket(path))
	assert.Equal(t, -1, *became, "a directory others can write is no proof of the socket's owner")
}

func TestKbAdminExplainsARootOpenedCredentialDescriptor(t *testing.T) {
	previous := rootDrop
	t.Cleanup(func() { rootDrop = previous })
	rootDrop.done, rootDrop.uid, rootDrop.gid = true, 7474, 7474
	message := safeError(commandError{command: "setup", cause: errRootOwnedSink})
	assert.Contains(t, message, "setup: invalid_input")
	assert.Contains(t, message, "setpriv --reuid=7474 --regid=7474 --clear-groups sh -c")
	assert.Equal(t, "invalid_input: check kb-admin help and protected descriptor prerequisites", safeError(domain.ErrInvalidInput))
}
