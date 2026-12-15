# Pinterest Unauthenticated Web API & Endpoint Reference (2026-12)

Grounded directly in a live unauthenticated Chrome 159 capture against `https://www.pinterest.com` (`appVersion: e0b9130`, `_auth=0`, `is_authenticated: false`, captured 2026-12-15). This document covers **both** endpoints implemented in `flinternet` and unimplemented endpoints available to logged-out guests (including the `/ideas/` Explore homepage, `/_/graphql/` persisted queries, `InterestResource`, `UserExperienceResource`, and telemetry endpoints).

---

## 1. Guest Session Lifecycle, Cookies & Required Headers

### 1.1 Guest Cookies (Observed on Logged-Out Session, `_auth=0`)

Pinterest does **not** allow cold, cookieless `/resource/*` requests from HTTP clients—calling `/resource/BaseSearchResource/get/` without an established guest cookie jar returns **HTTP 403 HTML**. Even when logged out (`_auth=0`), a standard browser navigation to `https://www.pinterest.com/` establishes the following guest cookies:

| Cookie | Domain | Flags | Purpose |
| :--- | :--- | :--- | :--- |
| `_pinterest_sess` | `.pinterest.com` | `HttpOnly; Secure; SameSite=None` | Anonymous guest session token (required alongside `_auth=0`) |
| `tst` | `.pinterest.com` | `HttpOnly; Secure; SameSite=None` | Signed trust/timestamp token |
| `_auth` | `.pinterest.com` | `HttpOnly; Secure` | Must be `"0"` for guest sessions (`"1"` indicates logged-in state) |
| `l_o` | `.pinterest.com` | `HttpOnly; Secure` | Logged-out session token |
| `__Secure-s_a` | `.pinterest.com` | `HttpOnly; Secure; SameSite=None` | Secure anonymous session cookie |
| `csrftoken` | `www.pinterest.com` | `Secure; SameSite=Lax` | 32-char hex CSRF token; echoed in `X-CSRFToken` on `POST` requests |
| `_routing_id` | `www.pinterest.com` | `HttpOnly` | Sticky routing UUID |
| `_b` | `.pinterest.com` | JS-readable | Encoded browser ID; also sent (without surrounding quotes) as `X-Pinterest-Platform-Bid` |
| `sessionFunnelEventLogged` | `www.pinterest.com` | `Secure` | `"1"` funnel state flag |
| `g_state` | `www.pinterest.com` | — | Google One Tap UI state (optional) |

### 1.2 Standard Browser XHR Headers (`/resource/*`)

Every successful `GET /resource/*/get/` call in the live capture sends:

