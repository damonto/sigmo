package message

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/labstack/echo/v5"

	"github.com/damonto/sigmo/internal/app/httpapi"
	"github.com/damonto/sigmo/internal/pkg/storage"
)

// ConversationResponse describes one SIM's history and its currently available send route.
type ConversationResponse struct {
	storage.Conversation
	LatestMessage MessageResponse `json:"latestMessage"`
	CanSend       bool            `json:"canSend"`
}

// ConversationsResponse includes an authoritative backend-wide badge, even when filtered.
type ConversationsResponse struct {
	storage.MessageState
	Items []ConversationResponse `json:"items"`
}

// Conversations lists archived threads without depending on their SIM being active.
func (h *Handler) Conversations(c *echo.Context) error {
	ctx := c.Request().Context()
	active := h.activeProfiles(ctx)
	snapshot, err := h.store.Conversations(ctx, storage.ConversationFilter{ModemID: c.QueryParam("modemId"), ProfileID: c.QueryParam("profileId"), Query: c.QueryParam("q"), Unassigned: c.QueryParam("unassigned") == "true"})
	if err != nil {
		return httpapi.Internal(c, "list_conversations_failed", err)
	}
	response := ConversationsResponse{MessageState: snapshot.MessageState, Items: make([]ConversationResponse, 0, len(snapshot.Items))}
	for _, conversation := range snapshot.Items {
		profile, ok := active[conversation.ModemID]
		response.Items = append(response.Items, ConversationResponse{
			Conversation: conversation, LatestMessage: ResponseFromMessage(conversation.Latest),
			CanSend: ok && profile == conversation.ProfileID,
		})
	}
	return c.JSON(http.StatusOK, response)
}

// activeProfiles maps each available send route to its SIM. Archived threads
// can still be read when live modem information is unavailable.
func (h *Handler) activeProfiles(ctx context.Context) map[string]string {
	if h.registry == nil {
		return nil
	}
	entries, err := h.registry.Inventory(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.WarnContext(ctx, "list modem routes for conversations", "error", err)
		}
		return nil
	}
	active := make(map[string]string, len(entries))
	for _, entry := range entries {
		snapshot := entry.Snapshot
		if !entry.Switching && !snapshot.Locked() && snapshot.SIMIdentity.ICCID != "" && entry.Modem.EquipmentIdentifier != "" {
			active[entry.Modem.EquipmentIdentifier] = snapshot.SIMIdentity.ICCID
		}
	}
	return active
}

// ConversationMessages pages a stable thread ID rather than whichever SIM is currently active.
func (h *Handler) ConversationMessages(c *echo.Context) error {
	limit := 50
	if value := c.QueryParam("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > 100 {
			return httpapi.BadRequest(c, "invalid_history_cursor", storage.ErrInvalidHistoryCursor)
		}
		limit = parsed
	}
	page, err := h.store.ConversationMessagesPage(c.Request().Context(), c.Param("conversationId"), storage.HistoryFilter{Limit: limit, Cursor: c.QueryParam("cursor")})
	if err != nil {
		return historyError(c, err)
	}
	return c.JSON(http.StatusOK, struct {
		storage.ConversationMessagePage
		Items []MessageResponse `json:"items"`
	}{ConversationMessagePage: page, Items: ResponsesFromMessages(page.Items)})
}

// UpdateConversation acknowledges a displayed watermark or manually marks a thread unread.
func (h *Handler) UpdateConversation(c *echo.Context) error {
	var update storage.ReadUpdate
	if err := httpapi.BindJSON(c, &update, "invalid_conversation_read_update"); err != nil {
		return err
	}
	update.ConversationID = c.Param("conversationId")
	if err := h.store.UpdateConversationRead(c.Request().Context(), update); err != nil {
		return historyError(c, err)
	}
	state, err := h.store.MessagesState(c.Request().Context())
	if err != nil {
		return historyError(c, err)
	}
	return c.JSON(http.StatusOK, state)
}

// DeleteConversation deletes archived history without switching the active SIM.
func (h *Handler) DeleteConversation(c *echo.Context) error {
	if err := h.store.DeleteConversation(c.Request().Context(), c.Param("conversationId")); err != nil {
		return historyError(c, err)
	}
	return c.NoContent(http.StatusNoContent)
}

func historyError(c *echo.Context, err error) error {
	if errors.Is(err, storage.ErrInvalidHistoryCursor) {
		return httpapi.BadRequest(c, "invalid_history_cursor", err)
	}
	if errors.Is(err, storage.ErrNotFound) {
		return httpapi.Error(c, http.StatusNotFound, "conversation_not_found", "conversation not found")
	}
	if errors.Is(err, storage.ErrInvalidReadUpdate) {
		return httpapi.BadRequest(c, "invalid_conversation_read_update", err)
	}
	return httpapi.Internal(c, "conversation_operation_failed", err)
}
