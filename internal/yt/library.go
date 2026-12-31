package yt

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

// The library's sections besides Songs and Playlists: each is one long list of albums, artists or
// podcasts, sent a page at a time.

const (
	LibAlbums        = "FEmusic_liked_albums"
	LibArtists       = "FEmusic_library_corpus_track_artists" // those of the library's songs
	LibSubscriptions = "FEmusic_library_corpus_artists"       // those the account follows
	LibPodcasts      = "FEmusic_library_non_music_audio_list"

	libraryMax    = 3000 // items of a section
	artistMax     = 2000 // songs of a library artist
	podcastLatest = 200  // episodes of a podcast, the newest
)

// KindPodcast is an Item only the library gives: Home and Explore leave podcasts out.
const KindPodcast = "podcast"

// LibraryItems is a section of the library, whole. progress, when not nil, hears the count after
// each page.
func (c *Client) LibraryItems(ctx context.Context, section string, progress func(int)) ([]Item, error) {
	var items []Item
	seen := map[string]bool{}
	body, query := map[string]any{"browseId": section}, ""
	for i := 0; i < maxPages; i++ {
		resp, err := c.ask(ctx, "browse", body, query, decodeSlim)
		if err != nil {
			return nil, err
		}
		if known, in := loggedIn(resp); known && !in && c.SignedIn() {
			return nil, ErrSignedOut
		}
		got, next, oldNext := parseLibrary(resp)
		had := len(items)
		for _, it := range got {
			if !seen[it.ID] {
				seen[it.ID] = true
				items = append(items, it)
			}
		}
		if progress != nil {
			progress(len(items))
		}
		if len(items) == had || len(items) >= libraryMax {
			break
		}
		if next != "" {
			body, query = map[string]any{"continuation": next}, ""
		} else if oldNext != "" {
			t := url.QueryEscape(oldNext)
			body, query = map[string]any{"browseId": section}, "ctoken="+t+"&continuation="+t+"&type=next"
		} else {
			break
		}
	}
	return items, nil
}

// parseLibrary reads a page of a section: its items and where it goes on, in the new style or the old.
func parseLibrary(resp map[string]any) (items []Item, next, oldNext string) {
	walk(resp, func(m map[string]any) bool {
		if m["musicCarouselShelfRenderer"] != nil { // suggestions, not the library's
			return false
		}
		r, thumb := asMap(m["musicTwoRowItemRenderer"]), "thumbnailRenderer"
		if r == nil {
			r, thumb = asMap(m["musicResponsiveListItemRenderer"]), "thumbnail"
		}
		if r != nil {
			it, ok := parseItem(m)
			if id := str(r, "navigationEndpoint", "browseEndpoint", "browseId"); strings.HasPrefix(id, "MPSP") {
				it.Kind, it.ID, ok = KindPodcast, id, it.Title != "" && ValidPage(id, "")
			}
			if ok && it.Kind != KindPage && it.Kind != KindSong {
				it.Thumb = lastThumb(get(r, thumb, "musicThumbnailRenderer", "thumbnail"))
				items = append(items, it)
			}
			return false
		}
		if t := str(m, "continuationItemRenderer", "continuationEndpoint", "continuationCommand", "token"); t != "" {
			next = t
			return false
		}
		if t := str(m, "nextContinuationData", "continuation"); t != "" {
			oldNext = t
			return false
		}
		return true
	})
	return items, next, oldNext
}

// LibraryArtistID is whether id is an artist's page in the library, which lists the account's songs
// of theirs; the artist's own page is id without the prefix.
func LibraryArtistID(id string) bool { return strings.HasPrefix(id, "MPLAUC") && ValidPage(id, "") }

// ArtistTracks is the library's songs of a library artist.
func (c *Client) ArtistTracks(ctx context.Context, id string) ([]Track, error) {
	t, _, err := c.browseAll(ctx, map[string]any{"browseId": id}, artistMax, nil)
	return t, err
}

// PodcastTracks is a podcast's newest episodes.
func (c *Client) PodcastTracks(ctx context.Context, id string) ([]Track, error) {
	t, _, err := c.browseAll(ctx, map[string]any{"browseId": id}, podcastLatest, nil)
	if errors.Is(err, ErrSignedOut) { // the same for everyone
		t, _, err = c.anonymous().browseAll(ctx, map[string]any{"browseId": id}, podcastLatest, nil)
	}
	return t, err
}

// parseEpisode reads a musicMultiRowListItemRenderer, a podcast's episode.
func parseEpisode(r map[string]any) (Track, bool) {
	t := Track{ID: str(r, "onTap", "watchEndpoint", "videoId"), Title: runsText(r["title"]), Artist: runsText(r["secondTitle"]),
		Thumb: lastThumb(get(r, "thumbnail", "musicThumbnailRenderer", "thumbnail"))}
	return t, ValidID(t.ID) && t.Title != ""
}
