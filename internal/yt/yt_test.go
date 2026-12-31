package yt

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func run(text string, page, id string) map[string]any {
	r := map[string]any{"text": text}
	if page != "" {
		r["navigationEndpoint"] = map[string]any{"browseEndpoint": map[string]any{"browseId": id,
			"browseEndpointContextSupportedConfigs": map[string]any{"browseEndpointContextMusicConfig": map[string]any{"pageType": page}}}}
	}
	return r
}

func col(runs ...map[string]any) map[string]any {
	l := make([]any, len(runs))
	for i, r := range runs {
		l[i] = r
	}
	return map[string]any{"musicResponsiveListItemFlexColumnRenderer": map[string]any{"text": map[string]any{"runs": l}}}
}

// track is a list row as YouTube Music's library, playlist and search pages send one.
func track(id, title, artist, album, dur string, inPlaylistData bool) map[string]any {
	r := map[string]any{
		"thumbnail": map[string]any{"musicThumbnailRenderer": map[string]any{"thumbnail": map[string]any{"thumbnails": []any{
			map[string]any{"url": "https://lh3.googleusercontent.com/" + id + "=w60-h60-l90-rj"},
			map[string]any{"url": "https://lh3.googleusercontent.com/" + id + "=w120-h120-l90-rj"}}}}},
		"overlay": map[string]any{"musicItemThumbnailOverlayRenderer": map[string]any{"content": map[string]any{"musicPlayButtonRenderer": map[string]any{
			"playNavigationEndpoint": map[string]any{"watchEndpoint": map[string]any{"videoId": id}}}}}},
		"flexColumns": []any{col(run(title, "", "")), col(run(artist, pageArtist, "UC"+id)), col(run(album, pageAlbum, "MPRE"+id))},
		"fixedColumns": []any{map[string]any{"musicResponsiveListItemFixedColumnRenderer": map[string]any{"text": map[string]any{
			"runs": []any{map[string]any{"text": dur}}}}}},
	}
	if inPlaylistData {
		r["playlistItemData"] = map[string]any{"videoId": id}
	}
	return map[string]any{"musicResponsiveListItemRenderer": r}
}

func shelf(items ...any) map[string]any {
	return map[string]any{
		"responseContext": map[string]any{"visitorData": "VIS",
			"serviceTrackingParams": []any{map[string]any{"params": []any{map[string]any{"key": "logged_in", "value": "1"}}}}},
		"contents": map[string]any{"singleColumnBrowseResultsRenderer": map[string]any{"tabs": []any{map[string]any{"tabRenderer": map[string]any{
			"content": map[string]any{"sectionListRenderer": map[string]any{"contents": []any{
				map[string]any{"musicShelfRenderer": map[string]any{"contents": items}}}}}}}}}},
	}
}

func cont(tok string) map[string]any {
	return map[string]any{"continuationItemRenderer": map[string]any{"continuationEndpoint": map[string]any{
		"continuationCommand": map[string]any{"token": tok}}}}
}

func id(n int) string { return fmt.Sprintf("vid%08d", n) }

type fake struct {
	t     *testing.T
	srv   *httptest.Server
	calls atomic.Int32
	h     func(ep string, body map[string]any, r *http.Request) any
}

func newFake(t *testing.T, h func(ep string, body map[string]any, r *http.Request) any) (*fake, *Client) {
	f := &fake{t: t, h: h}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/visitor_id") { // asked before the first player request
			json.NewEncoder(w).Encode(map[string]any{"responseContext": map[string]any{"visitorData": "V"}})
			return
		}
		f.calls.Add(1)
		var body map[string]any
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		out := h(strings.TrimPrefix(r.URL.Path, "/youtubei/v1/"), body, r)
		if code, ok := out.(int); ok {
			w.WriteHeader(code)
			return
		}
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(f.srv.Close)
	c := New(f.srv.Client(), "SAPISID=abc; __Secure-3PAPISID=def; SID=x", "0", "")
	c.MusicBase, c.YTBase = f.srv.URL, f.srv.URL
	c.Now = func() time.Time { return time.Unix(1700000000, 0) }
	return f, c
}

