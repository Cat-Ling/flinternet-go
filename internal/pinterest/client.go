package pinterest

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultBaseURL    = "https://www.pinterest.com"
	DefaultUserAgent  = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.0.0 Safari/537.36"
	DefaultAppVersion = "e0b9130"
	DefaultTimeout    = 20 * time.Second
	maxResourceBody   = 16 * 1024 * 1024
	maxBootstrapBody  = 2 * 1024 * 1024
)

var (
	chromeMajorPattern = regexp.MustCompile(`Chrome/(\d+)\.`)
	appVersionPattern  = regexp.MustCompile(`"appVersion"\s*:\s*"([0-9a-fA-F]{6,40})"`)
)

// Config configures a guest-only Pinterest client.
type Config struct {
	BaseURL                   string
	UserAgent                 string
	AppVersion                string
	DNS                       string
	Timeout                   time.Duration
	AllowUnverifiedPagination bool
	HTTPClient                *http.Client
	MediaTransport            http.RoundTripper

	// allowInsecureForTests permits http://127.0.0.1 or localhost inside package unit tests.
	allowInsecureForTests bool
}

// Client performs read-only unauthenticated requests against Pinterest's web-resource API.
type Client struct {
	baseURL                   *url.URL
	baseURLStr                string
	userAgent                 string
	secChUA                   string
	pinnedAppVersion          string
	timeout                   time.Duration
	allowUnverifiedPagination bool
	allowInsecureForTests     bool
	jar                       *AnonymousCookieJar
	httpClient                *http.Client
	mediaFetcher              *MediaFetcher

	bootstrapMu        sync.Mutex
	bootstrapped       bool
	appVersionMu       sync.RWMutex
	resolvedAppVersion string
}

// NewClient initializes an isolated, cookie-restricted Pinterest guest client.
func NewClient(cfg Config) (*Client, error) {
	baseStr := strings.TrimSpace(cfg.BaseURL)
	if baseStr == "" {
		baseStr = DefaultBaseURL
	}
	baseStr = strings.TrimRight(baseStr, "/")

	parsed, err := url.Parse(baseStr)
	if err != nil {
		return nil, newError(CodeValidationError, "invalid base_url", 0, "", "", err)
	}
	if !cfg.allowInsecureForTests {
		if !strings.EqualFold(parsed.Scheme, "https") || !isPinterestHost(parsed.Hostname()) {
			return nil, newError(CodeValidationError, "base_url must be an HTTPS pinterest.com host", 0, "", "", nil)
		}
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ua := strings.TrimSpace(cfg.UserAgent)
	if ua == "" {
		ua = DefaultUserAgent
	}

	jar := NewAnonymousCookieJar()
	if cfg.allowInsecureForTests {
		jar.testAllowedHost = strings.ToLower(parsed.Hostname())
	}

	resolver, err := NewResolver(cfg.DNS, timeout)
	if err != nil {
		return nil, err
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		dialer := &net.Dialer{
			Timeout:       5 * time.Second,
			KeepAlive:     30 * time.Second,
			FallbackDelay: 250 * time.Millisecond,
		}
		dialCtx := dialer.DialContext
		if resolver != nil {
			dialCtx = func(ctx context.Context, network, address string) (net.Conn, error) {
				host, port, splitErr := net.SplitHostPort(address)
				if splitErr != nil {
					return nil, splitErr
				}
				ips, lookupErr := resolver.LookupIPAddr(ctx, host)
				if lookupErr != nil {
					return nil, lookupErr
				}
				return dialHappyEyeballs(ctx, dialer, network, port, interleaveIPAddrs(ips), happyEyeballsStagger)
			}
		}
		httpClient = &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				ForceAttemptHTTP2: true,
				TLSClientConfig: &tls.Config{
					MinVersion: tls.VersionTLS13,
				},
				MaxIdleConns:          64,
				MaxIdleConnsPerHost:   32,
				IdleConnTimeout:       90 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: timeout,
				DialContext:           dialCtx,
			},
		}
	}
	// Never inherit caller cookie jars or cross-site session state.
	clonedClient := *httpClient
	clonedClient.Jar = jar
	if clonedClient.Timeout <= 0 {
		clonedClient.Timeout = timeout
	}
	if clonedClient.CheckRedirect == nil {
		clonedClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			if !cfg.allowInsecureForTests && (!strings.EqualFold(req.URL.Scheme, "https") || !isPinterestHost(req.URL.Hostname())) {
				return errors.New("refusing redirect outside pinterest.com")
			}
			return nil
		}
	}

	pinnedVer := strings.TrimSpace(cfg.AppVersion)
	resolvedVer := pinnedVer
	if resolvedVer == "" {
		resolvedVer = DefaultAppVersion
	}

	return &Client{
		baseURL:                   parsed,
		baseURLStr:                baseStr,
		userAgent:                 ua,
		secChUA:                   buildSecChUA(ua),
		pinnedAppVersion:          pinnedVer,
		resolvedAppVersion:        resolvedVer,
		timeout:                   timeout,
		allowUnverifiedPagination: cfg.AllowUnverifiedPagination,
		allowInsecureForTests:     cfg.allowInsecureForTests,
		jar:                       jar,
		httpClient:                &clonedClient,
		mediaFetcher:              newMediaFetcherWithTransport(timeout, ua, cfg.MediaTransport, resolver),
	}, nil
}

