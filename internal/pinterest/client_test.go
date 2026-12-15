package pinterest

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestAnonymousCookieJarPolicy(t *testing.T) {
	jar := NewAnonymousCookieJar()
	pinURL, _ := url.Parse("https://www.pinterest.com/search/pins/")
	evilURL, _ := url.Parse("https://evil.example.com/")
	httpPinURL, _ := url.Parse("http://www.pinterest.com/")

	jar.SetCookies(pinURL, []*http.Cookie{
		{Name: "csrftoken", Value: "anon-csrf-123", Domain: ".pinterest.com", Path: "/"},
		{Name: "_auth", Value: "0", Domain: ".pinterest.com", Path: "/"},
		{Name: "_pinterest_sess", Value: "guest-sess-abc", Domain: ".pinterest.com", Path: "/"},
		{Name: "tst", Value: "guest-tst-xyz", Domain: ".pinterest.com", Path: "/"},
		{Name: "_b", Value: `"bid-val-123"`, Domain: ".pinterest.com", Path: "/"},
	})
	// Authenticated _auth=1 must always be rejected.
	jar.SetCookies(pinURL, []*http.Cookie{
		{Name: "_auth", Value: "1", Domain: ".pinterest.com", Path: "/"},
	})
	jar.SetCookies(evilURL, []*http.Cookie{
		{Name: "csrftoken", Value: "evil-csrf", Path: "/"},
	})
	jar.SetCookies(httpPinURL, []*http.Cookie{
		{Name: "csrftoken", Value: "insecure-csrf", Path: "/"},
	})

	cookies := jar.Cookies(pinURL)
	if len(cookies) != 5 {
		t.Fatalf("expected 5 guest cookies for https pinterest, got %d: %+v", len(cookies), cookies)
	}
	if got := jar.CookieValue(pinURL, "_auth"); got != "0" {
		t.Fatalf("expected _auth=0 (authenticated _auth=1 rejected), got %q", got)
	}
	if got := jar.CookieValue(pinURL, "_pinterest_sess"); got != "guest-sess-abc" {
		t.Fatalf("expected guest _pinterest_sess preserved, got %q", got)
	}
	if !jar.HasGuestSession(pinURL) {
		t.Fatalf("expected HasGuestSession=true")
	}
	if got := jar.CSRFToken(pinURL); got != "anon-csrf-123" {
		t.Fatalf("expected CSRFToken=anon-csrf-123, got %q", got)
	}
	if got := jar.Cookies(evilURL); len(got) != 0 {
		t.Fatalf("expected no cookies for non-pinterest domain, got %+v", got)
	}
	if got := jar.Cookies(httpPinURL); len(got) != 0 {
		t.Fatalf("expected no cookies over plain HTTP, got %+v", got)
	}
}

func TestNewClientValidation(t *testing.T) {
	if _, err := NewClient(Config{BaseURL: "http://www.pinterest.com"}); err == nil {
		t.Fatalf("expected error for non-HTTPS base_url")
	}
	if _, err := NewClient(Config{BaseURL: "https://evil.example.com"}); err == nil {
		t.Fatalf("expected error for non-pinterest host")
	}
	if _, err := NewClient(Config{BaseURL: "https://ru.pinterest.com"}); err != nil {
		t.Fatalf("expected regional https pinterest host to succeed, got %v", err)
	}
}

