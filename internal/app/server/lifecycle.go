package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

const serverShutdownTimeout = 30 * time.Second

func watchSignals(cancelApp context.CancelCauseFunc) func() {
	signalCh := make(chan os.Signal, 1)
	stopSignalWatcher := make(chan struct{})
	signalWatcherDone := make(chan struct{})
	signal.Notify(signalCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		defer close(signalWatcherDone)
		select {
		case <-signalCh:
			// Restore the default behavior before shutdown so a second signal
			// still terminates a process stuck in cleanup.
			signal.Stop(signalCh)
			cancelApp(errSystemSignal)
		case <-stopSignalWatcher:
		}
	}()
	return func() {
		close(stopSignalWatcher)
		signal.Stop(signalCh)
		<-signalWatcherDone
	}
}

// serverTasks cancels the server on the first runner failure and reports
// every failure after all runners and background tasks have stopped.
type serverTasks struct {
	cancel   context.CancelCauseFunc
	wg       sync.WaitGroup
	cleanups cleanupStack

	mu       sync.Mutex
	failures []error
}

func (s *serverTasks) start(ctx context.Context, name string, runner func(context.Context) error) {
	s.wg.Go(func() {
		if err := superviseRunner(ctx, name, runner); err != nil {
			s.cancel(err)
			s.mu.Lock()
			s.failures = append(s.failures, err)
			s.mu.Unlock()
		}
	})
}

func (s *serverTasks) close(ctx context.Context) error {
	s.wg.Wait()
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), serverShutdownTimeout)
	defer cancel()
	cleanupErr := s.cleanups.Close(cleanupCtx)
	return errors.Join(append(s.failures, cleanupErr)...)
}

type cleanupStack struct {
	cleanups []Cleanup
}

func (s *cleanupStack) Add(cleanup Cleanup) {
	if cleanup == nil {
		return
	}
	s.cleanups = append(s.cleanups, cleanup)
}

func (s *cleanupStack) Close(ctx context.Context) error {
	var result error
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		result = errors.Join(result, s.cleanups[i](ctx))
	}
	s.cleanups = nil
	return result
}

func superviseRunner(ctx context.Context, name string, runner func(context.Context) error) error {
	if runner == nil {
		return fmt.Errorf("%s runner is nil", name)
	}
	err := runner(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil && onlyContextCancellation(err, ctxErr) {
			return nil
		}
		return fmt.Errorf("%s runner: %w", name, err)
	}
	if ctx.Err() != nil {
		return nil
	}
	return fmt.Errorf("%s runner stopped unexpectedly", name)
}

func onlyContextCancellation(err, ctxErr error) bool {
	if err == nil || ctxErr == nil {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		if len(joined.Unwrap()) == 0 {
			return false
		}
		for _, child := range joined.Unwrap() {
			if !onlyContextCancellation(child, ctxErr) {
				return false
			}
		}
		return true
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return onlyContextCancellation(wrapped.Unwrap(), ctxErr)
	}
	return errors.Is(err, ctxErr)
}

func finalizeRunError(runErr, shutdownCause error) error {
	gracefulShutdown := errors.Is(shutdownCause, errSystemSignal) || errors.Is(shutdownCause, ErrRestart)
	if gracefulShutdown && onlyContextCancellation(runErr, context.Canceled) {
		runErr = nil
	}
	if runErr == nil && errors.Is(shutdownCause, ErrRestart) {
		return ErrRestart
	}
	return runErr
}
