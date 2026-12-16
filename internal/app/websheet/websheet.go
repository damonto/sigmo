package websheet

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	defaultTTL           = 10 * time.Minute
	defaultClientTimeout = 45 * time.Second
	defaultBasePath      = "/api/v1/websheets"
	maxPendingCallbacks  = 64
	maxRecentCallbackIDs = 256
	callbackURLToken     = "{{CALLBACK_URL}}"
	targetQueryParam     = "target_query"
	initialPostParam     = "initial_post"
)

var (
	ErrNotFound          = errors.New("websheet session not found")
	ErrExpired           = errors.New("websheet session expired")
	ErrUnsafeURL         = errors.New("websheet URL is not allowed")
	ErrCallbackQueueFull = errors.New("websheet callback queue is full")
)

type Config struct {
	// PolicyID invalidates carrier capabilities when authentication settings change.
	PolicyID          func() string
	TTL               time.Duration
	BasePath          string
	AllowPrivateHosts bool
	Now               func() time.Time
}

type Broker struct {
	policyID          func() string
	mu                sync.Mutex
	sessions          map[string]*Session
	ttl               time.Duration
	basePath          string
	allowPrivateHosts bool
	now               func() time.Time
}

type Request struct {
	URL         string
	UserData    string
	ContentType string
	// PreservePostData sends UserData verbatim as the initial POST body when ContentType is set.
	PreservePostData bool
	Title            string
	// ClientName selects the carrier's JavaScript callback object.
	ClientName  string
	HTTPClient  *http.Client
	LookupNetIP func(context.Context, string, string) ([]netip.Addr, error)
	// OnCallback handles callbacks synchronously instead of queuing them. It may
	// be called concurrently and receives the delivery request's context.
	OnCallback func(context.Context, Callback) error
}

type Info struct {
	ID       string `json:"id" jsonschema:"Sigmo identifier for the pending websheet session"`
	EmbedURL string `json:"embedUrl" jsonschema:"Sigmo Web UI path that embeds the carrier interaction"`
	Title    string `json:"title" jsonschema:"display title for the carrier interaction; empty when unavailable"`
	URL      string `json:"url" jsonschema:"carrier URL opened through the protected websheet proxy"`
	Method   string `json:"method" jsonschema:"HTTP method used to open the carrier URL"`
}

type Session struct {
	policyID          string
	currentPolicy     func() string
	id                string
	target            *url.URL
	userData          string
	contentType       string
	preservePostData  bool
	title             string
	clientName        string
	expiresAt         time.Time
	basePath          string
	client            *http.Client
	lookupNetIP       func(context.Context, string, string) ([]netip.Addr, error)
	now               func() time.Time
	allowPrivateHosts bool
	onCallback        func(context.Context, Callback) error

	callbackMu        sync.Mutex
	callbacks         []Callback
	callbackIDs       map[string]struct{}
	recentCallbackIDs []string
	callbackNotify    chan struct{}
}

func New(cfg Config) *Broker {
	ttl := cfg.TTL
	if ttl == 0 {
		ttl = defaultTTL
	}
	basePath := strings.TrimRight(cfg.BasePath, "/")
	if basePath == "" {
		basePath = defaultBasePath
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Broker{
		policyID:          cfg.PolicyID,
		sessions:          make(map[string]*Session),
		ttl:               ttl,
		basePath:          basePath,
		allowPrivateHosts: cfg.AllowPrivateHosts,
		now:               now,
	}
}

func (b *Broker) Create(ctx context.Context, req Request) (*Session, error) {
	if b == nil {
		return nil, errors.New("websheet broker is nil")
	}
	target, err := parseAllowedURL(ctx, req.URL, b.allowPrivateHosts, req.LookupNetIP)
	if err != nil {
		return nil, err
	}
	client, err := newWebsheetHTTPClient(req.HTTPClient, b.allowPrivateHosts, req.LookupNetIP)
	if err != nil {
		return nil, err
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, fmt.Errorf("create websheet cookie jar: %w", err)
	}
	id, err := randomID()
	if err != nil {
		return nil, err
	}
	session := &Session{
		currentPolicy:     b.policyID,
		id:                id,
		target:            target,
		userData:          strings.TrimSpace(req.UserData),
		contentType:       strings.TrimSpace(req.ContentType),
		preservePostData:  req.PreservePostData,
		title:             strings.TrimSpace(req.Title),
		clientName:        strings.TrimSpace(req.ClientName),
		expiresAt:         b.now().Add(b.ttl),
		basePath:          b.basePath,
		lookupNetIP:       req.LookupNetIP,
		now:               b.now,
		allowPrivateHosts: b.allowPrivateHosts,
		callbackIDs:       make(map[string]struct{}),
		callbackNotify:    make(chan struct{}, 1),
		onCallback:        req.OnCallback,
	}
	if session.preservePostData {
		session.userData = req.UserData
	}
	if b.policyID != nil {
		session.policyID = b.policyID()
	}
	session.client = client
	session.client.Jar = jar
	session.client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		_, err := parseAllowedURL(r.Context(), r.URL.String(), b.allowPrivateHosts, req.LookupNetIP)
		return err
	}

	b.mu.Lock()
	b.sessions[id] = session
	b.mu.Unlock()
	return session, nil
}

func (b *Broker) Get(id string) (*Session, error) {
	if b == nil {
		return nil, ErrNotFound
	}
	b.mu.Lock()
	session := b.sessions[id]
	if session != nil && session.expired() {
		delete(b.sessions, id)
		session = nil
	}
	b.mu.Unlock()
	if session == nil {
		return nil, ErrNotFound
	}
	return session, nil
}

func (b *Broker) Delete(id string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	delete(b.sessions, id)
	b.mu.Unlock()
}

func (s *Session) Info() Info {
	return Info{
		ID:       s.id,
		EmbedURL: s.basePath + "/" + url.PathEscape(s.id),
		Title:    s.title,
		URL:      s.target.String(),
		Method:   s.method(),
	}
}

func (s *Session) expired() bool {
	return !s.now().Before(s.expiresAt) || (s.currentPolicy != nil && s.currentPolicy() != s.policyID)
}

func randomID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate websheet id: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}