func newMockServerClient(t *testing.T, handler http.HandlerFunc, allowUnverified bool) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	c, err := NewClient(Config{
		BaseURL:                   srv.URL,
		AllowUnverifiedPagination: allowUnverified,
		allowInsecureForTests:     true,
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	return c, srv
}

func TestSearchScopesAndPagination(t *testing.T) {
	var seenMethods []string
	var seenData []string
	var seenCSRF []string

	c, _ := newMockServerClient(t, func(w http.ResponseWriter, r *http.Request) {
		seenMethods = append(seenMethods, r.Method)
		seenCSRF = append(seenCSRF, r.Header.Get("X-CSRFToken"))

		if r.URL.Path != "/resource/BaseSearchResource/get/" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("X-Requested-With") != "XMLHttpRequest" {
			t.Fatalf("missing X-Requested-With header")
		}
		if r.Header.Get("X-Pinterest-AppState") != "active" {
			t.Fatalf("missing X-Pinterest-AppState header")
		}

		var rawData string
		if r.Method == http.MethodGet {
			rawData = r.URL.Query().Get("data")
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "fresh-csrf-token", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: "_auth", Value: "should-be-dropped", Path: "/"})
		} else {
			if err := r.ParseForm(); err != nil {
				t.Fatalf("ParseForm failed: %v", err)
			}
			rawData = r.FormValue("data")
		}
		seenData = append(seenData, rawData)

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"resource_response": {
				"status": "success",
				"bookmark": "cursor-page-2",
				"data": {
					"results": [
						{
							"id": "181199584997439257",
							"title": "Lake Michigan Dunes",
							"dominant_color": "#264653",
							"images": {
								"236x": {"url": "https://i.pinimg.com/236x/a.jpg", "width": 236, "height": 354},
								"orig": {"url": "https://i.pinimg.com/originals/a.jpg", "width": 1000, "height": 1500}
							}
						}
					],
					"rankedGuides": [
						{"id": "g1", "display": "Sunset", "term": "michigan sunset"}
					],
					"oneBarModules": [
						{
							"id": "obm-1",
							"type": "onebarmodule",
							"display": {"display_text": ""},
							"action": {
								"title": "Filters",
								"filters": [{"display": {"display_text": "All Pins"}, "action": {"feed_url": "/search/pins/?q=michigan"}}]
							}
						},
						{
							"id": "obm-genai",
							"type": "onebarmodule",
							"display": {"display_text": "Less AI", "is_selected": false},
							"aux_data": {"module_type": "GENAI_FILTER"},
							"action": {
								"feed_url": "/search/pins/?q=michigan&filter_genai=true"
							}
						}
					]
				}
			}
		}`))
	}, false)

	ctx := context.Background()
	page, err := c.SearchPins(ctx, SearchParams{Query: "michigan", Scope: ScopePins})
	if err != nil {
		t.Fatalf("SearchPins failed: %v", err)
	}
	if len(page.Results) != 1 || page.Results[0].ID != "181199584997439257" {
		t.Fatalf("unexpected pin results: %+v", page.Results)
	}
	if page.Results[0].ImageURL != "https://i.pinimg.com/originals/a.jpg" {
		t.Fatalf("expected best orig image URL, got %q", page.Results[0].ImageURL)
	}
	if page.Results[0].ThumbnailURL != "https://i.pinimg.com/236x/a.jpg" || page.Results[0].ProxyThumbnailURL == "" {
		t.Fatalf("expected best non-orig thumbnail URL 236x, got %q", page.Results[0].ThumbnailURL)
	}
	if bestThumb, ok := BestThumbnailVariant(map[string]ImageVariant{
		"orig":   {URL: "https://i.pinimg.com/originals/x.jpg", Width: 2000, Height: 3000},
		"236x":   {URL: "https://i.pinimg.com/236x/x.jpg", Width: 236, Height: 354},
		"474x":   {URL: "https://i.pinimg.com/474x/x.jpg", Width: 474, Height: 711},
		"custom": {URL: "https://i.pinimg.com/custom/x.jpg", Width: 736, Height: 1104},
		"heic":   {URL: "https://i.pinimg.com/900x/x.heic", Width: 900, Height: 1350},
	}); !ok || bestThumb.URL != "https://i.pinimg.com/custom/x.jpg" {
		t.Fatalf("expected highest-width non-orig non-heic thumbnail dynamically, got %+v ok=%v", bestThumb, ok)
	}
	if page.Results[0].ProxyImageURL == "" {
		t.Fatalf("expected non-empty proxy image URL")
	}
	if page.Bookmark != "cursor-page-2" {
		t.Fatalf("expected bookmark=cursor-page-2, got %q", page.Bookmark)
	}
	if len(page.Tabs) != 2 || page.Tabs[0].Label != "Sunset" || page.Tabs[1].Label != "Less AI" || !page.Tabs[1].FilterGenAI || !page.Tabs[1].IsGenAIFilter {
		t.Fatalf("expected extracted rankedGuide and Less AI tab, got %+v", page.Tabs)
	}
	// Verify ungated search options shape so Pinterest returns full pin metadata
	// (pinner, avatar, title, description, domain, stats) instead of stripped gated teasers.
	if !strings.Contains(seenData[0], `"filter_genai":false`) || !strings.Contains(seenData[0], `"static_feed":false`) ||
		!strings.Contains(seenData[0], `"gated":false`) || !strings.Contains(seenData[0], `"no_fetch_context_on_resource":false`) {
		t.Fatalf("unexpected pins search options JSON: %s", seenData[0])
	}

	// Default client blocks unverified search pagination.
	_, err = c.SearchPins(ctx, SearchParams{Query: "michigan", Scope: ScopePins, Bookmark: "cursor-page-2"})
	pErr, ok := AsError(err)
	if !ok || pErr.Code != CodePaginationNotVerified {
		t.Fatalf("expected CodePaginationNotVerified, got %v", err)
	}

	// Explicit per-call AllowUnverified sends POST continuation + csrftoken emitted above.
	allow := true
	page2, err := c.SearchPins(ctx, SearchParams{
		Query:           "michigan",
		Scope:           ScopePins,
		Bookmark:        "cursor-page-2",
		AllowUnverified: &allow,
	})
	if err != nil {
		t.Fatalf("continuation failed: %v", err)
	}
	if page2.EvidenceGrade != "C" {
		t.Fatalf("expected grade C on continuation, got %q", page2.EvidenceGrade)
	}
	if seenMethods[0] != "GET" || seenMethods[1] != "POST" {
		t.Fatalf("expected GET then POST, got %v", seenMethods)
	}
	if seenCSRF[1] != "fresh-csrf-token" {
		t.Fatalf("expected X-CSRFToken from anonymous csrftoken cookie, got %q", seenCSRF[1])
	}
	if !strings.Contains(seenData[1], `"bookmarks":["cursor-page-2"]`) {
		t.Fatalf("expected bookmarks array in POST continuation, got %s", seenData[1])
	}

	// Verify boards search uses null page_size by default.
	if _, err := c.SearchBoards(ctx, SearchParams{Query: "arch"}); err != nil {
		t.Fatalf("SearchBoards failed: %v", err)
	}
	if !strings.Contains(seenData[2], `"page_size":null`) || !strings.Contains(seenData[2], `"gated":false`) || !strings.Contains(seenData[2], `"rs":"content_type_filter"`) {
		t.Fatalf("unexpected boards search options: %s", seenData[2])
	}

	// Verify FilterGenAI=true sends "filter_genai":true upstream.
	if _, err := c.SearchPins(ctx, SearchParams{Query: "michigan", Scope: ScopePins, FilterGenAI: true}); err != nil {
		t.Fatalf("SearchPins FilterGenAI=true failed: %v", err)
	}
	if !strings.Contains(seenData[len(seenData)-1], `"filter_genai":true`) {
		t.Fatalf("expected filter_genai:true in upstream options, got %s", seenData[len(seenData)-1])
	}
}

func TestAllRemainingResources(t *testing.T) {
	seenResources := make(map[string]string)

	c, _ := newMockServerClient(t, func(w http.ResponseWriter, r *http.Request) {
		seenResources[r.URL.Path] = r.URL.Query().Get("data")
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/resource/AdvancedTypeaheadResource/get/":
			_, _ = w.Write([]byte(`{"resource_response":{"status":"success","data":{"items":[{"query":"michigan lakes","label":"michigan lakes","type":"query"}]}}}`))
		case "/resource/SearchTabResource/get/":
			_, _ = w.Write([]byte(`{"resource_response":{"status":"success","data":[{"id":"tab-1","label":"All Pins","query":"michigan","scope":"pins"}]}}`))
		case "/resource/UserResource/get/":
			_, _ = w.Write([]byte(`{"resource_response":{"status":"success","data":{"id":"99001","username":"puremichigan","full_name":"Pure Michigan","pin_count":420,"board_count":18}}}`))
		case "/resource/BoardsFeedResource/get/":
			_, _ = w.Write([]byte(`{"resource_response":{"status":"success","bookmark":"board-cursor-2","data":[{"id":"-8761351838208535046","name":"","owner":{}},{"id":"b1","name":"Great Lakes","url":"/puremichigan/great-lakes/","pin_count":55}]}}`))
		case "/resource/UserPinsResource/get/":
			_, _ = w.Write([]byte(`{"resource_response":{"status":"success","data":[{"id":"p1","title":"Mackinac","images":{"736x":{"url":"https://i.pinimg.com/736x/m.jpg","width":736,"height":900}}}]}}`))
		case "/resource/UserActivityPinsResource/get/":
			_, _ = w.Write([]byte(`{"resource_response":{"status":"success","data":[{"id":"p2","title":"Created Video","videos":{"video_list":{"V_720P":{"url":"https://v1.pinimg.com/videos/iht/expMp4/v.mp4","width":720,"height":1280,"duration":12.5,"thumbnail":"https://i.pinimg.com/videos/thumbnails/originals/t.jpg"}}}}]}}`))
		case "/resource/BoardResource/get/":
			_, _ = w.Write([]byte(`{"resource_response":{"status":"success","data":{"id":"b1","name":"Great Lakes","url":"/puremichigan/great-lakes/","pin_count":55}}}`))
		case "/resource/BoardFeedResource/get/":
			_, _ = w.Write([]byte(`{"resource_response":{"status":"success","bookmark":"bf-next","data":[{"id":"p3","title":"Tahquamenon","images":{"474x":{"url":"https://i.pinimg.com/474x/t.jpg","width":474,"height":600}}}]}}`))
		case "/resource/PinResource/get/":
			if r.Header.Get("X-Pinterest-Pws-Handler") != "www/pin/[id].js" {
				t.Fatalf("expected X-Pinterest-Pws-Handler=www/pin/[id].js, got %q", r.Header.Get("X-Pinterest-Pws-Handler"))
			}
			_, _ = w.Write([]byte(`{"resource_response":{"status":"success","data":{"id":"181199584997439257","title":"Meadows necklace","dominant_color":"#edeeec","reaction_counts":{"1":9},"repin_count":29,"aggregated_pin_data":{"id":"5172215728905962662","aggregated_stats":{"saves":44,"comments":2}},"images":{"orig":{"url":"https://i.pinimg.com/originals/8d/b4/68/neck.jpg","width":800,"height":1000}},"pinner":{"first_name":"Victoria","username":"victoria"},"board":{"id":"b99","name":"Jewelry","url":"/victoria/jewelry/"}}}}`))
		case "/resource/UnifiedCommentsResource/get/":
			_, _ = w.Write([]byte(`{"resource_response":{"status":"success","bookmark":"cmt-2","data":[{"id":"c1","type":"aggregatedcomment","text":"Gorgeous resin work!","like_count":4,"comment_count":1,"user":{"first_name":"Elena","username":"elena","image_medium_url":"https://i.pinimg.com/75x75_RS/elena.jpg"}}]}}`))
		case "/resource/AggregatedCommentReplyFeedResource/get/":
			_, _ = w.Write([]byte(`{"resource_response":{"status":"success","bookmark":"rep-2","data":[{"id":"r1","type":"aggregatedcomment","text":"Thank you!","like_count":2,"user":{"first_name":"Victoria","username":"victoria"}}]}}`))
		case "/resource/BestPinsFeedAltResource/get/":
			_, _ = w.Write([]byte(`{"resource_response":{"status":"success","bookmark":"idea-2","data":[{"id":"p9","title":"Resin Craft","images":{"736x":{"url":"https://i.pinimg.com/736x/resin.jpg","width":736,"height":920}}}]}}`))
		default:
			t.Fatalf("unexpected endpoint path: %s", r.URL.Path)
		}
	}, false)

	ctx := context.Background()

	suggestions, err := c.Suggest(ctx, "mich", "pins", 5)
	if err != nil || len(suggestions) != 1 || suggestions[0].Query != "michigan lakes" {
		t.Fatalf("Suggest unexpected: err=%v, suggestions=%+v", err, suggestions)
	}

	tabs, err := c.SearchTabs(ctx, "michigan", "pins")
	if err != nil || len(tabs) != 1 || tabs[0].Label != "All Pins" {
		t.Fatalf("SearchTabs unexpected: err=%v, tabs=%+v", err, tabs)
	}

	profile, err := c.PublicProfile(ctx, "@puremichigan")
	if err != nil || profile.ID != "99001" || profile.Username != "puremichigan" {
		t.Fatalf("PublicProfile unexpected: err=%v, profile=%+v", err, profile)
	}
	if !strings.Contains(seenResources["/resource/UserResource/get/"], `"field_set_key":"unauth_profile"`) {
		t.Fatalf("missing unauth_profile fieldset in UserResource call")
	}

	boards, err := c.PublicProfileBoards(ctx, "puremichigan", "cursor-1")
	if err != nil || len(boards.Results) != 1 || boards.Bookmark != "board-cursor-2" || boards.EvidenceGrade != "A-P" {
		t.Fatalf("PublicProfileBoards unexpected: err=%v, boards=%+v", err, boards)
	}
	if !strings.Contains(seenResources["/resource/BoardsFeedResource/get/"], `"bookmarks":["cursor-1"]`) {
		t.Fatalf("expected bookmarks in BoardsFeedResource call")
	}

	pins, err := c.PublicProfilePins(ctx, "puremichigan", 25, "", nil)
	if err != nil || len(pins.Results) != 1 || pins.Results[0].ID != "p1" {
		t.Fatalf("PublicProfilePins unexpected: err=%v, pins=%+v", err, pins)
	}

	created, err := c.PublicCreatedPins(ctx, "puremichigan", "99001", 25, "", nil)
	if err != nil || len(created.Results) != 1 || !created.Results[0].IsVideo {
		t.Fatalf("PublicCreatedPins unexpected: err=%v, created=%+v", err, created)
	}
	if created.Results[0].VideoURL != "https://v1.pinimg.com/videos/iht/expMp4/v.mp4" {
		t.Fatalf("expected best video URL, got %q", created.Results[0].VideoURL)
	}

	board, err := c.PublicBoard(ctx, "puremichigan", "great-lakes")
	if err != nil || board.ID != "b1" || board.Slug != "great-lakes" {
		t.Fatalf("PublicBoard unexpected: err=%v, board=%+v", err, board)
	}

	boardPins, err := c.PublicBoardPins(ctx, "b1", "/puremichigan/great-lakes/", 25, "", nil)
	if err != nil || len(boardPins.Results) != 1 || boardPins.Results[0].ID != "p3" {
		t.Fatalf("PublicBoardPins unexpected: err=%v, boardPins=%+v", err, boardPins)
	}
	for _, resPath := range []string{
		"/resource/UserPinsResource/get/",
		"/resource/UserActivityPinsResource/get/",
		"/resource/BoardFeedResource/get/",
	} {
		if !strings.Contains(seenResources[resPath], `"gated":false`) {
			t.Fatalf("expected gated:false for %s, got %s", resPath, seenResources[resPath])
		}
	}

	if got := ExtractPinID("meadows-necklace--181199584997439257"); got != "181199584997439257" {
		t.Fatalf("ExtractPinID slug mismatch: %q", got)
	}
	pin, err := c.PublicPin(ctx, "meadows-necklace--181199584997439257")
	if err != nil || pin.ID != "181199584997439257" || pin.Title != "Meadows necklace" || pin.Pinner.FullName != "Victoria" {
		t.Fatalf("PublicPin unexpected: err=%v, pin=%+v", err, pin)
	}
	if pin.Likes != 9 || pin.Saves != 44 || pin.Repins != 29 || pin.AggregatedPinID != "5172215728905962662" || pin.Board.Slug != "jewelry" {
		t.Fatalf("expected deep pin stats & board metadata, got %+v", pin)
	}
	if !strings.Contains(seenResources["/resource/PinResource/get/"], `"field_set_key":"detailed"`) ||
		!strings.Contains(seenResources["/resource/PinResource/get/"], `"add_fields":`) {
		t.Fatalf("missing detailed fieldset in PinResource call: %s", seenResources["/resource/PinResource/get/"])
	}

	comments, err := c.PublicPinComments(ctx, "181199584997439257", "", "")
	if err != nil || len(comments.Comments) != 1 || comments.Comments[0].Text != "Gorgeous resin work!" || comments.Bookmark != "cmt-2" {
		t.Fatalf("PublicPinComments unexpected: err=%v, comments=%+v", err, comments)
	}

	replies, err := c.PublicCommentReplies(ctx, "c1", "")
	if err != nil || len(replies.Comments) != 1 || replies.Comments[0].Text != "Thank you!" || replies.Bookmark != "rep-2" {
		t.Fatalf("PublicCommentReplies unexpected: err=%v, replies=%+v", err, replies)
	}

	// Verify AggregatedPinData base64 node_id decoding used by e1_ search pins.
	e1Pin, err := NormalizePin(json.RawMessage(`{"id":"e1_abc","title":"Roasted Carrots","aggregated_pin_data":{"node_id":"QWdncmVnYXRlZFBpbkRhdGE6NTExMjA1NDU0OTI4NzYzMzA5OA=="},"pin_join":{"visual_annotation":["Roasted carrots","Sheet pan veggies"]}}`))
	if err != nil || e1Pin.AggregatedPinID != "5112054549287633098" || len(e1Pin.VisualTags) != 2 {
		t.Fatalf("expected base64 node_id & visual_annotation decoding, got %+v (err=%v)", e1Pin, err)
	}

	ideas, err := c.PublicIdeas(ctx, "resin-crafts", "908182459161", "")
	if err != nil || len(ideas.Results) != 1 || ideas.Results[0].ID != "p9" || ideas.Bookmark != "idea-2" {
		t.Fatalf("PublicIdeas unexpected: err=%v, ideas=%+v", err, ideas)
	}
}

func TestErrorClassifications(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name     string
		status   int
		ctype    string
		retry    string
		body     string
		wantCode ErrorCode
	}{
		{
			name:     "403 denied",
			status:   403,
			ctype:    "application/json",
			body:     `{"message":"forbidden"}`,
			wantCode: CodeGuestAccessBlocked,
		},
		{
			name:     "429 rate limited",
			status:   429,
			ctype:    "application/json",
			retry:    "60",
			body:     `{"message":"slow down"}`,
			wantCode: CodeRateLimited,
		},
		{
			name:     "200 html challenge",
			status:   200,
			ctype:    "text/html; charset=utf-8",
			body:     `<html><body>captcha</body></html>`,
			wantCode: CodeChallengeRequired,
		},
		{
			name:     "invalid envelope",
			status:   200,
			ctype:    "application/json",
			body:     `{"unexpected":true}`,
			wantCode: CodeProtocolError,
		},
		{
			name:     "resource status failure",
			status:   200,
			ctype:    "application/json",
			body:     `{"resource_response":{"status":"failure","message":"login required"}}`,
			wantCode: CodeGuestAccessBlocked,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newMockServerClient(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.retry != "" {
					w.Header().Set("Retry-After", tc.retry)
				}
				w.Header().Set("Content-Type", tc.ctype)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}, false)

			_, err := c.PublicProfile(ctx, "puremichigan")
			pErr, ok := AsError(err)
			if !ok {
				t.Fatalf("expected *pinterest.Error, got %T (%v)", err, err)
			}
			if pErr.Code != tc.wantCode {
				t.Fatalf("expected code %s, got %s (%s)", tc.wantCode, pErr.Code, pErr.Message)
			}
			if tc.retry != "" && pErr.RetryAfter != tc.retry {
				t.Fatalf("expected RetryAfter=%s, got %s", tc.retry, pErr.RetryAfter)
			}
		})
	}
}

func TestMediaValidationSSRFAndHLSRewrite(t *testing.T) {
	validURLs := []string{
		"https://i.pinimg.com/originals/aa/bb/cc.jpg",
		"https://v1.pinimg.com/videos/iht/hls/master.m3u8",
		"https://i.pinimg.com:443/736x/12/34.webp",
	}
	for _, u := range validURLs {
		if _, err := ValidateMediaURL(u); err != nil {
			t.Fatalf("expected %q to be valid, got %v", u, err)
		}
	}

	invalidURLs := []string{
		"http://i.pinimg.com/a.jpg",
		"https://evil.example.com/a.jpg",
		"https://i.pinimg.com:8443/a.jpg",
		"https://user:pass@i.pinimg.com/a.jpg",
		"https://127.0.0.1/a.jpg",
	}
	for _, u := range invalidURLs {
		if _, err := ValidateMediaURL(u); err == nil {
			t.Fatalf("expected %q to be rejected", u)
		}
	}

	disallowedIPs := []string{
		"127.0.0.1",
		"10.0.0.1",
		"172.16.5.4",
		"192.168.1.10",
		"169.254.169.254",
		"100.64.0.1",
		"0.0.0.0",
		"::1",
		"fe80::1",
		"fc00::1",
	}
	for _, s := range disallowedIPs {
		if !IsDisallowedIP(net.ParseIP(s)) {
			t.Fatalf("expected IP %s to be disallowed", s)
		}
	}
	if IsDisallowedIP(net.ParseIP("151.101.1.1")) {
		t.Fatalf("expected public IP 151.101.1.1 to be allowed")
	}

	// Test redirect refusal in MediaFetcher.
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:8080/secret", http.StatusFound)
	}))
	defer redirectSrv.Close()

	mf := NewMediaFetcher(DefaultTimeout, DefaultUserAgent)
	mf.allowLoopbackMediaForTests = true
	_, err := mf.Fetch(context.Background(), redirectSrv.URL+"/img.jpg", "")
	if err == nil {
		t.Fatalf("expected redirect to be refused")
	}

	// Test HLS manifest rewriting & audio/mp4 (.cmfa) segment fetching.
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".cmfa") {
			w.Header().Set("Content-Type", "audio/mp4")
			_, _ = w.Write([]byte("cmaf-audio-bytes"))
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("jpeg-bytes"))
	}))
	defer okSrv.Close()
	resp, err := mf.Fetch(context.Background(), okSrv.URL+"/ok.jpg", "")
	if err != nil {
		t.Fatalf("expected loopback test media fetch to succeed, got %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "jpeg-bytes" {
		t.Fatalf("unexpected media body: %q", string(body))
	}

	audioResp, err := mf.Fetch(context.Background(), okSrv.URL+"/track_audio.cmfa", "bytes=0-15")
	if err != nil {
		t.Fatalf("expected audio/mp4 (.cmfa) fetch to succeed, got %v", err)
	}
	defer audioResp.Body.Close()
	if audioResp.ContentType != "audio/mp4" {
		t.Fatalf("expected audio/mp4 content type, got %q", audioResp.ContentType)
	}

	base, _ := url.Parse("https://v1.pinimg.com/videos/iht/hls/master.m3u8")
	manifest := strings.Join([]string{
		"#EXTM3U",
		`#EXT-X-MEDIA:TYPE=AUDIO,URI="audio.m3u8"`,
		"720p/index.m3u8",
		"https://v1.pinimg.com/videos/iht/hls/seg0.ts",
		"https://evil.example.com/leak.ts",
	}, "\n")
	rewritten := RewriteHLSManifest(manifest, base, "/api/v1/media/proxy?url=")
	if !strings.Contains(rewritten, "/api/v1/media/proxy?url=https%3A%2F%2Fv1.pinimg.com%2Fvideos%2Fiht%2Fhls%2Faudio.m3u8") {
		t.Fatalf("expected audio URI attribute rewritten, got:\n%s", rewritten)
	}
	if !strings.Contains(rewritten, "/api/v1/media/proxy?url=https%3A%2F%2Fv1.pinimg.com%2Fvideos%2Fiht%2Fhls%2F720p%2Findex.m3u8") {
		t.Fatalf("expected relative playlist rewritten, got:\n%s", rewritten)
	}
	if !strings.Contains(rewritten, "# blocked non-allowlisted segment URI") || strings.Contains(rewritten, "evil.example.com") {
		t.Fatalf("expected external segment URL blocked, got:\n%s", rewritten)
	}

	// Ensure unused json import isn't left behind if any; verify json marshaling of Pin.
	var p Pin
	if _, err := json.Marshal(p); err != nil {
		t.Fatalf("json marshal Pin failed: %v", err)
	}
}

