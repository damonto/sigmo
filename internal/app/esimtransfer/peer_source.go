package esimtransfer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/damonto/ts43-go"
	"github.com/labstack/echo/v5"

	"github.com/damonto/sigmo/internal/app/httpapi"
	ilpa "github.com/damonto/sigmo/internal/pkg/lpa"
)

// peerBackend keeps the hardware boundary small enough to exercise authorization
// and connection teardown with fake cards in local integration tests.
type peerBackend interface {
	peerCatalog(context.Context, string) ([]peerCatalogSource, error)
	peerPrepare(context.Context, peerApproval) (*sourceConnection, error)
	peerDelete(context.Context, peerApproval) error
}

// RemoteSession accepts requests only. An authenticated source-side selection
// and approval is required before any source-side mutation is performed.
func (h *Handler) RemoteSession(c *echo.Context) error {
	// Browser clients use the authenticated control routes, never this endpoint.
	if c.Request().Header.Get("Origin") != "" {
		return c.NoContent(http.StatusForbidden)
	}
	ctx, release, err := h.peers.beginRemote(c.Request().Context(), c.RealIP())
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, errPeerCapacity) {
			status = http.StatusTooManyRequests
		}
		return httpapi.Error(c, status, "transfer_esim_failed", err.Error())
	}
	defer release()
	conn, err := transferWSUpgrader.Upgrade(c.Response(), c.Request(), nil)
	if err != nil {
		return err
	}
	wire := newPeerWire(ctx, conn, h.peers.permits)
	defer wire.close()
	if err := servePeer(wire, h.peers, h.runner, c.RealIP()); err != nil {
		// No card/authentication data or backend error text crosses this boundary.
		_ = wire.send(peerFailure(err))
	}
	return nil
}

func peerFailure(err error) peerMessage {
	switch {
	case errors.Is(err, errPeerUnsupported):
		return peerMessage{Type: peerTypeError, Code: peerCodeUnsupported, Message: "unsupported remote transfer protocol"}
	case errors.Is(err, errPeerDeclined):
		return peerMessage{Type: peerTypeError, Code: peerCodeDeclined, Message: "remote transfer request was declined"}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, errPeerExpired):
		return peerMessage{Type: peerTypeError, Code: peerCodeExpired, Message: "remote transfer request expired"}
	default:
		return peerMessage{Type: peerTypeError, Code: peerCodeEnded, Message: "remote transfer ended; check both devices before retrying"}
	}
}

func receivePeerWithin(w *peerWire, timeout time.Duration) (peerMessage, error) {
	ctx, cancel := context.WithTimeout(w.ctx, timeout)
	defer cancel()
	return w.receive(ctx)
}

func servePeer(w *peerWire, broker *peerBroker, backend peerBackend, remote string) error {
	hello, err := receivePeerWithin(w, 10*time.Second)
	if err != nil {
		return err
	}
	if hello.Version != peerVersion {
		return errPeerUnsupported
	}
	if hello.Type != peerTypeAuthorize || hello.Target == nil ||
		!validPeerIMEI(hello.Target.IMEI) || len(hello.Target.EID) != 32 || len(hello.Target.Name) > 128 {
		return errors.New("invalid remote transfer handshake")
	}
	pending, err := broker.create(remote, *hello.Target, w.ctx.Done())
	if err != nil {
		return err
	}
	outcome := peerOutcomeFailed
	defer func() { broker.update(pending, peerPhaseEnded, outcome) }()
	if err := w.send(peerMessage{Type: peerTypePending, Version: peerVersion}); err != nil {
		return err
	}
	approved, err := requestPeerSelection(w.ctx, broker, pending, backend)
	if err != nil {
		return err
	}
	if approved.card.EID == hello.Target.EID {
		return ErrSourceIsTarget
	}
	selection, option := approved.selection, approved.profile
	release, err := broker.reserve(sourceLockKey(selection.SourceType, selection.SourceID))
	if err != nil {
		return err
	}
	defer release()
	if err := w.send(peerMessage{Type: peerTypeApproved, Version: peerVersion, Profile: &option, SourceName: approved.sourceName, SourceEID: approved.card.EID}); err != nil {
		return err
	}
	prepare, err := receivePeerWithin(w, 30*time.Second)
	if err != nil {
		return err
	}
	if prepare.Type != peerTypePrepare {
		return errors.New("expected approved source preparation")
	}
	if !broker.permits() {
		return errors.New("remote transfer authorization ended")
	}
	broker.update(pending, peerPhaseRunning, "")
	outcome = peerOutcomeUncertain
	source, err := backend.peerPrepare(w.ctx, approved)
	if err != nil {
		return err
	}
	defer source.Close()
	device := peerDeviceFrom(source.device)
	if err := w.send(peerMessage{Type: peerTypeReady, Device: &device}); err != nil {
		return err
	}
	session := peerSourceSession{wire: w, broker: broker, pending: pending, backend: backend,
		source: source, approval: approved}
	outcome, err = session.run()
	return err
}

