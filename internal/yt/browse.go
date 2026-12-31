package yt

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Track is a song as a list shows it.
type Track struct {
	ID      string `json:"id"` // the videoId
	Title   string `json:"t"`
	Artist  string `json:"a,omitempty"`
	Album   string `json:"al,omitempty"`
	Thumb   string `json:"th,omitempty"`
	Seconds int    `json:"s,omitempty"`
	// The library's feedback tokens for the song, when the list's menu had them, and whether it
	// is in the library.
	LibAdd    string `json:"la,omitempty"`
	LibRemove string `json:"lr,omitempty"`
	InLib     bool   `json:"il,omitempty"`

	artists, artistIDs []string // each artist and their page, for Search
}

// Playlist is a playlist in the library.
type Playlist struct {
	ID       string // without "VL"
	Title    string
	Subtitle string
	Thumb    string
}

const (
	pageArtist = "MUSIC_PAGE_TYPE_ARTIST"
	pageUser   = "MUSIC_PAGE_TYPE_USER_CHANNEL"
	pageAlbum  = "MUSIC_PAGE_TYPE_ALBUM"
	greyedOut  = "MUSIC_ITEM_RENDERER_DISPLAY_POLICY_GREY_OUT"
	// The songs filter of a search (ytmusicapi's get_search_params "songs").
	searchSongs = "EgWKAQIIAWoMEA4QChADEAQQCRAF"
	// Its videos filter: the fallback when youtube.com's own search can't be read.
	searchMusicVideos = "EgWKAQIQAWoMEA4QChADEAQQCRAF"
	maxPages          = 400 // continuations followed for one list, about 40,000 songs
)

var durationRe = regexp.MustCompile(`^(\d+:)?\d{1,2}:\d{2}$`)

func parseDuration(s string) int {
	if !durationRe.MatchString(s) {
		return 0
	}
	n := 0
	for _, p := range strings.Split(s, ":") {
		v, _ := strconv.Atoi(p)
		n = n*60 + v
	}
	return n
}

func pageType(run any) string {
	return str(run, "navigationEndpoint", "browseEndpoint", "browseEndpointContextSupportedConfigs",
		"browseEndpointContextMusicConfig", "pageType")
}

func lastThumb(v any) string {
	l := asList(get(v, "thumbnails"))
	if len(l) == 0 {
		return ""
	}
	return str(l[len(l)-1], "url")
}

// parseTrack reads a musicResponsiveListItemRenderer as a song; false for a row that isn't one
// (Shuffle All, an unavailable song, an album or artist).
func parseTrack(r map[string]any) (Track, bool) {
	if str(r, "musicItemRendererDisplayPolicy") == greyedOut {
		return Track{}, false
	}
	t := Track{ID: str(r, "playlistItemData", "videoId")}
	if t.ID == "" {
		walk(r["overlay"], func(m map[string]any) bool {
			if t.ID == "" {
				t.ID = str(m, "watchEndpoint", "videoId")
			}
			return t.ID == ""
		})
	}
	cols := asList(r["flexColumns"])
	col := func(i int) []any {
		return asList(get(cols, i, "musicResponsiveListItemFlexColumnRenderer", "text", "runs"))
	}
	if t.ID == "" {
		t.ID = str(col(0), 0, "navigationEndpoint", "watchEndpoint", "videoId")
	}
	if t.ID == "" || len(cols) == 0 {
		return Track{}, false
	}
	for _, run := range col(0) {
		t.Title += str(run, "text")
	}
	var artists []string
	var plain []string // the texts of runs that link nowhere, for a list without links
	for i := 1; i < len(cols); i++ {
		for _, run := range col(i) {
			text := strings.TrimSpace(str(run, "text"))
			switch pt := pageType(run); {
			case pt == pageArtist || pt == pageUser:
				artists = append(artists, text)
				t.artistIDs = append(t.artistIDs, str(run, "navigationEndpoint", "browseEndpoint", "browseId"))
			case pt == pageAlbum:
				if t.Album == "" {
					t.Album = text
				}
			case text == "" || text == "•" || text == "&" || text == ",":
			case durationRe.MatchString(text):
				if t.Seconds == 0 {
					t.Seconds = parseDuration(text)
				}
			default:
				plain = append(plain, text)
			}
		}
	}
	t.Artist, t.artists = strings.Join(artists, ", "), artists
	if t.Artist == "" {
		for _, p := range plain {
			if p != "Song" && p != "Video" && p != "Episode" && !strings.HasSuffix(p, " views") && !strings.HasSuffix(p, " plays") {
				t.Artist = p
				break
			}
		}
	}
	if t.Seconds == 0 {
		for _, fc := range asList(r["fixedColumns"]) {
			if s := parseDuration(strings.TrimSpace(runsText(get(fc, "musicResponsiveListItemFixedColumnRenderer", "text")))); s > 0 {
				t.Seconds = s
				break
			}
		}
	}
	t.Thumb = lastThumb(get(r, "thumbnail", "musicThumbnailRenderer", "thumbnail"))
	libraryTokens(r["menu"], &t)
	return t, t.Title != ""
}

