package websheet

import (
	"context"
	"net/url"
	"strings"
)

type Callback struct {
	ID                 string `json:"callbackId,omitempty"`
	Source             string `json:"source,omitempty"`
	Controller         string `json:"controller,omitempty"`
	Method             string `json:"method,omitempty"`
	Event              string `json:"event"`
	ResultCode         string `json:"resultCode,omitempty"`
	Href               string `json:"href,omitempty"`
	ActivationCode     string `json:"activationCode,omitempty"`
	DefaultSMDPAddress string `json:"defaultSmdpAddress,omitempty"`
	SMDPFQDN           string `json:"smdpFqdn,omitempty"`
	ICCID              string `json:"iccid,omitempty"`
	IMEI               string `json:"imei,omitempty"`
	NextAction         string `json:"nextAction,omitempty"`
}

// WaitCallback returns the next event for the session's single flow consumer.
func (s *Session) WaitCallback(ctx context.Context) (Callback, error) {
	for {
		if err := ctx.Err(); err != nil {
			return Callback{}, err
		}
		s.callbackMu.Lock()
		if len(s.callbacks) > 0 {
			callback := s.callbacks[0]
			s.callbacks[0] = Callback{}
			s.callbacks = s.callbacks[1:]
			s.callbackMu.Unlock()
			return callback, nil
		}
		s.callbackMu.Unlock()
		select {
		case <-s.callbackNotify:
		case <-ctx.Done():
			return Callback{}, ctx.Err()
		}
	}
}

func (s *Session) deliverCallback(ctx context.Context, callback Callback) error {
	if s.expired() {
		return ErrExpired
	}
	if s.onCallback != nil {
		return s.onCallback(ctx, callback)
	}
	return s.Callback(callback)
}

// Callback queues an event and ignores delivery retries with a recently seen ID.
// A full queue rejects new events so callers can retry instead of losing them.
func (s *Session) Callback(callback Callback) error {
	s.callbackMu.Lock()
	defer s.callbackMu.Unlock()
	if callback.ID != "" {
		if _, exists := s.callbackIDs[callback.ID]; exists {
			return nil
		}
	}
	if len(s.callbacks) >= maxPendingCallbacks {
		return ErrCallbackQueueFull
	}
	if callback.ID != "" {
		if len(s.recentCallbackIDs) == maxRecentCallbackIDs {
			delete(s.callbackIDs, s.recentCallbackIDs[0])
			s.recentCallbackIDs[0] = ""
			s.recentCallbackIDs = s.recentCallbackIDs[1:]
		}
		s.callbackIDs[callback.ID] = struct{}{}
		s.recentCallbackIDs = append(s.recentCallbackIDs, callback.ID)
	}
	// Callbacks are ordered protocol events; replacing an unread event can
	// skip token invalidation or installation when the portal finishes quickly.
	s.callbacks = append(s.callbacks, callback)
	select {
	case s.callbackNotify <- struct{}{}:
	default:
	}
	return nil
}

func (s *Session) callbackURL() string {
	values := url.Values{}
	path := s.basePath + "/" + url.PathEscape(s.id) + "/callback"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	return path
}

func callbackFromURL(target *url.URL) (Callback, bool) {
	if !strings.Contains(target.Path, "/_callback") {
		return Callback{}, false
	}
	query := target.Query()
	event := firstValue(query, "event", "callback", "action", "method")
	if event == "" {
		parts := strings.Split(strings.Trim(target.Path, "/"), "/")
		if len(parts) > 0 {
			event = parts[len(parts)-1]
		}
	}
	if normalize(event) == "callback" || normalize(event) == "esim" || event == "" {
		event = callbackEventFromQuery(query)
	}
	return Callback{
		Event:              event,
		ActivationCode:     firstValue(query, "activationCode", "activation_code"),
		DefaultSMDPAddress: firstValue(query, "defaultSmdpAddress", "default_smdp_address"),
		SMDPFQDN:           firstValue(query, "smdpFqdn", "smdp", "defaultSmdpAddress"),
		ICCID:              firstValue(query, "iccid", "ICCID"),
		IMEI:               firstValue(query, "imei", "IMEI"),
		NextAction:         firstValue(query, "nextAction", "next_action"),
	}, true
}

func callbackEventFromQuery(values url.Values) string {
	switch {
	case firstValue(values, "activationCode", "activation_code") != "":
		return "profileReadyWithActivationCode"
	case firstValue(values, "defaultSmdpAddress", "smdp", "smdpFqdn") != "":
		return "profileReadyWithDefaultSmdp"
	case firstValue(values, "nextAction", "next_action") != "":
		return "finishFlow"
	default:
		return "finishFlow"
	}
}

func normalize(value string) string {
	value = strings.TrimSpace(value)
	var b strings.Builder
	for _, r := range value {
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func firstValue(values url.Values, keys ...string) string {
	for _, key := range keys {
		if value := values.Get(key); value != "" {
			return value
		}
	}
	return ""
}

func callbackHTML() string {
	return `<!doctype html><html><body><script>try{window.parent.postMessage({type:"sigmo-websheet-callback"},"*")}catch(_){}</script>Carrier flow returned to Sigmo.</body></html>`
}
