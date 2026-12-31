package ims

import (
	"context"
	"errors"

	imsgo "github.com/damonto/ims-go"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

func (c *coordinator) ExecuteUSSD(ctx context.Context, modem *mmodem.Modem, action string, code string) (string, error) {
	profileID, err := modem.ProfileID(ctx)
	if err != nil {
		return "", err
	}
	client, err := c.connectedClient(modem.EquipmentIdentifier, profileID)
	if err != nil {
		return "", err
	}
	switch action {
	case actionUSSDInitialize:
		session, err := client.USSD().Start()
		if err != nil {
			return "", c.handleClientDisconnected(modem.EquipmentIdentifier, client, err)
		}
		result, err := session.Send(ctx, code)
		if err != nil {
			return "", c.handleClientDisconnected(modem.EquipmentIdentifier, client, err)
		}
		c.setUSSDSession(modem.EquipmentIdentifier, client, session, result.Closed)
		return result.Message.Text, nil
	case actionUSSDReply:
		session, err := c.ussdSession(modem.EquipmentIdentifier, client)
		if err != nil {
			return "", err
		}
		result, err := session.Reply(ctx, code)
		if err != nil {
			return "", c.handleClientDisconnected(modem.EquipmentIdentifier, client, err)
		}
		c.setUSSDSession(modem.EquipmentIdentifier, client, session, result.Closed)
		return result.Message.Text, nil
	default:
		return "", errors.New("action must be initialize or reply")
	}
}

func (c *coordinator) ussdSession(modemID string, client *imsgo.Client) (*imsgo.USSDSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[modemID]
	if session == nil || session.client != client || session.ussd == nil {
		return nil, imsgo.ErrUSSDNotStarted
	}
	return session.ussd, nil
}

func (c *coordinator) setUSSDSession(modemID string, client *imsgo.Client, ussd *imsgo.USSDSession, closed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[modemID]
	if session == nil || session.client != client {
		return
	}
	if closed {
		if session.ussd == ussd {
			session.ussd = nil
		}
		return
	}
	session.ussd = ussd
}
