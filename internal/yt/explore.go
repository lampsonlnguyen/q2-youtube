package yt

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strings"
	"time"
)

// YouTube Music's Home and Explore, and the pages they lead to (new releases, charts, moods and
// genres, an artist): each is a column of titled shelves of songs, albums, playlists, artists and
// links to more pages.

const (
	HomeID    = "FEmusic_home"
	ExploreID = "FEmusic_explore"

	homeShelves = 12 // YouTube sends Home a few shelves at a time: enough for a page of the Q2
	homePages   = 6
)

// The kinds of Item.
const (
	KindSong     = "song"
	KindPlaylist = "playlist"
	KindAlbum    = "album"
	KindArtist   = "artist"
	KindPage     = "page" // another page of shelves
)

// Item is one entry of a shelf.
type Item struct {
	Kind     string
	ID       string // a playlist's without "VL", an album's, artist's or page's browseId
	Params   string // a page's
	Title    string
	Subtitle string
	Thumb    string // a library section's items have it
	Track    Track  // a song's
}

// Shelf is a titled row of items. Titles are unique in a page ("" for one without).
type Shelf struct {
	Title string
	Items []Item
	More  *Item // where its whole list is, if YouTube shows only its start
}

// BrowsePage is the page id's shelves. Everything but Home is the same for everyone, so it is
// asked again without the sign-in when YouTube refuses that.
func (c *Client) BrowsePage(ctx context.Context, id, params string) ([]Shelf, error) {
	s, err := c.browsePage(ctx, id, params)
	if errors.Is(err, ErrSignedOut) && id != HomeID {
		return c.anonymous().browsePage(ctx, id, params)
	}
	return s, err
}

func (c *Client) browsePage(ctx context.Context, id, params string) ([]Shelf, error) {
	body := func() map[string]any {
		b := map[string]any{"browseId": id}
		if params != "" {
			b["params"] = params
		}
		return b
	}
	resp, err := c.ask(ctx, "browse", body(), "", decodeSlim)
	if err != nil {
		return nil, err
	}
	if known, in := loggedIn(resp); known && !in && c.SignedIn() {
		return nil, ErrSignedOut
	}
	shelves, next := parseShelves(resp)
	if id != HomeID {
		return uniqueTitles(shelves), nil
	}
	began := time.Now()
	for i := 1; i < homePages && next != "" && len(shelves) < homeShelves && time.Since(began) < 6*time.Second; i++ {
		t := url.QueryEscape(next)
		resp, err := c.ask(ctx, "browse", body(), "ctoken="+t+"&continuation="+t+"&type=next", decodeSlim)
		if err != nil {
			break // the shelves so far will do
		}
		var more []Shelf
		more, next = parseShelves(resp)
		if len(more) == 0 {
			break
		}
		shelves = append(shelves, more...)
	}
	return uniqueTitles(shelves), nil
}

func uniqueTitles(in []Shelf) []Shelf {
	seen := map[string]bool{}
	for i := range in {
		for t := in[i].Title; seen[in[i].Title]; {
			t += " ·"
			in[i].Title = t
		}
		seen[in[i].Title] = true
	}
	return in
}

// parseShelves reads a page's shelves that hold something the app can open, and its continuation.
func parseShelves(resp map[string]any) (out []Shelf, next string) {
	walk(resp, func(m map[string]any) bool {
		for _, k := range []string{"sectionListRenderer", "sectionListContinuation"} {
			if s := asMap(m[k]); s != nil && next == "" {
				next = str(s, "continuations", 0, "nextContinuationData", "continuation")
			}
		}
		for _, k := range []string{"musicCarouselShelfRenderer", "musicShelfRenderer", "gridRenderer"} {
			r := asMap(m[k])
			if r == nil {
				continue
			}
			if s := parseShelf(r); len(s.Items) > 0 {
				out = append(out, s)
			}
			return false
		}
		return true
	})
	return out, next
}

func parseShelf(r map[string]any) Shelf {
	s := Shelf{Title: runsText(r["title"])}
	for _, h := range asMap(r["header"]) {
		if t := runsText(get(h, "title")); t != "" {
			s.Title = t
		}
		// "Similar to" and "More from" stand over an artist's name; another strapline is the account's
		for _, p := range []string{"Similar to", "More from"} {
			if strings.EqualFold(strings.TrimSpace(runsText(get(h, "strapline"))), p) {
				s.Title = p + " " + s.Title
			}
		}
		s.More = moreItem(get(h, "moreContentButton", "buttonRenderer", "navigationEndpoint"))
	}
	if s.More == nil {
		s.More = moreItem(r["bottomEndpoint"])
	}
	s.Title = strings.TrimSpace(s.Title)
	items := asList(r["contents"])
	if items == nil {
		items = asList(r["items"])
	}
	for _, x := range items {
		if it, ok := parseItem(asMap(x)); ok {
			s.Items = append(s.Items, it)
		}
	}
	return s
}

func moreItem(ep any) *Item {
	it, ok := browseItem(ep)
	if !ok {
		return nil
	}
	return &it
}

// browseItem is what a browseEndpoint opens; false for what the app has no page for (podcasts).
func browseItem(ep any) (Item, bool) {
	id := str(ep, "browseEndpoint", "browseId")
	it := Item{ID: id}
	switch {
	case strings.HasPrefix(id, "VL"):
		it.Kind, it.ID = KindPlaylist, id[2:]
		return it, ValidPlaylistID(it.ID)
	case strings.HasPrefix(id, "MPRE"):
		it.Kind = KindAlbum
	case strings.HasPrefix(id, "UC"), strings.HasPrefix(id, "MPLA"):
		it.Kind, it.Params = KindArtist, str(ep, "browseEndpoint", "params")
	case strings.Contains(id, "non_music"):
		return it, false
	case strings.HasPrefix(id, "FEmusic_"), strings.HasPrefix(id, "MPAD"):
		it.Kind, it.Params = KindPage, str(ep, "browseEndpoint", "params")
	}
	return it, it.Kind != "" && ValidPage(it.ID, it.Params)
}

