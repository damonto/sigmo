package lpa

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/damonto/euicc-go/bertlv"
	euicclpa "github.com/damonto/euicc-go/lpa"
	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/sigmo/internal/pkg/modem"
)

type leaseDisposition uint8

const (
	leaseReusable leaseDisposition = iota
	leaseInvalidated
)

// clientView exposes the eUICC operations needed by a lease while keeping the
// raw client private. Closing that raw client directly would skip lease
// release and leave a closed client in the pool.
type clientView struct {
	// ctx is the lifetime of this checkout, including modem retirement.
	ctx    context.Context
	client *euicclpa.Client
	cache  *cardReadCache
	logger *slog.Logger
}

func (c *clientView) EID() ([]byte, error) {
	eid, err := c.client.EID(c.ctx)
	return eid, operationError(c.ctx, err)
}

func (c *clientView) ListProfile(searchCriteria any, tags []bertlv.Tag) ([]*sgp22.ProfileInfo, error) {
	items, err := c.client.ListProfile(c.ctx, searchCriteria, tags)
	return items, operationError(c.ctx, err)
}

func (c *clientView) ListNotification(filters ...sgp22.NotificationEvent) ([]*sgp22.NotificationMetadata, error) {
	items, err := c.client.ListNotification(c.ctx, filters...)
	return items, operationError(c.ctx, err)
}

func (c *clientView) RetrieveNotificationList(searchCriteria any) ([]*sgp22.PendingNotification, error) {
	items, err := c.client.RetrieveNotificationList(c.ctx, searchCriteria)
	return items, operationError(c.ctx, err)
}

func (c *clientView) HandleNotification(notification *sgp22.PendingNotification) error {
	return operationError(c.ctx, c.client.HandleNotification(c.ctx, notification))
}

func (c *clientView) RemoveNotificationFromList(sequenceNumber sgp22.SequenceNumber) error {
	// Removing a stored notification can change the available card memory.
	defer c.cache.invalidateInfo()
	return operationError(c.ctx, c.client.RemoveNotificationFromList(c.ctx, sequenceNumber))
}

func (c *clientView) EnableProfile(identifier any, refresh bool) error {
	defer c.cache.invalidateProfileData()
	return operationError(c.ctx, c.client.EnableProfile(c.ctx, identifier, refresh))
}

func (c *clientView) SetNickname(iccid sgp22.ICCID, nickname string) error {
	defer c.cache.invalidateProfileData()
	return operationError(c.ctx, c.client.SetNickname(c.ctx, iccid, nickname))
}

func (c *clientView) DownloadProfile(ctx context.Context, activationCode *euicclpa.ActivationCode, opts *euicclpa.DownloadOptions) (*euicclpa.ProfileResult, error) {
	ctx, cancel := c.bindContext(ctx)
	defer cancel()
	defer c.cache.invalidateProfileData()
	result, err := c.client.DownloadProfile(ctx, activationCode, opts)
	if result == nil {
		return nil, operationError(ctx, err)
	}
	// Keep the receipt and its independent follow-up errors together.
	return result, err
}

// Lease grants serialized access to a pooled eUICC client. Close returns the
// client to the pool; Invalidate retires it after an operation that triggers a
// SIM refresh.
type Lease struct {
	clientView
	owner   *Client
	reader  modem.CardReader
	release func(leaseDisposition) error
	finish  func()

	closeOnce sync.Once
	closeErr  error
}

func newLease(ctx context.Context, owner *Client, reader modem.CardReader, release func(leaseDisposition) error) *Lease {
	view := owner.clientView
	view.ctx = ctx
	return &Lease{clientView: view, owner: owner, reader: reader, release: release}
}

// Close returns a pooled client for reuse or closes a local session.
func (l *Lease) Close() error {
	return l.releaseWith(leaseReusable)
}

// Invalidate retires the persistent client without closing its logical channel.
// Some firmware stops answering UIM requests immediately after accepting a
// profile operation with refresh enabled. The lease is released even when the
// transport disconnect reports an error.
func (l *Lease) Invalidate() error {
	return l.releaseWith(leaseInvalidated)
}

func (l *Lease) releaseWith(disposition leaseDisposition) error {
	if l == nil {
		return nil
	}
	l.closeOnce.Do(func() {
		if l.finish != nil {
			defer l.finish()
		}
		if l.release != nil {
			l.closeErr = l.release(disposition)
		}
	})
	return l.closeErr
}

func (l *Lease) Logger() *slog.Logger {
	if l == nil || l.owner == nil {
		return slog.Default()
	}
	return l.owner.Logger()
}

// Explicit contexts can carry narrower deadlines and operation-specific values
// such as deletion approval. Keep those while honoring the lifetime of the
// borrowed channel.
func (c *clientView) bindContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return bindLifetime(ctx, c.ctx)
}

// DownloadProfile downloads on the leased channel until cancellation or retirement.
func (l *Lease) DownloadProfile(ctx context.Context, activationCode *euicclpa.ActivationCode, opts *euicclpa.DownloadOptions) (*euicclpa.ProfileResult, error) {
	if err := l.CheckProvisioning(ctx); err != nil {
		return nil, err
	}
	return l.clientView.DownloadProfile(ctx, activationCode, opts)
}

func (l *Lease) Delete(ctx context.Context, id sgp22.ICCID) error {
	if !l.reader.Managed {
		return l.clientView.Delete(ctx, id)
	}
	// A managed delete ends the activation. Confirm absence and deliver its
	// notifications using a fresh, verified lease.
	ctx, cancel := l.bindContext(ctx)
	defer cancel()
	return l.deleteSelectedProfile(ctx, id, nil)
}

func (l *Lease) DeleteSource(ctx context.Context, id sgp22.ICCID) error {
	if l.reader.Managed {
		return errors.New("managed source deletion requires a separate activation for readback")
	}
	return l.clientView.DeleteSource(ctx, id)
}

func (l *Lease) Discovery(ctx context.Context, imei string) ([]sgp22.EventEntry, error) {
	if err := l.CheckProvisioning(ctx); err != nil {
		return nil, err
	}
	return l.clientView.Discovery(ctx, imei)
}
