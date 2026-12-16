package ims

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	imsgo "github.com/damonto/ims-go"
	mmodem "github.com/damonto/sigmo/internal/pkg/modem"
)

func (c *coordinator) stop(ctx context.Context, modemID string) {
	c.stopSession(ctx, modemID)
}

func (c *coordinator) stopAsync(ctx context.Context, modemID string) {
	session, events, tracked := c.detachSession(modemID)
	c.closeDetachedSessionAsync(ctx, session, events, tracked)
}

func (c *coordinator) stopAsyncSession(ctx context.Context, modemID string, sessionID uint64) {
	session, events, tracked := c.detachSessionByID(modemID, sessionID)
	c.closeDetachedSessionAsync(ctx, session, events, tracked)
}

func (c *coordinator) restart(ctx context.Context, modem *mmodem.Modem, profileID string) {
	if modem == nil || strings.TrimSpace(modem.EquipmentIdentifier) == "" {
		return
	}
	session, events, tracked := c.detachSession(modem.EquipmentIdentifier)
	c.finishDetachedSession(ctx, session, events, tracked)
	c.start(ctx, modem, profileID)
}

func (c *coordinator) stopSession(ctx context.Context, modemID string) {
	session, events, tracked := c.detachSession(modemID)
	c.finishDetachedSession(ctx, session, events, tracked)
}

func (c *coordinator) closeDetachedSession(ctx context.Context, session *sessionState, events []VoiceCall) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), imsSessionCleanupTimeout)
	defer cancel()
	return c.closeDetachedSessionContext(ctx, session, events)
}

func (c *coordinator) closeDetachedSessionContext(ctx context.Context, session *sessionState, events []VoiceCall) error {
	if session == nil {
		return nil
	}
	c.deleteSessionWebsheet(session)
	err := closeSessionContext(ctx, session)
	for _, call := range events {
		c.publishCallUpdate(call)
	}
	return err
}

func (c *coordinator) finishDetachedSession(ctx context.Context, session *sessionState, events []VoiceCall, tracked bool) {
	err := c.closeDetachedSession(ctx, session, events)
	c.completeDetachedSession(err, tracked)
}

func (c *coordinator) completeDetachedSession(err error, tracked bool) {
	if err != nil {
		slog.Warn("close IMS session", "error", err)
	}
	if !tracked {
		return
	}
	c.mu.Lock()
	c.cleanupErr = errors.Join(c.cleanupErr, err)
	c.mu.Unlock()
	c.cleanupWG.Done()
}

func (c *coordinator) closeDetachedSessionAsync(ctx context.Context, session *sessionState, events []VoiceCall, tracked bool) {
	if session == nil {
		return
	}
	c.deleteSessionWebsheet(session)
	if session.cancel != nil {
		session.cancel()
	}
	if tracked {
		go func() {
			c.completeDetachedSession(waitSession(ctx, session), true)
		}()
	} else {
		c.completeDetachedSession(waitSession(ctx, session), false)
	}
	for _, call := range events {
		c.publishCallUpdate(call)
	}
}

func (c *coordinator) deleteSessionWebsheet(session *sessionState) {
	if session == nil || session.websheet == nil || c.websheets == nil {
		return
	}
	c.websheets.Delete(session.websheet.Info().ID)
	session.websheet = nil
}

func (c *coordinator) detachSession(modemID string) (*sessionState, []VoiceCall, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.detachSessionLocked(modemID)
}

func (c *coordinator) detachSessionByID(modemID string, sessionID uint64) (*sessionState, []VoiceCall, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if session := c.sessions[modemID]; session == nil || session.id != sessionID {
		return nil, nil, false
	}
	return c.detachSessionLocked(modemID)
}

func (c *coordinator) detachSessionLocked(modemID string) (*sessionState, []VoiceCall, bool) {
	session := c.sessions[modemID]
	c.publishRegistrationLocked(session, imsgo.RegistrationInfo{})
	delete(c.sessions, modemID)
	events := c.disconnectedCallEvents(session)
	// Register before unlocking so stopAll cannot miss this detached session.
	tracked := session != nil && !c.closing
	if tracked {
		c.cleanupWG.Add(1)
	}
	return session, events, tracked
}

