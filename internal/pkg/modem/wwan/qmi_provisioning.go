package wwan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/uim"
)

func (u *qmiSession) ActivateProvisioningIfSIMMissing(ctx context.Context) (err error) {
	client, release, err := u.acquireClient(ctx, u.slot)
	if err != nil {
		return fmt.Errorf("open QMI UIM client: %w", err)
	}
	defer func() { release(err) }()

	status, err := readQMICardStatus(ctx, client)
	if err != nil {
		return err
	}
	card, ok := deviceCardForSlot(status, u.slot)
	if !ok {
		return fmt.Errorf("qmi UIM card status missing slot %d", u.slot)
	}
	app, ok := deviceUSIMApplication(card)
	if !ok {
		return fmt.Errorf("qmi UIM USIM application missing in slot %d", u.slot)
	}
	if app.Ready {
		return nil
	}
	if len(app.AID) == 0 {
		return errors.New("qmi UIM USIM application AID is empty")
	}

	slog.Info(
		"sim missing, activate provisioning session",
		"imei", u.imei,
		"slot", u.slot,
		"applicationState", app.ApplicationState,
		"personalizationState", app.PersonalizationState,
	)
	if err := changeQMIProvisioningSession(ctx, client, u.slot, app.AID); err != nil {
		return fmt.Errorf("activate provisioning session: %w", err)
	}
	return nil
}

func qmiCardSession(slot uint8) (uim.SessionType, error) {
	switch slot {
	case 1:
		return uim.SessionTypeCardOnSlot1, nil
	case 2:
		return uim.SessionTypeCardOnSlot2, nil
	case 3:
		return uim.SessionTypeCardOnSlot3, nil
	case 4:
		return uim.SessionTypeCardOnSlot4, nil
	case 5:
		return uim.SessionTypeCardOnSlot5, nil
	default:
		return 0, fmt.Errorf("map QMI UIM card session: slot %d is out of range", slot)
	}
}

func changeQMIProvisioningSession(ctx context.Context, client qmiClient, slot uint8, aid []byte) error {
	if err := client.ChangeProvisioningSession(ctx, uim.ChangeProvisioningSessionRequest{
		SessionChange:          uim.SessionChangeType{SessionType: uim.SessionTypePrimaryGW, Activate: 1},
		ApplicationInformation: &uim.ApplicationInformationType{Slot: uim.Slot(slot), AID: slices.Clone(aid)},
	}); err != nil {
		return fmt.Errorf("change provisioning session: %w", err)
	}
	return nil
}

func (c *qmiServiceClient) ChangeProvisioningSession(ctx context.Context, req uim.ChangeProvisioningSessionRequest) error {
	_, err := qcom.CallOnce(ctx, c.Client, &req)
	return err
}
