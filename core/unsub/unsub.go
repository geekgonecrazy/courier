// Package unsub detects and acts on the unsubscribe headers mail clients use:
// List-Unsubscribe (RFC 2369), List-Unsubscribe-Post / one-click (RFC 8058)
// and List-ID (RFC 2919).
package unsub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/geekgonecrazy/courier/store"
)

// Unsubscribe methods stored on records and returned by Choose.
const (
	MethodOneClick = "one_click"
	MethodHTTP     = "http"
	MethodMailto   = "mailto"
)

// OneClickBody is the exact form body RFC 8058 specifies for a one-click
// unsubscribe POST.
const OneClickBody = "List-Unsubscribe=One-Click"

// ParseHeaders extracts unsubscribe metadata from the raw values of the
// List-Unsubscribe, List-Unsubscribe-Post and List-ID headers. Only http,
// https and mailto URIs are kept; anything malformed or unsupported is
// ignored. OneClick is only set when the one-click header is present and an
// HTTPS URI is available, as RFC 8058 requires.
func ParseHeaders(listUnsubscribe, listUnsubscribePost, listID []string) store.MailUnsubscribeInfo {
	info := store.MailUnsubscribeInfo{ListID: ParseListID(listID)}
	seen := map[string]bool{}
	for _, header := range listUnsubscribe {
		for _, raw := range splitUnsubscribeURIs(header) {
			uri, ok := validURI(raw)
			if !ok || seen[uri] {
				continue
			}
			seen[uri] = true
			info.URIs = append(info.URIs, uri)
		}
	}
	if hasOneClickPost(listUnsubscribePost) && anyScheme(info.URIs, "https") {
		info.OneClick = true
	}
	return info
}

// splitUnsubscribeURIs pulls the URI references out of one List-Unsubscribe
// header value. RFC 2369 wraps each URI in angle brackets (possibly several,
// comma separated); a bare URI is accepted too so slightly malformed mail is
// not silently ignored.
func splitUnsubscribeURIs(v string) []string {
	var out []string
	rest := v
	for {
		i := strings.IndexByte(rest, '<')
		if i < 0 {
			break
		}
		j := strings.IndexByte(rest[i+1:], '>')
		if j < 0 {
			break
		}
		out = append(out, rest[i+1:i+1+j])
		rest = rest[i+1+j+1:]
	}
	if len(out) > 0 {
		return out
	}
	for _, part := range strings.Split(v, ",") {
		out = append(out, part)
	}
	return out
}

// validURI validates and normalizes one List-Unsubscribe reference. It returns
// the trimmed URI (scheme lowercased) when it is http, https or mailto.
func validURI(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 8192 {
		return "", false
	}
	// Header folding and control characters have no place in a URI.
	if strings.IndexFunc(raw, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return "", false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if u.Host == "" {
			return "", false
		}
		u.Scheme = strings.ToLower(u.Scheme)
		return u.String(), true
	case "mailto":
		if strings.TrimSpace(u.Opaque) == "" && strings.TrimSpace(u.Path) == "" {
			return "", false
		}
		u.Scheme = "mailto"
		return u.String(), true
	default:
		return "", false
	}
}

// hasOneClickPost reports whether List-Unsubscribe-Post offers RFC 8058
// one-click unsubscribe (List-Unsubscribe=One-Click, key and value compared
// case-insensitively).
func hasOneClickPost(values []string) bool {
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			key, val, ok := strings.Cut(part, "=")
			if !ok {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(key), "List-Unsubscribe") &&
				strings.EqualFold(strings.TrimSpace(val), "One-Click") {
				return true
			}
		}
	}
	return false
}

// ParseListID normalizes the List-ID header to the lowercased identifier
// inside angle brackets, dropping an optional description before it. It
// returns "" when no identifier is present.
func ParseListID(values []string) string {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if i := strings.LastIndexByte(value, '<'); i >= 0 {
			if j := strings.IndexByte(value[i+1:], '>'); j >= 0 {
				value = value[i+1 : i+1+j]
			}
		}
		value = strings.ToLower(strings.Join(strings.Fields(value), ""))
		if value != "" {
			return value
		}
	}
	return ""
}

func anyScheme(uris []string, scheme string) bool {
	for _, uri := range uris {
		if u, err := url.Parse(uri); err == nil && strings.EqualFold(u.Scheme, scheme) {
			return true
		}
	}
	return false
}

func firstWithScheme(uris []string, scheme string) string {
	for _, uri := range uris {
		if u, err := url.Parse(uri); err == nil && strings.EqualFold(u.Scheme, scheme) {
			return uri
		}
	}
	return ""
}

// Plan is the way Choose decided to carry out an unsubscribe.
type Plan struct {
	Method string
	Target string
}

// Choose picks the best unsubscribe method the headers offer: RFC 8058
// one-click over HTTPS first, then an HTTPS link, an HTTP link, and finally a
// mailto address.
func Choose(info store.MailUnsubscribeInfo) (Plan, bool) {
	if info.OneClick {
		if target := firstWithScheme(info.URIs, "https"); target != "" {
			return Plan{Method: MethodOneClick, Target: target}, true
		}
	}
	if target := firstWithScheme(info.URIs, "https"); target != "" {
		return Plan{Method: MethodHTTP, Target: target}, true
	}
	if target := firstWithScheme(info.URIs, "http"); target != "" {
		return Plan{Method: MethodHTTP, Target: target}, true
	}
	if target := firstWithScheme(info.URIs, "mailto"); target != "" {
		return Plan{Method: MethodMailto, Target: target}, true
	}
	return Plan{}, false
}