func waitSession(ctx context.Context, session *sessionState) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), imsSessionCleanupTimeout)
	defer cancel()
	return waitSessionContext(ctx, session)
}

func closeSessionContext(ctx context.Context, session *sessionState) error {
	if session == nil {
		return nil
	}
	if session.cancel != nil {
		session.cancel()
	}
	return waitSessionContext(ctx, session)
}

func waitSessionContext(ctx context.Context, session *sessionState) error {
	var err error
	if session.done != nil {
		select {
		case <-session.done:
			err = session.closeErr
		case <-ctx.Done():
			// If both are ready, report the completed cleanup result instead
			// of allowing select to turn a successful close into a timeout.
			select {
			case <-session.done:
				err = session.closeErr
			default:
				err = fmt.Errorf("wait for IMS session: %w", ctx.Err())
			}
		}
	}
	if err == nil {
		return nil
	}
	imei := ""
	if session.modem != nil {
		imei = session.modem.EquipmentIdentifier
	}
	return fmt.Errorf("close IMS session (imei=%s, generation=%d, session=%d): %w", imei, session.generation, session.id, err)
}

func (c *coordinator) stopAll(ctx context.Context) ([]*mmodem.Modem, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), imsSessionCleanupTimeout)
	defer cancel()
	return c.stopAllContext(ctx)
}

func (c *coordinator) stopAllContext(ctx context.Context) ([]*mmodem.Modem, error) {
	c.mu.Lock()
	c.closing = true
	// Completed detachments have already been logged. Only errors from cleanup
	// still in flight when shutdown begins belong to this shutdown result.
	c.cleanupErr = nil
	// Detach the complete session set under the lock; new async stops then see
	// an empty map and cannot create work after the shutdown wait begins.
	sessions := slices.Collect(maps.Values(c.sessions))
	events := make([][]VoiceCall, len(sessions))
	modems := make([]*mmodem.Modem, 0, len(sessions))
	for i, session := range sessions {
		c.publishRegistrationLocked(session, imsgo.RegistrationInfo{})
		events[i] = c.disconnectedCallEvents(session)
		if session != nil && session.modem != nil {
			modems = append(modems, session.modem)
		}
	}
	clear(c.sessions)
	clear(c.airplaneSuspended)
	clear(c.deferredStarts)
	c.mu.Unlock()
	// Cancel every owner before waiting. The connection loops close their clients
	// concurrently; shutdown needs no additional goroutine per session.
	for _, session := range sessions {
		if session == nil {
			continue
		}
		c.deleteSessionWebsheet(session)
		if session.cancel != nil {
			session.cancel()
		}
	}
	var result error
	for i, session := range sessions {
		if session == nil {
			continue
		}
		result = errors.Join(result, waitSessionContext(ctx, session))
		for _, call := range events[i] {
			c.publishCallUpdate(call)
		}
	}
	cleanupDone := make(chan struct{})
	go func() {
		c.cleanupWG.Wait()
		close(cleanupDone)
	}()
	select {
	case <-cleanupDone:
	case <-ctx.Done():
		result = errors.Join(result, fmt.Errorf("wait for IMS session cleanup: %w", ctx.Err()))
	}
	c.mu.Lock()
	result = errors.Join(result, c.cleanupErr)
	c.cleanupErr = nil
	c.mu.Unlock()
	return modems, result
}

func (c *coordinator) stopByDevice(ctx context.Context, deviceKey string, generation uint64) {
	if deviceKey == "" {
		return
	}
	c.mu.Lock()

	// A replacement session can start while an earlier one is closing.
	// Only detach the exact sessions observed for this generation.
	targets := make(map[string]uint64)
	for modemID, session := range c.sessions {
		if session != nil && session.deviceKey == deviceKey && (generation == 0 || session.generation == generation) {
			targets[modemID] = session.id
		}
	}
	for modemID, deferred := range c.deferredStarts {
		if deferred.modem == nil || deferred.modem.Path() != deviceKey {
			continue
		}
		if generation == 0 || deferred.modem.Generation() == generation {
			delete(c.deferredStarts, modemID)
		}
	}
	c.mu.Unlock()

	for modemID, sessionID := range targets {
		session, events, tracked := c.detachSessionByID(modemID, sessionID)
		c.finishDetachedSession(ctx, session, events, tracked)
	}
}
