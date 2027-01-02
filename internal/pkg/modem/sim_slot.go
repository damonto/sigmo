package modem

import (
	"context"
	"errors"
	"sync"
)

// The token protects the card until the owner returns it, including after
// cancellation. The mutex only protects admission and never covers card I/O.
type simSlot struct {
	mu         sync.Mutex
	token      chan struct{}
	waiters    int
	interrupt  context.CancelFunc
	operations map[*SIMOperation]struct{}
}

func (s *simSlot) interruptOperations(reason error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interruptOperationsLocked(reason)
}

func (s *simSlot) interruptOperationsLocked(reason error) {
	if s.interrupt != nil {
		s.interrupt()
	}
	for op := range s.operations {
		op.Cancel(reason)
	}
}

// PauseBackgroundSIMReads interrupts background reads and prevents new ones
// until the returned function is called. Foreground callers must still
// reserve the slot for each card operation.
func (m *Modem) PauseBackgroundSIMReads() func() {
	s := &m.simSlot
	s.mu.Lock()
	s.beginWaitLocked()
	s.mu.Unlock()
	return sync.OnceFunc(s.endWait)
}

func (s *simSlot) beginWaitLocked() {
	s.waiters++
	if s.interrupt != nil {
		s.interrupt()
	}
}

func (s *simSlot) endWait() {
	s.mu.Lock()
	s.waiters--
	s.mu.Unlock()
}

// ReserveSIMSlot prevents the active SIM slot from changing until the
// returned release function is called. An interruptible read yields first.
func (m *Modem) ReserveSIMSlot(ctx context.Context) (func(), error) {
	if m == nil {
		return nil, errModemRequired
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := &m.simSlot
	s.mu.Lock()
	if m.Retired() {
		s.mu.Unlock()
		return nil, ErrModemRetired
	}
	if s.token == nil {
		s.token = make(chan struct{}, 1)
	}
	s.beginWaitLocked()
	s.mu.Unlock()
	defer s.endWait()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-m.Done():
		return nil, ErrModemRetired
	case s.token <- struct{}{}:
		if m.Retired() {
			<-s.token
			return nil, ErrModemRetired
		}
		if err := ctx.Err(); err != nil {
			<-s.token
			return nil, err
		}
		var once sync.Once
		return func() { once.Do(func() { <-s.token }) }, nil
	}
}

// ReadSIMInBackground runs a read only while the SIM slot is idle. It returns
// context.Canceled if the slot is busy or a reservation interrupts the read.
// The callback must honor cancellation and must not switch slots or perform AKA.
func (m *Modem) ReadSIMInBackground(ctx context.Context, read func(context.Context) error) error {
	if m == nil {
		return errModemRequired
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s := &m.simSlot
	s.mu.Lock()
	if m.Retired() || m.SIMReloadPending() {
		s.mu.Unlock()
		return ErrModemRetired
	}
	if s.token == nil {
		s.token = make(chan struct{}, 1)
	}
	if s.waiters != 0 || len(s.token) != 0 {
		s.mu.Unlock()
		return context.Canceled
	}
	s.token <- struct{}{}
	ctx, cancel := context.WithCancel(ctx)
	s.interrupt = cancel
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		s.interrupt = nil
		<-s.token
		s.mu.Unlock()
	}()
	err := read(ctx)
	// Optional USIM file reads may have swallowed an interruption.
	if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
		return errors.Join(ctxErr, err)
	}
	return err
}
