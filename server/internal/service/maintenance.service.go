package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
)

type MaintenanceStateStore interface {
	Load(context.Context) (domain.MaintenanceState, []domain.OperationPermit, error)
	Save(context.Context, domain.MaintenanceState, []domain.OperationPermit) error
}
type OperationAdmission interface {
	Admit(context.Context, string, string) (domain.OperationPermit, error)
	Finish(context.Context, domain.OperationPermit) error
}
type MaintenanceControl interface {
	Begin(context.Context, string) (domain.MaintenanceFence, error)
	WaitDrained(context.Context, domain.MaintenanceFence) error
	State(context.Context) (domain.MaintenanceState, error)
	SetPhase(context.Context, domain.MaintenanceFence, string) error
	Resume(context.Context, domain.MaintenanceFence) error
	AdmitRecovery(context.Context, domain.MaintenanceFence, string, string) (domain.OperationPermit, error)
}

// MaintenanceService is the single supervisor's durable admission authority.
// Cancellation or process exit never imply that a remote effect has settled.
type MaintenanceService struct {
	mu      sync.Mutex
	store   MaintenanceStateStore
	state   domain.MaintenanceState
	permits map[string]domain.OperationPermit
	changed chan struct{}
	failed  bool
	// quiesced refuses every new admission while the supervisor shuts down,
	// so registered operations can finish before the process exits.
	quiesced bool
}

func NewMaintenanceService(ctx context.Context, store MaintenanceStateStore) (*MaintenanceService, error) {
	if store == nil {
		return nil, domain.ErrInvalidInput
	}
	state, permits, err := store.Load(ctx)
	if err != nil {
		return nil, err
	}
	if !validPhase(state.Phase) || state.Fence.Generation == 0 || state.Fence.OperationID == "" {
		return nil, domain.ErrUnavailable
	}
	s := &MaintenanceService{store: store, state: state, permits: make(map[string]domain.OperationPermit), changed: make(chan struct{})}
	for _, p := range permits {
		if p.ID == "" || p.InstanceID == "" || p.Kind == "" || p.Generation == 0 {
			return nil, domain.ErrUnavailable
		}
		if _, ok := s.permits[p.ID]; ok {
			return nil, domain.ErrUnavailable
		}
		// A permit its holder never declared uncertain may still be finished by
		// that holder. Service-role kinds can never be declared uncertain, so a
		// legacy record of one is restored too.
		p.Restored = p.Restored || !p.Unknown || serviceRoleKind(p.Kind)
		p.Unknown = true
		s.permits[p.ID] = p
	}
	s.state.RecoveryComplete = false
	if s.state.Phase == "open" {
		id, err := randomOperationID()
		if err != nil {
			return nil, err
		}
		s.state.Phase = "recovering"
		s.state.Fence = domain.MaintenanceFence{OperationID: "startup-" + id, Generation: state.Fence.Generation + 1}
		if s.state.Fence.Generation == 0 {
			return nil, domain.ErrUnavailable
		}
	}
	if err = s.save(ctx); err != nil {
		return nil, err
	}
	return s, nil
}
func randomOperationID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", domain.ErrUnavailable
	}
	return hex.EncodeToString(b[:]), nil
}

