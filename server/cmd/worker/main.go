package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/JustinBeaudry/kb/server/internal/gateway"
	"github.com/JustinBeaudry/kb/server/internal/platform"
	"github.com/JustinBeaudry/kb/server/internal/platform/graph"
	"github.com/JustinBeaudry/kb/server/internal/repository"
	"github.com/JustinBeaudry/kb/server/internal/service"
)

func main() {
	telemetry, err := platform.NewTelemetry(os.Stderr, "worker")
	if err != nil {
		os.Exit(1)
	}
	defer func() { _ = telemetry.Shutdown(context.Background()) }()
	http.DefaultTransport = telemetry.HTTPClientTransport(http.DefaultTransport)
	logger := telemetry.Logger()
	platform.InstallHoldWatchdog(logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The liveness listener outlives every startup attempt, so a worker that is
	// deliberately waiting out a graph restart still answers /livez.
	health, err := startWorkerHealth(ctx)
	if err != nil {
		err = platform.AtStage("health", err)
	} else {
		attempt := func(ctx context.Context, hooks startupHooks) error {
			return runCapture(ctx, logger, captureOptions{health: health, admission: hooks.admission, admitted: hooks.admitted, closed: hooks.closed, ready: hooks.ready, telemetry: telemetry})
		}
		err = superviseStartup(ctx, logger, defaultStartupRetry, attempt)
		_ = health.Close()
	}
	if err != nil {
		logger.Error("worker_stopped", "reason", "configuration_or_handlers_unavailable", "stage", platform.FailureStage(err), "error_class", platform.ErrorClass(err))
		stop()
		os.Exit(1)
	}
}

// captureOptions carries what main owns across startup attempts. A zero value
// starts a private liveness listener, which is what the composition tests use.
type captureOptions struct {
	health    *workerHealth
	admission context.Context // bounds only the admission wait when set
	admitted  func()          // called once maintenance admission is granted
	closed    func()          // called each time admission is refused because kb is closed for maintenance
	ready     func()
	telemetry *platform.Telemetry
}

func run(parent context.Context, logger *slog.Logger, handlers map[string]platform.RunJob) error {
	if len(handlers) == 0 {
		return domain.ErrUnavailable
	}
	kinds := make([]string, 0, len(handlers))
	for kind, handler := range handlers {
		if handler == nil || domain.ValidateIDs(kind) != nil {
			return domain.ErrInvalidInput
		}
		kinds = append(kinds, kind)
	}
	cfg, err := platform.LoadConfig()
	if err != nil {
		return err
	}
	journalConfig, err := platform.LoadJournalConfig()
	if err != nil {
		return err
	}
	journal, err := gateway.NewS3DeletionJournal(journalConfig)
	if err != nil {
		return err
	}
	mc, err := platform.LoadMaintenanceConfig()
	if err != nil {
		return err
	}
	admission, err := gateway.NewMaintenanceHTTPClient(mc.Endpoint, mc.Secret, mc.InstanceID)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()
	permit, held, release, err := platform.WaitForAdmission(ctx, admission, mc.InstanceID, "worker-startup")
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	startupCtx := domain.WithOperationOutcome(held)
	startupFinished := false
	defer func() {
		if failure := recover(); failure != nil {
			domain.MarkEffectUncertain(startupCtx)
			panic(failure)
		}
		if !startupFinished {
			release(startupCtx)
			_ = platform.FinishOperation(startupCtx, admission, permit, nil)
		}
	}()
	store, err := graph.Connect(startupCtx, cfg.Graph)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(startupCtx), 5*time.Second)
		defer cancel()
		_ = store.Close(cleanup)
	}()
	objectConfig, err := platform.LoadObjectConfig()
	if err != nil {
		return err
	}
	objects, err := gateway.NewS3(objectConfig)
	if err != nil {
		return err
	}
	lifecycle := service.NewLifecycleService(store, repository.NewLifecycleRepository(store), repository.NewIdentityRepository(store), repository.NewJobsRepository(store), objects, journal, time.Now)
	if err = lifecycle.Recover(startupCtx); err != nil {
		return err
	}
	release(startupCtx)
	if err = platform.FinishOperation(startupCtx, admission, permit, nil); err != nil {
		return err
	}
	startupFinished = true
	jobs := service.NewJobsService(store, repository.NewJobsRepository(store))
	worker := platform.Worker{ID: os.Getenv("KB_WORKER_ID"), InstanceID: mc.InstanceID, Admission: admission, Kinds: kinds, Jobs: jobs, RunJob: platform.DispatchJobs(handlers), Logger: logger}
	return worker.Run(ctx)
}

