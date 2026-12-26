package modem

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/damonto/wwan-go/qcom/idl/uim"
	"github.com/damonto/wwan-go/qcom/qmi"
)

const uimProbeTimeout = 3 * time.Second

// A modem may stop responding on an existing UIM CID during a card change
// while continuing to accept GetCardStatus from independently allocated CIDs.
func (m *Modem) reportWatcherFailure(ctx context.Context, err error) bool {
	if m.reportTerminalRuntimeError(err) {
		return true
	}
	original := unansweredCardStatus(err)
	if original == nil || ctx.Err() != nil {
		return false
	}
	if !confirmStaleUIM(ctx, original.ClientID, m.probeFreshUIM, func(ctx context.Context) error {
		// The QMI backend obtains PIN state from GetCardStatus on its own CID.
		_, err := m.core.SIMPINStatus(ctx)
		return err
	}) {
		return false
	}

	m.failureOnce.Do(func() {
		if m.onFailure != nil {
			m.onFailure(fmt.Errorf("UIM card status responds only on a fresh client: %w", err))
		}
	})
	return true
}

func unansweredCardStatus(err error) *qmi.ResponseTimeoutError {
	e, ok := errors.AsType[*qmi.ResponseTimeoutError](err)
	if ok && e.Service == uim.Service && e.Message == uim.MessageGetCardStatus {
		return e
	}
	return nil
}

func (m *Modem) probeFreshUIM(ctx context.Context) error {
	client, err := m.core.QMIClient(ctx, 1)
	if err != nil {
		return err
	}
	_, err = client.CardStatus(ctx)
	return errors.Join(err, client.Close())
}

func confirmStaleUIM(ctx context.Context, previousCID uint8, fresh, current func(context.Context) error) bool {
	probeCtx, cancel := context.WithTimeout(ctx, uimProbeTimeout)
	err := fresh(probeCtx)
	cancel()
	if err != nil || ctx.Err() != nil {
		return false
	}

	// The modem may have recovered during the first timeout. Confirm again on
	// the old client. A deadline spent waiting for its local lock is inconclusive.
	probeCtx, cancel = context.WithTimeout(ctx, uimProbeTimeout)
	defer cancel()
	err = current(probeCtx)
	timeout := unansweredCardStatus(err)
	return ctx.Err() == nil && timeout != nil && timeout.ClientID == previousCID
}