// serviceRoleKind reports the kinds admitted only through the service-role
// control API, which offers no way to declare an outcome uncertain.
func serviceRoleKind(kind string) bool {
	switch kind {
	case "api", "api-startup", "worker", "worker-startup", "sweep", "access-audit", "health":
		return true
	}
	return false
}
func validPhase(p string) bool {
	switch p {
	case "bootstrap", "open", "draining", "offline", "recovering", "failed":
		return true
	}
	return false
}
func (s *MaintenanceService) save(ctx context.Context) error {
	permits := make([]domain.OperationPermit, 0, len(s.permits))
	s.state.Active = 0
	s.state.Unknown = 0
	for _, p := range s.permits {
		permits = append(permits, p)
		if p.Unknown {
			s.state.Unknown++
		} else {
			s.state.Active++
		}
	}
	if err := s.store.Save(ctx, s.state, permits); err != nil {
		s.failed = true
		s.state.Phase = "failed"
		s.state.RecoveryComplete = false
		close(s.changed)
		s.changed = make(chan struct{})
		return domain.ErrUnavailable
	}
	close(s.changed)
	s.changed = make(chan struct{})
	return nil
}
func (s *MaintenanceService) State(ctx context.Context) (domain.MaintenanceState, error) {
	if ctx.Err() != nil {
		return domain.MaintenanceState{}, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state, nil
}
func (s *MaintenanceService) Admit(ctx context.Context, instance, kind string) (domain.OperationPermit, error) {
	if strings.HasPrefix(kind, "host-admin:") || strings.Contains(kind, "recovery") {
		return domain.OperationPermit{}, domain.ErrForbidden
	}
	return s.admit(ctx, instance, kind, nil, domain.DeclaredHold(ctx, kind))
}

// AdmitHost is deliberately absent from the service-role HTTP interface.
func (s *MaintenanceService) AdmitHost(ctx context.Context, instance, kind string) (domain.OperationPermit, error) {
	if !strings.HasPrefix(kind, "host-admin:") {
		return domain.OperationPermit{}, domain.ErrForbidden
	}
	return s.admit(ctx, instance, kind, nil, 0)
}
func (s *MaintenanceService) AdmitRecovery(ctx context.Context, f domain.MaintenanceFence, instance, kind string) (domain.OperationPermit, error) {
	if !recoveryKind(kind) {
		return domain.OperationPermit{}, domain.ErrForbidden
	}
	return s.admit(ctx, instance, kind, &f, 0)
}
func recoveryKind(kind string) bool {
	switch kind {
	case "startup-recovery", "backup-recovery", "restore-recovery", "host-admin:setup", "host-admin:owner-status", "host-admin:journal-init", "host-admin:journal-check", "host-admin:policy", "host-admin:policy-update", "host-admin:enroll", "host-admin:revoke", "host-admin:list", "host-admin:access", "host-admin:judgments", "host-admin:delete", "host-admin:deletion-status":
		return true
	}
	return false
}
func validAdmissionName(s string) bool {
	return s != "" && len(s) <= 128 && !strings.ContainsAny(s, "\x00\r\n")
}

// maxDeclaredHold bounds the hold a service-role holder may declare.
const maxDeclaredHold = time.Hour

// holdGrace is how long past a permit's HoldUntil the supervisor waits before
// settling it, so calls the holder started before its deadline, such as a
// graph commit or an object write, have ended too.
const holdGrace = 5 * time.Minute

func (s *MaintenanceService) admit(ctx context.Context, instance, kind string, f *domain.MaintenanceFence, hold time.Duration) (domain.OperationPermit, error) {
	if !validAdmissionName(instance) || !validAdmissionName(kind) {
		return domain.OperationPermit{}, domain.ErrInvalidInput
	}
	if hold < 0 || hold > maxDeclaredHold || (hold > 0 && !serviceRoleKind(kind)) {
		return domain.OperationPermit{}, domain.ErrInvalidInput
	}
	if ctx.Err() != nil {
		return domain.OperationPermit{}, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed || s.quiesced {
		return domain.OperationPermit{}, domain.ErrMaintenance
	}
	if f != nil {
		if *f != s.state.Fence {
			return domain.OperationPermit{}, domain.ErrStale
		}
		if (s.state.Phase != "bootstrap" && s.state.Phase != "recovering") || len(s.permits) != 0 {
			return domain.OperationPermit{}, domain.ErrMaintenance
		}
	} else if s.state.Phase != "open" {
		return domain.OperationPermit{}, domain.ErrMaintenance
	}
	if len(s.permits) >= 10000 {
		return domain.OperationPermit{}, domain.ErrMaintenance
	}
	id, err := randomOperationID()
	if err != nil {
		return domain.OperationPermit{}, err
	}
	p := domain.OperationPermit{ID: id, InstanceID: instance, Kind: kind, Generation: s.state.Fence.Generation}
	if hold > 0 {
		// Taken after the holder's deadline started, so the holder has always
		// stopped by HoldUntil.
		p.HoldUntil = time.Now().UTC().Add(hold)
	}
	s.permits[id] = p
	s.state.RecoveryComplete = false
	if err = s.save(ctx); err != nil {
		return domain.OperationPermit{}, err
	}
	return p, nil
}
func samePermit(a, b domain.OperationPermit) bool {
	return a.ID == b.ID && a.InstanceID == b.InstanceID && a.Kind == b.Kind && a.Generation == b.Generation
}
func (s *MaintenanceService) Finish(ctx context.Context, p domain.OperationPermit) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.permits[p.ID]
	if !ok {
		return nil
	} // A lost Finish response can be retried; missing IDs never grant authority.
	if !samePermit(current, p) {
		return domain.ErrStale
	}
	if current.Unknown && !current.Restored {
		return domain.ErrUnknownOutcome
	}
	delete(s.permits, p.ID)
	if err := s.save(ctx); err != nil {
		// The permit is still on disk, so keep it: a retried Finish must save
		// again rather than see a missing permit and report success.
		s.permits[p.ID] = current
		return err
	}
	return nil
}
func (s *MaintenanceService) MarkUnknown(ctx context.Context, p domain.OperationPermit) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.permits[p.ID]
	if !ok || !samePermit(current, p) {
		return domain.ErrStale
	}
	current.Unknown = true
	current.Restored = false
	// An uncertain outcome is never settled by time, even after a restart
	// restores the record, so the declared hold is dropped with it.
	current.HoldUntil = time.Time{}
	s.permits[p.ID] = current
	return s.save(ctx)
}

