package yt

import (
	"context"
	"net/http"
	"strings"
)

// youtube.com's own search, for any video rather than YouTube Music's catalogue: covers, live sets,
// mixes. It is always asked signed out, so a search needs no account and isn't tied to one.

const (
	// A version youtube.com serves; InnerTube goes on answering old ones.
	webVersion = "2.20250312.04.00"
	// The search filter Type: Video.
	searchVideos = "EgIQAQ=="
	// A search stops at this many videos or pages, whichever is first.
	videosMax, videoPages = 60, 4
)

// web posts body to www.youtube.com's InnerTube endpoint ep, signed out.
func (c *Client) web(ctx context.Context, ep string, body map[string]any) (map[string]any, error) {
	body["context"] = map[string]any{"client": map[string]any{"clientName": "WEB", "clientVersion": webVersion,
		"hl": "en", "timeZone": "UTC", "utcOffsetMinutes": 0}}
	h := http.Header{}
	h.Set("User-Agent", desktopUA)
	h.Set("Origin", ytOrigin)
	h.Set("Referer", ytOrigin+"/")
	h.Set("X-YouTube-Client-Name", "1")
	h.Set("X-YouTube-Client-Version", webVersion)
	if v := c.visitorID(); v != "" {
		h.Set("X-Goog-Visitor-Id", v)
	}
	resp, err := c.postJSON(ctx, c.YTBase+"/youtubei/v1/"+ep+"?prettyPrint=false", h, body, ep)
	if err != nil {
		return nil, err
	}
	c.learnVisitor(resp)
	return resp, nil
}

// SearchVideos is the videos YouTube finds for q. A later page that fails leaves the ones before it;
// when the first gives nothing, YouTube Music's video search answers instead.
func (c *Client) SearchVideos(ctx context.Context, q string) ([]Track, error) {
	var out []Track
	seen := map[string]bool{}
	body := map[string]any{"query": q, "params": searchVideos}
	var first error
	for n := 0; n < videoPages && len(out) < videosMax; n++ {
		resp, err := c.web(ctx, "search", body)
		if err != nil {
			first = err
			break
		}
		l, next := parseVideos(resp)
		for _, t := range l {
			if !seen[t.ID] {
				seen[t.ID] = true
				out = append(out, t)
			}
		}
		if next == "" || len(l) == 0 {
			break
		}
		body = map[string]any{"continuation": next}
	}
	if len(out) > 0 {
		return out, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	l, err := c.searchMusic(ctx, q, searchMusicVideos)
	if err != nil && first != nil {
		return nil, first
	}
	return l, err
}

// parseVideos reads a search page's videos and the token of its next page. Live streams, premieres,
// Shorts shelves, channels and playlists are passed over: a video here has a length.
func parseVideos(resp map[string]any) (out []Track, next string) {
	walk(resp, func(m map[string]any) bool {
		if r := asMap(m["videoRenderer"]); r != nil {
			if t, ok := parseVideo(r); ok {
				out = append(out, t)
			}
			return false
		}
		if r := asMap(m["lockupViewModel"]); r != nil {
			if t, ok := parseLockup(r); ok {
				out = append(out, t)
			}
			return false
		}
		if m["reelShelfRenderer"] != nil || m["gridShelfViewModel"] != nil {
			return false
		}
		if tok := str(m, "continuationItemRenderer", "continuationEndpoint", "continuationCommand", "token"); tok != "" {
			next = tok
			return false
		}
		return true
	})
	return out, next
}

func parseVideo(r map[string]any) (Track, bool) {
	t := Track{ID: str(r, "videoId"), Title: runsText(r["title"]), Seconds: parseDuration(runsText(r["lengthText"])),
		Thumb: lastThumb(r["thumbnail"])}
	for _, k := range []string{"ownerText", "longBylineText", "shortBylineText"} {
		if t.Artist = channel(runsText(r[k])); t.Artist != "" {
			break
		}
	}
	return t, ValidID(t.ID) && t.Title != "" && t.Seconds > 0
}

// parseLockup reads the newer shape youtube.com is moving its lists to.
func parseLockup(r map[string]any) (Track, bool) {
	if str(r, "contentType") != "LOCKUP_CONTENT_TYPE_VIDEO" {
		return Track{}, false
	}
	meta := get(r, "metadata", "lockupMetadataViewModel")
	t := Track{ID: str(r, "contentId"), Title: str(meta, "title", "content"),
		Artist: channel(str(meta, "metadata", "contentMetadataViewModel", "metadataRows", 0, "metadataParts", 0, "text", "content"))}
	walk(r["contentImage"], func(m map[string]any) bool {
		if s := parseDuration(str(m, "thumbnailBadgeViewModel", "text")); s > 0 {
			t.Seconds = s
		}
		if l := asList(get(m, "image", "sources")); len(l) > 0 && t.Thumb == "" {
			t.Thumb = str(l[len(l)-1], "url")
		}
		return true
	})
	return t, ValidID(t.ID) && t.Title != "" && t.Seconds > 0
}

// channel is an artist's name without the "- Topic" of YouTube's automatic artist channels.
func channel(s string) string { return strings.TrimSuffix(strings.TrimSpace(s), " - Topic") }

// Radio is YouTube Music's radio of a video: the video, then music like it.
func (c *Client) Radio(ctx context.Context, id string) ([]Track, error) {
	if !ValidID(id) {
		return nil, ErrUnplayable
	}
	resp, err := c.music(ctx, "next", map[string]any{"videoId": id, "playlistId": "RDAMVM" + id,
		"isAudioOnly": true, "enablePersistentPlaylistPanel": true, "tunerSettingValue": "AUTOMIX_SETTING_NORMAL",
		"watchEndpointMusicSupportedConfigs": map[string]any{"watchEndpointMusicConfig": map[string]any{
			"hasPersistentPlaylistPanel": true, "musicVideoType": "MUSIC_VIDEO_TYPE_ATV"}}}, "")
	if err != nil {
		return nil, err
	}
	var out []Track
	seen := map[string]bool{}
	var visit func(m map[string]any) bool
	visit = func(m map[string]any) bool {
		// a song with a video of its own (or the other way round) comes with it as its counterpart
		if w := asMap(m["playlistPanelVideoWrapperRenderer"]); w != nil {
			walk(w["primaryRenderer"], visit)
			return false
		}
		r := asMap(m["playlistPanelVideoRenderer"])
		if r == nil {
			return true
		}
		if t, ok := parsePanel(r); ok && !seen[t.ID] {
			seen[t.ID] = true
			out = append(out, t)
		}
		return false
	}
	walk(resp, visit)
	return out, nil
}

func parsePanel(r map[string]any) (Track, bool) {
	t := Track{ID: str(r, "videoId"), Title: runsText(r["title"]), Seconds: parseDuration(runsText(r["lengthText"])),
		Thumb: lastThumb(r["thumbnail"])}
	var artists []string
	for _, run := range asList(get(r, "longBylineText", "runs")) {
		switch pageType(run) {
		case pageArtist, pageUser:
			artists = append(artists, channel(str(run, "text")))
		case pageAlbum:
			t.Album = str(run, "text")
		}
	}
	if t.Artist = strings.Join(artists, ", "); t.Artist == "" {
		t.Artist = channel(str(r, "longBylineText", "runs", 0, "text"))
	}
	return t, ValidID(t.ID) && t.Title != "" && r["unplayableText"] == nil
}
