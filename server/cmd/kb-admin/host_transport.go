package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/JustinBeaudry/kb/server/internal/gateway"
)

// Production callers cannot compose services directly. Only a child holding a
// verified inherited supervisor channel reaches the factory; local callers use
// the protected host socket. Injected runAdmin tests have no production bypass.
func productionAdminRoute(ctx context.Context, out io.Writer) (adminRoute, func(error) error) {
	var child *gateway.HostAdminChildSession
	route := func(req domain.HostAdminRequest, sink *os.File) (bool, error) {
		if hint := os.Getenv("KB_HOST_EXECUTION_FD"); hint != "" {
			if hint != "4" {
				return false, domain.ErrForbidden
			}
			var err error
			child, err = gateway.BeginHostAdminChild(ctx, req, os.NewFile(4, "host-execution"))
			return false, err
		}
		client, err := gateway.NewUnixHostAdminClient(hostAdminSocketPath(), os.Geteuid())
		if err != nil {
			return true, err
		}
		req.RequestID = rand.Text()
		result, err := client.Run(ctx, req, sink)
		if err != nil {
			return true, hostFailure(result, err)
		}
		if !result.Completed {
			return true, hostFailure(result, domain.ErrUnknownOutcome)
		}
		_, err = out.Write(result.ResultJSON)
		return true, err
	}
	complete := func(result error) error {
		if child == nil {
			return nil
		}
		defer func() { _ = child.Close() }()
		code := completedAdminOutcome(ctx, result)
		if code == "" {
			return nil
		}
		return child.CompleteWithCode(context.WithoutCancel(ctx), code)
	}
	return route, complete
}
func completedAdminCode(err error) string {
	if err == nil {
		return "ok"
	}
	for _, item := range []struct {
		err  error
		code string
	}{
		{domain.ErrConflict, "conflict"}, {domain.ErrStale, "stale"}, {domain.ErrInvalidInput, "invalid_input"},
		{domain.ErrJournalMissing, "journal_missing"}, {domain.ErrPolicyMissing, "policy_missing"},
		{domain.ErrUnavailable, "unavailable"}, {domain.ErrForbidden, "forbidden"}, {domain.ErrUnauthorized, "unauthorized"}, {domain.ErrIncomplete, "incomplete"}, {domain.ErrDeleted, "deleted"},
	} {
		if errors.Is(err, item.err) {
			return item.code
		}
	}
	return ""
}

// Only private host failures carry reconciliation identity. Never retain payloads
// or remote error text in this diagnostic.
type hostOperationError struct {
	operation, stage string
	cause            error
}

func (e hostOperationError) Error() string {
	return fmt.Sprintf("unknown_outcome: operation=%s stage=%s; reconcile this operation before retry", e.operation, e.stage)
}
func (e hostOperationError) Unwrap() error { return e.cause }
func hostFailure(result domain.HostAdminResult, err error) error {
	if result.OperationID == "" || len(result.OperationID) > 128 {
		return err
	}
	for _, c := range result.OperationID {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
			continue
		}
		return err
	}
	switch result.Stage {
	case "reconcile_operation", "finish":
	default:
		return err
	}
	return hostOperationError{operation: result.OperationID, stage: result.Stage, cause: domain.ErrUnknownOutcome}
}

func completedAdminOutcome(ctx context.Context, err error) string {
	if !domain.OperationSettled(ctx) {
		return ""
	}
	return completedAdminCode(err)
}

// hostAdminSocketPath is the protected socket local callers dial.
func hostAdminSocketPath() string {
	if path := os.Getenv("KB_HOST_ADMIN_SOCKET"); path != "" {
		return path
	}
	return "/data/kb/control/admin.sock"
}

// adminEUID and becomeAdminUser are replaced in tests.
var (
	adminEUID       = os.Geteuid
	becomeAdminUser = gateway.BecomeUser
)

// rootDrop records the user a root caller became, so a credential descriptor
// that the root shell opened can be refused with the way to open it instead.
var rootDrop struct {
	done     bool
	uid, gid int
}

// errRootOwnedSink is a credential descriptor opened by the root shell, which
// the runtime user kb-admin became can neither prove private nor hand over.
var errRootOwnedSink = fmt.Errorf("%w: credential descriptor owned by root", domain.ErrInvalidInput)

// dropRootForSocket lets kb-admin run as typed from a root shell on the host,
// such as a Railway SSH shell: root becomes the host socket's owner before it
// reads arguments or descriptors, as kb-supervisor does, so the rest of the
// command runs exactly as it would under setpriv. It only ever gives privileges up. Anything
// it can't establish is left to the socket validation that follows, which
// refuses a socket the current user does not own.
func dropRootForSocket(path string) error {
	if adminEUID() != 0 {
		return nil
	}
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return nil
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	uid, gid, drop := gateway.SocketOwnerForRoot(0, dir, stat)
	if !drop {
		return nil
	}
	if becomeAdminUser(uid, gid) != nil {
		return domain.ErrForbidden
	}
	rootDrop.done, rootDrop.uid, rootDrop.gid = true, uid, gid
	return nil
}