func buildSecChUA(ua string) string {
	m := chromeMajorPattern.FindStringSubmatch(ua)
	if len(m) != 2 {
		return ""
	}
	major := m[1]
	return fmt.Sprintf(`"Google Chrome";v="%s", "Not/A)Brand";v="8", "Chromium";v="%s"`, major, major)
}

func (c *Client) effectiveAppVersion() string {
	c.appVersionMu.RLock()
	defer c.appVersionMu.RUnlock()
	return c.resolvedAppVersion
}

func (c *Client) updateAppVersionFromHTML(body []byte) {
	if c.pinnedAppVersion != "" || len(body) == 0 {
		return
	}
	m := appVersionPattern.FindSubmatch(body)
	if len(m) != 2 {
		return
	}
	ver := string(m[1])
	c.appVersionMu.Lock()
	c.resolvedAppVersion = ver
	c.appVersionMu.Unlock()
}

// BaseURL returns the normalized Pinterest web host URL.
func (c *Client) BaseURL() string {
	return c.baseURLStr
}

// AllowUnverifiedPagination reports whether unverified guest continuations are enabled.
func (c *Client) AllowUnverifiedPagination() bool {
	return c.allowUnverifiedPagination
}

// Media returns the SSRF-hardened Pinterest CDN media fetcher.
func (c *Client) Media() *MediaFetcher {
	return c.mediaFetcher
}

type resourcePayload[T any] struct {
	Options T        `json:"options"`
	Context struct{} `json:"context"`
}

type requestOpts struct {
	sourceURL string
	method    string
	handler   string
	referer   string
}

func validateSourcePath(sourceURL string) (string, error) {
	if sourceURL == "" || !strings.HasPrefix(sourceURL, "/") || strings.HasPrefix(sourceURL, "//") {
		return "", newError(CodeValidationError, "source_url must be a same-site absolute path beginning with a single slash", 0, "", "", nil)
	}
	parsed, err := url.Parse(sourceURL)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" {
		return "", newError(CodeValidationError, "external source_url is not allowed", 0, "", "", err)
	}
	return sourceURL, nil
}

func validateResourceName(resource string) error {
	if !strings.HasSuffix(resource, "Resource") {
		return newError(CodeValidationError, "invalid resource name", 0, "", "", nil)
	}
	prefix := strings.TrimSuffix(resource, "Resource")
	if prefix == "" {
		return newError(CodeValidationError, "invalid resource name", 0, "", "", nil)
	}
	for _, r := range prefix {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return newError(CodeValidationError, "invalid resource name", 0, "", "", nil)
		}
	}
	return nil
}

func encodeResourceData[T any](options T) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(resourcePayload[T]{Options: options}); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func (c *Client) applyBrowserHeaders(req *http.Request) {
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("DNT", "1")
	if c.secChUA != "" {
		req.Header.Set("Sec-Ch-Ua", c.secChUA)
		req.Header.Set("Sec-Ch-Ua-Mobile", "?0")
		req.Header.Set("Sec-Ch-Ua-Platform", `"Linux"`)
	}
}