// libraryTokens reads a row's Save to Library / Remove from Library menu item (ytmusicapi's
// parse_song_library_status): which icon shows says which of its two tokens adds.
func libraryTokens(menu any, t *Track) {
	walk(menu, func(m map[string]any) bool {
		it := asMap(m["toggleMenuServiceItemRenderer"])
		if it == nil {
			return true
		}
		tok := func(ep string) string { return str(it, ep, "feedbackEndpoint", "feedbackToken") }
		toggled := get(it, "isToggled") == true
		switch str(it, "defaultIcon", "iconType") {
		case "BOOKMARK_BORDER", "LIBRARY_ADD":
			t.LibAdd, t.LibRemove, t.InLib = tok("defaultServiceEndpoint"), tok("toggledServiceEndpoint"), toggled
		case "BOOKMARK", "LIBRARY_SAVED", "LIBRARY_REMOVE":
			t.LibAdd, t.LibRemove, t.InLib = tok("toggledServiceEndpoint"), tok("defaultServiceEndpoint"), !toggled
		}
		return false
	})
}

// page is one answer's songs, playlists and where the list goes on.
type page struct {
	tracks    []Track
	playlists []Playlist
	next      string // a new-style continuation token
	oldNext   string // an old-style one, sent as ctoken
}

func parsePage(resp map[string]any) page {
	var p page
	seen := map[string]bool{}
	walk(resp, func(m map[string]any) bool {
		if r := asMap(m["musicResponsiveListItemRenderer"]); r != nil {
			if t, ok := parseTrack(r); ok {
				p.tracks = append(p.tracks, t)
			} else if pl, ok := parseListPlaylist(r); ok && !seen[pl.ID] {
				seen[pl.ID] = true
				p.playlists = append(p.playlists, pl)
			}
			return false
		}
		if r := asMap(m["musicMultiRowListItemRenderer"]); r != nil {
			if t, ok := parseEpisode(r); ok {
				p.tracks = append(p.tracks, t)
			}
			return false
		}
		if r := asMap(m["musicTwoRowItemRenderer"]); r != nil {
			if pl, ok := parseTwoRowPlaylist(r); ok && !seen[pl.ID] {
				seen[pl.ID] = true
				p.playlists = append(p.playlists, pl)
			}
			return false
		}
		if tok := str(m, "continuationItemRenderer", "continuationEndpoint", "continuationCommand", "token"); tok != "" {
			p.next = tok
			return false
		}
		if tok := str(m, "nextContinuationData", "continuation"); tok != "" {
			p.oldNext = tok
			return false
		}
		if _, ok := m["reloadContinuationData"]; ok {
			return false // a playlist's suggestions: not its songs
		}
		return true
	})
	return p
}