// The catalog is read-only and is disclosed only through authenticated local
// request events. The requester receives only the profile chosen by the source.
func requestPeerSelection(ctx context.Context, broker *peerBroker, pending *peerPending, backend peerBackend) (peerApproval, error) {
	ctx, cancel := context.WithTimeout(ctx, broker.waitTimeout)
	defer cancel()
	catalog, err := backend.peerCatalog(ctx, pending.request.Target.IMEI)
	if err != nil {
		return peerApproval{}, err
	}
	return broker.awaitApproval(ctx, pending, catalog)
}

func validPeerIMEI(value string) bool {
	if len(value) != 15 {
		return false
	}
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

type peerSourceSession struct {
	wire     *peerWire
	broker   *peerBroker
	pending  *peerPending
	backend  peerBackend
	source   *sourceConnection
	approval peerApproval
}

func (s *peerSourceSession) run() (peerOutcome, error) {
	outcome := peerOutcomeUncertain
	deleted := false
	nextID := uint64(1)
	for {
		message, err := s.wire.receive(s.wire.ctx)
		if err != nil {
			return outcome, err
		}
		if !s.broker.permits() {
			return outcome, errors.New("remote transfer authorization ended")
		}
		if message.ID != nextID {
			return outcome, errors.New("invalid remote operation sequence")
		}
		nextID++
		reply := peerMessage{Type: peerTypeReply, ID: message.ID}
		switch message.Type {
		case peerTypeIdentity:
			var identity *ts43.Identity
			identity, err = s.identity()
			reply.Identity = peerIdentityFrom(identity)
		case peerTypeAKA:
			if message.AKA == nil {
				return outcome, errors.New("authentication challenge is missing")
			}
			if _, err := message.AKA.request().MarshalBinary(); err != nil {
				return outcome, err
			}
			if _, err = s.identity(); err == nil {
				var response *ts43.AKAResponse
				response, err = s.source.channel.AuthenticateAKA(s.wire.ctx, message.AKA.request())
				reply.AKAResponse = peerAKAResponseFrom(response)
			}
		case peerTypeCloseSource:
			s.source.Close()
		case peerTypeDelete:
			if deleted || message.ICCID != s.approval.profile.ICCID {
				return outcome, errors.New("source deletion is outside the approved transfer")
			}
			deleted = true
			s.source.Close()
			err = s.backend.peerDelete(s.wire.ctx, s.approval)
		case peerTypeProgress:
			if len(message.Stage) > 64 {
				return outcome, errors.New("invalid transfer progress")
			}
			s.broker.progress(s.pending, message.Stage)
		case peerTypeFinish:
			if message.Outcome == peerOutcomeCompleted {
				outcome = peerOutcomeCompleted
			} else {
				outcome = peerOutcomeFailed
			}
			s.source.Close()
			s.broker.update(s.pending, peerPhaseEnded, outcome)
			if err := s.wire.send(reply); err != nil {
				return outcome, err
			}
			// The peer closes after receiving the terminal acknowledgement. No
			// further operations are dispatched while waiting for that close.
			timer := time.NewTimer(10 * time.Second)
			defer timer.Stop()
			select {
			case <-s.wire.ctx.Done():
			case <-timer.C:
			}
			return outcome, nil
		default:
			return outcome, errors.New("unsupported remote transfer operation")
		}
		if err != nil {
			return outcome, err
		}
		if err := s.wire.send(reply); err != nil {
			return outcome, err
		}
	}
}

func (s *peerSourceSession) identity() (*ts43.Identity, error) {
	if s.source.release == nil {
		return nil, errors.New("source channel is closed")
	}
	identity, err := s.source.channel.Identity(s.wire.ctx)
	if err != nil {
		return nil, err
	}
	if identity == nil || identity.ICCID != s.approval.profile.ICCID {
		return nil, errors.New("source profile changed")
	}
	return identity, nil
}

func catalogSelection(catalog []peerCatalogSource, selection peerSelection) (ProfileResponse, ilpa.CardIdentity, string, bool) {
	for _, entry := range catalog {
		if entry.Source.ID != selection.SourceID || entry.Source.Type != selection.SourceType {
			continue
		}
		option, ok := findSourceProfileOption(entry.Profiles, selection.ProfileID)
		card := entry.cards[option.SEID]
		return option, card, entry.Source.Name, ok && validPeerProfile(&option) && card.EID != ""
	}
	return ProfileResponse{}, ilpa.CardIdentity{}, "", false
}

func (a peerApproval) start() startRequest {
	selection := a.selection
	return startRequest{sourceCard: a.card, SourceType: selection.SourceType, SourceID: selection.SourceID, ProfileID: selection.ProfileID, SourceIMEI: selection.SourceIMEI}
}

func (s *transferRunner) peerCatalog(ctx context.Context, targetIMEI string) ([]peerCatalogSource, error) {
	sources, err := s.Sources(ctx, nil)
	if err != nil {
		return nil, err
	}
	if s.carrierConfig == nil {
		return nil, errors.New("carrier configuration is unavailable")
	}
	config, err := s.carrierConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("load transfer carrier configuration: %w", err)
	}
	catalog := make([]peerCatalogSource, 0, len(sources.Sources))
	current := s.settingsSnapshot()
	for _, source := range sources.Sources {
		if source.Type == SourceModem && source.ID == targetIMEI {
			continue
		}
		// Read eUICC profiles directly: physical SIM identity reads can authenticate
		// or open an active USIM and are unnecessary for this eSIM-only catalog.
		req := ProfilesRequest{SourceType: source.Type, SourceID: source.ID, SourceIMEI: targetIMEI}
		var profiles []ProfileResponse
		if source.Type == SourceModem {
			modem, findErr := s.registry.Find(ctx, source.ID)
			if findErr != nil {
				continue
			}
			rows, listErr := s.sourceModemProfiles(ctx, modem, current)
			if listErr != nil {
				continue
			}
			profiles = modemESIMOptions(rows, config.Entitlements)
		} else {
			rows, listErr := s.sourceCCIDProfiles(ctx, current, req)
			if listErr != nil {
				continue
			}
			profiles = esimOptions(rows, "", config.Entitlements)
		}
		entry := peerCatalogSource{
			peerSourceOption: peerSourceOption{Source: source},
			cards:            make(map[string]ilpa.CardIdentity),
		}
		for _, profile := range profiles {
			if !validPeerProfile(&profile) {
				continue
			}
			start := startRequest{SourceType: source.Type, SourceID: source.ID, ProfileID: profile.ID, SourceIMEI: targetIMEI}
			if _, known := entry.cards[profile.SEID]; !known {
				card, err := s.sourceCard(ctx, current, start)
				if err != nil {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					continue
				}
				entry.cards[profile.SEID] = card
			}
			entry.Profiles = append(entry.Profiles, profile)
		}
		if len(entry.Profiles) > 0 {
			catalog = append(catalog, entry)
		}
	}
	return catalog, nil
}

