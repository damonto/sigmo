package websheet

import (
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
)

// ServeBootstrap starts the carrier flow with a redirect or an HTML form.
func (s *Session) ServeBootstrap(w http.ResponseWriter, r *http.Request) error {
	if s.expired() {
		return ErrExpired
	}
	target := *s.target
	if s.method() == http.MethodGet && s.userData != "" {
		appendRawQuery(&target, s.userData)
	}
	proxyURL := s.proxyURL(target.String())
	if s.method() == http.MethodGet {
		http.Redirect(w, r, proxyURL, http.StatusFound)
		return nil
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, err := io.WriteString(w, s.postBootstrapHTML(proxyURL))
	return err
}

// Proxy handles callbacks locally and forwards allowed targets to the carrier.
func (s *Session) Proxy(w http.ResponseWriter, r *http.Request) error {
	if s.expired() {
		return ErrExpired
	}
	rawTarget := strings.TrimSpace(r.URL.Query().Get("target"))
	if rawTarget == "" {
		rawTarget = s.proxyPathTarget(r)
	}
	if rawTarget == "" {
		rawTarget = s.target.String()
	}
	target, err := parseAllowedURL(r.Context(), rawTarget, s.allowPrivateHosts, s.lookupNetIP)
	if err != nil {
		return err
	}
	if callback, ok := callbackFromURL(target); ok {
		if err := s.deliverCallback(r.Context(), callback); err != nil {
			return err
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, err := io.WriteString(w, callbackHTML())
		return err
	}

	req, err := s.proxyRequest(r, target, rawTarget)
	if err != nil {
		return err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("proxy websheet request: %w", err)
	}
	defer resp.Body.Close()

	return s.writeProxyResponse(w, r, resp, target)
}

func (s *Session) proxyRequest(r *http.Request, target *url.URL, rawTarget string) (*http.Request, error) {
	var body io.Reader
	if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
		body = r.Body
	}
	initialPost := s.preservePostData && s.contentType != "" && r.Method == http.MethodPost &&
		r.URL.Query().Get(initialPostParam) == "1" && rawTarget == s.target.String()
	if initialPost {
		body = strings.NewReader(s.userData)
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), body)
	if err != nil {
		return nil, fmt.Errorf("create websheet request: %w", err)
	}
	copyProxyHeaders(req.Header, r.Header)
	origin := targetOrigin(target)
	if origin != "" {
		req.Header.Set("Referer", origin+"/")
		if body != nil {
			req.Header.Set("Origin", origin)
		}
	}
	if initialPost || (req.Header.Get("Content-Type") == "" && s.contentType != "") {
		req.Header.Set("Content-Type", s.contentType)
	}
	return req, nil
}

func (s *Session) writeProxyResponse(w http.ResponseWriter, r *http.Request, resp *http.Response, target *url.URL) error {
	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	contentType := resp.Header.Get("Content-Type")
	if isHTML(contentType) {
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			return fmt.Errorf("read websheet response: %w", err)
		}
		base := target
		if resp.Request != nil && resp.Request.URL != nil {
			base = resp.Request.URL
		}
		html := s.rewriteHTML(string(data), base, requestOrigin(r), shouldInjectBridge(r))
		_, err = io.WriteString(w, html)
		return err
	}
	_, err := io.Copy(w, resp.Body)
	return err
}

func (s *Session) method() string {
	if s.contentType != "" {
		return http.MethodPost
	}
	return http.MethodGet
}

func (s *Session) proxyURL(rawTarget string) string {
	if target, err := url.Parse(rawTarget); err == nil && target.Scheme != "" && target.Host != "" {
		values := url.Values{}
		if target.RawQuery != "" {
			values.Set(targetQueryParam, target.RawQuery)
		}
		proxyPath := s.basePath + "/" + url.PathEscape(s.id) + "/proxy/" + target.Scheme + "/" + target.Host + target.EscapedPath()
		if target.EscapedPath() == "" {
			proxyPath += "/"
		}
		if encoded := values.Encode(); encoded != "" {
			proxyPath += "?" + encoded
		}
		return proxyPath
	}
	values := url.Values{}
	values.Set("target", rawTarget)
	return s.basePath + "/" + url.PathEscape(s.id) + "/proxy?" + values.Encode()
}

func (s *Session) proxyPathTarget(r *http.Request) string {
	if r == nil || r.URL == nil {
		return ""
	}
	prefix := s.basePath + "/" + url.PathEscape(s.id) + "/proxy/"
	escapedPath := r.URL.EscapedPath()
	if !strings.HasPrefix(escapedPath, prefix) {
		return ""
	}
	rest := strings.TrimPrefix(escapedPath, prefix)
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) < 2 {
		return ""
	}
	target := url.URL{
		Scheme: parts[0],
		Host:   parts[1],
	}
	if len(parts) == 3 {
		pathValue, err := url.PathUnescape("/" + parts[2])
		if err != nil {
			return ""
		}
		target.Path = pathValue
	} else {
		target.Path = "/"
	}
	target.RawQuery = r.URL.Query().Get(targetQueryParam)
	return target.String()
}

func requestOrigin(r *http.Request) string {
	if r == nil {
		return ""
	}
	host := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if host == "" {
		host = strings.TrimSpace(r.Host)
	}
	if host == "" {
		return ""
	}
	proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if proto == "" {
		if r.TLS != nil {
			proto = "https"
		} else {
			proto = "http"
		}
	}
	return proto + "://" + host
}

func absoluteLocalURL(raw string, publicOrigin string) string {
	publicOrigin = strings.TrimRight(strings.TrimSpace(publicOrigin), "/")
	if publicOrigin == "" || !strings.HasPrefix(raw, "/") {
		return raw
	}
	return publicOrigin + raw
}

func copyProxyHeaders(dst http.Header, src http.Header) {
	for _, key := range []string{"Accept", "Accept-Language", "Content-Type", "User-Agent", "Range", "If-None-Match", "If-Modified-Since"} {
		for _, value := range src.Values(key) {
			dst.Add(key, value)
		}
	}
}

func targetOrigin(target *url.URL) string {
	if target == nil || target.Scheme == "" || target.Host == "" {
		return ""
	}
	return target.Scheme + "://" + target.Host
}

func copyResponseHeaders(dst http.Header, src http.Header) {
	for key, values := range src {
		switch strings.ToLower(key) {
		case "content-security-policy", "content-security-policy-report-only", "x-frame-options", "content-length", "set-cookie", "access-control-allow-origin", "access-control-allow-credentials", "referrer-policy", "cache-control":
			continue
		}
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

func isHTML(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return strings.Contains(strings.ToLower(contentType), "html")
	}
	return mediaType == "text/html" || mediaType == "application/xhtml+xml"
}

func appendRawQuery(target *url.URL, raw string) {
	raw = strings.TrimLeft(raw, "?&")
	if raw == "" {
		return
	}
	if target.RawQuery == "" {
		target.RawQuery = raw
		return
	}
	target.RawQuery += "&" + raw
}
