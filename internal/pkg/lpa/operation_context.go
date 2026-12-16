package lpa

import (
	"context"
	"net/http"
	"sync"

	"github.com/damonto/euicc-go/driver"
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

type contextRoundTripper struct {
	operation *operationContext
	next      http.RoundTripper
}

func (t *contextRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := t.operation.context()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return t.next.RoundTrip(req.Clone(ctx))
}

type contextSmartCardChannel struct {
	operation *operationContext
	driver.SmartCardChannel
	disconnectOnce sync.Once
	disconnectErr  error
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
		return nil, err
	}
	if channel, ok := c.SmartCardChannel.(smartCardChannelWithContext); ok {
		return channel.TransmitContext(ctx, command)
	}
	return c.SmartCardChannel.Transmit(command)
}

func (c *contextSmartCardChannel) CloseLogicalChannel(channel byte) error {
	ctx := context.WithoutCancel(c.operation.context())
	if closer, ok := c.SmartCardChannel.(smartCardChannelCloserWithContext); ok {
		return closer.CloseLogicalChannelContext(ctx, channel)
	}
	return c.SmartCardChannel.CloseLogicalChannel(channel)
}