func (c *Client) applyResourceHeaders(req *http.Request, path, referer, handler, csrf string) {
	if referer == "" {
		referer = c.baseURLStr + "/"
	}
	c.applyBrowserHeaders(req)
	req.Header.Set("Accept", "application/json, text/javascript, */*, q=0.01")
	req.Header.Set("Referer", referer)
	req.Header.Set("Sec-Fetch-Dest", "empty")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("X-Pinterest-AppState", "active")
	req.Header.Set("X-Pinterest-Source-Url", path)
	if handler != "" {
		req.Header.Set("X-Pinterest-Pws-Handler", handler)
	}
	if appVer := c.effectiveAppVersion(); appVer != "" {
		req.Header.Set("X-App-Version", appVer)
	}
	if bid := strings.Trim(c.jar.CookieValue(c.baseURL, "_b"), `"`); bid != "" {
		req.Header.Set("X-Pinterest-Platform-Bid", bid)
	}
	if req.Method == http.MethodPost {
		req.Header.Set("Origin", c.baseURLStr)
		if csrf != "" {
			req.Header.Set("X-CSRFToken", csrf)
		}
	}
}

func (c *Client) bootstrapCSRF(ctx context.Context) string {
	bootURL := c.baseURLStr + `/resource/AdvancedTypeaheadResource/get/?source_url=%2F&data=%7B%22options%22%3A%7B%22term%22%3A%22a%22%2C%22pin_scope%22%3A%22pins%22%2C%22autocomplete_request_surface%22%3A0%2C%22count%22%3A1%7D%2C%22context%22%3A%7B%7D%7D`
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, bootURL, nil)
	if err != nil {
		return ""
	}
	c.applyResourceHeaders(req, "/", "", "www/search/[scope].js", "")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return ""
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResourceBody))
	resp.Body.Close()
	return c.jar.CSRFToken(c.baseURL)
}

// bootstrapGuestSession navigates to Pinterest's public HTML shell to receive
// anonymous guest cookies (_pinterest_sess, tst, _auth=0, l_o, __Secure-s_a,
// csrftoken, _routing_id, _b) and the live X-App-Version.
func (c *Client) bootstrapGuestSession(ctx context.Context, force bool) bool {
	c.bootstrapMu.Lock()
	defer c.bootstrapMu.Unlock()

	if !force && (c.bootstrapped || c.jar.HasGuestSession(c.baseURL)) {
		return c.jar.HasGuestSession(c.baseURL)
	}
	if force {
		c.jar.Clear()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURLStr+"/", nil)
	if err == nil {
		c.applyBrowserHeaders(req)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8")
		req.Header.Set("Sec-Fetch-Dest", "document")
		req.Header.Set("Sec-Fetch-Mode", "navigate")
		req.Header.Set("Sec-Fetch-Site", "none")
		req.Header.Set("Sec-Fetch-User", "?1")
		req.Header.Set("Upgrade-Insecure-Requests", "1")
		if resp, doErr := c.httpClient.Do(req); doErr == nil {
			hdrVer := strings.TrimSpace(resp.Header.Get("Pinterest-Version"))
			if hdrVer != "" && c.pinnedAppVersion == "" {
				c.appVersionMu.Lock()
				c.resolvedAppVersion = hdrVer
				c.appVersionMu.Unlock()
			}
			if c.pinnedAppVersion == "" && hdrVer == "" {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBootstrapBody))
				c.updateAppVersionFromHTML(body)
			} else {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
			}
			resp.Body.Close()
		}
	}

	if c.jar.CSRFToken(c.baseURL) == "" {
		c.bootstrapCSRF(ctx)
	}
	c.bootstrapped = true
	return c.jar.HasGuestSession(c.baseURL)
}

