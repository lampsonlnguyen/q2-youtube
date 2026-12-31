package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"q2-youtube/internal/q2spot"
	"q2-youtube/internal/yt"
)

// fakeSection answers a browse of the library for the fake YouTube, given its ctoken; nil is a failure.
var fakeSection map[string]func(ctoken string) map[string]any

func grid(next string, items ...any) map[string]any {
	g := map[string]any{"items": items}
	if next != "" {
		g["continuations"] = []any{map[string]any{"nextContinuationData": map[string]any{"continuation": next}}}
	}
	return map[string]any{"contents": map[string]any{"gridRenderer": g}}
}

// ytArtist is an artist's row in the library.
func ytArtist(name, id string) map[string]any {
	return map[string]any{"musicResponsiveListItemRenderer": map[string]any{
		"navigationEndpoint": map[string]any{"browseEndpoint": map[string]any{"browseId": id}},
		"thumbnail": map[string]any{"musicThumbnailRenderer": map[string]any{"thumbnail": map[string]any{"thumbnails": []any{
			map[string]any{"url": "https://lh3.googleusercontent.com/" + id + "=w60-h60"}}}}},
		"flexColumns": []any{map[string]any{"musicResponsiveListItemFlexColumnRenderer": map[string]any{"text": map[string]any{"runs": []any{map[string]any{"text": name}}}}}}}}
}

func ytEpisode(n int) map[string]any {
	return map[string]any{"musicMultiRowListItemRenderer": map[string]any{
		"title": map[string]any{"runs": []any{map[string]any{"text": fmt.Sprintf("Episode %d", n)}}},
		"onTap": map[string]any{"watchEndpoint": map[string]any{"videoId": vid(n)}}}}
}

func shelfOf(items ...any) map[string]any {
	return map[string]any{"contents": map[string]any{"musicShelfRenderer": map[string]any{"contents": items}}}
}

func withSections(t *testing.T, s map[string]func(string) map[string]any) {
	fakeSection = s
	t.Cleanup(func() { fakeSection = nil })
}

func always(m func() map[string]any) func(string) map[string]any {
	return func(string) map[string]any { return m() }
}

