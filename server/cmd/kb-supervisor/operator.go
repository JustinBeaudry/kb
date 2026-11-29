package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/JustinBeaudry/kb/server/internal/gateway"
	"github.com/JustinBeaudry/kb/server/internal/platform"
)

type operatorRunner interface {
	Run(context.Context, string) (domain.BackupResult, error)
	Restore(context.Context, string, string) (domain.BackupResult, error)
	Recover(context.Context, string) error
	Pause(context.Context, string) error
}
type operatorRequest struct {
	Version              int
	Action, ID, BackupID string
}
type operatorStatus struct {
	HostReady                          bool
	Maintenance                        domain.MaintenanceState
	Operation                          domain.BackupOperation
	Schedule                           domain.BackupSchedule
	JournalSequence, JournalCapacity   uint64
	JournalCapacityWarning             bool
	BackupAgeSeconds                   int64
	DiskAvailableBytes, DiskTotalBytes uint64
	DiskUsageWarning                   bool
	// RestoredPermits are operations registered before this supervisor
	// process started that their holders have not finished yet.
	RestoredPermits []domain.OperationPermit
}
type operatorResponse struct {
	Version          int
	Code, NextAction string
	Result           domain.BackupResult
	Status           operatorStatus
	Settled          *domain.OperationPermit `json:",omitempty"`
}

// restoredSettler removes a restored permit after the operator proved its
// holder ended. Only the protected local operator socket offers it.
type restoredSettler interface {
	SettleRestored(context.Context, string) (domain.OperationPermit, error)
}

type privateStatusAdmission interface {
	Admit(context.Context, string, string) (domain.OperationPermit, error)
	Finish(context.Context, domain.OperationPermit) error
	MarkUnknown(context.Context, domain.OperationPermit) error
}
type privateStatusMaintenance interface {
	privateStatusAdmission
	State(context.Context) (domain.MaintenanceState, error)
}
type privateStatusJournal interface {
	CheckHealth(context.Context) (uint64, uint64, error)
}

func privateJournalStatus(ctx context.Context, admission privateStatusAdmission, journal privateStatusJournal, instance string) (uint64, uint64, error) {
	ctx = domain.WithOperationOutcome(ctx)
	permit, err := admission.Admit(ctx, instance, "private-status")
	if err != nil {
		return 0, 0, err
	}
	sequence, capacity, err := journal.CheckHealth(ctx)
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if !domain.OperationSettled(ctx) {
		_ = admission.MarkUnknown(cleanup, permit)
		return sequence, capacity, domain.ErrUnknownOutcome
	}
	if admission.Finish(cleanup, permit) != nil {
		return sequence, capacity, domain.ErrUnavailable
	}
	return sequence, capacity, err
}

// sampleOpenJournal samples the journal for a status that read the open phase.
// A drain may begin before admission, which is a state to report, not a failure:
// the refreshed phase leaves the journal unsampled like any other closed phase.
func sampleOpenJournal(ctx context.Context, maintenance privateStatusMaintenance, journal privateStatusJournal, instance string, out *operatorStatus) error {
	sequence, capacity, err := privateJournalStatus(ctx, maintenance, journal, instance)
	if errors.Is(err, domain.ErrMaintenance) {
		if current, stateErr := maintenance.State(ctx); stateErr == nil && current.Phase != "open" {
			out.Maintenance = current
			return nil
		}
	}
	if err != nil {
		return err
	}
	out.JournalSequence = sequence
	out.JournalCapacity = capacity
	out.JournalCapacityWarning = capacity > 0 && sequence >= capacity*9/10
	return nil
}

func operatorCode(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, domain.ErrInvalidInput):
		return "invalid_input"
	case errors.Is(err, domain.ErrMaintenance):
		return "maintenance"
	case errors.Is(err, domain.ErrConflict):
		return "conflict"
	case errors.Is(err, domain.ErrUnknownOutcome):
		return "unknown_outcome"
	case errors.Is(err, domain.ErrIncomplete):
		return "not_found"
	default:
		return "unavailable"
	}
}
func dispatchOperator(ctx context.Context, runner operatorRunner, status func(context.Context) (operatorStatus, error), r operatorRequest) operatorResponse {
	out := operatorResponse{Version: 1, NextAction: "inspect_status_and_recovery_runbook"}
	if r.Version != 1 || domain.ValidateIDs(r.ID) != nil && r.Action != "status" {
		out.Code = "invalid_input"
		return out
	}
	var err error
	switch r.Action {
	case "backup":
		out.Result, err = runner.Run(ctx, r.ID)
	case "restore":
		out.Result, err = runner.Restore(ctx, r.BackupID, r.ID)
	case "recover":
		err = runner.Recover(ctx, r.ID)
	case "pause":
		err = runner.Pause(ctx, r.ID)
	case "status":
		out.Status, err = status(ctx)
	case "settle":
		settler, ok := runner.(restoredSettler)
		if !ok {
			err = domain.ErrInvalidInput
			break
		}
		var settled domain.OperationPermit
		if settled, err = settler.SettleRestored(ctx, r.ID); err == nil {
			out.Settled = &settled
		}
	default:
		err = domain.ErrInvalidInput
	}
	out.Code = operatorCode(err)
	if err == nil {
		out.NextAction = "none"
	}
	return out
}
func serveOperator(ctx context.Context, listener *net.UnixListener, runner operatorRunner, status func(context.Context) (operatorStatus, error)) error {
	var workers sync.WaitGroup
	defer workers.Wait()
	go func() { <-ctx.Done(); _ = listener.Close() }()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return domain.ErrUnavailable
		}
		if gateway.ValidateUnixPeer(conn, os.Geteuid()) != nil {
			_ = conn.Close()
			continue
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer func() { _ = conn.Close() }()
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			var request operatorRequest
			dec := json.NewDecoder(io.LimitReader(conn, 16385))
			dec.DisallowUnknownFields()
			if dec.Decode(&request) != nil || dec.Decode(new(any)) != io.EOF {
				_ = json.NewEncoder(conn).Encode(operatorResponse{Version: 1, Code: "invalid_input"})
				return
			}
			work, cancel := context.WithTimeout(ctx, 4*time.Hour)
			defer cancel()
			response := dispatchOperator(work, runner, status, request)
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			_ = json.NewEncoder(conn).Encode(response)
		}()
	}
}