func parseTwoRowPlaylist(r map[string]any) (Playlist, bool) {
	id := str(r, "navigationEndpoint", "browseEndpoint", "browseId")
	if !strings.HasPrefix(id, "VL") {
		return Playlist{}, false
	}
	return Playlist{ID: strings.TrimPrefix(id, "VL"), Title: runsText(r["title"]), Subtitle: runsText(r["subtitle"]),
		Thumb: lastThumb(get(r, "thumbnailRenderer", "musicThumbnailRenderer", "thumbnail"))}, true
}

func parseListPlaylist(r map[string]any) (Playlist, bool) {
	id := str(r, "navigationEndpoint", "browseEndpoint", "browseId")
	if !strings.HasPrefix(id, "VL") {
		return Playlist{}, false
	}
	cols := asList(r["flexColumns"])
	pl := Playlist{ID: strings.TrimPrefix(id, "VL"),
		Title: runsText(get(cols, 0, "musicResponsiveListItemFlexColumnRenderer", "text")),
		Thumb: lastThumb(get(r, "thumbnail", "musicThumbnailRenderer", "thumbnail"))}
	if len(cols) > 1 {
		pl.Subtitle = runsText(get(cols, 1, "musicResponsiveListItemFlexColumnRenderer", "text"))
	}
	return pl, pl.Title != ""
}

// browseAll follows a list's continuations until it ends, max songs are in or a page brings none.
// progress, when not nil, hears the count so far.
func (c *Client) browseAll(ctx context.Context, body map[string]any, max int, progress func(int)) ([]Track, []Playlist, error) {
	resp, err := c.music(ctx, "browse", body, "")
	if err != nil {
		return nil, nil, err
	}
	if known, in := loggedIn(resp); known && !in && c.SignedIn() {
		return nil, nil, ErrSignedOut
	}
	p := parsePage(resp)
	tracks, lists := p.tracks, p.playlists
	for i := 0; i < maxPages && (max <= 0 || len(tracks) < max); i++ {
		if progress != nil {
			progress(len(tracks))
		}
		var next map[string]any
		switch {
		case p.next != "":
			next, err = c.music(ctx, "browse", map[string]any{"continuation": p.next}, "")
		case p.oldNext != "":
			t := url.QueryEscape(p.oldNext)
			b := map[string]any{}
			for k, v := range body {
				b[k] = v
			}
			next, err = c.music(ctx, "browse", b, "ctoken="+t+"&continuation="+t+"&type=next")
		default:
			return tracks, lists, nil
		}
		if err != nil {
			return tracks, lists, err
		}
		p = parsePage(next)
		if len(p.tracks) == 0 && len(p.playlists) == 0 {
			break
		}
		tracks, lists = append(tracks, p.tracks...), append(lists, p.playlists...)
	}
	if max > 0 && len(tracks) > max {
		tracks = tracks[:max]
	}
	return tracks, lists, nil
}

// LibrarySongs is the library's songs (Library → Songs).
func (c *Client) LibrarySongs(ctx context.Context, max int, progress func(int)) ([]Track, error) {
	t, _, err := c.browseAll(ctx, map[string]any{"browseId": "FEmusic_liked_videos"}, max, progress)
	return t, err
}

// PlaylistTracks is a playlist's songs; "LM" is Liked Music.
func (c *Client) PlaylistTracks(ctx context.Context, id string, max int, progress func(int)) ([]Track, error) {
	t, _, err := c.browseAll(ctx, map[string]any{"browseId": "VL" + strings.TrimPrefix(id, "VL")}, max, progress)
	return t, err
}

// Playlists is the library's playlists, Liked Music first.
func (c *Client) Playlists(ctx context.Context) ([]Playlist, error) {
	_, l, err := c.browseAll(ctx, map[string]any{"browseId": "FEmusic_liked_playlists"}, 0, nil)
	if err != nil {
		return nil, err
	}
	for i, p := range l {
		if p.ID == "LM" && i > 0 {
			l = append([]Playlist{p}, append(l[:i:i], l[i+1:]...)...)
			break
		}
	}
	return l, nil
}

