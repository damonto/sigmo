package ims

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"slices"
	"time"

	imsgo "github.com/damonto/ims-go"
	"github.com/damonto/sigmo/internal/app/httpapi"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
	pussd "github.com/damonto/sigmo/internal/pkg/ussd"
	"github.com/labstack/echo/v5"
)

// USSDNotice identifies one network-initiated prompt on the active SIM.
// Only the latest outstanding request on each access can receive a reply.
type USSDNotice struct {
	ID           string    `json:"id"`
	ProfileID    string    `json:"profileId"`
	Text         string    `json:"text"`
	ReplyAllowed bool      `json:"replyAllowed"`
	ReceivedAt   time.Time `json:"receivedAt"`
}

// The endpoint accepts one USSD dialog at a time. Its next INVITE can already
// be queued while the previous dialog's final text is still in Results.
func nextUSSDDialog(incoming <-chan imsgo.IncomingUSSD, results <-chan imsgo.USSDResult) <-chan imsgo.IncomingUSSD {
	if results != nil {
		return nil
	}
	return incoming
}

func (c *coordinator) recordIncomingUSSD(modemID string, owner clientRef, dialog *imsgo.USSDSession, result imsgo.USSDResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.sessions[modemID]
	if !owner.matches(s) {
		return
	}
	if len(s.notices) > 0 {
		s.notices[len(s.notices)-1].ReplyAllowed = false
	}
	if result.HasMessage {
		const limit = 16
		if len(s.notices) == limit {
			s.notices = slices.Delete(s.notices, 0, 1)
		}
		s.notices = append(s.notices, USSDNotice{
			ID:           rand.Text(),
			ProfileID:    s.profileID,
			Text:         result.Message.Text,
			ReplyAllowed: result.Message.Request && !result.Closed,
			ReceivedAt:   result.ReceivedAt,
		})
	}
	s.networkUSSD = dialog
	if result.Closed {
		s.networkUSSD = nil
	}
}

// Two activations of the same ICCID may briefly coexist during a SIM refresh.
func (s *sessionState) matchesUSSDActivation(target mmodem.SIMIdentity) bool {
	return s != nil && s.client != nil && target.ICCID != "" && s.numberTarget == target && s.profileID == target.ICCID
}

func (c *coordinator) ussdNotices(modemID string, target mmodem.SIMIdentity) []USSDNotice {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s := c.sessions[modemID]; s.matchesUSSDActivation(target) {
		return slices.Clone(s.notices)
	}
	return nil
}

func (c *coordinator) takeUSSDPrompt(modemID string, target mmodem.SIMIdentity, id string) *imsgo.USSDSession {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.sessions[modemID]
	if !s.matchesUSSDActivation(target) || s.networkUSSD == nil || len(s.notices) == 0 {
		return nil
	}
	last := &s.notices[len(s.notices)-1]
	if last.ID != id || !last.ReplyAllowed {
		return nil
	}
	// Claim before sending. A timeout does not prove that the input was lost.
	last.ReplyAllowed = false
	return s.networkUSSD
}

func (c *Connectivity) incomingUSSD(modem *mmodem.Modem) []USSDNotice {
	id, target := modem.EquipmentIdentifier, modem.SIMIdentity()
	out := append([]USSDNotice{}, c.wifiCalling.ussdNotices(id, target)...)
	out = append(out, c.volte.ussdNotices(id, target)...)
	slices.SortStableFunc(out, func(a, b USSDNotice) int { return a.ReceivedAt.Compare(b.ReceivedAt) })
	return out
}

// A busy session rejected the reply before sending. A newer prompt, a closed
// dialog or a change of SIM must still invalidate the original claim.
func (c *coordinator) restoreBusyUSSDPrompt(modemID string, target mmodem.SIMIdentity, id string, dialog *imsgo.USSDSession) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.sessions[modemID]
	if !s.matchesUSSDActivation(target) || s.networkUSSD != dialog || len(s.notices) == 0 {
		return
	}
	last := &s.notices[len(s.notices)-1]
	if last.ID == id {
		last.ReplyAllowed = true
	}
}

func (c *Connectivity) respondUSSD(ctx context.Context, modem *mmodem.Modem, id, text string) error {
	target := modem.SIMIdentity()
	release, err := modem.ReserveSIMSlot(ctx)
	if err != nil {
		return err
	}
	defer release()
	if !modem.MatchesSIMActivation(target) {
		return pussd.ErrSessionNotReady
	}
	for _, access := range []*coordinator{c.wifiCalling, c.volte} {
		if dialog := access.takeUSSDPrompt(modem.EquipmentIdentifier, target, id); dialog != nil {
			err := dialog.Respond(ctx, text)
			if errors.Is(err, imsgo.ErrUSSDInProgress) {
				access.restoreBusyUSSDPrompt(modem.EquipmentIdentifier, target, id, dialog)
				return pussd.ErrSessionNotReady
			}
			return err
		}
	}
	return pussd.ErrSessionNotReady
}

func (h *Handler) IncomingUSSD(c *echo.Context) error {
	modem, err := h.registry.Find(c.Request().Context(), c.Param("id"))
	if err != nil {
		return httpapi.ModemLookupError(c, err, "execute_ussd_failed")
	}
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(http.StatusOK, h.connectivity.incomingUSSD(modem))
}

func (h *Handler) RespondUSSD(c *echo.Context) error {
	ctx := c.Request().Context()
	modem, err := h.registry.Find(ctx, c.Param("id"))
	if err != nil {
		return httpapi.ModemLookupError(c, err, "execute_ussd_failed")
	}
	var req struct {
		Code string `json:"code" validate:"required"`
	}
	if err := httpapi.BindAndValidate(c, &req, "execute_ussd_invalid_request"); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := h.connectivity.respondUSSD(ctx, modem, c.Param("prompt"), req.Code); err != nil {
		if errors.Is(err, pussd.ErrSessionNotReady) || errors.Is(err, imsgo.ErrUSSDClosed) {
			return httpapi.BadRequest(c, "ussd_session_not_ready", pussd.ErrSessionNotReady)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return httpapi.RequestTimeout(c, "ussd_timeout", err)
		}
		return httpapi.Internal(c, "execute_ussd_failed", err)
	}
	return c.NoContent(http.StatusNoContent)
}
