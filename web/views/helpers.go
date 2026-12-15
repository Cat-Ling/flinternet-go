//go:generate templ generate

// Package views provides strongly-typed templ components for Flinternet's web UI.
package views

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/a-h/templ"
	"github.com/flinternet/flinternet/internal/pinterest"
)

var hexColorPattern = regexp.MustCompile(`^#[0-9a-fA-F]{3,8}$`)

// PageBase holds shared metadata and navigation state for full HTML pages.
type PageBase struct {
	Version       string
	Query         string
	Scope         string
	FilterGenAI   bool
	Tabs          []pinterest.SearchTab
	HasVideo      bool
	IsSafari      bool
	BaseOrigin    string
	OgURL         string
	OgTitle       string
	OgDescription string
	OgImage       string
	OgImageWidth  int
	OgImageHeight int
	OgImageAlt    string
	OgType        string
	OgVideo       string
	OgVideoWidth  int
	OgVideoHeight int
	TwitterCard   string
	PinTokens     map[string]string
}

// PinGridView configures a masonry pin grid component.
type PinGridView struct {
	Query     string
	Scope     string
	IsSafari  bool
	Pins      []pinterest.Pin
	PinTokens map[string]string
}

// SearchPageData drives the search results page.
type SearchPageData struct {
	PageBase
	Pins     []pinterest.Pin
	Boards   []pinterest.Board
	Users    []pinterest.UserProfile
	Bookmark string
}

// PinPageData drives the pin detail page.
type PinPageData struct {
	PageBase
	Pin         pinterest.Pin
	RelatedPins []pinterest.Pin
	RelatedGrid PinGridView
}

// CommentsPageData drives the embedded comments iframe page.
type CommentsPageData struct {
	Version    string
	PinID      string
	Aid        string
	RepliesFor string
	Result     *pinterest.CommentResult
}

// UserPageData drives public user profile pages.
type UserPageData struct {
	PageBase
	Profile  *pinterest.UserProfile
	Tab      string
	Boards   []pinterest.Board
	Pins     []pinterest.Pin
	Bookmark string
}

// BoardPageData drives public board pages.
type BoardPageData struct {
	PageBase
	Username string
	Slug     string
	Board    *pinterest.Board
	Pins     []pinterest.Pin
	Bookmark string
}

// IdeasPageData drives /ideas/ and /ideas/{slug}/{id}/ pages.
type IdeasPageData struct {
	PageBase
	Title      string
	Slug       string
	InterestID string
	Pins       []pinterest.Pin
	Boards     []pinterest.Board
	Bookmark   string
}

// ErrorPageData drives error pages.
type ErrorPageData struct {
	PageBase
	Status  int
	Message string
	Detail  string
}

// ProxyURL rewrites a Pinterest CDN URL to the local SSRF-hardened proxy path.
func ProxyURL(u string) string {
	if p := pinterest.ProxyPath(u); p != "" {
		return p
	}
	return u
}

// FormatCount formats large engagement counts (e.g. 1.2K, 3.4M).
func FormatCount(n int) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000.0)
	}
	if n >= 1_000 {
		return fmt.Sprintf("%.1fK", float64(n)/1_000.0)
	}
	return fmt.Sprintf("%d", n)
}

// FormatDuration formats a duration in seconds as M:SS.
func FormatDuration(sec float64) string {
	if sec <= 0 {
		return ""
	}
	total := int(sec + 0.5)
	return fmt.Sprintf("%d:%02d", total/60, total%60)
}

// FirstNonEmpty returns the first non-empty string among vals.
func FirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// SafeHexColor validates that raw is a CSS hex color (#RGB..#RRGGBBAA).
func SafeHexColor(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if hexColorPattern.MatchString(trimmed) {
		return trimmed
	}
	return ""
}

// PinHref builds a local /pin/{id}/ link with an optional snapshot ?p= token.
func PinHref(id string, tokens map[string]string) string {
	base := "/pin/" + url.PathEscape(id) + "/"
	if tok := tokens[id]; tok != "" {
		return base + "?p=" + url.QueryEscape(tok)
	}
	return base
}

// SearchScopeHref builds a scope-filtered search URL.
func SearchScopeHref(scope, query string) string {
	if scope == "" {
		scope = "pins"
	}
	return "/search/" + url.PathEscape(scope) + "/?q=" + url.QueryEscape(query)
}

// SearchNextPageHref builds the pagination URL for search results.
func SearchNextPageHref(d SearchPageData) string {
	scope := FirstNonEmpty(d.Scope, "pins")
	u := "/search/" + url.PathEscape(scope) + "/?q=" + url.QueryEscape(d.Query)
	if scope == "pins" {
		if d.FilterGenAI {
			u += "&filter_genai=true"
		} else {
			u += "&filter_genai=false"
		}
	}
	return u + "&bookmark=" + url.QueryEscape(d.Bookmark)
}