// searchMusic is what YouTube Music finds for q with one of its filters.
func (c *Client) searchMusic(ctx context.Context, q, params string) ([]Track, error) {
	resp, err := c.music(ctx, "search", map[string]any{"query": q, "params": params}, "")
	if err != nil {
		return nil, err
	}
	return parsePage(resp).tracks, nil
}

// Account is the signed-in account's name; ErrSignedOut when YouTube doesn't take the cookies.
func (c *Client) Account(ctx context.Context) (string, error) {
	resp, err := c.music(ctx, "account/account_menu", map[string]any{}, "")
	if err != nil {
		return "", err
	}
	if known, in := loggedIn(resp); known && !in {
		return "", ErrSignedOut
	}
	name := ""
	walk(resp, func(m map[string]any) bool {
		if name == "" {
			if t := runsText(m["accountName"]); t != "" {
				name = t
			}
		}
		return name == ""
	})
	if name == "" {
		known, in := loggedIn(resp)
		if !known || !in {
			return "", ErrSignedOut
		}
		name = "your account"
	}
	return name, nil
}

// Like sets a song's thumbs up (on) or takes it away.
func (c *Client) Like(ctx context.Context, id string, on bool) error {
	ep := "like/removelike"
	if on {
		ep = "like/like"
	}
	_, err := c.music(ctx, ep, map[string]any{"target": map[string]any{"videoId": id}}, "")
	return err
}

// Feedback sends a library feedback token (Save to Library, Remove from Library).
func (c *Client) Feedback(ctx context.Context, token string) error {
	resp, err := c.music(ctx, "feedback", map[string]any{"feedbackTokens": []any{token}}, "")
	if err != nil {
		return err
	}
	for _, r := range asList(get(resp, "feedbackResponses")) {
		if get(r, "isProcessed") == false {
			return errors.New("YouTube Music didn't take the change")
		}
	}
	return nil
}

// CreatePlaylist makes a private playlist named title, holding videoIDs; its id.
func (c *Client) CreatePlaylist(ctx context.Context, title string, videoIDs []string) (string, error) {
	body := map[string]any{"title": title, "description": "", "privacyStatus": "PRIVATE"}
	if len(videoIDs) > 0 {
		body["videoIds"] = videoIDs
	}
	resp, err := c.music(ctx, "playlist/create", body, "")
	if err != nil {
		return "", err
	}
	id := str(resp, "playlistId")
	if id == "" {
		return "", errors.New("YouTube Music made no playlist")
	}
	return id, nil
}

// AddToPlaylist adds a song to the end of a playlist, unless it is there already.
func (c *Client) AddToPlaylist(ctx context.Context, playlistID, videoID string) error {
	resp, err := c.music(ctx, "browse/edit_playlist", map[string]any{"playlistId": playlistID,
		"actions": []any{map[string]any{"action": "ACTION_ADD_VIDEO", "addedVideoId": videoID, "dedupeOption": "DEDUPE_OPTION_SKIP"}}}, "")
	if err != nil {
		return err
	}
	if st := str(resp, "status"); st != "" && st != "STATUS_SUCCEEDED" {
		return errors.New("YouTube Music didn't add it: " + st)
	}
	return nil
}

// ValidID is whether s can be a videoId, so nothing else reaches a URL.
func ValidID(s string) bool {
	if len(s) < 8 || len(s) > 16 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// ValidPlaylistID is whether s can be a playlist id.
func ValidPlaylistID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// CoverURL is a song's thumbnail at about px square. YouTube Music's own (lh3, yt3) take a size
// suffix; a video's frame from i.ytimg.com is used as it is.
func CoverURL(thumb string, px int) string {
	if thumb == "" {
		return ""
	}
	if strings.Contains(thumb, "googleusercontent.com") || strings.Contains(thumb, "ggpht.com") {
		if i := strings.LastIndex(thumb, "="); i > strings.LastIndex(thumb, "/") {
			thumb = thumb[:i]
		}
		return thumb + "=w" + strconv.Itoa(px) + "-h" + strconv.Itoa(px) + "-l90-rj"
	}
	return thumb
}