- `Accept: application/json, text/javascript, */*, q=0.01`
- `Accept-Language: en-US,en;q=0.9`
- `Referer: https://www.pinterest.com/` *(always root origin across all resource & GraphQL calls)*
- `Sec-Fetch-Dest: empty`, `Sec-Fetch-Mode: cors`, `Sec-Fetch-Site: same-origin`
- `Sec-Ch-Ua`, `Sec-Ch-Ua-Mobile: ?0`, `Sec-Ch-Ua-Platform: "Linux"` (matching `User-Agent`)
- `X-Requested-With: XMLHttpRequest`
- `X-Pinterest-AppState: active`
- `X-App-Version: e0b9130` *(live hash embedded as `"appVersion":"..."` in the HTML shell's `__PWS_INITIAL_PROPS__`)*
- `X-Pinterest-Source-Url: <same-site path + query>`
- `X-Pinterest-Pws-Handler: <route handler>` *(e.g. `www/search/[scope].js` — literal `[scope]`, never `pins.js`)*
- `X-Pinterest-Platform-Bid: <value of _b cookie without quotes>` *(optional client sync header)*
- `X-CSRFToken: <csrftoken>` + `Origin: https://www.pinterest.com` *(required on `POST` requests such as `/_/graphql/` and POST continuations)*

### 1.3 TLS / Fastly Edge Fingerprinting Note

`www.pinterest.com` sits behind Fastly (`x-cdn: fastly`). Stock Go `net/http` defaults to TLS 1.2 minimum, whose ClientHello JA3 fingerprint is rejected by Fastly with `HTTP/2.0 403` (`Pinterest - Forbidden`) even on `GET /`. Setting `TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13}` on `http.Transport` (with `ForceAttemptHTTP2: true`) avoids that TLS 1.2 signature and returns `HTTP/2.0 200` with zero external dependencies.

---

## 2. Implemented Read-Only `/resource/` Endpoints (in `flinternet`)

### 2.1 `GET /resource/BaseSearchResource/get/` (Search & Ideas Feed)
- **Status**: Implemented in `flinternet` (`Client.Search`, `SearchPins`, `SearchBoards`, `SearchUsers`, and `PublicIdeas` fallback).
- **`X-Pinterest-Pws-Handler`**:
  - Search pages (`pins`, `videos`, `boards`, `users`): `www/search/[scope].js`
  - Ideas hub pages (`/ideas/<slug>/<id>/`): `www/ideas/[interest]/[id].js`
- **Key `options` differences by scope (verified in live capture)**:
  - `scope: "pins"` / `"videos"`: `"page_size": 25`, `"rs": "typed"` (or `"ac"` / `"content_type_filter"`). **Important (`gated`)**: Pinterest's logged-out web UI sends `"gated": true`, which strips every pin down to a minimal teaser stub (`id` as opaque `e1_...`, `images`, `dominant_color`, `type`, `videos`) with **no `pinner`, avatar, `title`, `description`, `domain`, `link`, or engagement stats**. `flinternet` intentionally sends `"gated": false` (and `"no_fetch_context_on_resource": false`) so Pinterest returns full pin metadata.
  - `scope: "boards"` / `"users"`: `"page_size": null`, `"gated": false` (logged-out web UI sends `null`), `"rs": "content_type_filter"`.
  - Ideas hub feed (`/ideas/art/961238559656/`): `"query": "Art"`, `"scope": "pins"`, `"page_size": 25`, `"gated": false` (logged-out web UI sends `true`), `"rs": "ipsf"`, `"source_url": ""` (while top-level query param `source_url` and `X-Pinterest-Source-Url` are `/ideas/art/961238559656/`).
- **Response**: `resource_response.data.results[]` (25 pins/videos, 49 boards/users; full pin objects with `gated: false`, or stripped `e1_...` teasers with `gated: true`), `rankedGuides[]`, `oneBarModules[]`, and `resource_response.bookmark`.

### 2.2 `GET /resource/AdvancedTypeaheadResource/get/` (Autocomplete)
- **Status**: Implemented (`Client.Suggest`).
- **`X-Pinterest-Pws-Handler`**: `www/search/[scope].js` (or `www/[username].js` from profile pages).
- **Options**: `{"pin_scope":"pins","autocomplete_request_surface":0,"count":5,"term":"<prefix>"}`.
- **Response**: `resource_response.data.items[]` (`{query, type, id, url, label, resultIndex}`).

### 2.3 `GET /resource/UserResource/get/` (Public Profile)
- **Status**: Implemented (`Client.PublicProfile`).
- **`X-Pinterest-Pws-Handler`**: `www/[username].js`.
- **Observed field sets**:
  - `{"field_set_key":"unauth_profile","username":"<user>","is_mobile_fork":true}`
  - `{"field_set_key":"profile","username":"<user>"}`
- **Response**: Single user object with `id`, `username`, `full_name`, `about`, `follower_count`, `following_count`, `pin_count`, `board_count`, `image_xlarge_url`, `domain_verified`, `eligible_profile_tabs`, etc.

### 2.4 `GET /resource/BoardsFeedResource/get/` (User & Official Boards)
- **Status**: Implemented (`Client.PublicProfileBoards`).
- **`X-Pinterest-Pws-Handler`**: `www/[username].js` (profile) or `www/ideas.js` (Explore homepage calls this with `username: "pinterest"`!).
- **Options**: `{"field_set_key":"profile_grid_item","filter_stories":false,"sort":"last_pinned_to","username":"<user>","bookmarks":["<cursor>"]}`.
- **Pagination**: Guest cursor pagination via `GET` `bookmarks` array is verified working (multiple consecutive pages returned HTTP 200 in live capture).
- **Note**: `data` may include `type: "story"` items with negative IDs alongside real `type: "board"` items.

### 2.5 `GET /resource/UserPinsResource/get/` (User Saved Pins)
- **Status**: Implemented (`Client.PublicProfilePins`).
- **`X-Pinterest-Pws-Handler`**: `www/[username].js`.
- **Options**: `{"add_vase":false,"field_set_key":"mobile_grid_item","is_own_profile_pins":false,"username":"<user>","page_size":25,"gated":true}`.
- **Response**: `resource_response.data[]` list of pin objects (`id`, `type`, `images`, `videos`, `dominant_color`, `image_signature`) + `bookmark`.

### 2.6 `GET /resource/BoardResource/get/` (Board Metadata)
- **Status**: Implemented (`Client.PublicBoard`).
- **`X-Pinterest-Pws-Handler`**: `www/[username]/[slug].js`.
- **Options**: `{"field_set_key":"profile_grid_item","is_mobile_fork":true,"username":"<user>","slug":"<slug>","add_fields":"board.meal_plan(),mealplan.{id,meal_groups,shopping_lists},meal.{pins()},pin.{id,images[236x,474x,orig],domain,dominant_color,rich_summary(),tracking_params,type}"}`.

### 2.7 `GET /resource/BoardFeedResource/get/` (Board Pins)
- **Status**: Implemented (`Client.PublicBoardPins`).
- **`X-Pinterest-Pws-Handler`**: `www/[username]/[slug].js`.
- **Options**: `{"add_vase":true,"board_id":"<id>","field_set_key":"react_grid_pin","filter_section_pins":false,"is_react":true,"prepend":false,"page_size":25,"bookmarks":null,"redux_normalize_feed":true,"gated":true}`.

### 2.8 `GET /resource/InterestResource/get/` (Ideas / Explore Topic Metadata)
- **Status**: Used in `Client.PublicIdeas` fallback to resolve canonical topic query; full metadata fields are available for future UI expansion.
- **`X-Pinterest-Pws-Handler`**: `www/ideas/[interest]/[id].js`.
- **Options**: `{"field_set_key":"ideas_hub","get_page_metadata":true,"interest":"<interest_id>","is_internal_preview":false}`.
- **Response (`resource_response.data`)**: Rich topic object including:
  - `id`, `key`, `url_name`, `canonical_term`, `idea_klp_title`, `curated_on_page_title`, `curated_description`, `idea_klp_description`
  - `follower_count`, `background_color`, `image_signature`, `cover_image_signature`
  - `seo_breadcrumbs[]`, `ideas_klp_pivots[]` (sub-topic filter pills), `related_boards[]`, `related_questions[]`, `trending_searches[]`, `seo_related_interests[]`, `page_metadata`

---

## 3. Unimplemented Endpoints Available to Logged-Out Guests

### 3.1 Explore Homepage (`/ideas/`) & Topic Hubs via `POST /_/graphql/`

Pinterest's Explore homepage (`/ideas/`) and topic hubs (`/ideas/<slug>/<id>/`) use **persisted Relay GraphQL queries** against `POST https://www.pinterest.com/_/graphql/`.

**Common Request Format:**
- **Method & URL**: `POST https://www.pinterest.com/_/graphql/`
- **Headers**:
  - `Content-Type: application/json`
  - `Accept: application/json`
  - `Origin: https://www.pinterest.com`
  - `Referer: https://www.pinterest.com/`
  - `X-CSRFToken: <csrftoken>` *(required)*
  - `X-Requested-With: XMLHttpRequest`
  - `X-Pinterest-AppState: active`
  - `X-Pinterest-GraphQL-Name: <OperationName>`
  - `X-Pinterest-Pws-Handler: www/ideas.js` (or `www/ideas/[interest]/[id].js`)
  - `X-Pinterest-Source-Url: /ideas/` (or `/ideas/<slug>/<id>/`)
- **JSON Body**: `{"queryHash":"<sha256_persisted_hash>","variables":{...}}`

#### A. `IdeasRootCategoryTabsQuery` (Explore Category Tabs — Live Verified HTTP 200)
- **Operation**: `IdeasRootCategoryTabsQuery`
- **`queryHash`**: `f2ac02e8e037597e4f9086ced5811e0af960b88fded5f513fe07af338fe194e2`
- **Variables**: `{}`
- **Response Path**: `data.v3IdeasRootPageInterestsQuery.data[]`
- **Observed 13 Top-Level Categories**:
  - `Animals` (`/ideas/animals/925056443165/`)
  - `Art` (`/ideas/art/961238559656/`)
  - `Beauty` (`/ideas/beauty/935541271955/`)
  - `Design` (`/ideas/design/902065567321/`)
  - `Diy And Crafts` (`/ideas/diy-and-crafts/934876475639/`)
  - `Food And Drink` (`/ideas/food-and-drink/918530398158/`)
  - `Home Decor` (`/ideas/home-decor/935249274030/`)
  - `Mens Fashion` (`/ideas/mens-fashion/924581335376/`)
  - `Quotes` (`/ideas/quotes/948192800438/`)
  - `Tattoos` (`/ideas/tattoos/922203297757/`)
  - `Travel` (`/ideas/travel/908182459161/`)
  - `Weddings` (`/ideas/weddings/903260720461/`)
  - `Womens Fashion` (`/ideas/womens-fashion/948967005229/`)

#### B. `GatedTier1CandidatesFeedQuery` (Explore Main Pin Feed — Live Verified HTTP 200)
- **Operation**: `GatedTier1CandidatesFeedQuery`
- **`queryHash`**: `c2c83caa7503cb45857e581c12741be28ac498377058c28f20c2c82f35a803b6`
- **Variables**: `{"count": 25}`
- **Response Path**: `data.v3GetTier1CandidatesQuery.data.connection.edges[].node`
- **Node Fields**: `__typename` (`"Pin"`), `entityId` (`e1_...`), `id` (base64 Relay node ID), `trackingParams`, `imageSignature`, `images_236x`, `images_474x`, `images_736x`, `images_orig` (`{dominantColor, height, url, width}`), `videos`.
- **Observed Count**: 23 pins returned in a single guest call.

#### C. `IdeasHubFeaturedBoardRowModuleQuery` (Topic Hub Featured Boards — Live Verified HTTP 200)
- **Operation**: `IdeasHubFeaturedBoardRowModuleQuery`
- **`queryHash`**: `a2e7b87e18ae06938bb3d49a7792bfdd925437b683416a7f26baae58f6629730`
- **Variables**: `{"interestId": "961238559656", "scoreThreshold": 0.7, "numBoards": 10}`
- **Response Path**: `data.v3GetHubPageFeaturedBoardsQuery.data[]`
- **Board Fields**: `entityId`, `name`, `description`, `url`, `pinCount`, `sectionCount`, `privacy`, `owner`, `coverPin`, `imageCoverUrl`, `imageCoverHdUrl`, `images236x`, `pinThumbnailUrls`, `coverImageSpec_236x`, `coverImageSpec_400x300`, `coverImageSpec_216x146`, `featuredBoardMetadata`.

#### D. Additional Persisted GraphQL Queries Found in Explore Runtime Bundles (Not Triggered in Trace)
Discovered in the captured `PreloadableConcreteRequest` modules for `/ideas/`:

| Operation Name | `queryHash` | Likely Purpose |
| :--- | :--- | :--- |
| `IdeasRootPageFeaturedBoardsQuery` | `2ed7e3a0b6d2daa8e752b4d4a1294f417e8ee4d44b0601cce9736589a308e0d0` | Curated board carousel on `/ideas/` root |
| `IdeasRootPageInterestsQuery` | `26007c3717ca5c4bd0163e39a9699357c0d11bd810d8b1ab9049c9d1ef5e21d9` | Full interest directory on `/ideas/` root |
| `Tier1CandidatesFeedQuery` | `e0d4d61988b1c396757d8b2b96f3206c2f730f0528161bba581f970941e17238` | Ungated variant of `GatedTier1CandidatesFeedQuery` |
| `TodayTabQuery` | `7649d753aa8d74a222871d734b9a7c0b8dd06a8031ef82569e583a1cd4b2e1e8` | Daily curated "Today" editorial articles/collections |

> **Note on GraphQL Hashes**: Persisted `queryHash` values can rotate when Pinterest deploys a new `appVersion`. If implementing Explore in `flinternet`, keep hashes configurable or extractable from the `/ideas/` bundle.

---

### 3.2 `GET /resource/UserExperienceResource/get/` (Upsell / Banners / Placement Prompts)
- **Status**: Unimplemented (intentionally omitted—only returns UI prompts/upsells).
- **Options**: `{"placement_ids":[29],"extra_context":{"search_query":"<query>"}}` (also called on profile/board pages with page-specific placement IDs).
- **Response**: Often returns an empty object `{}` or banner/modal metadata for logged-out upsell prompts.

---

### 3.3 Telemetry, Experiments & Internal Endpoints (Do Not Implement in Privacy Frontend)
Observed in the live trace; documented here for completeness so maintainers know what can safely be ignored:

| Method & Path | Observed Count | Purpose |
| :--- | :---: | :--- |
| `POST /resource/ApiCResource/create/` | 24 | Client-side event/analytics logging |
| `POST /resource/ApiSResource/create/` | 15 | Secondary telemetry / impression beacon |
| `POST /resource/UserRegisterTrackActionResource/update/` | 12 | Unauth funnel / registration prompt tracking |
| `POST /resource/ActivateExperimentResource/create/` | 4 | A/B experiment exposure logging |
| `POST /secure/sso_info/` | 3 | Checks whether an email has SSO/Google login configured |
| `POST /_/_/storage_report/` | 1 (204) | Reports `localStorage` unauth counters (`_unauthVisitedPages`, `unauthCompletedSearches`, etc.) |
| `POST /_/_/report/string_usage/` | 1 (204) | i18n string usage telemetry |
| `POST /_/_/trace/trace/` | 86 | Distributed tracing / performance spans |
