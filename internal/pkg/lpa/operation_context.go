package lpa

import (
	"context"
	"errors"
	"sync"

	"github.com/damonto/euicc-go/driver"
)

// bindLifetime keeps the caller's values and deadline while allowing a SIM
// generation or lease to cancel the same I/O.
func bindLifetime(ctx, lifetime context.Context) (context.Context, context.CancelFunc) {
	if lifetime == nil || lifetime.Done() == nil || ctx.Done() == lifetime.Done() {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(lifetime, func() { cancel(context.Cause(lifetime)) })
	if cause := context.Cause(lifetime); cause != nil {
		cancel(cause)
	}
	return ctx, func() {
		stop()
		cancel(nil)
	}
}

type contextSmartCardChannel struct {
	// The pool entry gate serializes changes to the active cleanup context.
	cleanup context.Context
	driver.SmartCardChannel
	disconnectOnce sync.Once
	disconnectErr  error
}

func (c *contextSmartCardChannel) reusable() bool {
	if c == nil {
		return true
	}
	channel, ok := c.SmartCardChannel.(interface{ Reusable() bool })
	return !ok || channel.Reusable()
}

func (c *contextSmartCardChannel) Disconnect() error {
	c.disconnectOnce.Do(func() {
		c.disconnectErr = c.SmartCardChannel.Disconnect()
	})
	return c.disconnectErr
}

type smartCardChannelCloserWithContext interface {
	CloseLogicalChannelContext(context.Context, byte) error
}

// euicc-go may detach its cleanup APDUs from request cancellation. They must
// still stop if this channel's SIM generation is withdrawn.
func (c *contextSmartCardChannel) Transmit(ctx context.Context, command []byte) ([]byte, error) {
	ctx, cancel := bindLifetime(ctx, c.cleanup)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, operationError(ctx, err)
	}
	reply, err := c.SmartCardChannel.Transmit(ctx, command)
	return reply, operationError(ctx, err)
}

// A transport may return only context.Canceled. Keep the lifecycle cause so
// callers can distinguish a retired modem from an abandoned HTTP request.
func operationError(ctx context.Context, err error) error {
	if !errors.Is(err, context.Canceled) {
		return err
	}
	if cause := context.Cause(ctx); cause != nil && !errors.Is(err, cause) {
		return errors.Join(err, cause)
	}
	return err
}

func (c *contextSmartCardChannel) CloseLogicalChannel(channel byte) error {
	ctx := c.cleanup
	if ctx != nil && ctx.Err() != nil {
		return c.Disconnect()
	}
	if closer, ok := c.SmartCardChannel.(smartCardChannelCloserWithContext); ok && ctx != nil {
		return closer.CloseLogicalChannelContext(ctx, channel)
	}
	return c.SmartCardChannel.CloseLogicalChannel(channel)
}
