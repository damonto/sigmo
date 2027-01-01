package license

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/labstack/echo/v5"
)

// doJSON closes the body after decoding the response. Canceling here makes
// the next storage write fail after the Worker has returned a valid proof.
type cancelOnResponseClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancelOnResponseClose) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

func requireLifecycleSession(t *testing.T, c *Controller, want *storedSession) {
	t.Helper()
	var persisted storedSession
	if err := c.storage.Get(t.Context(), licenseStateScope, sessionStateKey, &persisted); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(&persisted, want) {
		t.Fatal("unexpected persisted session or pending rotation")
	}
	if !reflect.DeepEqual(c.currentSession(), want) {
		t.Fatal("unexpected published session or pending rotation")
	}
}

func lifecycleChallenge() *http.Response {
	return response(http.StatusCreated, challenge{
		Challenge: "Y2hhbGxlbmdl",
		ExpiresAt: time.Now().Add(time.Minute),
	})
}

func TestRotationPersistenceRollback(t *testing.T) {
	c, issuer := authorizedConfigurationController(t)
	before := c.currentSession()
	beforeProof := c.leaseProof
	c.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("sent a request after the pending rotation write failed")
		return nil, errors.New("unexpected request")
	})
	canceled, stop := context.WithCancel(t.Context())
	stop()
	if err := c.refresh(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("pending rotation write returned %v", err)
	}
	requireLifecycleSession(t, c, before)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lease := validLease(c.identity.DeviceID, "Renewed")
	lease.SessionID, lease.Generation = before.SessionID, before.Generation+1
	proof := signedProof(t, issuer, lease)
	var staged *storedSession
	c.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/v1/license-challenges":
			return lifecycleChallenge(), nil
		case "/v1/license-leases":
			staged = c.currentSession()
			requireLifecycleSession(t, c, staged)
			resp := response(http.StatusCreated, proof)
			resp.Body = cancelOnResponseClose{resp.Body, cancel}
			return resp, nil
		default:
			return nil, fmt.Errorf("unexpected request to %s", req.URL.Path)
		}
	})
	if err := c.refresh(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("renewal commit returned %v", err)
	}
	if staged == nil || staged.Pending == nil || staged.Generation != before.Generation || staged.RefreshToken != before.RefreshToken {
		t.Fatal("renewal did not stage a retry against the original generation")
	}
	requireLifecycleSession(t, c, staged)
	if !c.Authorized() || c.leaseProof != beforeProof {
		t.Fatal("failed renewal replaced the active proof")
	}
}

func TestPairingPersistenceRollback(t *testing.T) {
	c, issuer := authorizedConfigurationController(t)
	before := c.currentSession()
	beforeProof := c.leaseProof
	next := validSession(t)
	next.SessionID = "replacement-session"
	lease := validLease(c.identity.DeviceID, "Replacement")
	lease.SessionID, lease.Generation = next.SessionID, next.Generation
	proof := signedProof(t, issuer, lease)
	const id = "replacement-pairing"
	pending := pairingSession{
		PollToken:           "test-poll-token",
		InitialRefreshToken: next.RefreshToken,
		ExpiresAt:           time.Now().Add(time.Minute),
	}
	c.pairings[id] = pending
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	failWrite := true
	c.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/v1/license-pairings/"+id {
			return nil, fmt.Errorf("unexpected request to %s", req.URL.Path)
		}
		resp := response(http.StatusOK, pairing{ID: id, Status: "active", ExpiresAt: pending.ExpiresAt, Lease: &proof})
		if failWrite {
			resp.Body = cancelOnResponseClose{resp.Body, cancel}
		}
		return resp, nil
	})
	e := echo.New()
	e.GET("/pairings/:id", c.GetPairing)
	poll := func(ctx context.Context) int {
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/pairings/"+id, nil))
		return rec.Code
	}
	if status := poll(ctx); status != http.StatusInternalServerError {
		t.Fatalf("failed activation returned HTTP %d", status)
	}
	requireLifecycleSession(t, c, before)
	if c.leaseProof != beforeProof || !c.Authorized() || c.pairings[id] != pending {
		t.Fatal("failed activation changed the authorization or consumed the pairing")
	}

	failWrite = false
	if status := poll(t.Context()); status != http.StatusOK {
		t.Fatalf("retried activation returned HTTP %d", status)
	}
	requireLifecycleSession(t, c, &next)
	if got := c.Licensee(); got == nil || got.DisplayName != lease.DisplayName {
		t.Fatal("retried activation did not publish the replacement lease")
	}
	if _, ok := c.pairings[id]; ok {
		t.Fatal("committed activation retained the pairing")
	}
	// Deliver the result of a poll that took its snapshot before this commit.
	published := c.leaseProof
	if err := c.activatePairing(t.Context(), id, pending, &lease, &proof); err != nil {
		t.Fatal(err)
	}
	if c.leaseProof != published {
		t.Fatal("a duplicate activation republished the lease")
	}
}