// runCapture composes durable capture and lifecycle handlers. Intelligence owns
// evidence.extract later; it is deliberately absent from the claimed kinds.
func runCapture(parent context.Context, logger *slog.Logger, opts captureOptions) error {
	cfg, err := platform.LoadConfig()
	if err != nil {
		return platform.AtStage("config", err)
	}
	objectConfig, err := platform.LoadObjectConfig()
	if err != nil {
		return platform.AtStage("config", err)
	}
	objects, err := gateway.NewS3(objectConfig)
	if err != nil {
		return platform.AtStage("objects", err)
	}
	journalConfig, err := platform.LoadJournalConfig()
	if err != nil {
		return platform.AtStage("config", err)
	}
	journal, err := gateway.NewS3DeletionJournal(journalConfig)
	if err != nil {
		return platform.AtStage("journal", err)
	}
	mc, err := platform.LoadMaintenanceConfig()
	if err != nil {
		return platform.AtStage("config", err)
	}
	admission, err := gateway.NewMaintenanceHTTPClient(mc.Endpoint, mc.Secret, mc.InstanceID)
	if err != nil {
		return platform.AtStage("maintenance", err)
	}
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()
	health := opts.health
	if health == nil {
		if health, err = startWorkerHealth(ctx); err != nil {
			return platform.AtStage("health", err)
		}
		defer func() { _ = health.Close() }()
	}
	// /readyz reports starting again whenever this attempt ends.
	defer health.Unready()
	// Only the admission wait observes the startup deadline; work under a
	// granted permit runs on ctx.
	admissionCtx, stopAdmission := context.WithCancel(ctx)
	defer stopAdmission()
	if opts.admission != nil {
		defer context.AfterFunc(opts.admission, stopAdmission)()
	}
	refused := func(err error) {
		if opts.closed != nil && errors.Is(err, domain.ErrMaintenance) {
			opts.closed()
		}
	}
	permit, admitted, release, err := platform.WaitForAdmissionObserving(admissionCtx, admission, mc.InstanceID, "worker-startup", refused)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return platform.AtStage("admission", err)
	}
	// Startup work runs on ctx, not the admission wait's context, but keeps
	// the deadline the permit's hold was declared with. release still ends the
	// hold, with this work's outcome.
	holdDeadline, _ := admitted.Deadline()
	held, releaseHold := context.WithDeadline(ctx, holdDeadline)
	defer releaseHold()
	if opts.admitted != nil {
		opts.admitted()
	}
	startupCtx := domain.WithOperationOutcome(held)
	startupFinished := false
	defer func() {
		if failure := recover(); failure != nil {
			domain.MarkEffectUncertain(startupCtx)
			panic(failure)
		}
		if !startupFinished {
			release(startupCtx)
			_ = platform.FinishOperation(startupCtx, admission, permit, nil)
		}
	}()
	store, err := graph.Connect(startupCtx, cfg.Graph)
	if err != nil {
		return platform.AtStage("graph_connect", err)
	}
	if opts.telemetry != nil {
		store.SetTrace(opts.telemetry.TraceIO)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(startupCtx), 5*time.Second)
		defer cancel()
		_ = store.Close(cleanup)
	}()
	repo := repository.NewEvidenceRepository(store)
	jobsRepo := repository.NewJobsRepository(store)
	jobs := service.NewJobsService(store, jobsRepo)
	lifecycle := service.NewLifecycleService(store, repository.NewLifecycleRepository(store), repository.NewIdentityRepository(store), jobsRepo, objects, journal, time.Now)
	if err = lifecycle.Recover(startupCtx); err != nil {
		return platform.AtStage("lifecycle_recover", err)
	}
	release(startupCtx)
	if err = platform.FinishOperation(startupCtx, admission, permit, nil); err != nil {
		return platform.AtStage("finish_operation", err)
	}
	startupFinished = true
	health.Ready(service.NewHealthService(admission, store, objects, journal, 5*time.Second, mc.InstanceID))
	capture := service.NewCaptureService(store, repo, jobsRepo, objects, repository.NewRetrievalRepository(store))
	handlers := map[string]platform.RunJob{"capture.reconcile": func(ctx context.Context, job domain.Job, lease domain.Lease) error {
		return capture.Reconcile(ctx, job, lease, jobs)
	}, "lifecycle.purge": func(ctx context.Context, job domain.Job, lease domain.Lease) error {
		return lifecycle.Purge(ctx, job, lease, jobs)
	}, "lifecycle.reconcile": func(ctx context.Context, job domain.Job, lease domain.Lease) error {
		return lifecycle.ReconcilePolicy(ctx, job, lease, jobs)
	}}
	var recorder gateway.GenerationRecorder
	if opts.telemetry != nil {
		recorder = opts.telemetry
	}
	dreaming, err := composeDreaming(store, jobs, jobsRepo, recorder)
	if err != nil {
		return platform.AtStage("dreaming", err)
	}
	// Report ready only once every fallible composition step has passed, so
	// worker_ready never precedes a startup failure.
	if opts.ready != nil {
		opts.ready()
	}
	handlers[service.DreamJobKind] = dreaming.Process
	dreams := &dreamScheduler{dreaming: dreaming}
	worker := platform.Worker{ID: os.Getenv("KB_WORKER_ID"), InstanceID: mc.InstanceID, Admission: admission, Kinds: []string{"capture.reconcile", "lifecycle.purge", "lifecycle.reconcile", service.DreamJobKind}, Jobs: jobs, RunJob: platform.DispatchJobs(handlers), Logger: logger}
	sweepCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		timer := time.NewTicker(time.Minute)
		defer timer.Stop()
		for {
			select {
			case <-sweepCtx.Done():
				return
			case <-timer.C:
				held, release := domain.WithPermitHold(sweepCtx, "sweep")
				checkCtx, stopCheck := context.WithTimeout(domain.WithOperationOutcome(held), 30*time.Second)
				sweepPermit, err := admission.Admit(checkCtx, mc.InstanceID, "sweep")
				if err != nil {
					stopCheck()
					release(nil)
					continue
				}
				err = platform.AtStage("lifecycle_recover", lifecycle.Recover(checkCtx))
				if err == nil {
					_, expireErr := lifecycle.Expire(checkCtx, time.Now().UTC())
					err = platform.AtStage("lifecycle_expire", expireErr)
				}
				if err == nil {
					err = platform.AtStage("capture_sweep", capture.Sweep(checkCtx, 100))
				}
				if err == nil {
					// Dream scheduling never blocks capture reconciliation.
					_ = dreams.tick(checkCtx, time.Now().UTC())
				}
				release(checkCtx)
				err = platform.AtStage("finish_operation", platform.FinishOperation(checkCtx, admission, sweepPermit, err))
				stopCheck()
				if err != nil {
					logger.Warn("capture_reconciliation_incomplete", "reason", "objects_or_policy_unavailable", "stage", platform.FailureStage(err), "error_class", platform.ErrorClass(err))
				}
			}
		}
	}()
	err = worker.Run(ctx)
	cancel()
	<-stopped
	return platform.AtStage("worker_run", err)
}
