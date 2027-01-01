package esim

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	elpa "github.com/damonto/euicc-go/lpa"
	"github.com/damonto/euicc-go/sgp22"

	"github.com/damonto/sigmo/internal/pkg/lpa"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

// A managed reader starts a new activation after every profile change.
// Confirm absence on the original card before completing the deletion.
func (s *deleteSession) Delete(ctx context.Context) error {
	reader := s.client.Reader()
	if !reader.Managed {
		return s.deleteProfile(ctx)
	}
	eid, err := s.client.EID()
	if err != nil {
		return fmt.Errorf("read eUICC before deletion: %w", err)
	}
	last, err := lastNotificationSequence(s.client)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if s.disableSource {
		disableErr := s.client.DisableSource(ctx, s.iccid)
		if disableErr == nil || errors.Is(disableErr, elpa.ErrStateUncertain) {
			s.modem.InvalidateSIMActivation()
		}
		if disableErr != nil {
			return fmt.Errorf("disable transfer source: %w", disableErr)
		}
		// Disabling the last source leaves no active ICCID. A test profile
		// can also restore a different active subscription.
		if err := s.reopen(ctx, reader, eid, mmodem.SIMIdentity{}); err != nil {
			return err
		}
		profiles, err := s.client.ListProfile(s.iccid, nil)
		if err != nil {
			return fmt.Errorf("verify disabled transfer source: %w", err)
		}
		if profile, ok := profileByICCID(profiles, s.iccid); !ok || profile.ProfileState != sgp22.ProfileDisabled {
			return errors.New("transfer source not confirmed disabled")
		}
	}
	identity := s.modem.SIMIdentity()
	if err := s.deleteProfile(ctx); err != nil {
		return err
	}
	if err := s.reopen(ctx, reader, eid, identity); err != nil {
		return err
	}
	profiles, err := s.client.ListProfile(nil, nil)
	if err != nil {
		return fmt.Errorf("confirm profile deletion: %w", err)
	}
	if _, found := profileByICCID(profiles, s.iccid); found {
		return errors.New("profile still present after deletion")
	}
	sequences, err := notificationSequences(s.client, last, func(n *sgp22.NotificationMetadata) bool {
		sourceDisabled := s.disableSource && n.ProfileManagementOperation == sgp22.NotificationEventDisable
		return (sourceDisabled || n.ProfileManagementOperation == sgp22.NotificationEventDelete) && bytes.Equal(n.ICCID, s.iccid)
	})
	if err == nil {
		err = deliverNotifications(ctx, s.client, sequences, false)
	}
	if err != nil {
		s.modem.Logger().Warn("deliver profile deletion notifications", "error", err)
	}
	return nil
}

func (s *deleteSession) deleteProfile(ctx context.Context) error {
	if err := s.client.Delete(ctx, s.iccid); err != nil {
		return fmt.Errorf("delete profile %s: %w", s.iccid.String(), err)
	}
	return nil
}

// Retry only the readback. Never replay a disable or delete.
func (s *deleteSession) reopen(ctx context.Context, reader mmodem.CardReader, eid []byte, identity mmodem.SIMIdentity) error {
	s.Close()
	target := mmodem.SIMTarget{Slot: identity.Slot, ICCID: identity.ICCID, RequireActiveSlot: true}
	for {
		if identity.ICCID != "" {
			current, err := s.l.ensureSIMVisible(ctx, s.modem, target)
			if err != nil {
				return fmt.Errorf("wait for active SIM during deletion: %w", err)
			}
			s.modem = current
		}
		client, err := s.l.reopen(ctx, s.modem, s.seID, reader, eid)
		if err == nil {
			s.client = client
			return nil
		}
		canFollow := identity.ICCID != "" || s.modem.EquipmentIdentifier != ""
		changed := errors.Is(err, lpa.ErrModemRetired) || errors.Is(err, mmodem.ErrSIMActivationChanged)
		if !errors.Is(err, mmodem.ErrReaderNotReady) && !(canFollow && changed) {
			return err
		}
		if err := waitForProfileRetry(ctx); err != nil {
			return err
		}
		if identity.ICCID == "" && s.modem.EquipmentIdentifier != "" {
			if err := s.followReader(ctx, reader.Slot); err != nil {
				return err
			}
		}
	}
}

// WithSIMChange holds the per-device lock, so Find would wait for this
// operation itself. Use the live registry snapshot when disabling the last
// Profile leaves no active ICCID for EnsureSIMVisible. A fresh lease still
// has to confirm the original reader and EID before any write.
func (s *deleteSession) followReader(ctx context.Context, slot uint8) error {
	devices, err := s.l.modems(ctx)
	if err != nil {
		return err
	}
	var match *mmodem.Modem
	for _, device := range devices {
		if device.EquipmentIdentifier != s.modem.EquipmentIdentifier {
			continue
		}
		current, err := mmodem.ActiveSIMSlot(device)
		if err != nil || current != slot || device.PrimaryPortType() != s.modem.PrimaryPortType() || match != nil {
			return mmodem.ErrSIMActivationChanged
		}
		match = device
	}
	if match != nil {
		s.modem = match
	}
	return nil
}