func TestExtractPinIDPreservesDoubleHyphenOpaqueIDs(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"181199584997439257", "181199584997439257"},
		{"meadows-necklace--181199584997439257", "181199584997439257"},
		{"e1_AfqPShx5RnTbTQyvkjDJ--ZmdoiIVjrQepld14FRe1aeJFhrUCNGaA", "e1_AfqPShx5RnTbTQyvkjDJ--ZmdoiIVjrQepld14FRe1aeJFhrUCNGaA"},
		{"banana-dock--e1_AfqPShx5RnTbTQyvkjDJ--ZmdoiIVjrQepld14FRe1aeJFhrUCNGaA", "e1_AfqPShx5RnTbTQyvkjDJ--ZmdoiIVjrQepld14FRe1aeJFhrUCNGaA"},
	}
	for _, tc := range cases {
		if got := ExtractPinID(tc.in); got != tc.want {
			t.Fatalf("ExtractPinID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDerivedExpMP4FromHLSAndOpaqueComments(t *testing.T) {
	hls := "https://v1.pinimg.com/videos/iht/hls/61/b7/69/61b769d4b88ae6d4d39e3b3d1ca84553.m3u8"
	wantMP4 := "https://v1.pinimg.com/videos/iht/expMp4/61/b7/69/61b769d4b88ae6d4d39e3b3d1ca84553_720w.mp4"

	pin, err := NormalizePin(json.RawMessage(`{
		"id": "e1_vid1",
		"videos": {
			"video_list": {
				"V_HLSV4": {"url": "` + hls + `", "width": 720, "height": 1280, "duration": 6800}
			}
		}
	}`))
	if err != nil {
		t.Fatalf("NormalizePin failed: %v", err)
	}
	if !pin.IsVideo || pin.HLSVideoURL != hls || pin.MP4VideoURL != wantMP4 || pin.ProxyMP4VideoURL == "" {
		t.Fatalf("expected derived MP4VideoURL %q, got hls=%q mp4=%q proxy=%q", wantMP4, pin.HLSVideoURL, pin.MP4VideoURL, pin.ProxyMP4VideoURL)
	}
	if DeriveExpMP4FromHLS("https://v1.pinimg.com/videos/mc/hls/61/b7/69/61b769d4b88ae6d4d39e3b3d1ca84553.m3u8") != "" {
		t.Fatalf("expected non-iht HLS path not to derive iht/expMp4 URL")
	}

	upstreamCalls := 0
	c, _ := newMockServerClient(t, func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.WriteHeader(http.StatusInternalServerError)
	}, false)
	comments, err := c.PublicPinComments(context.Background(), "e1_opaque-no-aid", "", "")
	if err != nil || len(comments.Comments) != 0 || upstreamCalls != 0 {
		t.Fatalf("expected 0 upstream calls and empty comments for e1_ pin without aid, got err=%v calls=%d", err, upstreamCalls)
	}
}

func TestMediaFetcherStripsHLSRangeAndDecompressesGzip(t *testing.T) {
	var seenM3U8Range, seenSegRange, seenReferer, seenOrigin string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenReferer = r.Header.Get("Referer")
		seenOrigin = r.Header.Get("Origin")
		if strings.HasSuffix(r.URL.Path, ".m3u8") {
			seenM3U8Range = r.Header.Get("Range")
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			_, _ = gz.Write([]byte("#EXTM3U\n61b769d4b88ae6d4d39e3b3d1ca84553_240w.m3u8\n"))
			_ = gz.Close()
			w.Header().Set("Content-Type", "application/x-mpegURL")
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(buf.Bytes())
			return
		}
		seenSegRange = r.Header.Get("Range")
		w.Header().Set("Content-Type", "video/mp4")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("seg-bytes"))
	}))
	defer srv.Close()

	mf := NewMediaFetcher(DefaultTimeout, DefaultUserAgent)
	mf.allowLoopbackMediaForTests = true

	m3u8Resp, err := mf.Fetch(context.Background(), srv.URL+"/videos/iht/hls/61/b7/69/master.m3u8", "bytes=0-")
	if err != nil {
		t.Fatalf("m3u8 Fetch failed: %v", err)
	}
	defer m3u8Resp.Body.Close()
	body, err := io.ReadAll(m3u8Resp.Body)
	if err != nil {
		t.Fatalf("read m3u8 body failed: %v", err)
	}
	if seenM3U8Range != "" {
		t.Fatalf("expected Range header stripped on .m3u8 fetch, got %q", seenM3U8Range)
	}
	if seenReferer != DefaultBaseURL+"/" || seenOrigin != DefaultBaseURL {
		t.Fatalf("expected Referer/Origin headers for CDN, got referer=%q origin=%q", seenReferer, seenOrigin)
	}
	if !strings.HasPrefix(string(body), "#EXTM3U\n") {
		t.Fatalf("expected gunzipped #EXTM3U playlist, got %q", string(body))
	}

	segResp, err := mf.Fetch(context.Background(), srv.URL+"/videos/iht/hls/61/b7/69/seg.cmfv", "bytes=0-983")
	if err != nil {
		t.Fatalf("segment Fetch failed: %v", err)
	}
	defer segResp.Body.Close()
	if seenSegRange != "bytes=0-983" {
		t.Fatalf("expected Range header preserved on segment fetch, got %q", seenSegRange)
	}
}