func parseItem(m map[string]any) (Item, bool) {
	if r := asMap(m["musicNavigationButtonRenderer"]); r != nil {
		it, ok := browseItem(r["clickCommand"])
		it.Title = runsText(r["buttonText"])
		return it, ok && it.Title != ""
	}
	if r := asMap(m["musicTwoRowItemRenderer"]); r != nil {
		if id := str(r, "navigationEndpoint", "watchEndpoint", "videoId"); id != "" {
			// the same song as a list row would have it
			col := func(text any) any {
				return map[string]any{"musicResponsiveListItemFlexColumnRenderer": map[string]any{"text": text}}
			}
			return songItem(map[string]any{"playlistItemData": map[string]any{"videoId": id}, "thumbnail": r["thumbnailRenderer"],
				"flexColumns": []any{col(r["title"]), col(r["subtitle"])}})
		}
		it, ok := browseItem(r["navigationEndpoint"])
		it.Title, it.Subtitle = runsText(r["title"]), runsText(r["subtitle"])
		return it, ok && it.Title != ""
	}
	if r := asMap(m["musicResponsiveListItemRenderer"]); r != nil {
		if get(r, "navigationEndpoint", "browseEndpoint") == nil {
			return songItem(r)
		}
		it, ok := browseItem(r["navigationEndpoint"])
		text := func(i int) string {
			return runsText(get(r, "flexColumns", i, "musicResponsiveListItemFlexColumnRenderer", "text"))
		}
		it.Title, it.Subtitle = text(0), text(1)
		return it, ok && it.Title != ""
	}
	return Item{}, false
}

func songItem(r map[string]any) (Item, bool) {
	t, ok := parseTrack(r)
	return Item{Kind: KindSong, ID: t.ID, Title: t.Title, Track: t}, ok && ValidID(t.ID)
}

// AlbumTracks is an album's title and songs. Its rows leave out what its header says (the artist,
// the album and the cover), so that is filled in.
func (c *Client) AlbumTracks(ctx context.Context, id string) (string, []Track, error) {
	resp, err := c.music(ctx, "browse", map[string]any{"browseId": id}, "")
	if err != nil {
		return "", nil, err
	}
	if known, in := loggedIn(resp); known && !in && c.SignedIn() {
		return "", nil, ErrSignedOut
	}
	var title, artist, thumb string
	var tracks []Track
	walk(resp, func(m map[string]any) bool {
		if h := asMap(m["musicResponsiveHeaderRenderer"]); h != nil {
			title, artist = runsText(h["title"]), runsText(h["straplineTextOne"])
			thumb = lastThumb(get(h, "thumbnail", "musicThumbnailRenderer", "thumbnail"))
			return false
		}
		if m["musicCarouselShelfRenderer"] != nil { // other versions, more albums
			return false
		}
		if s := asMap(m["musicShelfRenderer"]); s != nil {
			tracks = append(tracks, parsePage(s).tracks...)
			return false
		}
		return true
	})
	for i := range tracks {
		t := &tracks[i]
		if t.Artist == "" {
			t.Artist = artist
		}
		if t.Album == "" {
			t.Album = title
		}
		if t.Thumb == "" {
			t.Thumb = thumb
		}
	}
	return title, tracks, nil
}

// Anonymous is the client without its sign-in, for what YouTube shows anyone.
func (c *Client) Anonymous() *Client { return c.anonymous() }

// ValidPage is whether id and params can name a page or an album.
func ValidPage(id, params string) bool {
	if !ValidPlaylistID(id) || len(params) > 512 {
		return false
	}
	for _, c := range params {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_%=+/", c)) {
			return false
		}
	}
	return true
}

// unread are the keys these pages have by the megabyte and the app doesn't read. Every item's menu
// is most of a page; a song saved from one asks for its library tokens (WithLibraryTokens).
var unread = map[string]bool{"menu": true, "trackingParams": true, "clickTrackingParams": true, "accessibility": true,
	"accessibilityData": true, "accessibilityPlayData": true, "accessibilityPauseData": true, "thumbnailOverlay": true,
	"loggingContext": true, "loggingDirectives": true, "frameworkUpdates": true}

// decodeSlim decodes an answer as it arrives, without the unread keys: a genre's page is 2.6 MB
// of JSON, which decoded whole would take most of the memory the app may use.
func decodeSlim(r io.Reader) (map[string]any, error) {
	d := json.NewDecoder(r)
	v, err := slimValue(d, 0)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("not a JSON object")
	}
	return m, nil
}

func slimValue(d *json.Decoder, depth int) (any, error) {
	if depth > 200 {
		return nil, errors.New("JSON too deep")
	}
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		m := map[string]any{}
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			key, _ := k.(string)
			if unread[key] {
				if err := skipValue(d); err != nil {
					return nil, err
				}
				continue
			}
			if m[key], err = slimValue(d, depth+1); err != nil {
				return nil, err
			}
		}
		_, err := d.Token()
		return m, err
	case json.Delim('['):
		l := []any{}
		for d.More() {
			v, err := slimValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			l = append(l, v)
		}
		_, err := d.Token()
		return l, err
	}
	return t, nil
}

func skipValue(d *json.Decoder) error {
	for depth := 0; ; {
		t, err := d.Token()
		if err != nil {
			return err
		}
		switch t {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return nil
		}
	}
}
