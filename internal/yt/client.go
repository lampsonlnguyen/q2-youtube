// Package yt is a small YouTube Music client: the InnerTube API that music.youtube.com itself
// calls, signed in with the browser's cookies (as ytmusicapi's "browser" sign-in), and the player
// API of YouTube's JS-less clients (as yt-dlp's) for the audio streams.
package yt

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	musicOrigin = "https://music.youtube.com"
	ytOrigin    = "https://www.youtube.com"
	// A desktop browser's, as music.youtube.com is only served whole to one.
	desktopUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36"
	maxBody   = 16 << 20
)

var (
	// ErrSignedOut is YouTube refusing the saved cookies: they expired or were signed out.
	ErrSignedOut = errors.New("YouTube Music signed this Q2 out")
	// ErrUnplayable is a song no player client could get a stream for.
	ErrUnplayable = errors.New("YouTube gave no stream for this song")
)

// APIError is an InnerTube answer that wasn't a 200.
type APIError struct {
	Endpoint string
	HTTP     int
	Msg      string
}

func (e *APIError) Error() string {
	if e.Msg != "" {
		return fmt.Sprintf("%s: HTTP %d: %s", e.Endpoint, e.HTTP, e.Msg)
	}
	return fmt.Sprintf("%s: HTTP %d", e.Endpoint, e.HTTP)
}

// Client talks to YouTube Music. It is safe for concurrent use.
type Client struct {
	HTTP *http.Client
	Now  func() time.Time // for SAPISIDHASH: the Q2's clock may be unset

	cookie   string // the Cookie header, "" signed out
	sapisid  map[string]string
	authUser string // X-Goog-AuthUser, the account's index in the browser ("0")
	pageID   string // a brand account's id (onBehalfOfUser), optional

	// Players are tried in order for a stream; Config can replace them.
	Players []Player
	// Where the APIs are; tests point them at a fake.
	MusicBase, YTBase string

	mu      sync.Mutex
	visitor string // X-Goog-Visitor-Id, learned from any signed-in answer
	// the one of the players asked without the sign-in: the account's must not stand in for it
	anonVisitor string
}

// New is a client signed in with cookie (a Cookie header, "" for none).
func New(h *http.Client, cookie, authUser, pageID string) *Client {
	c := &Client{HTTP: h, Now: time.Now, authUser: authUser, pageID: pageID, Players: DefaultPlayers(),
		MusicBase: musicOrigin, YTBase: ytOrigin}
	c.cookie = strings.TrimSpace(cookie)
	c.sapisid = sidCookies(c.cookie)
	if c.authUser == "" {
		c.authUser = "0"
	}
	return c
}

// SignedIn is whether the client has cookies that can sign requests.
func (c *Client) SignedIn() bool { return c.cookie != "" && len(c.sapisid) > 0 }

// sidCookies are the cookies Google signs a request's Authorization with, by scheme.
func sidCookies(cookie string) map[string]string {
	vals := ParseCookie(cookie)
	out := map[string]string{}
	if v := vals["SAPISID"]; v != "" {
		out["SAPISIDHASH"] = v
	} else if v := vals["__Secure-3PAPISID"]; v != "" {
		out["SAPISIDHASH"] = v // YouTube falls back to it too
	}
	if v := vals["__Secure-1PAPISID"]; v != "" {
		out["SAPISID1PHASH"] = v
	}
	if v := vals["__Secure-3PAPISID"]; v != "" {
		out["SAPISID3PHASH"] = v
	}
	return out
}

// ParseCookie splits a Cookie header into its values.
func ParseCookie(s string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(s, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && k != "" {
			out[k] = strings.Trim(v, `"`)
		}
	}
	return out
}

// authorization is the SAPISIDHASH header music.youtube.com's own page sends.
func (c *Client) authorization(origin string) string {
	ts := strconv.FormatInt(c.Now().Unix(), 10)
	var parts []string
	for _, scheme := range []string{"SAPISIDHASH", "SAPISID1PHASH", "SAPISID3PHASH"} {
		sid := c.sapisid[scheme]
		if sid == "" {
			continue
		}
		h := sha1.Sum([]byte(ts + " " + sid + " " + origin))
		parts = append(parts, scheme+" "+ts+"_"+hex.EncodeToString(h[:]))
	}
	return strings.Join(parts, " ")
}

func (c *Client) visitorID() string { c.mu.Lock(); defer c.mu.Unlock(); return c.visitor }

// isBotCheck is YouTube asking to "sign in to confirm you're not a bot". It asks nearly every player
// request without a visitor id, and now and then one with (seen December 2026).
func isBotCheck(resp map[string]any) bool {
	return str(resp, "playabilityStatus", "status") == "LOGIN_REQUIRED" &&
		strings.Contains(str(resp, "playabilityStatus", "reason"), "not a bot")
}

// visitorFor is the visitor id for a player request, asked of YouTube when there is none yet or
// fresh wants another; "" when it can't be had.
func (c *Client) visitorFor(ctx context.Context, signedIn, fresh bool) string {
	c.mu.Lock()
	v := c.anonVisitor
	if signedIn {
		v = c.visitor
	}
	c.mu.Unlock()
	if v != "" && !fresh {
		return v
	}
	asker := c
	if !signedIn {
		asker = c.anonymous()
	}
	resp, err := asker.music(ctx, "visitor_id", map[string]any{}, "")
	if err != nil {
		return v
	}
	if n := str(resp, "responseContext", "visitorData"); n != "" {
		v = n
		if !signedIn { // a signed-in answer's is learned by music
			c.mu.Lock()
			c.anonVisitor = v
			c.mu.Unlock()
		}
	}
	return v
}