// Restored lists the permits carried over from an earlier supervisor process
// that are still waiting for their holder.
func (s *MaintenanceService) Restored(ctx context.Context) ([]domain.OperationPermit, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []domain.OperationPermit{}
	for _, p := range s.permits {
		if p.Restored {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b domain.OperationPermit) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// SettleRestored removes a restored permit whose holder can no longer finish
// it, such as a worker whose deployment was replaced. It is a host operator
// action, offered only on the protected local socket, and only while admission
// is closed for startup recovery. The operator must first prove the holder's
// process ended, as docs/runbooks/recovery.md describes. A permit its holder
// declared uncertain is never settled this way.
func (s *MaintenanceService) SettleRestored(ctx context.Context, id string) (domain.OperationPermit, error) {
	if ctx.Err() != nil {
		return domain.OperationPermit{}, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed || (s.state.Phase != "bootstrap" && s.state.Phase != "recovering") {
		return domain.OperationPermit{}, domain.ErrMaintenance
	}
	current, ok := s.permits[id]
	if !ok {
		return domain.OperationPermit{}, domain.ErrIncomplete
	}
	if !current.Restored {
		return domain.OperationPermit{}, domain.ErrUnknownOutcome
	}
	delete(s.permits, id)
	if err := s.save(ctx); err != nil {
		return domain.OperationPermit{}, err
	}
	return current, nil
}

// ExpireHolds settles every service-role permit whose holder declared a hold
// that, with holdGrace, has passed by now. Such a holder cancelled its
// operation at its deadline, so nothing it started can still be running,
// even if its process died before it could Finish. This is what lets a worker
// killed mid-job, or one cut off by a graph restart, stop blocking drains and
// startup recovery without an operator. It runs in every phase. A permit its
// holder declared uncertain is never settled this way.
func (s *MaintenanceService) ExpireHolds(ctx context.Context, now time.Time) ([]domain.OperationPermit, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed {
		// A failed supervisor changes nothing until an operator recovers it.
		return nil, nil
	}
	expired := map[string]domain.OperationPermit{}
	for id, p := range s.permits {
		if p.HoldUntil.IsZero() || !serviceRoleKind(p.Kind) || (p.Unknown && !p.Restored) || !now.After(p.HoldUntil.Add(holdGrace)) {
			continue
		}
		expired[id] = p
	}
	if len(expired) == 0 {
		return nil, nil
	}
	for id := range expired {
		delete(s.permits, id)
	}
	if err := s.save(ctx); err != nil {
		for id, p := range expired {
			s.permits[id] = p
		}
		return nil, err
	}
	out := make([]domain.OperationPermit, 0, len(expired))
	for _, p := range expired {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b domain.OperationPermit) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// Quiesce refuses every new admission from now on. The supervisor calls it on
// shutdown, then waits in WaitIdle so operations already admitted can finish
// and are not left unknown by the restart.
func (s *MaintenanceService) Quiesce() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.quiesced = true
	close(s.changed)
	s.changed = make(chan struct{})
}

// WaitIdle waits until no admitted operation is still running. Unknown and
// restored permits do not count, since they belong to no running operation of
// this process.
func (s *MaintenanceService) WaitIdle(ctx context.Context) error {
	for {
		s.mu.Lock()
		running := 0
		for _, p := range s.permits {
			// A restored permit's holder may still be running from before an
			// earlier restart, so it gets the drain too. Only an uncertain
			// permit, whose holder can no longer finish it, is not waited on.
			if !p.Unknown || p.Restored {
				running++
			}
		}
		changed := s.changed
		s.mu.Unlock()
		if running == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}
func (s *MaintenanceService) ValidatePermit(ctx context.Context, p domain.OperationPermit) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.permits[p.ID]
	if !ok || !samePermit(current, p) || current.Unknown || s.failed {
		return domain.ErrMaintenance
	}
	if s.state.Phase == "open" || s.state.Phase == "draining" {
		return nil
	}
	if (s.state.Phase == "bootstrap" || s.state.Phase == "recovering") && recoveryKind(p.Kind) {
		return nil
	}
	return domain.ErrMaintenance
}
func (s *MaintenanceService) Begin(ctx context.Context, id string) (domain.MaintenanceFence, error) {
	if !validAdmissionName(id) {
		return domain.MaintenanceFence{}, domain.ErrInvalidInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed {
		return domain.MaintenanceFence{}, domain.ErrMaintenance
	}
	if s.state.Phase != "open" {
		if s.state.Fence.OperationID == id {
			return s.state.Fence, nil
		}
		return domain.MaintenanceFence{}, domain.ErrConflict
	}
	if s.state.Fence.Generation == ^uint64(0) {
		return domain.MaintenanceFence{}, domain.ErrUnavailable
	}
	s.state.Fence = domain.MaintenanceFence{OperationID: id, Generation: s.state.Fence.Generation + 1}
	s.state.Phase = "draining"
	s.state.RecoveryComplete = false
	if err := s.save(ctx); err != nil {
		return domain.MaintenanceFence{}, err
	}
	return s.state.Fence, nil
}
func (s *MaintenanceService) WaitDrained(ctx context.Context, f domain.MaintenanceFence) error {
	for {
		s.mu.Lock()
		if s.state.Fence != f {
			s.mu.Unlock()
			return domain.ErrStale
		}
		if s.failed {
			s.mu.Unlock()
			return domain.ErrMaintenance
		}
		if len(s.permits) == 0 {
			s.mu.Unlock()
			return nil
		}
		changed := s.changed
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}
func (s *MaintenanceService) SetPhase(ctx context.Context, f domain.MaintenanceFence, phase string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f != s.state.Fence {
		return domain.ErrStale
	}
	if s.failed {
		return domain.ErrMaintenance
	}
	current := s.state.Phase
	if phase == current {
		return nil
	}
	allowed := phase == "failed" || (phase == "offline" && (current == "draining" || current == "recovering")) || (phase == "recovering" && (current == "offline" || current == "draining" || current == "bootstrap" || current == "failed"))
	if !allowed || len(s.permits) != 0 {
		return domain.ErrMaintenance
	}
	s.state.Phase = phase
	s.state.RecoveryComplete = false
	return s.save(ctx)
}
func (s *MaintenanceService) MarkRecoveryComplete(ctx context.Context, f domain.MaintenanceFence) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f != s.state.Fence {
		return domain.ErrStale
	}
	if s.failed || s.state.Phase != "recovering" || len(s.permits) != 0 {
		return domain.ErrMaintenance
	}
	s.state.RecoveryComplete = true
	return s.save(ctx)
}
func (s *MaintenanceService) Resume(ctx context.Context, f domain.MaintenanceFence) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f != s.state.Fence {
		return domain.ErrStale
	}
	if s.failed || s.state.Phase != "recovering" || !s.state.RecoveryComplete || len(s.permits) != 0 {
		return domain.ErrMaintenance
	}
	s.state.Phase = "open"
	s.state.RecoveryComplete = false
	return s.save(ctx)
}
func (s *MaintenanceService) RecordBackup(ctx context.Context, f domain.MaintenanceFence, id string, completedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f != s.state.Fence {
		return domain.ErrStale
	}
	if s.failed || s.state.Phase != "offline" || !validAdmissionName(id) || completedAt.IsZero() {
		return domain.ErrMaintenance
	}
	s.state.BackupID = id
	s.state.LastSuccessfulBackup = completedAt.UTC()
	return s.save(ctx)
}