func TestSearchPost403BootstrapsCSRFOnce(t *testing.T) {
	postCalls := 0
	bootCalls := 0
	c, _ := newMockServerClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/resource/AdvancedTypeaheadResource/get/":
			bootCalls++
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "boot-csrf-99", Path: "/"})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"resource_response":{"status":"success","data":{"items":[]}}}`))
		case "/resource/BaseSearchResource/get/":
			postCalls++
			if r.Header.Get("X-CSRFToken") != "boot-csrf-99" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"resource_response":{"status":"success","data":{"results":[{"id":"e1_p1","images":{"orig":{"url":"https://i.pinimg.com/originals/p1.jpg","width":100,"height":100}}}]}}}`))
		}
	}, true)

	page, err := c.SearchPins(context.Background(), SearchParams{Query: "cats", Scope: ScopeVideos, Bookmark: "bm-1"})
	if err != nil {
		t.Fatalf("expected CSRF bootstrap retry to succeed, got %v", err)
	}
	if len(page.Results) != 1 || bootCalls != 1 || postCalls != 2 {
		t.Fatalf("unexpected counts: results=%d bootCalls=%d postCalls=%d", len(page.Results), bootCalls, postCalls)
	}
}

func TestGuestSessionBootstrapOn403AndAppVersionExtraction(t *testing.T) {
	var bootstrapCalls int
	var searchCalls int
	var gotAppVersion string
	var gotPlatformBid string
	var gotHandler string
	var gotSecFetchMode string
	var gotCookieHeader string

	c, _ := newMockServerClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			bootstrapCalls++
			if r.Header.Get("Sec-Fetch-Mode") != "navigate" || r.Header.Get("Sec-Fetch-Dest") != "document" {
				t.Errorf("expected browser navigation headers on bootstrap GET /, got mode=%q dest=%q",
					r.Header.Get("Sec-Fetch-Mode"), r.Header.Get("Sec-Fetch-Dest"))
			}
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "boot-csrf-999", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: "_pinterest_sess", Value: "guest-sess-tok", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: "tst", Value: "signed-tst-tok", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: "_auth", Value: "0", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: "l_o", Value: "logged-out-tok", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: "__Secure-s_a", Value: "sec-sa-tok", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: "_b", Value: "AZrsF8nkboTestBid", Path: "/"})
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><script id="__PWS_INITIAL_PROPS__" type="application/json">{"appVersion":"a1b2c3d"}</script>`))
		case "/resource/BaseSearchResource/get/":
			searchCalls++
			if searchCalls == 1 {
				// Simulate cold 403 HTML response before guest cookies are present.
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`<html><body>403 Forbidden</body></html>`))
				return
			}
			gotAppVersion = r.Header.Get("X-App-Version")
			gotPlatformBid = r.Header.Get("X-Pinterest-Platform-Bid")
			gotHandler = r.Header.Get("X-Pinterest-Pws-Handler")
			gotSecFetchMode = r.Header.Get("Sec-Fetch-Mode")
			gotCookieHeader = r.Header.Get("Cookie")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"resource_response": {
					"status": "success",
					"data": {
						"results": [
							{
								"id": "e1_AfqPShxe1Udv6EefbeasL",
								"type": "pin",
								"dominant_color": "#112233",
								"images": {
									"236x": {"url": "https://i.pinimg.com/236x/a/b/c.jpg", "width": 236, "height": 354},
									"orig": {"url": "https://i.pinimg.com/originals/a/b/c.jpg", "width": 1000, "height": 1500}
								}
							}
						]
					}
				}
			}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}, false)

	page, err := c.SearchPins(context.Background(), SearchParams{Query: "emma watson", Scope: ScopePins})
	if err != nil {
		t.Fatalf("SearchPins failed after 403 bootstrap: %v", err)
	}
	if bootstrapCalls != 1 || searchCalls != 2 {
		t.Fatalf("expected 1 bootstrap call and 2 search calls, got bootstrap=%d search=%d", bootstrapCalls, searchCalls)
	}
	if len(page.Results) != 1 || page.Results[0].ID != "e1_AfqPShxe1Udv6EefbeasL" {
		t.Fatalf("unexpected search results: %+v", page.Results)
	}
	if gotAppVersion != "a1b2c3d" {
		t.Fatalf("expected dynamically extracted X-App-Version=a1b2c3d, got %q", gotAppVersion)
	}
	if gotPlatformBid != "AZrsF8nkboTestBid" {
		t.Fatalf("expected X-Pinterest-Platform-Bid stripped of quotes, got %q", gotPlatformBid)
	}
	if gotHandler != "www/search/[scope].js" {
		t.Fatalf("expected X-Pinterest-Pws-Handler=www/search/[scope].js, got %q", gotHandler)
	}
	if gotSecFetchMode != "cors" {
		t.Fatalf("expected Sec-Fetch-Mode=cors, got %q", gotSecFetchMode)
	}
	for _, wantCookie := range []string{"csrftoken=boot-csrf-999", "_pinterest_sess=guest-sess-tok", "tst=signed-tst-tok", "_auth=0", "l_o=logged-out-tok", "__Secure-s_a=sec-sa-tok"} {
		if !strings.Contains(gotCookieHeader, wantCookie) {
			t.Fatalf("expected Cookie header to contain %q, got %q", wantCookie, gotCookieHeader)
		}
	}
}

func TestPublicIdeasFallbackToInterestAndBaseSearch(t *testing.T) {
	var seenInterest bool
	var seenSearchData string
	var seenSearchHandler string

	c, _ := newMockServerClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/resource/BestPinsFeedAltResource/get/":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"resource_response":{"status":"failure","message":"not found"}}`))
		case "/resource/InterestResource/get/":
			seenInterest = true
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"resource_response":{"status":"success","data":{"id":"961238559656","canonical_term":"Art","idea_klp_title":"Art"}}}`))
		case "/resource/BaseSearchResource/get/":
			seenSearchData = r.URL.Query().Get("data")
			seenSearchHandler = r.Header.Get("X-Pinterest-Pws-Handler")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"resource_response": {
					"status": "success",
					"bookmark": "ideas-bm-2",
					"data": {
						"results": [
							{"id": "7257604652407752", "type": "story"},
							{
								"id": "549791067028690222",
								"type": "pin",
								"images": {"orig": {"url": "https://i.pinimg.com/originals/1/2/3.jpg", "width": 800, "height": 1200}}
							}
						]
					}
				}
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}, false)

	page, err := c.PublicIdeas(context.Background(), "art", "961238559656", "")
	if err != nil {
		t.Fatalf("PublicIdeas fallback failed: %v", err)
	}
	if !seenInterest {
		t.Fatalf("expected InterestResource/get to be called on fallback")
	}
	if seenSearchHandler != "www/ideas/[interest]/[id].js" {
		t.Fatalf("expected handler www/ideas/[interest]/[id].js, got %q", seenSearchHandler)
	}
	if !strings.Contains(seenSearchData, `"query":"Art"`) || !strings.Contains(seenSearchData, `"rs":"ipsf"`) || !strings.Contains(seenSearchData, `"gated":false`) {
		t.Fatalf("unexpected ideas fallback search data: %s", seenSearchData)
	}
	if len(page.Results) != 1 || page.Results[0].ID != "549791067028690222" {
		t.Fatalf("expected 1 filtered pin (story skipped), got %+v", page.Results)
	}
}