// wrongUserError reports that the operator command ran as a user other than
// the socket's owner, so the operator can rerun it as the runtime user.
type wrongUserError struct{ uid, gid uint32 }

func (e wrongUserError) Error() string { return domain.ErrForbidden.Error() }
func (e wrongUserError) Unwrap() error { return domain.ErrForbidden }

// effectiveUID and becomeUser are replaced in tests.
var (
	effectiveUID = os.Geteuid
	becomeUser   = func(uid, gid int) error {
		if err := syscall.Setgroups(nil); err != nil {
			return err
		}
		if err := syscall.Setgid(gid); err != nil {
			return err
		}
		return syscall.Setuid(uid)
	}
)

// socketOwnerForRoot names the user root should become to reach the socket:
// its owner, when the private directory holding it belongs to that same user
// and no one else can write there. A Railway SSH shell opens as root, and the
// supervisor answers only its own user, so this spares the operator setpriv.
func socketOwnerForRoot(euid int, dir os.FileInfo, sock *syscall.Stat_t) (uid, gid int, ok bool) {
	d, isStat := dir.Sys().(*syscall.Stat_t)
	if euid != 0 || !isStat || !dir.IsDir() || sock.Uid == 0 || d.Uid != sock.Uid || dir.Mode().Perm()&0022 != 0 {
		return 0, 0, false
	}
	return int(sock.Uid), int(sock.Gid), true
}

func callOperator(ctx context.Context, path string, r operatorRequest, stdout io.Writer) error {
	// Check the named socket before dialing, then authenticate the connected peer.
	resolved, e := filepath.EvalSymlinks(filepath.Dir(path))
	if e != nil || resolved != filepath.Dir(path) {
		return domain.ErrForbidden
	}
	dir, e := os.Lstat(filepath.Dir(path))
	if e != nil {
		return domain.ErrUnavailable
	}
	info, e := os.Lstat(path)
	if e != nil {
		return domain.ErrUnavailable
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0600 {
		return domain.ErrForbidden
	}
	if uid, gid, drop := socketOwnerForRoot(effectiveUID(), dir, stat); drop {
		// Root gives up its privileges for the runtime user's; it never
		// gains any. A failed drop leaves the setpriv hint.
		if becomeUser(uid, gid) != nil {
			return wrongUserError{uid: stat.Uid, gid: stat.Gid}
		}
	}
	if stat.Uid != uint32(effectiveUID()) {
		return wrongUserError{uid: stat.Uid, gid: stat.Gid}
	}
	dialer := net.Dialer{}
	connection, e := dialer.DialContext(ctx, "unix", path)
	if e != nil {
		return domain.ErrUnavailable
	}
	defer func() { _ = connection.Close() }()
	conn, ok := connection.(*net.UnixConn)
	if !ok || gateway.ValidateUnixPeer(conn, effectiveUID()) != nil {
		return domain.ErrForbidden
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if json.NewEncoder(conn).Encode(r) != nil || conn.CloseWrite() != nil {
		return domain.ErrUnavailable
	}
	var response operatorResponse
	dec := json.NewDecoder(io.LimitReader(conn, 65537))
	dec.DisallowUnknownFields()
	if dec.Decode(&response) != nil || dec.Decode(new(any)) != io.EOF || response.Version != 1 {
		return domain.ErrUnknownOutcome
	}
	if json.NewEncoder(stdout).Encode(response) != nil {
		return domain.ErrUnavailable
	}
	if response.Code != "ok" {
		return domain.ErrUnavailable
	}
	return nil
}

// evidenceRunner logs recovery point evidence for operator-requested backups,
// so manual backups leave the same trail as scheduled ones.
type evidenceRunner struct {
	operatorRunner
	state   platform.SupervisorMaintenance
	observe func(platform.BackupEvidence)
	settle  func(context.Context, string) (domain.OperationPermit, error)
}

func (r evidenceRunner) SettleRestored(ctx context.Context, id string) (domain.OperationPermit, error) {
	if r.settle == nil {
		return domain.OperationPermit{}, domain.ErrInvalidInput
	}
	return r.settle(ctx, id)
}

func (r evidenceRunner) Run(ctx context.Context, id string) (domain.BackupResult, error) {
	return platform.ObserveManualBackup(ctx, r.state, func(ctx context.Context) (domain.BackupResult, error) { return r.operatorRunner.Run(ctx, id) }, r.observe)
}
