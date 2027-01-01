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
	client *euicclpa.Client
	cache  *cardReadCache
}

func (c *clientView) EID() ([]byte, error) {
	return c.client.EID()
}

func (c *clientView) ListProfile(searchCriteria any, tags []bertlv.Tag) ([]*sgp22.ProfileInfo, error) {
	return c.client.ListProfile(searchCriteria, tags)
}

func (c *clientView) ListNotification(filters ...sgp22.NotificationEvent) ([]*sgp22.NotificationMetadata, error) {
	return c.client.ListNotification(filters...)
}

func (c *clientView) RetrieveNotificationList(searchCriteria any) ([]*sgp22.PendingNotification, error) {
	return c.client.RetrieveNotificationList(searchCriteria)
}

func (c *clientView) HandleNotification(notification *sgp22.PendingNotification) error {
	return c.client.HandleNotification(notification)
}

func (c *clientView) RemoveNotificationFromList(sequenceNumber sgp22.SequenceNumber) error {
	// Removing a stored notification can change the available card memory.
	defer c.cache.invalidateInfo()
	return c.client.RemoveNotificationFromList(sequenceNumber)
}

func (c *clientView) EnableProfile(identifier any, refresh bool) error {
	defer c.cache.invalidateProfileData()
	return c.client.EnableProfile(identifier, refresh)
}

func (c *clientView) SetNickname(iccid sgp22.ICCID, nickname string) error {
	defer c.cache.invalidateProfileData()
	return c.client.SetNickname(iccid, nickname)
}

func (c *clientView) DownloadProfile(ctx context.Context, activationCode *euicclpa.ActivationCode, opts *euicclpa.DownloadOptions) (*sgp22.LoadBoundProfilePackageResponse, error) {
	defer c.cache.invalidateProfileData()
	// euicc-go delivers the signed receipt in recipient order. Preserve a
	// pending result for the caller without draining unrelated notifications.
	return c.client.DownloadProfile(ctx, activationCode, opts)
}

// Lease grants serialized access to a pooled eUICC client. Close returns the
// client to the pool; Invalidate retires it after an operation that triggers a
// SIM refresh.
type Lease struct {
	*clientView
	owner   *Client
	reader  modem.CardReader
	release func(leaseDisposition) error
	finish  func()

	closeOnce sync.Once
	closeErr  error
}

func newLease(owner *Client, reader modem.CardReader, release func(leaseDisposition) error) *Lease {
	var view *clientView
	if owner != nil {
		view = owner.clientView
	}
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
// borrowed channel, even when euicc-go replaces the HTTP client's context.
func (l *Lease) bindContext(ctx context.Context) (context.Context, func()) {
	if l.owner.operation == nil {
		return ctx, func() {}
	}
	lifetime := l.owner.operation.context()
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

// DownloadProfile downloads on the leased channel until cancellation or retirement.
func (l *Lease) DownloadProfile(ctx context.Context, activationCode *euicclpa.ActivationCode, opts *euicclpa.DownloadOptions) (*sgp22.LoadBoundProfilePackageResponse, error) {
	if err := l.CheckProvisioning(ctx); err != nil {
		return nil, err
	}
	ctx, cancel := l.bindContext(ctx)
	defer cancel()
	return l.clientView.DownloadProfile(ctx, activationCode, opts)
}

func (l *Lease) Delete(ctx context.Context, id sgp22.ICCID) error {
	ctx, cancel := l.bindContext(ctx)
	defer cancel()
	// A local delete ends the activation. The application must confirm
	// absence and deliver notifications using a fresh, verified lease.
	if l.reader.Managed {
		return l.owner.deleteSelectedProfile(ctx, id, nil)
	}
	return l.owner.Delete(ctx, id)
}

func (l *Lease) DeleteSource(ctx context.Context, id sgp22.ICCID) error {
	if l.reader.Managed {
		return errors.New("managed source deletion requires a separate activation for readback")
	}
	ctx, cancel := l.bindContext(ctx)
	defer cancel()
	return l.owner.DeleteSource(ctx, id)
}

func (l *Lease) SendNotification(searchCriteria any, delete bool) error {
	return l.owner.SendNotification(searchCriteria, delete)
}

func (l *Lease) Download(ctx context.Context, activationCode *euicclpa.ActivationCode, opts *euicclpa.DownloadOptions) error {
	_, err := l.DownloadProfile(ctx, activationCode, opts)
	return err
}

func (l *Lease) Discovery(ctx context.Context, imei string) ([]*sgp22.EventEntry, error) {
	if err := l.CheckProvisioning(ctx); err != nil {
		return nil, err
	}
	ctx, cancel := l.bindContext(ctx)
	defer cancel()
	return l.owner.Discovery(ctx, imei)
}
