package pinterest

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type cookieKey struct {
	domain string
	name   string
}

// AnonymousCookieJar starts empty and accepts only naturally emitted guest
// cookies from Pinterest HTTPS hosts (such as csrftoken, _pinterest_sess, tst,
// l_o, __Secure-s_a, _routing_id, _b, and _auth=0). Authenticated session
// cookies (_auth with any value other than "0") are always rejected.
type AnonymousCookieJar struct {
	mu              sync.RWMutex
	cookies         map[cookieKey]storedCookie
	testAllowedHost string
}

type storedCookie struct {
	cookie  *http.Cookie
	expires time.Time
}

// NewAnonymousCookieJar constructs an empty anonymous cookie jar.
func NewAnonymousCookieJar() *AnonymousCookieJar {
	return &AnonymousCookieJar{
		cookies: make(map[cookieKey]storedCookie),
	}
}

func isPinterestHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	return h == "pinterest.com" || strings.HasSuffix(h, ".pinterest.com")
}

func isAllowedGuestCookie(c *http.Cookie) bool {
	if c == nil {
		return false
	}
	name := strings.TrimSpace(c.Name)
	if name == "" {
		return false
	}
	if strings.EqualFold(name, "_auth") {
		return strings.TrimSpace(c.Value) == "0"
	}
	return true
}

func (j *AnonymousCookieJar) isAllowedURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if j.testAllowedHost != "" && host == j.testAllowedHost {
		return true
	}
	return strings.EqualFold(u.Scheme, "https") && isPinterestHost(host)
}

func (j *AnonymousCookieJar) isAllowedCookieDomain(cookieDomain, reqHost string) bool {
	if cookieDomain == "" {
		return true
	}
	domain := strings.ToLower(strings.TrimPrefix(cookieDomain, "."))
	if j.testAllowedHost != "" && domain == j.testAllowedHost {
		return true
	}
	if !isPinterestHost(domain) {
		return false
	}
	reqHost = strings.ToLower(reqHost)
	return reqHost == domain || strings.HasSuffix(reqHost, "."+domain)
}

// SetCookies stores guest cookies for allowed Pinterest HTTPS origins while
// rejecting authenticated _auth values.
func (j *AnonymousCookieJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	if !j.isAllowedURL(u) {
		return
	}
	reqHost := strings.ToLower(u.Hostname())
	now := time.Now()

	j.mu.Lock()
	defer j.mu.Unlock()

	for _, c := range cookies {
		if !isAllowedGuestCookie(c) {
			continue
		}
		if !j.isAllowedCookieDomain(c.Domain, reqHost) {
			continue
		}
		domainKey := strings.ToLower(strings.TrimPrefix(c.Domain, "."))
		if domainKey == "" {
			domainKey = reqHost
		}
		key := cookieKey{
			domain: domainKey,
			name:   strings.ToLower(strings.TrimSpace(c.Name)),
		}
		if c.MaxAge < 0 || (!c.Expires.IsZero() && !c.Expires.After(now)) {
			delete(j.cookies, key)
			continue
		}
		var exp time.Time
		if c.MaxAge > 0 {
			exp = now.Add(time.Duration(c.MaxAge) * time.Second)
		} else if !c.Expires.IsZero() {
			exp = c.Expires
		}
		copied := *c
		j.cookies[key] = storedCookie{cookie: &copied, expires: exp}
	}
}

// Cookies returns active guest cookies if u is an allowed Pinterest HTTPS origin.
func (j *AnonymousCookieJar) Cookies(u *url.URL) []*http.Cookie {
	if !j.isAllowedURL(u) {
		return nil
	}
	reqHost := strings.ToLower(u.Hostname())
	now := time.Now()

	j.mu.Lock()
	defer j.mu.Unlock()

	var result []*http.Cookie
	for key, entry := range j.cookies {
		if !entry.expires.IsZero() && !now.Before(entry.expires) {
			delete(j.cookies, key)
			continue
		}
		if reqHost == key.domain || strings.HasSuffix(reqHost, "."+key.domain) {
			copied := *entry.cookie
			result = append(result, &copied)
		}
	}
	return result
}

// CookieValue returns the active value of the named cookie for u, if present.
func (j *AnonymousCookieJar) CookieValue(u *url.URL, name string) string {
	for _, c := range j.Cookies(u) {
		if strings.EqualFold(c.Name, name) && c.Value != "" {
			return c.Value
		}
	}
	return ""
}

// CSRFToken returns the current anonymous csrftoken value for u, if any.
func (j *AnonymousCookieJar) CSRFToken(u *url.URL) string {
	return j.CookieValue(u, "csrftoken")
}

// HasGuestSession reports whether the jar currently holds Pinterest guest
// session cookies (csrftoken or anonymous session tokens).
func (j *AnonymousCookieJar) HasGuestSession(u *url.URL) bool {
	for _, c := range j.Cookies(u) {
		if c.Value == "" {
			continue
		}
		switch strings.ToLower(c.Name) {
		case "csrftoken", "_pinterest_sess", "tst", "l_o", "__secure-s_a":
			return true
		}
	}
	return false
}

// Clear removes all stored cookies from the jar.
func (j *AnonymousCookieJar) Clear() {
	j.mu.Lock()
	defer j.mu.Unlock()
	clear(j.cookies)
}
