package lpa

import (
	"context"
	"errors"
	"sync"

	"github.com/damonto/euicc-go/driver"
	"github.com/damonto/sigmo/internal/pkg/modem"
)

// operationContext bridges request cancellation into euicc-go APIs that do not
// accept a context. Pool leases serialize updates through the same entry gate.
type operationContext struct {
	mu      sync.RWMutex
	base    context.Context
	current context.Context
}

func newOperationContext(ctx context.Context) *operationContext {
	return &operationContext{base: ctx}
}

func (c *operationContext) context() context.Context {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.current != nil {
		return c.current
	}
	return c.base
}

func (c *operationContext) use(ctx context.Context) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.current = ctx
	c.mu.Unlock()
}

func (c *operationContext) reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.current = nil
	c.mu.Unlock()
}

type contextSmartCardChannel struct {
	operation *operationContext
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

// Keep the concrete driver visible to the optional context-aware methods.
func (c *contextSmartCardChannel) Disconnect() error {
	c.disconnectOnce.Do(func() {
		c.disconnectErr = c.SmartCardChannel.Disconnect()
	})
	return c.disconnectErr
}

type smartCardChannelWithContext interface {
	OpenLogicalChannelContext(context.Context, []byte) (byte, error)
	TransmitContext(context.Context, []byte) ([]byte, error)
}

type smartCardChannelCloserWithContext interface {
	CloseLogicalChannelContext(context.Context, byte) error
}

func (c *contextSmartCardChannel) Connect() error {
	if err := c.operation.context().Err(); err != nil {
		return err
	}
	return c.SmartCardChannel.Connect()
}

func (c *contextSmartCardChannel) OpenLogicalChannel(aid []byte) (byte, error) {
	ctx := c.operation.context()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if channel, ok := c.SmartCardChannel.(smartCardChannelWithContext); ok {
		return channel.OpenLogicalChannelContext(ctx, aid)
	}
	return c.SmartCardChannel.OpenLogicalChannel(aid)
}

func (c *contextSmartCardChannel) Transmit(command []byte) ([]byte, error) {
	ctx := c.operation.context()
	if err := ctx.Err(); err != nil {
		return nil, operationError(ctx, err)
	}
	if channel, ok := c.SmartCardChannel.(smartCardChannelWithContext); ok {
		reply, err := channel.TransmitContext(ctx, command)
		return reply, operationError(ctx, err)
	}
	return c.SmartCardChannel.Transmit(command)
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
	ctx := modem.SIMCleanupContext(c.operation.context())
	if ctx.Err() != nil {
		return c.Disconnect()
	}
	if closer, ok := c.SmartCardChannel.(smartCardChannelCloserWithContext); ok {
		return closer.CloseLogicalChannelContext(ctx, channel)
	}
	return c.SmartCardChannel.CloseLogicalChannel(channel)
}