func TestLibrarySections(t *testing.T) {
	withSections(t, map[string]func(string) map[string]any{
		// 120 albums in two pages, one of them in both
		yt.LibAlbums: func(tok string) map[string]any {
			from, to, next := 0, 60, "more"
			if tok == "more" {
				from, to, next = 59, 120, ""
			}
			var items []any
			for n := from; n < to; n++ {
				items = append(items, ytTwoRow(fmt.Sprintf("Album %d", n), fmt.Sprintf("MPREb_%d", n), ""))
			}
			return grid(next, items...)
		},
		yt.LibArtists:       always(func() map[string]any { return shelfOf(ytArtist("Zoé", "MPLAUCzoe"), ytArtist("Nobody", "MPLAUCnone")) }),
		yt.LibSubscriptions: always(func() map[string]any { return shelfOf(ytArtist("Zoé", "UCzoe")) }),
		yt.LibPodcasts: always(func() map[string]any {
			return grid("", ytTwoRow("Add podcast", "", ""), ytTwoRow("A Podcast", "MPSPPLpod", ""))
		}),
		"MPLAUCzoe":  always(func() map[string]any { return shelfOf(ytTrack(1), ytTrack(2)) }),
		"MPLAUCnone": always(func() map[string]any { return shelfOf() }),
		"UCzoe": always(func() map[string]any {
			return map[string]any{"contents": []any{ytShelf("Top songs", "", ytTrack(5)), ytShelf("Albums", "", ytTwoRow("An Album", "MPREb_a", ""))}}
		}),
		"UCnone":    always(func() map[string]any { return map[string]any{"contents": []any{ytShelf("Top songs", "", ytTrack(6))}} }),
		"MPSPPLpod": always(func() map[string]any { return shelfOf(ytEpisode(11), ytEpisode(12)) }),
	})
	r := newRig(t, "urls now fav pages window art")
	r.signIn()
	menu := r.do("menu")
	var names []string
	for _, x := range menu.Rows[2:] {
		names = append(names, x.Title)
	}
	if s := strings.Join(names, ","); s != "Home,Explore,Songs,Liked Songs,Playlists,Albums,Artists,Subscriptions,Podcasts,Downloads,Settings" {
		t.Fatalf("menu %s", s)
	}

	p := r.open(row(t, menu, "Albums"))
	var got []string
	for {
		for _, x := range p.Rows {
			got = append(got, x.Title)
		}
		if p.Cursor == "" {
			break
		}
		p = r.do("albums", p.Cursor)
	}
	if len(got) != 120 || got[0] != "Album 0" || got[119] != "Album 119" {
		t.Fatalf("%d albums: %v", len(got), got)
	}
	if s := row(t, r.do("menu"), "Albums").Subtitle; s != "120 albums" {
		t.Errorf("menu says %q", s)
	}

	artists := r.open(row(t, menu, "Artists"))
	zoe := row(t, artists, "Zoé")
	if !exists(filepath.Join(r.tmp, "q2-youtube.art", artKey(zoe.URI, zoe.Context)+".jpg")) {
		t.Error("the artist has no picture")
	}
	songs := r.open(zoe)
	if row(t, songs, "Shuffle").Subtitle != "2 songs" {
		t.Errorf("artist %+v", songs.Rows)
	}
	if rep := r.do("shuffle", row(t, songs, "Shuffle").Context); !strings.Contains(rep.Message, "Shuffling 2 songs") {
		t.Errorf("shuffle %+v", rep)
	}
	row(t, r.open(row(t, songs, "Artist's Page")), "Albums")
	if none := r.open(row(t, artists, "Nobody")); !strings.HasPrefix(none.Rows[len(none.Rows)-1].Title, "Song number 6") {
		t.Errorf("artist without songs %+v", none.Rows)
	}
	row(t, r.open(row(t, r.open(row(t, menu, "Subscriptions")), "Zoé")), "Top songs")

	pods := r.open(row(t, menu, "Podcasts"))
	if len(pods.Rows) != 1 {
		t.Errorf("podcasts %+v", pods.Rows)
	}
	ep := row(t, r.open(row(t, pods, "A Podcast")), "Episode 12")
	if ep.Subtitle != "A Podcast" {
		t.Errorf("episode %+v", ep)
	}
	r.do(ep.URI, ep.Context)
	if _, start, ids, _ := readQueue(t, r.tmp); start != 1 || len(ids) != 2 || ids[1] != vid(12) {
		t.Errorf("queue from %d: %v", start, ids)
	}
	for _, op := range []string{"artist", "podcast"} {
		if rep := r.do(op, "../x"); rep.Status != q2spot.Bad {
			t.Errorf("%s: %+v", op, rep)
		}
	}
	r.d.setAuth(auth{})
	if r.d.sections != nil {
		t.Error("the library kept after Sign Out")
	}
}

// A slow section says how far it is; one that fails says why and is tried again when opened again.
func TestLibrarySectionSlowAndFailing(t *testing.T) {
	defer func(w time.Duration) { sectionWait = w }(sectionWait)
	sectionWait = 30 * time.Millisecond
	hold, fail := make(chan struct{}), true
	withSections(t, map[string]func(string) map[string]any{
		yt.LibAlbums: func(string) map[string]any { <-hold; return grid("") },
		yt.LibArtists: func(string) map[string]any {
			if fail {
				return nil
			}
			return shelfOf(ytArtist("Zoé", "MPLAUCzoe"))
		},
	})
	r := newRig(t, "urls pages window")
	r.signIn()
	if p := r.do("albums"); p.Message != "refresh" || p.Rows[0].Title != "Loading…" {
		t.Errorf("slow %+v", p)
	}
	close(hold)
	r.d.loads.Wait()
	if p := r.do("albums"); p.Message != "" || p.Rows[0].Title != sectionEmpty["albums"] {
		t.Errorf("empty %+v", p)
	}
	r.do("artists")
	r.d.loads.Wait()
	if p := r.do("artists"); p.Message != "" || p.Rows[0].Title != "Couldn't load this list" || p.Rows[0].Subtitle == "" {
		t.Errorf("failed %+v", p)
	}
	fail = false
	r.do("artists")
	r.d.loads.Wait()
	row(t, r.do("artists"), "Zoé")
}