// askPlayer sends a player request, again when YouTube takes it for a bot's: once as it was, then
// with a new visitor id.
func (c *Client) askPlayer(ctx context.Context, h http.Header, body any, signedIn bool) (map[string]any, error) {
	for try := 0; ; try++ {
		if v := c.visitorFor(ctx, signedIn, try == 2); v != "" {
			h.Set("X-Goog-Visitor-Id", v)
		}
		resp, err := c.postPlayer(ctx, h, body)
		if err != nil || !isBotCheck(resp) || try == 2 {
			return resp, err
		}
	}
}

// playerWait is how long a player request's first try may take. A connection kept from the song before
// may have died unnoticed (Wi-Fi asleep), and would only be given up after 30 s.
var playerWait = 4 * time.Second

func (c *Client) postPlayer(ctx context.Context, h http.Header, body any) (map[string]any, error) {
	u := c.YTBase + "/youtubei/v1/player?prettyPrint=false"
	first, cancel := context.WithTimeout(ctx, playerWait)
	resp, err := c.postJSON(first, u, h, body, "player")
	late := first.Err() != nil
	cancel()
	if err == nil || !late || ctx.Err() != nil {
		return resp, err
	}
	c.HTTP.CloseIdleConnections()
	return c.postJSON(ctx, u, h, body, "player")
}

func (c *Client) learnVisitor(resp map[string]any) {
	if v := str(resp, "responseContext", "visitorData"); v != "" {
		c.mu.Lock()
		c.visitor = v
		c.mu.Unlock()
	}
}

// musicContext is the WEB_REMIX client music.youtube.com's page is, its version dated today as
// ytmusicapi's.
func (c *Client) musicContext() map[string]any {
	client := map[string]any{
		"clientName":       "WEB_REMIX",
		"clientVersion":    "1." + c.Now().UTC().Format("20060102") + ".01.00",
		"hl":               "en",
		"timeZone":         "UTC",
		"utcOffsetMinutes": 0,
	}
	user := map[string]any{}
	if c.pageID != "" {
		user["onBehalfOfUser"] = c.pageID
	}
	return map[string]any{"client": client, "user": user}
}

// music posts body to music.youtube.com's InnerTube endpoint ep, signed in when the client is.
// query is added to the URL ("ctoken=…&continuation=…&type=next" for an old-style next page).
func (c *Client) music(ctx context.Context, ep string, body map[string]any, query string) (map[string]any, error) {
	return c.ask(ctx, ep, body, query, decodeWhole)
}

// ask is music with the answer read by decode.
func (c *Client) ask(ctx context.Context, ep string, body map[string]any, query string, decode decoder) (map[string]any, error) {
	body["context"] = c.musicContext()
	u := c.MusicBase + "/youtubei/v1/" + ep + "?prettyPrint=false"
	if query != "" {
		u += "&" + query
	}
	h := http.Header{}
	h.Set("User-Agent", desktopUA)
	h.Set("Origin", musicOrigin)
	h.Set("X-Origin", musicOrigin)
	h.Set("Referer", musicOrigin+"/")
	h.Set("X-YouTube-Client-Name", "67")
	h.Set("X-YouTube-Client-Version", str(body, "context", "client", "clientVersion"))
	if v := c.visitorID(); v != "" {
		h.Set("X-Goog-Visitor-Id", v)
	}
	if c.SignedIn() {
		h.Set("Cookie", c.cookie)
		h.Set("Authorization", c.authorization(musicOrigin))
		h.Set("X-Goog-AuthUser", c.authUser)
		if c.pageID != "" {
			h.Set("X-Goog-PageId", c.pageID)
		}
	}
	resp, err := c.postDecoded(ctx, u, h, body, ep, decode)
	if err != nil {
		var ae *APIError
		if c.SignedIn() && errors.As(err, &ae) && (ae.HTTP == 401 || ae.HTTP == 403) {
			return nil, ErrSignedOut
		}
		return nil, err
	}
	c.learnVisitor(resp)
	return resp, nil
}

func (c *Client) postJSON(ctx context.Context, u string, h http.Header, body any, ep string) (map[string]any, error) {
	return c.postDecoded(ctx, u, h, body, ep, decodeWhole)
}

type decoder func(io.Reader) (map[string]any, error)

func decodeWhole(r io.Reader) (map[string]any, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	err = json.Unmarshal(data, &out)
	return out, err
}

func (c *Client) postDecoded(ctx context.Context, u string, h http.Header, body any, ep string, decode decoder) (map[string]any, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header = h
	req.Header.Set("Content-Type", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	out, jerr := decode(io.LimitReader(res.Body, maxBody))
	if res.StatusCode != 200 {
		return nil, &APIError{Endpoint: ep, HTTP: res.StatusCode, Msg: str(out, "error", "message")}
	}
	if jerr != nil {
		return nil, fmt.Errorf("%s: %w", ep, jerr)
	}
	return out, nil
}

// LoggedIn reports whether YouTube took the cookies, per its own answer's logged-in flag.
func loggedIn(resp map[string]any) (known, in bool) {
	for _, p := range asList(get(resp, "responseContext", "serviceTrackingParams")) {
		for _, kv := range asList(get(p, "params")) {
			if str(kv, "key") == "logged_in" {
				return true, str(kv, "value") == "1"
			}
		}
	}
	return false, false
}
