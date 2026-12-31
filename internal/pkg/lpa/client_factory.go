package lpa

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/damonto/euicc-go/lpa"
	"github.com/damonto/sigmo/internal/pkg/settings"
)

var supportedAIDs = [][]byte{
	lpa.GSMAISDRApplicationAID,
	{0xA0, 0x00, 0x00, 0x05, 0x59, 0x10, 0x10, 0xFF, 0xFF, 0xFF, 0xFF, 0x89, 0x00, 0x05, 0x05, 0x00}, // 5ber Ultra
	{0xA0, 0x00, 0x00, 0x05, 0x59, 0x10, 0x10, 0x00, 0x00, 0x00, 0x89, 0x00, 0x00, 0x00, 0x03, 0x00}, // eSIM.me V2
	{0xA0, 0x65, 0x73, 0x74, 0x6B, 0x6D, 0x65, 0xFF, 0xFF, 0xFF, 0xFF, 0x49, 0x53, 0x44, 0x2D, 0x52}, // ESTKme 2025
	{0xA0, 0x00, 0x00, 0x05, 0x59, 0x10, 0x10, 0xFF, 0xFF, 0xFF, 0xFF, 0x89, 0x00, 0x00, 0x01, 0x77}, // XeSIM
	{0xA0, 0x00, 0x00, 0x06, 0x28, 0x10, 0x10, 0xFF, 0xFF, 0xFF, 0xFF, 0x89, 0x00, 0x00, 0x01, 0x00}, // GlocalMe
}

// NewWithChannelFactory creates an LPA client using a fresh channel for each
// AID attempt. The returned client owns a successful channel; failed attempts
// are released before the next AID is tried.
func NewWithChannelFactory(ctx context.Context, cfg ChannelConfig, factory ChannelFactory) (*Client, error) {
	if factory == nil {
		return nil, errors.New("LPA channel factory is required")
	}
	if cfg.LockKey != "" {
		if err := operationLocks.LockContext(ctx, cfg.LockKey); err != nil {
			return nil, fmt.Errorf("reserve LPA client: %w", err)
		}
	}
	instance, err := newWithChannelFactoryLocked(ctx, cfg, factory)
	if err != nil {
		if cfg.LockKey != "" {
			operationLocks.Unlock(cfg.LockKey)
		}
		return nil, err
	}
	if cfg.LockKey != "" {
		instance.release = func() { operationLocks.Unlock(cfg.LockKey) }
	}
	return instance, nil
}

func newWithChannelFactoryLocked(ctx context.Context, cfg ChannelConfig, factory ChannelFactory) (*Client, error) {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	currentSettings := cfg.Settings
	if currentSettings == nil {
		currentSettings = settings.Default()
	}
	operation := newOperationContext(ctx)
	instance := &Client{
		clientView: &clientView{},
		logger:     logger,
		operation:  operation,
	}
	opts := &lpa.Options{
		Version: lpa.V2,
		Logger:  logger,
		MSS:     currentSettings.FindModem(cfg.ConfigID).MSS,
	}
	if err := instance.tryCreateClient(ctx, opts, factory, cfg); err != nil {
		return nil, err
	}
	return instance, nil
}

func (l *Client) tryCreateClient(ctx context.Context, opts *lpa.Options, factory ChannelFactory, cfg ChannelConfig) error {
	aids := supportedAIDs
	if len(cfg.AID) > 0 {
		aids = [][]byte{cfg.AID}
	}
	var errs error
	allUnsupported := true
	for _, aid := range aids {
		if err := ctx.Err(); err != nil {
			return errors.Join(errs, err)
		}
		opts.AID = slices.Clone(aid)
		channel, err := factory(ctx)
		if err != nil {
			return errors.Join(errs, fmt.Errorf("open channel for AID %X: %w", opts.AID, err))
		}
		if channel == nil {
			return errors.Join(errs, fmt.Errorf("open channel for AID %X: channel is nil", opts.AID))
		}
		ownedChannel := &contextSmartCardChannel{operation: l.operation, SmartCardChannel: channel}
		opts.Channel = ownedChannel
		client, err := lpa.New(opts)
		if err == nil {
			client.HTTP = client.HTTP.WithContext(ctx)
			l.clientView.client = client
			l.channel = ownedChannel
			l.logger.Info("LPA client created", "AID", fmt.Sprintf("%X", opts.AID))
			return nil
		}
		// euicc-go disconnects channels after transport setup failures, but it
		// validates options before taking ownership. The wrapper makes this
		// fallback safe in both cases.
		closeErr := ownedChannel.Disconnect()
		rejected := closeErr == nil && errors.Is(err, errAIDNotSupported)
		allUnsupported = allUnsupported && rejected
		err = errors.Join(err, closeErr)
		l.logger.Warn("failed to create LPA client", "AID", fmt.Sprintf("%X", opts.AID), "error", err)
		errs = errors.Join(errs, fmt.Errorf("open AID %X: %w", opts.AID, err))
		if cfg.requireAIDRejection && !rejected {
			return errs
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return errs
		}
	}
	if allUnsupported && errs != nil {
		return &unsupportedAIDsError{cause: errors.Join(ErrNoSupportedAID, errCacheableNoSupportedAID, errs)}
	}
	return errors.Join(ErrNoSupportedAID, errs)
}

// Each rejected AID is logged at the probe. Keep its cause available to
// errors.Is and errors.As while reporting the outcome once.
type unsupportedAIDsError struct {
	cause error
}

func (e *unsupportedAIDsError) Error() string { return ErrNoSupportedAID.Error() }
func (e *unsupportedAIDsError) Unwrap() error { return e.cause }