// Run derives a request timeout after deciding a refresh is due. Observing
// that call lets the test hold rotationMu across the scheduling decision.
type queuedRefreshContext struct {
	context.Context
	started chan struct{}
	once    sync.Once
}

func (ctx *queuedRefreshContext) Deadline() (time.Time, bool) {
	ctx.once.Do(func() { close(ctx.started) })
	return ctx.Context.Deadline()
}

func TestRunRevokesGenerationUsedByQueuedRefresh(t *testing.T) {
	for _, endpoint := range []string{"license-challenges", "license-leases"} {
		t.Run(endpoint, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, issuer := authorizedConfigurationController(t)
				c.leaseRefreshAt = time.Time{}
				next := validSession(t)
				next.Generation = c.currentSession().Generation + 1
				lease := validLease(c.identity.DeviceID, "Replacement")
				lease.SessionID, lease.Generation = next.SessionID, next.Generation
				proof := signedProof(t, issuer, lease)

				var sent leaseChallengeRequest
				rejected := make(chan struct{})
				c.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if sent.SessionID != "" {
						return nil, errors.New("offline after the first rejection")
					}
					if req.URL.Path == "/v1/"+endpoint {
						if err := json.NewDecoder(req.Body).Decode(&sent); err != nil {
							return nil, err
						}
						close(rejected)
						return response(http.StatusConflict, errorResponse{ErrorCode: "license_session_superseded", Message: "superseded"}), nil
					}
					if req.URL.Path == "/v1/license-challenges" {
						return lifecycleChallenge(), nil
					}
					return nil, fmt.Errorf("unexpected request to %s", req.URL.Path)
				})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				queued := &queuedRefreshContext{Context: ctx, started: make(chan struct{})}
				done := make(chan error, 1)
				c.rotationMu.Lock()
				go func() { done <- c.Run(queued) }()
				<-queued.started
				err := c.commitLease(t.Context(), &lease, &proof, next.RefreshToken)
				c.rotationMu.Unlock()
				if err == nil {
					select {
					case <-rejected:
						synctest.Wait()
					case <-time.After(5 * time.Second):
						t.Error("queued refresh did not reach the Worker")
					}
				}
				cancel()
				if runErr := <-done; runErr != nil {
					t.Fatal(runErr)
				}
				if err != nil {
					t.Fatal(err)
				}
				if sent.SessionID != next.SessionID || sent.Generation != next.Generation {
					t.Fatalf("Worker received session %q generation %d", sent.SessionID, sent.Generation)
				}
				if c.Authorized() || !c.configuration.denied {
					t.Fatal("rejection did not revoke the generation sent to the Worker")
				}
			})
		})
	}
}

func TestLateConfigurationDenialPreservesRenewedGeneration(t *testing.T) {
	c, issuer := authorizedConfigurationController(t)
	c.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return configurationResponse(t, req, c, issuer), nil
	})
	cached, err := c.CarrierConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := os.ReadFile(c.configuration.path)
	if err != nil {
		t.Fatal(err)
	}
	c.configuration.grant.RefreshAfter = time.Now().Add(-time.Second)
	session := c.currentSession()
	lease := validLease(c.identity.DeviceID, "Renewed")
	lease.SessionID, lease.Generation = session.SessionID, session.Generation+1
	proof := signedProof(t, issuer, lease)
	started, release := make(chan struct{}), make(chan struct{})
	c.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/v1/configurations/current":
			close(started)
			select {
			case <-release:
				return response(http.StatusConflict, errorResponse{ErrorCode: "license_session_superseded", Message: "superseded"}), nil
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
		case "/v1/license-challenges":
			return lifecycleChallenge(), nil
		case "/v1/license-leases":
			return response(http.StatusCreated, proof), nil
		default:
			return nil, fmt.Errorf("unexpected request to %s", req.URL.Path)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.CarrierConfig(ctx)
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("configuration request stopped before reaching the Worker: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	refreshErr := c.refresh(ctx)
	close(release)
	configErr := <-done
	if refreshErr != nil {
		t.Fatal(refreshErr)
	}
	var remote *serviceError
	if !errors.As(configErr, &remote) || remote.ErrorCode != "license_session_superseded" || errors.Is(configErr, errExplicitUnauthorized) {
		t.Fatalf("stale configuration rejection returned %v", configErr)
	}
	if !c.Authorized() || c.configuration.denied || c.currentSession().Generation != lease.Generation || c.configuration.current != cached {
		t.Fatal("stale configuration rejection changed the renewed authorization or catalog")
	}
	got, err := os.ReadFile(c.configuration.path)
	if err != nil || !bytes.Equal(got, ciphertext) {
		t.Fatalf("stale configuration rejection changed the disk cache, read error %v", err)
	}
}
