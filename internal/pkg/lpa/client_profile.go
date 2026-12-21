package lpa

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/damonto/euicc-go/lpa"
	sgp22 "github.com/damonto/euicc-go/v2"
)

type deletionApprovalKey struct{}

// WithDeletionApproval binds a profile-specific user decision to this request.
// Call only after the interaction that authorizes permanent deletion succeeds.
func WithDeletionApproval(ctx context.Context, confirmedICCID string) context.Context {
	return context.WithValue(ctx, deletionApprovalKey{}, confirmedICCID)
}

func confirmDeletion(ctx context.Context, profile *sgp22.ProfileInfo) error {
	approved, ok := ctx.Value(deletionApprovalKey{}).(string)
	if !ok || approved == "" || approved != profile.ICCID.String() {
		return errors.New("explicit user confirmation is required for this profile deletion")
	}
	return ctx.Err()
}

func (l *Client) Delete(ctx context.Context, id sgp22.ICCID) error {
	return l.delete(ctx, id, nil)
}

// DeleteSource allows a transfer to disable its approved source when there is no fallback profile.
func (l *Client) DeleteSource(ctx context.Context, id sgp22.ICCID) error {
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
				profile, err := l.rawClient().ProfileDetails(id)
				if err == nil && profile.ProfileState == sgp22.ProfileDisabled {
					return nil
				}
				lastErr = err
			}
		}
	})
}

func (l *Client) delete(ctx context.Context, id sgp22.ICCID, waitForRefresh func(context.Context) error) error {
	currentNotifications, err := l.ListNotification()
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

	deletionNotifications, err := l.ListNotification(sgp22.NotificationEventDelete)
	if err != nil {
		return err
	}
	var errs error
	for _, n := range deletionNotifications {
		if n.SequenceNumber > lastSeq && bytes.Equal(n.ICCID, id) {
			l.logger.Info("sending deletion notification", "sequence", n.SequenceNumber)
			if err := l.SendNotification(n.SequenceNumber, false); err != nil {
				errs = errors.Join(errs, err)
			}
		}
	}
	return errs
}

// The application's deletion flow checks the selected profile before mutating it.
func (l *Client) deleteSelectedProfile(ctx context.Context, id sgp22.ICCID, waitForRefresh func(context.Context) error) error {
	defer l.cache.invalidateProfileData()
	if err := ctx.Err(); err != nil {
		return err
	}
	client := l.rawClient()
	profile, err := client.ProfileDetails(id)
	if err != nil {
		return err
	}
	if err := confirmDeletion(ctx, profile); err != nil {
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
		if err := client.DisableProfile(id, true); err != nil {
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
	return client.DeleteProfile(id)
}

func (l *Client) SendNotification(searchCriteria any, delete bool) error {
	notifications, err := l.RetrieveNotificationList(searchCriteria)
	if err != nil {
		return err
	}
	var errs error
	for _, notification := range notifications {
		if err := l.HandleNotification(notification); err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		if delete {
			if err := l.RemoveNotificationFromList(notification.Notification.SequenceNumber); err != nil {
				errs = errors.Join(errs, err)
			}
		}
	}
	return errs
}

func (l *Client) Download(ctx context.Context, activationCode *lpa.ActivationCode, opts *lpa.DownloadOptions) error {
	l.logger.Info("downloading profile")
	_, err := l.DownloadProfile(ctx, activationCode, opts)
	return err
}

func (l *Client) Discovery(ctx context.Context, imei string) ([]*sgp22.EventEntry, error) {
	var entries []*sgp22.EventEntry
	var errs error
	addresses := []url.URL{
		{Scheme: "https", Host: "lpa.ds.gsma.com"},
		{Scheme: "https", Host: "lpa.live.esimdiscovery.com"},
	}
	for _, address := range addresses {
		l.logger.Info("discovering profiles", "address", address.Host)
		discovered, err := l.rawClient().Discovery(ctx, &address, lpa.DeviceInfo{IMEI: imei}, "")
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("discover profiles from %s: %w", address.Host, err))
			continue
		}
		for _, entry := range discovered {
			if entry == nil {
				continue
			}
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 && errs != nil {
		return nil, errs
	}
	return entries, nil
}
