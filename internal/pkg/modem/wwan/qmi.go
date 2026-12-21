package wwan

import (
	"context"
	"errors"
	"sync"

	wwanmodem "github.com/damonto/wwan-go/modem"
	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/dms"
	"github.com/damonto/wwan-go/qcom/idl/imsa"
	"github.com/damonto/wwan-go/qcom/idl/nas"
	"github.com/damonto/wwan-go/qcom/idl/uim"
	"github.com/damonto/wwan-go/qcom/idl/wds"
)

type qmiServiceClient struct {
	*qcom.Client
}

type qmiSession struct {
	slot           uint8
	imei           string
	openClient     func(context.Context, uint8) (qmiClient, error)
	openUSIMClient func(context.Context, uint8) (*qcom.Client, error)
	mu             sync.Mutex
	clients        map[uint8]qmiClient
	cats           map[uint8]qmiCATClient
	refreshDone    chan struct{}
	refreshWG      sync.WaitGroup
	closeOnce      sync.Once
	closed         bool
	closeErr       error
}

type qmiCATClient struct {
	client *qcom.Client
	cat    *qcom.CAT
}

func newQMISession(cfg Config) *qmiSession {
	return newQMISessionWithQCOMOpener(cfg, nil)
}

func newQMISessionWithQCOMOpener(cfg Config, open func(context.Context, uint8) (*qcom.Client, error)) *qmiSession {
	if open == nil {
		open = func(ctx context.Context, slot uint8) (*qcom.Client, error) {
			return OpenQMIClient(ctx, QMIClientConfig{Device: cfg.Device, Slot: slot})
		}
	}
	return &qmiSession{
		slot:           cfg.Slot,
		imei:           cfg.IMEI,
		openUSIMClient: open,
		openClient: func(ctx context.Context, slot uint8) (qmiClient, error) {
			client, err := open(ctx, slot)
			if err != nil {
				return nil, err
			}
			return &qmiServiceClient{client}, nil
		},
	}
}

func (u *qmiSession) Close() error {
	u.closeOnce.Do(func() {
		u.mu.Lock()
		u.closed = true
		if u.refreshDone != nil {
			close(u.refreshDone)
		}
		clients := make([]closer, 0, len(u.clients)+len(u.cats))
		for _, client := range u.clients {
			clients = append(clients, client)
		}
		for _, cat := range u.cats {
			clients = append(clients, cat.client)
		}
		u.clients = nil
		u.cats = nil
		u.mu.Unlock()

		u.refreshWG.Wait()
		for _, client := range clients {
			u.closeErr = errors.Join(u.closeErr, client.Close())
		}
	})
	return u.closeErr
}

func (u *qmiSession) acquireClient(ctx context.Context, slot uint8) (qmiClient, func(error), error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return nil, func(error) {}, wwanmodem.ErrClosed
	}
	if client := u.clients[slot]; client != nil {
		return client, func(err error) { u.evictTerminalClient(slot, client, err) }, nil
	}
	client, err := u.openClient(ctx, slot)
	if err != nil {
		return nil, func(error) {}, err
	}
	if u.clients == nil {
		u.clients = make(map[uint8]qmiClient)
	}
	u.clients[slot] = client
	return client, func(err error) { u.evictTerminalClient(slot, client, err) }, nil
}

func (u *qmiSession) evictTerminalClient(slot uint8, client qmiClient, err error) {
	if !IsTerminalError(err) {
		return
	}
	u.evictClient(slot, client)
}

func (u *qmiSession) evictClient(slot uint8, client qmiClient) {
	u.mu.Lock()
	if u.clients[slot] != client {
		u.mu.Unlock()
		return
	}
	delete(u.clients, slot)
	u.mu.Unlock()
	closeQMIClient(client)
}

type qmiClient interface {
	MSISDN(ctx context.Context) (*dms.GetMsisdnResponse, error)
	FileAttributes(ctx context.Context, file qcom.File) (qcom.FileAttributes, error)
	ReadTransparent(ctx context.Context, req qcom.TransparentRead) ([]byte, error)
	WriteRecord(ctx context.Context, req qcom.RecordWrite) error
	IMSAStatus(ctx context.Context) (*imsa.GetRegistrationStatusResponse, error)
	NASServingSystem(ctx context.Context) (nas.ServingSystemType, error)
	SystemSelectionPreference(ctx context.Context) (*nas.GetSystemSelectionPreferenceResponse, error)
	WDSProfiles(ctx context.Context, profileType wds.ProfileType) ([]wds.ProfileInfoType, error)
	WDSProfileSettings(ctx context.Context, id wds.ProfileIdentifierType) (*wds.GetProfileSettingsResponse, error)
	IMSSTestMode(ctx context.Context) (bool, error)
	SetIMSSTestMode(ctx context.Context, enabled bool) error
	CardStatus(ctx context.Context) (qcom.CardStatus, error)
	ChangeProvisioningSession(ctx context.Context, req uim.ChangeProvisioningSessionRequest) error
	Close() error
}

// isUnsupportedQMICommand reports firmware answers that mean "this message is
// not implemented here" rather than a transient failure.
func isUnsupportedQMICommand(err error) bool {
	return errors.Is(err, qcom.QMIErrorInvalidQMICommand) ||
		errors.Is(err, qcom.QMIErrorNotSupported) ||
		errors.Is(err, qcom.QMIErrorDeviceUnsupported)
}

func closeQMIClient(client qmiClient) {
	closeClient(client, "QMI UIM")
}
