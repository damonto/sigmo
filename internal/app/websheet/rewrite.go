package websheet

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

//go:embed bridge.js
var websheetBridgeJS string

func (s *Session) postBootstrapHTML(action string) string {
	if s.preservePostData {
		// The browser submits an empty form. The proxy supplies the carrier body
		// from the session so the browser cannot re-encode it.
		path, _, _ := strings.Cut(action, "?")
		action = path + "?" + url.Values{initialPostParam: {"1"}, "target": {s.target.String()}}.Encode()
	}
	var body bytes.Buffer
	body.WriteString("<!doctype html><html><body>")
	body.WriteString(`<form id="websheet" method="post" action="`)
	body.WriteString(html.EscapeString(action))
	body.WriteString(`">`)
	if !s.preservePostData {
		writeWebsheetFormFields(&body, s.userData)
	}
	body.WriteString(`</form><script>document.getElementById("websheet").submit();</script></body></html>`)
	return body.String()
}

func writeWebsheetFormFields(body *bytes.Buffer, userData string) {
	values, err := url.ParseQuery(strings.TrimLeft(userData, "?&"))
	if err == nil {
		for key, items := range values {
			for _, item := range items {
				body.WriteString(`<input type="hidden" name="`)
				body.WriteString(html.EscapeString(key))
				body.WriteString(`" value="`)
				body.WriteString(html.EscapeString(item))
				body.WriteString(`">`)
			}
		}
	} else if userData != "" {
		body.WriteString(`<input type="hidden" name="payload" value="`)
		body.WriteString(html.EscapeString(userData))
		body.WriteString(`">`)
	}
}

func (s *Session) rewriteHTML(doc string, base *url.URL, publicOrigin string, injectBridge bool) string {
	docBase := s.documentBaseURL(doc, base)
	rewritten := attrURLPattern.ReplaceAllStringFunc(doc, func(match string) string {
		parts := attrURLPattern.FindStringSubmatch(match)
		if len(parts) < 6 {
			return match
		}
		attr := parts[1]
		raw := parts[3]
		if raw == "" {
			raw = parts[4]
		}
		if raw == "" {
			raw = parts[5]
		}
		next, ok := s.rewriteURL(raw, docBase, publicOrigin)
		if !ok {
			return match
		}
		return attr + `="` + html.EscapeString(next) + `"`
	})
	if !injectBridge {
		return rewritten
	}
	script := s.bridgeScript(publicOrigin, docBase)
	lower := strings.ToLower(rewritten)
	if idx := strings.Index(lower, "<head"); idx >= 0 {
		if end := strings.Index(rewritten[idx:], ">"); end >= 0 {
			insertAt := idx + end + 1
			return rewritten[:insertAt] + script + rewritten[insertAt:]
		}
	}
	if idx := strings.LastIndex(lower, "</head>"); idx >= 0 {
		return rewritten[:idx] + script + rewritten[idx:]
	}
	if idx := strings.LastIndex(lower, "</body>"); idx >= 0 {
		return rewritten[:idx] + script + rewritten[idx:]
	}
	return script + rewritten
}

func shouldInjectBridge(r *http.Request) bool {
	if r == nil {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest"))) {
	case "", "document", "iframe", "frame":
		return true
	default:
		return false
	}
}

func (s *Session) documentBaseURL(doc string, fallback *url.URL) *url.URL {
	match := baseHrefPattern.FindStringSubmatch(doc)
	if len(match) < 5 {
		return fallback
	}
	raw := match[2]
	if raw == "" {
		raw = match[3]
	}
	if raw == "" {
		raw = match[4]
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	ref, err := url.Parse(raw)
	if err != nil {
		return fallback
	}
	return fallback.ResolveReference(ref)
}

func (s *Session) rewriteURL(raw string, base *url.URL, publicOrigin string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "#") {
		return raw, false
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "mailto:") || strings.HasPrefix(lower, "tel:") || strings.HasPrefix(lower, "data:") {
		return raw, false
	}
	ref, err := url.Parse(raw)
	if err != nil {
		return raw, false
	}
	target := base.ResolveReference(ref)
	return absoluteLocalURL(s.proxyURL(target.String()), publicOrigin), true
}

func (s *Session) bridgeScript(publicOrigin string, carrierBase *url.URL) string {
	callbackURL := absoluteLocalURL(s.callbackURL(), publicOrigin)
	script := strings.ReplaceAll(websheetBridgeJS, callbackURLToken, jsString(callbackURL))
	script = strings.ReplaceAll(script, "{{ABSOLUTE_PATH_PROXY_PREFIX}}", jsString(s.absolutePathProxyPrefix(carrierBase, publicOrigin)))
	script = strings.ReplaceAll(script, "{{WFC_CLIENT_NAME}}", jsString(s.clientName))
	return "<script>\n" + script + "\n</script>"
}

func (s *Session) absolutePathProxyPrefix(carrierBase *url.URL, publicOrigin string) string {
	origin := targetOrigin(carrierBase)
	if origin == "" {
		return ""
	}
	return strings.TrimRight(absoluteLocalURL(s.proxyURL(origin+"/"), publicOrigin), "/")
}

var (
	attrURLPattern  = regexp.MustCompile("(?i)\\b(href|src|action)=(\"([^\"]*)\"|'([^']*)'|([^\\s\"'=<>`]+))")
	baseHrefPattern = regexp.MustCompile("(?is)<base\\b[^>]*\\bhref=(\"([^\"]*)\"|'([^']*)'|([^\\s\"'=<>`]+))[^>]*>")
)

func jsString(value string) string {
	// Marshaling a string cannot fail; JSON also escapes HTML script delimiters.
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
