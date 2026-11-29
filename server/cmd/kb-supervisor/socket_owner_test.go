package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/JustinBeaudry/kb/server/internal/gateway"
)

type dirInfo struct {
	mode fs.FileMode
	uid  uint32
}

func (d dirInfo) Name() string       { return "control" }
func (d dirInfo) Size() int64        { return 0 }
func (d dirInfo) Mode() fs.FileMode  { return d.mode }
func (d dirInfo) ModTime() time.Time { return time.Time{} }
func (d dirInfo) IsDir() bool        { return d.mode.IsDir() }
func (d dirInfo) Sys() any           { return &syscall.Stat_t{Uid: d.uid} }

func TestRootBecomesTheSocketOwner(t *testing.T) {
	uid, gid, ok := socketOwnerForRoot(0, dirInfo{mode: fs.ModeDir | 0700, uid: 7474}, &syscall.Stat_t{Uid: 7474, Gid: 7475})
	require.True(t, ok)
	assert.Equal(t, 7474, uid)
	assert.Equal(t, 7475, gid)
}

func TestOnlyRootChangesUser(t *testing.T) {
	for name, c := range map[string]struct {
		euid int
		dir  dirInfo
		sock syscall.Stat_t
	}{
		"not root":               {euid: 1000, dir: dirInfo{mode: fs.ModeDir | 0700, uid: 7474}, sock: syscall.Stat_t{Uid: 7474}},
		"socket owned by root":   {euid: 0, dir: dirInfo{mode: fs.ModeDir | 0700, uid: 0}, sock: syscall.Stat_t{Uid: 0}},
		"directory of another":   {euid: 0, dir: dirInfo{mode: fs.ModeDir | 0700, uid: 1000}, sock: syscall.Stat_t{Uid: 7474}},
		"directory others write": {euid: 0, dir: dirInfo{mode: fs.ModeDir | 0722, uid: 7474}, sock: syscall.Stat_t{Uid: 7474}},
		"not a directory":        {euid: 0, dir: dirInfo{mode: 0700, uid: 7474}, sock: syscall.Stat_t{Uid: 7474}},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, ok := socketOwnerForRoot(c.euid, c.dir, &c.sock)
			assert.False(t, ok)
		})
	}
}

func TestOperatorCommandRunAsRootReachesTheSupervisor(t *testing.T) {
	owner := os.Geteuid()
	if owner == 0 {
		t.Skip("needs a non-root test user to own the socket")
	}
	temporary := t.TempDir()
	root, err := filepath.EvalSymlinks(temporary)
	require.NoError(t, err)
	dir := filepath.Join(root, "control")
	require.NoError(t, os.Mkdir(dir, 0700))
	path := filepath.Join(dir, "backup.sock")
	listener, err := gateway.ListenProtectedUnix(path, owner)
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_ = serveOperator(ctx, listener, &operatorFake{}, func(context.Context) (operatorStatus, error) { return operatorStatus{}, nil })
	}()
	euid, became := 0, -1
	previousUID, previousBecome := effectiveUID, becomeUser
	t.Cleanup(func() { effectiveUID, becomeUser = previousUID, previousBecome })
	effectiveUID = func() int { return euid }
	becomeUser = func(uid, _ int) error { became, euid = uid, uid; return nil }
	var output bytes.Buffer
	require.NoError(t, callOperator(t.Context(), path, operatorRequest{Version: 1, Action: "backup", ID: "backup-1"}, &output))
	assert.Equal(t, owner, became)
	var response operatorResponse
	require.NoError(t, json.Unmarshal(output.Bytes(), &response))
	assert.Equal(t, "complete", response.Result.State)
}