// Mailto is the parsed content of a mailto: unsubscribe URI.
type Mailto struct {
	To      []string
	Subject string
	Body    string
}

// ParseMailto extracts recipients and the optional subject/body from a
// mailto: URI (RFC 6068). Defaults are an "unsubscribe" subject and a short
// unsubscribe request body.
func ParseMailto(uri string) (Mailto, error) {
	u, err := url.Parse(uri)
	if err != nil || !strings.EqualFold(u.Scheme, "mailto") {
		return Mailto{}, errors.New("not a mailto: unsubscribe address")
	}
	rawTo := u.Opaque
	if rawTo == "" {
		rawTo = u.Path
	}
	decoded, err := url.PathUnescape(rawTo)
	if err != nil {
		return Mailto{}, fmt.Errorf("invalid mailto address: %w", err)
	}
	var m Mailto
	for _, part := range strings.Split(decoded, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		addr, err := mail.ParseAddress(part)
		if err != nil || strings.ContainsAny(addr.Address, "\r\n") || strings.ContainsAny(addr.Name, "\r\n") {
			return Mailto{}, fmt.Errorf("invalid mailto address %q", part)
		}
		m.To = append(m.To, addr.Address)
	}
	if len(m.To) == 0 {
		return Mailto{}, errors.New("mailto: unsubscribe address has no recipient")
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return Mailto{}, fmt.Errorf("invalid mailto query: %w", err)
	}
	if values := query["subject"]; len(values) > 0 && strings.TrimSpace(values[0]) != "" {
		m.Subject = strings.TrimSpace(values[0])
	} else {
		m.Subject = "unsubscribe"
	}
	if strings.ContainsAny(m.Subject, "\r\n") {
		return Mailto{}, errors.New("mailto subject must not contain line breaks")
	}
	if values := query["body"]; len(values) > 0 && strings.TrimSpace(values[0]) != "" {
		m.Body = values[0]
	} else {
		m.Body = "Please unsubscribe me from this mailing list.\n"
	}
	return m, nil
}

// PerformHTTP carries out an HTTP unsubscribe: an RFC 8058 one-click POST for
// MethodOneClick, otherwise a GET. Any final 2xx response counts as success.
// Redirects are followed by client, which must be non-nil (NewHTTPClient
// blocks non-public destinations, since the URI comes from untrusted mail).
func PerformHTTP(ctx context.Context, client *http.Client, plan Plan) error {
	if client == nil {
		return errors.New("no HTTP client configured")
	}
	if plan.Method != MethodOneClick && plan.Method != MethodHTTP {
		return fmt.Errorf("method %q is not an HTTP unsubscribe", plan.Method)
	}
	u, err := url.Parse(plan.Target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("invalid unsubscribe URL %q", plan.Target)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	method := http.MethodGet
	var body io.Reader
	if plan.Method == MethodOneClick {
		method = http.MethodPost
		body = strings.NewReader(OneClickBody)
	}
	req, err := http.NewRequestWithContext(ctx, method, plan.Target, body)
	if err != nil {
		return fmt.Errorf("build unsubscribe request: %w", err)
	}
	req.Header.Set("User-Agent", "Courier/1.0 (+unsubscribe)")
	req.Header.Set("Accept", "*/*")
	if plan.Method == MethodOneClick {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("request unsubscribe endpoint: %w", err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("unsubscribe endpoint returned HTTP %s", res.Status)
	}
	return nil
}

// NewHTTPClient returns the client used for unsubscribe requests. It refuses
// to connect to loopback, private, link-local and other non-public addresses
// (including after redirects), so a malicious List-Unsubscribe header cannot
// turn the server into an SSRF proxy. Requests time out, and HTTPS pages are
// never redirected down to plaintext HTTP.
func NewHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			var lastErr error
			for _, ip := range ips {
				if !isPublicIP(ip.IP) {
					continue
				}
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, fmt.Errorf("refusing to connect to non-public address for %s", host)
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		ExpectContinueTimeout: time.Second,
		IdleConnTimeout:       60 * time.Second,
		MaxIdleConns:          10,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   20 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errors.New("redirect to unsupported URL scheme")
			}
			if len(via) > 0 && via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https" {
				return errors.New("refusing redirect from HTTPS to HTTP")
			}
			return nil
		},
	}
}

// isPublicIP reports whether ip is a globally routable unicast address, i.e.
// not loopback, private, link-local, multicast, unspecified or a reserved
// documentation/benchmark range.
func isPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0, v4[0] == 10, v4[0] == 127:
			return false
		case v4[0] == 100 && v4[1]&0xc0 == 64: // 100.64.0.0/10 CGNAT
			return false
		case v4[0] == 169 && v4[1] == 254:
			return false
		case v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31:
			return false
		case v4[0] == 192 && v4[1] == 168:
			return false
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 0:
			return false
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 2:
			return false
		case v4[0] == 198 && (v4[1] == 18 || v4[1] == 19):
			return false
		case v4[0] == 198 && v4[1] == 51 && v4[2] == 100:
			return false
		case v4[0] == 203 && v4[1] == 0 && v4[2] == 113:
			return false
		case v4[0] >= 224:
			return false
		}
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return false
	}
	// IPv6 documentation range 2001:db8::/32.
	if len(ip) == net.IPv6len && ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x0d && ip[3] == 0xb8 {
		return false
	}
	return true
}
