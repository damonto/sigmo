package router

import (
	"github.com/labstack/echo/v5"

	"github.com/damonto/sigmo/internal/app/handler/communication"
	"github.com/damonto/sigmo/internal/app/handler/message"
	"github.com/damonto/sigmo/internal/app/handler/ussd"
	"github.com/damonto/sigmo/internal/app/simprofile"
)

func (deps *RegisterConfig) registerMessages(protected *echo.Group) {
	messages := message.New(deps.Registry, deps.Storage, deps.MessageRoute)
	protected.GET("/conversations", messages.Conversations)
	protected.GET("/conversations/:conversationId/messages", messages.ConversationMessages)
	protected.PATCH("/conversations/:conversationId", messages.UpdateConversation)
	protected.DELETE("/conversations/:conversationId", messages.DeleteConversation)
	protected.POST("/modems/:id/messages", messages.Send)

	sessions := ussd.New(deps.Registry, deps.USSDRoute)
	protected.POST("/modems/:id/ussd", sessions.Execute)
}

func (deps *RegisterConfig) registerHistory(protected *echo.Group) {
	contacts := communication.NewContactHandler(deps.Storage)
	protected.GET("/contacts", contacts.Contacts)
	protected.POST("/contacts", contacts.SaveContact)
	protected.GET("/contacts/:id", contacts.Contact)
	protected.PUT("/contacts/:id", contacts.SaveContact)
	protected.DELETE("/contacts/:id", contacts.DeleteContact)
	protected.GET("/contacts/:id/avatar", contacts.Avatar)
	protected.PUT("/contacts/:id/avatar", contacts.SetAvatar)
	protected.DELETE("/contacts/:id/avatar", contacts.SetAvatar)

	threads := communication.NewThreadHandler(deps.Storage)
	protected.GET("/message-threads", threads.Threads)
	protected.GET("/message-threads/:id", threads.Thread)
	protected.GET("/message-threads/:id/messages", threads.ThreadMessages)
	protected.PATCH("/message-threads/:id", threads.ReadThread)
	protected.DELETE("/message-threads/:id", threads.DeleteThread)

	profiles := communication.NewSIMProfileHandler(simprofile.New(deps.Storage, deps.Registry, deps.ESIM))
	protected.GET("/sim-profiles", profiles.Lines)
	protected.PUT("/sim-profiles/:profileId/history-assignment", profiles.AssignHistory)
}
