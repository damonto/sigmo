package lpa

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/damonto/euicc-go/lpa"
	"github.com/damonto/euicc-go/sgp22"
)

type deletionApprovalKey struct{}

// WithDeletionApproval binds a profile-specific user decision to this request.
// Call only after the interaction that authorizes permanent deletion succeeds.
func WithDeletionApproval(ctx context.Context, confirmedICCID string) context.Context {
	return context.WithValue(ctx, deletionApprovalKey{}, confirmedICCID)
}

func confirmDeletion(ctx context.Context, id sgp22.ICCID) error {
	approved, ok := ctx.Value(deletionApprovalKey{}).(string)
	if !ok || approved == "" || approved != id.String() {
		return errors.New("explicit user confirmation is required for this profile deletion")
	}
	return ctx.Err()
}

func (l *clientView) Delete(ctx context.Context, id sgp22.ICCID) error {
	return l.delete(ctx, id, nil)
}

// DeleteSource allows a transfer to disable its approved source when there is no fallback profile.
func (l *clientView) DeleteSource(ctx context.Context, id sgp22.ICCID) error {
	return l.delete(ctx, id, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		var lastErr error
		for {
			select {
			case <-ctx.Done():
				return fmt.Errorf("wait for source profile refresh: %w", errors.Join(ctx.Err(), lastErr))
			case <-ticker.C:
				profile, err := l.client.ProfileDetails(ctx, id)
				if err == nil && profile.ProfileState == sgp22.ProfileDisabled {
					return nil
				}
				lastErr = err
			}
		}
	})
}

func (l *clientView) delete(ctx context.Context, id sgp22.ICCID, waitForRefresh func(context.Context) error) error {
	ctx, cancel := l.bindContext(ctx)
	defer cancel()
	currentNotifications, err := l.client.ListNotification(ctx)
	if err != nil {
		return err
	}
	var lastSeq sgp22.SequenceNumber
	for _, n := range currentNotifications {
		lastSeq = max(n.SequenceNumber, lastSeq)
	}

	if err := l.deleteSelectedProfile(ctx, id, waitForRefresh); err != nil {
		return err
	}

	deletionNotifications, err := l.client.ListNotification(ctx, sgp22.NotificationEventDelete)
	if err != nil {
		return err
	}
	var errs error
	for _, n := range deletionNotifications {
		if n.SequenceNumber > lastSeq && bytes.Equal(n.ICCID, id) {
			l.logger.Info("sending deletion notification", "sequence", n.SequenceNumber)
			if err := l.sendNotification(ctx, n.SequenceNumber); err != nil {
				errs = errors.Join(errs, err)
			}
		}
	}
	return errs
}

// The application's deletion flow checks the selected profile before mutating it.
func (l *clientView) deleteSelectedProfile(ctx context.Context, id sgp22.ICCID, waitForRefresh func(context.Context) error) error {
	defer l.cache.invalidateProfileData()
	if err := ctx.Err(); err != nil {
		return err
	}
	client := l.client
	profile, err := client.ProfileDetails(ctx, id)
	if err != nil {
		return err
	}
	if err := confirmDeletion(ctx, profile.ICCID); err != nil {
		return err
	}
	if profile.ProfilePolicyRules.DeletionNotAllowed {
		return sgp22.ErrPolicyNotAllowed
	}
	switch profile.ProfileState {
	case sgp22.ProfileDisabled:
	case sgp22.ProfileEnabled:
		if profile.ProfilePolicyRules.DisablingNotAllowed {
			return sgp22.ErrPolicyNotAllowed
		}
		if waitForRefresh == nil {
			return errors.New("disable the active profile before deletion")
		}
		if err := client.DisableProfile(ctx, id, true); err != nil {
			return err
		}
		if err := waitForRefresh(ctx); err != nil {
			return err
		}
	default:
		return errors.New("unknown source profile state")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return client.DeleteProfile(ctx, id)
}

// SendNotification resends a selected notification and leaves it on the card.
func (l *clientView) SendNotification(sequence sgp22.SequenceNumber) error {
	return l.sendNotification(l.ctx, sequence)
}

func (l *clientView) sendNotification(ctx context.Context, sequence sgp22.SequenceNumber) error {
	notifications, err := l.client.RetrieveNotificationList(ctx, sequence)
	if err != nil {
		return operationError(ctx, err)
	}
	var errs error
	for _, notification := range notifications {
		if err := l.client.HandleNotification(ctx, notification); err != nil {
			errs = errors.Join(errs, err)
		}
	}
	return operationError(ctx, errs)
}

func (l *clientView) Discovery(ctx context.Context, imei string) ([]sgp22.EventEntry, error) {
	ctx, cancel := l.bindContext(ctx)
	defer cancel()
	var entries []sgp22.EventEntry
	var errs error
	addresses := []url.URL{
		{Scheme: "https", Host: "lpa.ds.gsma.com"},
		{Scheme: "https", Host: "lpa.live.esimdiscovery.com"},
	}
	for _, address := range addresses {
		l.logger.Info("discovering profiles", "address", address.Host)
		discovered, err := l.client.Discovery(ctx, &address, lpa.DeviceInfo{IMEI: imei}, "")
		if ctx.Err() != nil {
			return nil, operationError(ctx, ctx.Err())
		}
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("discover profiles from %s: %w", address.Host, err))
			continue
		}
		entries = append(entries, discovered...)
	}
	if len(entries) == 0 && errs != nil {
		return nil, errs
	}
	return entries, nil
}