func doResourceRequest[T any](ctx context.Context, c *Client, resource string, options T, opts requestOpts) (*resourceEnvelope, json.RawMessage, error) {
	if err := validateResourceName(resource); err != nil {
		return nil, nil, err
	}
	path, err := validateSourcePath(opts.sourceURL)
	if err != nil {
		return nil, nil, err
	}

	dataJSON, err := encodeResourceData(options)
	if err != nil {
		return nil, nil, newError(CodeProtocolError, "failed to encode resource request options", 0, "", "", err)
	}

	method := strings.ToUpper(strings.TrimSpace(opts.method))
	if method == "" {
		method = http.MethodGet
	}

	// Warm up a real anonymous guest session before hitting /resource/ cold.
	if !c.allowInsecureForTests && !c.jar.HasGuestSession(c.baseURL) {
		c.bootstrapGuestSession(ctx, false)
	}

	endpoint := c.baseURLStr + "/resource/" + resource + "/get/"
	execute := func() (*http.Response, string, error) {
		var req *http.Request
		var reqErr error
		switch method {
		case http.MethodGet:
			q := url.Values{}
			q.Set("source_url", path)
			q.Set("data", dataJSON)
			q.Set("_", strconv.FormatInt(time.Now().UnixMilli(), 10))
			req, reqErr = http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+q.Encode(), nil)
		case http.MethodPost:
			form := url.Values{}
			form.Set("source_url", path)
			form.Set("data", dataJSON)
			req, reqErr = http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
			if reqErr == nil {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			}
		default:
			return nil, "", newError(CodeValidationError, fmt.Sprintf("unsupported HTTP method %q", method), 0, "", "", nil)
		}
		if reqErr != nil {
			return nil, "", newError(CodeProtocolError, "failed to build request", 0, "", "", reqErr)
		}

		csrf := c.jar.CSRFToken(c.baseURL)
		c.applyResourceHeaders(req, path, opts.referer, opts.handler, csrf)
		resp, doErr := c.httpClient.Do(req)
		if doErr != nil {
			return nil, "", newError(CodeHTTPError, fmt.Sprintf("network error calling %s: %v", resource, doErr), 0, "", "", doErr)
		}
		return resp, csrf, nil
	}

	resp, csrf, err := execute()
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode == http.StatusForbidden {
		ctype := resp.Header.Get("Content-Type")
		retryAfter := resp.Header.Get("Retry-After")
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
		resp.Body.Close()

		refreshed := false
		if method == http.MethodPost && csrf == "" {
			refreshed = c.bootstrapGuestSession(ctx, true) && c.jar.CSRFToken(c.baseURL) != ""
		} else {
			refreshed = c.bootstrapGuestSession(ctx, true)
		}
		if !refreshed {
			return nil, nil, newError(CodeGuestAccessBlocked, "Pinterest denied guest access (HTTP 403); no bypass attempted", http.StatusForbidden, ctype, retryAfter, nil)
		}
		resp, _, err = execute()
		if err != nil {
			return nil, nil, err
		}
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxResourceBody+1))
	if err != nil {
		return nil, nil, newError(CodeProtocolError, fmt.Sprintf("failed reading %s response body", resource), resp.StatusCode, resp.Header.Get("Content-Type"), "", err)
	}
	if len(bodyBytes) > maxResourceBody {
		return nil, nil, newError(CodeProtocolError, "resource response exceeded maximum size limit", resp.StatusCode, resp.Header.Get("Content-Type"), "", nil)
	}

	ctype := resp.Header.Get("Content-Type")
	retryAfter := resp.Header.Get("Retry-After")

	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, nil, newError(CodeRateLimited, "Pinterest returned HTTP 429; respect Retry-After and stop", http.StatusTooManyRequests, ctype, retryAfter, nil)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, nil, newError(CodeGuestAccessBlocked, fmt.Sprintf("Pinterest denied guest access (HTTP %d); no bypass attempted", resp.StatusCode), resp.StatusCode, ctype, retryAfter, nil)
	}
	if resp.StatusCode >= 400 {
		preview := string(bodyBytes)
		if len(preview) > 160 {
			preview = preview[:160]
		}
		return nil, nil, newError(CodeHTTPError, fmt.Sprintf("Pinterest returned HTTP %d: %s", resp.StatusCode, preview), resp.StatusCode, ctype, retryAfter, nil)
	}
	if !strings.Contains(strings.ToLower(ctype), "json") {
		return nil, nil, newError(CodeChallengeRequired, fmt.Sprintf("Expected JSON but received %s; possible interstitial or challenge", firstNonEmpty(ctype, "unknown content type")), resp.StatusCode, ctype, "", nil)
	}

	var envelope resourceEnvelope
	if err := json.Unmarshal(bodyBytes, &envelope); err != nil {
		return nil, nil, newError(CodeProtocolError, "Pinterest response declared JSON but could not be decoded", resp.StatusCode, ctype, "", err)
	}
	if envelope.ResourceResponse == nil {
		return nil, nil, newError(CodeProtocolError, "missing resource_response envelope", resp.StatusCode, ctype, "", nil)
	}

	status := strings.ToLower(strings.TrimSpace(envelope.ResourceResponse.Status))
	if status != "" && status != "success" && status != "ok" {
		msg := firstNonEmpty(envelope.ResourceResponse.Message, "resource-level error")
		if len(msg) > 240 {
			msg = msg[:240]
		}
		return nil, nil, newError(CodeGuestAccessBlocked, fmt.Sprintf("Pinterest resource was not successful: %s", msg), resp.StatusCode, ctype, "", nil)
	}

	return &envelope, json.RawMessage(bodyBytes), nil
}