// SearchTabHref builds the link for a topic guide or Less AI filter pill.
func SearchTabHref(tab pinterest.SearchTab) string {
	scope := FirstNonEmpty(tab.Scope, "pins")
	u := "/search/" + url.PathEscape(scope) + "/?q=" + url.QueryEscape(tab.Query)
	if tab.IsGenAIFilter {
		if tab.IsSelected {
			u += "&filter_genai=false"
		} else {
			u += "&filter_genai=true"
		}
	} else if tab.FilterGenAI {
		u += "&filter_genai=true"
	}
	return u
}

// UserPath builds a local profile path.
func UserPath(username string) string {
	return "/" + url.PathEscape(username) + "/"
}

// UserTabHref builds a profile tab URL.
func UserTabHref(username, tab string) string {
	base := UserPath(username)
	switch tab {
	case "created":
		return base + "_created/"
	case "pins":
		return base + "_saved/"
	default:
		return base
	}
}

// UserNextPageHref builds the pagination URL for a user profile tab.
func UserNextPageHref(username, tab, bookmark string) string {
	return UserTabHref(username, tab) + "?bookmark=" + url.QueryEscape(bookmark)
}

// BoardHref builds a local board URL with optional search context query params.
func BoardHref(username, slug, query, scope string) string {
	owner := FirstNonEmpty(username, "pinterest")
	base := "/" + url.PathEscape(owner) + "/" + url.PathEscape(slug) + "/"
	if query != "" {
		return base + "?q=" + url.QueryEscape(query) + "&s=" + url.QueryEscape(scope)
	}
	return base
}

// PinMediaSrc picks the best proxied image/poster URL for a pin.
func PinMediaSrc(pin pinterest.Pin, isSafari, allowThumb bool) string {
	if allowThumb && pin.ThumbnailURL != "" {
		return ProxyURL(pin.ThumbnailURL)
	}
	if isSafari {
		return ProxyURL(pin.ImageURL)
	}
	return ProxyURL(pin.FallbackImageURL)
}

// PinVideoSrc picks the best proxied video URL for a pin.
func PinVideoSrc(pin pinterest.Pin) string {
	if pin.HLSVideoURL != "" {
		return ProxyURL(pin.HLSVideoURL)
	}
	return ProxyURL(pin.VideoURL)
}

// MediaPaddingStyle returns the aspect-ratio padding-bottom CSS for a grid pin.
func MediaPaddingStyle(w, h int) templ.SafeCSS {
	if w > 0 && h > 0 {
		return templ.SafeCSS(fmt.Sprintf("padding-bottom: calc(%d / %d * 100%%);", h, w))
	}
	return templ.SafeCSS("padding-bottom: 133.33%;")
}

// PinAspectStyle returns CSS custom properties for the pin detail frame.
func PinAspectStyle(w, h int) templ.SafeCSS {
	return templ.SafeCSS(fmt.Sprintf("--w: %d; --h: %d;", w, h))
}

// SwatchBackgroundStyle returns a safe background style for a validated hex color.
func SwatchBackgroundStyle(hex string) templ.SafeCSS {
	if safe := SafeHexColor(hex); safe != "" {
		return templ.SafeCSS("background:" + safe)
	}
	return ""
}

// CommentsIframeSrc builds the iframe URL for pin comments.
func CommentsIframeSrc(pinID, aid string) string {
	base := "/pin/" + url.PathEscape(pinID) + "/comments/"
	if aid != "" {
		return base + "?aid=" + url.QueryEscape(aid)
	}
	return base
}

// CommentsLinkHref builds navigation links inside the comments iframe.
func CommentsLinkHref(pinID, aid, repliesFor, bookmark string) string {
	base := "/pin/" + url.PathEscape(pinID) + "/comments/"
	q := url.Values{}
	if repliesFor != "" {
		q.Set("replies_for", repliesFor)
	}
	if bookmark != "" {
		q.Set("bookmark", bookmark)
	}
	if aid != "" {
		q.Set("aid", aid)
	}
	if encoded := q.Encode(); encoded != "" {
		return base + "?" + encoded
	}
	return base
}

// PinDisplayTitle resolves the best display title for a pin page.
func PinDisplayTitle(pin pinterest.Pin) string {
	if t := FirstNonEmpty(pin.Title, pin.RichTitle, pin.SEOTitle, pin.AltText); t != "" {
		return t
	}
	if pin.Pinner.FullName != "" {
		return "Pin by " + pin.Pinner.FullName
	}
	return "Pin #" + pin.ID
}