func TestLibrarySongsFollowsContinuations(t *testing.T) {
	shuffle := map[string]any{"musicResponsiveListItemRenderer": map[string]any{"flexColumns": []any{col(run("Shuffle all", "", ""))}}}
	greyed := track(id(99), "Gone", "X", "Y", "1:00", true)
	greyed["musicResponsiveListItemRenderer"].(map[string]any)["musicItemRendererDisplayPolicy"] = greyedOut
	_, c := newFake(t, func(ep string, body map[string]any, r *http.Request) any {
		if ep != "browse" {
			t.Errorf("endpoint %s", ep)
		}
		if got := r.Header.Get("Authorization"); !strings.HasPrefix(got, "SAPISIDHASH 1700000000_") || !strings.Contains(got, "SAPISID3PHASH 1700000000_") {
			t.Errorf("Authorization %q", got)
		}
		if r.Header.Get("Cookie") == "" || r.Header.Get("X-Goog-AuthUser") != "0" {
			t.Errorf("headers %v", r.Header)
		}
		switch {
		case body["browseId"] == "FEmusic_liked_videos" && r.URL.Query().Get("ctoken") == "":
			return shelf(shuffle, track(id(1), "One", "Artist A", "Album A", "3:33", true), greyed, cont("T1"))
		case body["continuation"] == "T1":
			return map[string]any{"onResponseReceivedActions": []any{map[string]any{"appendContinuationItemsAction": map[string]any{
				"continuationItems": []any{track(id(2), "Two", "Artist B", "Album B", "1:02:03", false),
					map[string]any{"musicShelfContinuation": map[string]any{"continuations": []any{
						map[string]any{"nextContinuationData": map[string]any{"continuation": "OLD"}}}}}}}}}}
		case r.URL.Query().Get("ctoken") == "OLD" && body["browseId"] == "FEmusic_liked_videos":
			return map[string]any{"continuationContents": map[string]any{"musicShelfContinuation": map[string]any{
				"contents": []any{track(id(3), "Three", "Artist C", "", "4:00", true)}}}}
		}
		t.Errorf("unexpected %v %v", body, r.URL)
		return 404
	})
	songs, err := c.LibrarySongs(context.Background(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(songs) != 3 {
		t.Fatalf("got %d songs: %+v", len(songs), songs)
	}
	want := Track{ID: id(2), Title: "Two", Artist: "Artist B", Album: "Album B", Seconds: 3723,
		Thumb: "https://lh3.googleusercontent.com/" + id(2) + "=w120-h120-l90-rj"}
	songs[1].artists, songs[1].artistIDs = nil, nil // Search's own
	if !reflect.DeepEqual(songs[1], want) {
		t.Errorf("song 2 %+v, want %+v", songs[1], want)
	}
	if c.visitorID() != "VIS" {
		t.Errorf("visitor %q", c.visitorID())
	}
}

func TestSearchRowsWithoutLinks(t *testing.T) {
	r := track(id(5), "Song", "", "", "", false)
	cols := r["musicResponsiveListItemRenderer"].(map[string]any)
	cols["flexColumns"] = []any{col(run("Song", "", "")), col(run("Song", "", ""), run(" • ", "", ""),
		run("Some Band", "", ""), run(" • ", "", ""), run("Record", pageAlbum, "MP"), run(" • ", "", ""), run("2:05", "", ""))}
	delete(cols, "fixedColumns")
	_, c := newFake(t, func(ep string, body map[string]any, _ *http.Request) any {
		if ep != "search" || body["params"] != searchSongs || body["query"] != "band" {
			t.Errorf("%s %v", ep, body)
		}
		return shelf(r)
	})
	got, err := c.SearchSongs(context.Background(), "band")
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	if got[0].Artist != "Some Band" || got[0].Album != "Record" || got[0].Seconds != 125 {
		t.Errorf("%+v", got[0])
	}
}

func TestPlaylists(t *testing.T) {
	two := func(id, title string) map[string]any {
		return map[string]any{"musicTwoRowItemRenderer": map[string]any{"title": map[string]any{"runs": []any{map[string]any{"text": title}}},
			"subtitle":           map[string]any{"runs": []any{map[string]any{"text": "Playlist • 12 songs"}}},
			"navigationEndpoint": map[string]any{"browseEndpoint": map[string]any{"browseId": id}}}}
	}
	_, c := newFake(t, func(ep string, body map[string]any, _ *http.Request) any {
		return map[string]any{"contents": map[string]any{"gridRenderer": map[string]any{"items": []any{
			two("", "New playlist"), two("VLPLmine", "Mine"), two("VLLM", "Liked Music")}}}}
	})
	got, err := c.Playlists(context.Background())
	if err != nil || len(got) != 2 || got[0].ID != "LM" || got[1].ID != "PLmine" || got[1].Subtitle != "Playlist • 12 songs" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestSignedOut(t *testing.T) {
	_, c := newFake(t, func(ep string, body map[string]any, _ *http.Request) any { return 401 })
	if _, err := c.LibrarySongs(context.Background(), 0, nil); err != ErrSignedOut {
		t.Errorf("401: %v", err)
	}
	_, c = newFake(t, func(ep string, body map[string]any, _ *http.Request) any {
		return map[string]any{"responseContext": map[string]any{"serviceTrackingParams": []any{map[string]any{
			"params": []any{map[string]any{"key": "logged_in", "value": "0"}}}}}}
	})
	if _, err := c.Account(context.Background()); err != ErrSignedOut {
		t.Errorf("logged_in 0: %v", err)
	}
}

func TestResolveFallsThroughClients(t *testing.T) {
	var seen []string
	_, c := newFake(t, func(ep string, body map[string]any, r *http.Request) any {
		name := str(body, "context", "client", "clientName")
		seen = append(seen, name)
		if r.Header.Get("X-YouTube-Client-Name") == "" || body["videoId"] != id(7) {
			t.Errorf("player request %v %v", r.Header, body)
		}
		switch name {
		case "VISIONOS":
			return map[string]any{"playabilityStatus": map[string]any{"status": "LOGIN_REQUIRED", "reason": "Sign in to confirm"}}
		case "ANDROID_VR":
			return map[string]any{"playabilityStatus": map[string]any{"status": "OK"}, "streamingData": map[string]any{"adaptiveFormats": []any{
				map[string]any{"itag": 137, "mimeType": "video/mp4", "url": "https://v/137"},
				map[string]any{"itag": 141, "mimeType": "audio/mp4; codecs=\"mp4a.40.2\"", "signatureCipher": "s=x"},
				map[string]any{"itag": 139, "mimeType": "audio/mp4; codecs=\"mp4a.40.5\"", "bitrate": 48000, "url": "https://v/139?expire=1700003600"},
				map[string]any{"itag": 140, "mimeType": "audio/mp4; codecs=\"mp4a.40.2\"", "bitrate": 130000, "contentLength": "3456789", "url": "https://v/140?expire=1700003600"},
				map[string]any{"itag": 251, "mimeType": "audio/webm; codecs=\"opus\"", "bitrate": 160000, "url": "https://v/251"},
			}}}
		}
		return 500
	})
	s, err := c.Resolve(context.Background(), id(7), "m4a")
	if err != nil {
		t.Fatal(err)
	}
	if s.Itag != 140 || s.Size != 3456789 || s.Ext() != "m4a" || s.Client != "ANDROID_VR" || s.Expires.Unix() != 1700003600 {
		t.Errorf("%+v", s)
	}
	if strings.Join(seen, ",") != "VISIONOS,ANDROID_VR" {
		t.Errorf("clients %v", seen)
	}
	if s, _ = c.Resolve(context.Background(), id(7), "opus"); s.Itag != 251 || s.Ext() != "webm" {
		t.Errorf("opus %+v", s)
	}
	if _, err := c.Resolve(context.Background(), "../../etc", "m4a"); err == nil {
		t.Error("a bad id resolved")
	}
}

func TestStreamsCacheOneResolve(t *testing.T) {
	f, c := newFake(t, func(ep string, body map[string]any, r *http.Request) any {
		time.Sleep(20 * time.Millisecond)
		return map[string]any{"playabilityStatus": map[string]any{"status": "OK"}, "streamingData": map[string]any{"adaptiveFormats": []any{
			map[string]any{"itag": 140, "mimeType": "audio/mp4", "url": fmt.Sprintf("https://v/140?expire=%d", time.Now().Add(6*time.Hour).Unix())}}}}
	})
	s := &Streams{C: c}
	done := make(chan error)
	for i := 0; i < 5; i++ {
		go func() { _, err := s.Get(context.Background(), id(1), "m4a"); done <- err }()
	}
	for i := 0; i < 5; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if n := f.calls.Load(); n != 1 {
		t.Errorf("%d player calls", n)
	}
	s.Forget(id(1))
	s.Get(context.Background(), id(1), "m4a")
	if n := f.calls.Load(); n != 2 {
		t.Errorf("after Forget: %d calls", n)
	}
}

func TestNormalizeCookie(t *testing.T) {
	want := "SID=1; SAPISID=abc; __Secure-3PAPISID=def"
	cases := map[string]string{
		"bare":     "SID=1; SAPISID=abc; __Secure-3PAPISID=def",
		"header":   "Cookie: SID=1; SAPISID=abc;\n __Secure-3PAPISID=def",
		"headers":  "accept: */*\ncookie: SID=1; SAPISID=abc; __Secure-3PAPISID=def\nx-origin: https://music.youtube.com",
		"curl":     `curl 'https://music.youtube.com/youtubei/v1/browse' -H 'accept: */*' -H 'cookie: SID=1; SAPISID=abc; __Secure-3PAPISID=def' --data-raw '{}'`,
		"curl -b":  `curl "https://music.youtube.com/" -b "SID=1; SAPISID=abc; __Secure-3PAPISID=def"`,
		"netscape": "# Netscape HTTP Cookie File\n.youtube.com\tTRUE\t/\tTRUE\t0\tSID\t1\n.youtube.com\tTRUE\t/\tTRUE\t0\tSAPISID\tabc\n#HttpOnly_.youtube.com\tTRUE\t/\tTRUE\t0\t__Secure-3PAPISID\tdef\n.google.com\tTRUE\t/\tTRUE\t0\tNID\tz\n",
		"json":     `[{"domain":".youtube.com","name":"SID","value":"1"},{"domain":".youtube.com","name":"SAPISID","value":"abc"},{"domain":".youtube.com","name":"__Secure-3PAPISID","value":"def"},{"domain":".google.com","name":"NID","value":"z"}]`,
	}
	for name, in := range cases {
		got, err := NormalizeCookie(in)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if ParseCookie(got)["SAPISID"] != "abc" || ParseCookie(got)["SID"] != "1" || ParseCookie(got)["NID"] != "" {
			t.Errorf("%s: %q, want the cookies of %q", name, got, want)
		}
	}
	if _, err := NormalizeCookie("hello"); err != ErrNoCookie {
		t.Errorf("no cookie: %v", err)
	}
}

func TestCoverURL(t *testing.T) {
	if got := CoverURL("https://lh3.googleusercontent.com/abc=w60-h60-l90-rj", 544); got != "https://lh3.googleusercontent.com/abc=w544-h544-l90-rj" {
		t.Error(got)
	}
	if got := CoverURL("https://i.ytimg.com/vi/x/sddefault.jpg", 544); got != "https://i.ytimg.com/vi/x/sddefault.jpg" {
		t.Error(got)
	}
}

func TestLibraryTokensAndWrites(t *testing.T) {
	menuItem := func(icon string, toggled bool) map[string]any {
		return map[string]any{"menuRenderer": map[string]any{"items": []any{map[string]any{"toggleMenuServiceItemRenderer": map[string]any{
			"defaultIcon": map[string]any{"iconType": icon}, "isToggled": toggled,
			"defaultServiceEndpoint": map[string]any{"feedbackEndpoint": map[string]any{"feedbackToken": "DEF"}},
			"toggledServiceEndpoint": map[string]any{"feedbackEndpoint": map[string]any{"feedbackToken": "TOG"}}}}}}}
	}
	out := track(id(1), "Out", "A", "B", "1:00", true)
	out["musicResponsiveListItemRenderer"].(map[string]any)["menu"] = menuItem("BOOKMARK_BORDER", false)
	in := track(id(2), "In", "A", "B", "1:00", true)
	in["musicResponsiveListItemRenderer"].(map[string]any)["menu"] = menuItem("BOOKMARK", false)
	var bodies []map[string]any
	var eps []string
	_, c := newFake(t, func(ep string, body map[string]any, _ *http.Request) any {
		eps, bodies = append(eps, ep), append(bodies, body)
		switch ep {
		case "search":
			return shelf(out, in)
		case "playlist/create":
			return map[string]any{"playlistId": "PLnew"}
		case "browse/edit_playlist":
			return map[string]any{"status": "STATUS_SUCCEEDED"}
		case "feedback":
			return map[string]any{"feedbackResponses": []any{map[string]any{"isProcessed": true}}}
		}
		return 404
	})
	got, err := c.SearchSongs(context.Background(), "x")
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	if got[0].InLib || got[0].LibAdd != "DEF" || got[0].LibRemove != "TOG" {
		t.Errorf("not in library: %+v", got[0])
	}
	if !got[1].InLib || got[1].LibAdd != "TOG" || got[1].LibRemove != "DEF" {
		t.Errorf("in library: %+v", got[1])
	}
	if err := c.Feedback(context.Background(), "DEF"); err != nil {
		t.Error(err)
	}
	if pl, err := c.CreatePlaylist(context.Background(), "Road", []string{id(1)}); err != nil || pl != "PLnew" {
		t.Error(pl, err)
	}
	if err := c.AddToPlaylist(context.Background(), "PLnew", id(2)); err != nil {
		t.Error(err)
	}
	b, _ := json.Marshal(bodies[1:])
	for _, want := range []string{`"feedbackTokens":["DEF"]`, `"privacyStatus":"PRIVATE"`, `"title":"Road"`, `"addedVideoId":"` + id(2) + `"`, `"playlistId":"PLnew"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("no %s in %s", want, b)
		}
	}
}
