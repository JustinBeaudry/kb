package main

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/platform"
)

// startupRetry bounds how long the worker keeps retrying a composition that
// fails on an unreachable dependency, such as the graph restarting during a
// deploy. Configuration and policy failures are never retried.
type startupRetry struct {
	initial time.Duration // first backoff
	max     time.Duration // backoff ceiling
	giveUp  time.Duration // continuous failure before the process exits
	healthy time.Duration // time serving after ready that resets the failure window
	// closed is how recently admission must have refused because kb is closed
	// for maintenance for the startup deadline to keep waiting instead of
	// stopping the worker. Admission asks again every second.
	closed time.Duration
}

var defaultStartupRetry = startupRetry{initial: time.Second, max: 30 * time.Second, giveUp: 15 * time.Minute, healthy: 2 * time.Minute, closed: 30 * time.Second}

const (
	attemptStarting int32 = iota
	attemptAdmitted
	attemptReady
	attemptTimedOut
)

// startupHooks lets an attempt report its progress. The startup deadline
// cancels only admission, the context the attempt waits for maintenance
// admission on, so work that runs under a granted permit (graph connection,
// lifecycle recovery and releasing the permit) is never cancelled part way,
// even when the deadline fires just as the permit arrives. admitted records
// that the permit was granted; closed records a refusal because kb is closed
// for maintenance; ready marks the worker serving.
type startupHooks struct {
	admission context.Context
	admitted  func()
	closed    func()
	ready     func()
}

// superviseStartup runs attempt until it returns nil, the context ends, it
// fails with a non-transient error, or transient failures continue for longer
// than giveUp. Before this, one graph restart stopped the worker process and
// relied on the platform restart budget to bring it back.
//
// An attempt's admission wait is bounded by what is left of the failure window,
// so an admission wait that blocks forever (admission retries indefinitely on
// its own) still ends in worker_stopped. The exception is kb being closed for
// maintenance: that ends only when the owner reopens it, and a worker that
// stopped meanwhile would stay down after kb reopened, once the platform's
// restart budget ran out. While admission keeps refusing for maintenance, the
// deadline keeps waiting and logs worker_waiting_for_maintenance each window.
// The window and backoff reset only after an attempt served for healthy.
//
// Each attempt that becomes ready logs worker_ready with its attempt number and
// waited_ms, the time since the current run of failures began, so an operator
// can see from the logs alone that the worker came back after kb reopened.
func superviseStartup(ctx context.Context, logger *slog.Logger, policy startupRetry, attempt func(context.Context, startupHooks) error) error {
	backoff := policy.initial
	var failingSince time.Time
	for n := 1; ; n++ {
		started := time.Now()
		if failingSince.IsZero() {
			failingSince = started
		}
		since, attemptN := failingSince, n
		onReady := func() {
			logger.Info("worker_ready", "attempt", int64(attemptN), "waited_ms", time.Since(since).Milliseconds())
		}
		result := runAttempt(ctx, logger, policy, failingSince.Add(policy.giveUp), onReady, attempt)
		err, readyAt, timedOut := result.err, result.readyAt, result.timedOut
		if ctx.Err() != nil {
			return nil
		}
		if err == nil && !timedOut {
			return nil
		}
		if timedOut {
			// A real failure from the attempt explains more than the deadline; the
			// cancellation the deadline itself caused does not.
			if platform.FailureStage(err) == "" || errors.Is(err, context.Canceled) {
				err = platform.AtStage("startup_deadline", context.DeadlineExceeded)
			}
			return err
		}
		if !platform.Transient(err) {
			return err
		}
		if !readyAt.IsZero() && time.Since(readyAt) >= policy.healthy {
			backoff, failingSince = policy.initial, time.Time{}
		} else if time.Since(failingSince) >= policy.giveUp {
			return err
		}
		logger.Warn("worker_startup_retry", "stage", platform.FailureStage(err), "error_class", platform.ErrorClass(err), "attempt", n, "retry_after_ms", backoff.Milliseconds())
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		backoff = min(backoff*2, policy.max)
	}
}

type attemptResult struct {
	err      error
	readyAt  time.Time // zero when the attempt never became ready
	timedOut bool      // the deadline passed before admission or ready
}

// runAttempt cancels the attempt's admission context at deadline unless it was
// admitted or became ready first. An attempt that reports admitted after the
// deadline fired got its permit in time and is not treated as timed out. A
// deadline that finds admission refused for maintenance within policy.closed
// waits another policy.giveUp instead. onReady runs once, when the attempt
// first reports ready.
func runAttempt(ctx context.Context, logger *slog.Logger, policy startupRetry, deadline time.Time, onReady func(), attempt func(context.Context, startupHooks) error) attemptResult {
	admissionCtx, cancelAdmission := context.WithCancel(ctx)
	defer cancelAdmission()
	var state atomic.Int32
	var readyAt atomic.Pointer[time.Time]
	var closedAt atomic.Int64 // UnixNano of the latest maintenance refusal
	closed := func() { closedAt.Store(time.Now().UnixNano()) }
	admitted := func() {
		_ = state.CompareAndSwap(attemptStarting, attemptAdmitted) || state.CompareAndSwap(attemptTimedOut, attemptAdmitted)
	}
	ready := func() {
		for _, from := range []int32{attemptStarting, attemptAdmitted, attemptTimedOut} {
			if state.CompareAndSwap(from, attemptReady) {
				now := time.Now()
				readyAt.Store(&now)
				onReady()
				return
			}
		}
	}
	finished, exited := make(chan struct{}), make(chan struct{})
	defer func() {
		close(finished)
		<-exited // nothing of this attempt's deadline outlives it
	}()
	go func() {
		defer close(exited)
		wait, waited := max(time.Until(deadline), 0), time.Duration(0)
		for {
			timer := time.NewTimer(wait)
			select {
			case <-finished:
				timer.Stop()
				return
			case <-admissionCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			waited += wait
			if at := closedAt.Load(); at != 0 && time.Since(time.Unix(0, at)) <= policy.closed && state.Load() == attemptStarting {
				logger.Warn("worker_waiting_for_maintenance", "waited_ms", waited.Milliseconds())
				wait = policy.giveUp
				continue
			}
			if state.CompareAndSwap(attemptStarting, attemptTimedOut) {
				cancelAdmission()
			}
			return
		}
	}()
	err := attempt(ctx, startupHooks{admission: admissionCtx, admitted: admitted, closed: closed, ready: ready})
	var at time.Time
	if p := readyAt.Load(); p != nil {
		at = *p
	}
	return attemptResult{err: err, readyAt: at, timedOut: state.Load() == attemptTimedOut}
}