func (s *transferRunner) verifyPeerProfile(ctx context.Context, approval peerApproval) error {
	if err := s.verifySourceCard(ctx, s.settingsSnapshot(), approval.start()); err != nil {
		return err
	}
	selection, approved := approval.selection, approval.profile
	options, err := s.sourceProfileOptions(ctx, s.settingsSnapshot(), ProfilesRequest{SourceType: selection.SourceType, SourceID: selection.SourceID, SourceIMEI: selection.SourceIMEI})
	if err != nil {
		return err
	}
	option, ok := findSourceProfileOption(options, selection.ProfileID)
	if !ok || !validPeerProfile(&option) || option.ICCID != approved.ICCID || option.SEID != approved.SEID {
		return errors.New("source profile changed")
	}
	return nil
}

func (s *transferRunner) peerPrepare(ctx context.Context, approval peerApproval) (*sourceConnection, error) {
	if err := s.verifyPeerProfile(ctx, approval); err != nil {
		return nil, err
	}
	start := approval.start()
	if err := s.activateSourceProfile(ctx, s.settingsSnapshot(), start, approval.profile); err != nil {
		return nil, err
	}
	// Enabling a profile can replace the modem generation. Check its identity
	// again rather than trusting a reader/modem name that may have been reused.
	if err := s.verifyPeerProfile(ctx, approval); err != nil {
		return nil, err
	}
	source, err := s.openSource(ctx, s.settingsSnapshot(), start)
	if err != nil {
		return nil, err
	}
	source.device.ICCID, source.device.EID = approval.profile.ICCID, approval.card.EID
	if err := source.verifyIdentity(ctx); err != nil {
		source.Close()
		return nil, err
	}
	source.simType = ts43.SIMTypeESIM
	return source, nil
}

func (s *transferRunner) peerDelete(ctx context.Context, approval peerApproval) error {
	if err := s.verifyPeerProfile(ctx, approval); err != nil {
		return err
	}
	// Source-side approval covers deletion of the selected profile if the carrier requires it.
	ctx = ilpa.WithDeletionApproval(ctx, approval.profile.ICCID)
	if err := s.deleteSourceProfile(ctx, s.settingsSnapshot(), approval.start(), approval.profile.ICCID); err != nil {
		return fmt.Errorf("delete approved source profile: %w", err)
	}
	return nil
}
