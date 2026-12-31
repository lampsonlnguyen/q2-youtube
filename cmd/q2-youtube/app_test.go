package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"q2-youtube/internal/q2"
	"q2-youtube/internal/q2spot"
)

const (
	libSize  = 3200
	pageSize = 100
	songSize = 3_000_000
)

func vid(n int) string { return fmt.Sprintf("v%010d", n) }

func ytTrack(n int) map[string]any {
	col := func(text, page string) map[string]any {
		r := map[string]any{"text": text}
		if page != "" {
			r["navigationEndpoint"] = map[string]any{"browseEndpoint": map[string]any{"browseId": "x",
				"browseEndpointContextSupportedConfigs": map[string]any{"browseEndpointContextMusicConfig": map[string]any{"pageType": page}}}}
		}
		return map[string]any{"musicResponsiveListItemFlexColumnRenderer": map[string]any{"text": map[string]any{"runs": []any{r}}}}
	}
	var menu []any // as large as YouTube's own, for mem_test.go
	if os.Getenv("Q2MEM") != "" {
		for i := range 10 {
			menu = append(menu, map[string]any{"menuNavigationItemRenderer": map[string]any{"text": map[string]any{"runs": []any{map[string]any{"text": "Start radio"}}},
				"icon": map[string]any{"iconType": "MIX"}, "trackingParams": strings.Repeat("CIYBEMn0AhgA", 12) + strconv.Itoa(n*i)}})
		}
	}
	return map[string]any{"musicResponsiveListItemRenderer": map[string]any{
		"menu":             menu,
		"playlistItemData": map[string]any{"videoId": vid(n)},
		"flexColumns": []any{col(fmt.Sprintf("Song number %d with a fairly long title for size", n), ""),
			col(fmt.Sprintf("Artist %d", n%40), "MUSIC_PAGE_TYPE_ARTIST"), col(fmt.Sprintf("Album %d", n%90), "MUSIC_PAGE_TYPE_ALBUM")},
		"fixedColumns": []any{map[string]any{"musicResponsiveListItemFixedColumnRenderer": map[string]any{"text": map[string]any{"runs": []any{map[string]any{"text": "3:20"}}}}}},
	}}
}

func ytTwoRow(title, id, params string) map[string]any {
	return map[string]any{"musicTwoRowItemRenderer": map[string]any{"title": map[string]any{"runs": []any{map[string]any{"text": title}}},
		"navigationEndpoint": map[string]any{"browseEndpoint": map[string]any{"browseId": id, "params": params}}}}
}

// ytShelf is a titled shelf; with chartsMore its More button opens the charts.
func ytShelf(title, chartsMore string, items ...any) map[string]any {
	h := map[string]any{"title": map[string]any{"runs": []any{map[string]any{"text": title}}}}
	if chartsMore != "" {
		h["moreContentButton"] = map[string]any{"buttonRenderer": map[string]any{"navigationEndpoint": map[string]any{
			"browseEndpoint": map[string]any{"browseId": "FEmusic_charts", "params": chartsMore}}}}
	}
	return map[string]any{"musicCarouselShelfRenderer": map[string]any{"header": map[string]any{"musicCarouselShelfBasicHeaderRenderer": h}, "contents": items}}
}

var gotFeedback, created, added []string

func str(v any, path ...string) string { return fmt.Sprint(get(v, path...)) }

func get(v any, path ...string) any {
	for _, k := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func songByte(i int64) byte { return byte(i*7 + i/251) }

// fakeYT is YouTube Music's API, its player and googlevideo, enough for the app.
func fakeYT(t *testing.T) *httptest.Server {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/video/") {
			if f := videoFault.Load(); f != nil && (*f)(w, r) {
				return
			}
			rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
			a, b, _ := strings.Cut(rng, "-")
			s, _ := strconv.ParseInt(a, 10, 64)
			e, err := strconv.ParseInt(b, 10, 64)
			if err != nil || e >= songSize {
				e = songSize - 1
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", s, e, songSize))
			w.WriteHeader(206)
			buf := make([]byte, e-s+1)
			for i := range buf {
				buf[i] = songByte(s + int64(i))
			}
			w.Write(buf)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/pic/") {
			w.Write(testJPEG(120, 90))
			return
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		ep := strings.TrimPrefix(r.URL.Path, "/youtubei/v1/")
		in := map[string]any{"serviceTrackingParams": []any{map[string]any{"params": []any{map[string]any{"key": "logged_in", "value": "1"}}}}}
		var out map[string]any
		page := func(from, to int, next string) []any {
			var items []any
			for n := from; n < to; n++ {
				items = append(items, ytTrack(n))
			}
			if next != "" {
				items = append(items, map[string]any{"continuationItemRenderer": map[string]any{"continuationEndpoint": map[string]any{
					"continuationCommand": map[string]any{"token": next}}}})
			}
			return items
		}
		switch {
		case ep == "account/account_menu":
			out = map[string]any{"responseContext": in, "actions": []any{map[string]any{"accountName": map[string]any{"runs": []any{map[string]any{"text": "Tester"}}}}}}
		case ep == "browse" && body["browseId"] == "FEmusic_liked_videos":
			out = map[string]any{"responseContext": in, "contents": map[string]any{"musicShelfRenderer": map[string]any{"contents": page(0, pageSize, "lib:100")}}}
		case ep == "browse" && fakeSection[str(body, "browseId")] != nil:
			out = fakeSection[str(body, "browseId")](r.URL.Query().Get("ctoken"))
			if out == nil {
				w.WriteHeader(500)
				return
			}
			out["responseContext"] = in
		case ep == "browse" && body["browseId"] == "VLLM":
			// Liked: 50 songs, half of them in the library too
			out = map[string]any{"responseContext": in, "contents": map[string]any{"musicPlaylistShelfRenderer": map[string]any{"contents": page(libSize-25, libSize+25, "")}}}
		case ep == "browse" && body["browseId"] == "FEmusic_home":
			out = map[string]any{"responseContext": in, "contents": []any{
				ytShelf("Quick picks | 100%", "", page(8000, 8030, "")...),
				ytShelf("Listen again", "", ytTwoRow("An Album", "MPREb_a", ""), ytTwoRow("A Mix", "VLRDTMAKmix", ""), ytTrack(8100))}}
		case ep == "browse" && body["browseId"] == "FEmusic_explore":
			nav := map[string]any{"musicNavigationButtonRenderer": map[string]any{"buttonText": map[string]any{"runs": []any{map[string]any{"text": "Charts"}}},
				"clickCommand": map[string]any{"browseEndpoint": map[string]any{"browseId": "FEmusic_charts", "params": "ab%3D"}}}}
			out = map[string]any{"responseContext": in, "contents": []any{map[string]any{"gridRenderer": map[string]any{"items": []any{nav}}},
				ytShelf("Charts again", "ab%3D", ytTwoRow("Top 100", "VLPLtop", "")), ytShelf("Trending", "", ytTrack(8200))}}
		case ep == "browse" && body["browseId"] == "FEmusic_charts":
			if body["params"] != "ab%3D" {
				t.Errorf("charts asked with %v", body["params"])
			}
			out = map[string]any{"responseContext": in, "contents": []any{ytShelf("Charts", "", ytTwoRow("Top 100", "VLPLtop", ""))}}
		case ep == "browse" && (body["browseId"] == "MPREb_a" || body["browseId"] == "VLRDTMAKmix"):
			out = map[string]any{"responseContext": in, "contents": map[string]any{"musicShelfRenderer": map[string]any{"contents": page(8300, 8310, "")}}}
		case ep == "browse" && body["continuation"] != nil:
			tok := body["continuation"].(string)
			from, _ := strconv.Atoi(strings.TrimPrefix(tok, "lib:"))
			to, next := from+pageSize, fmt.Sprintf("lib:%d", from+pageSize)
			if to >= libSize {
				to, next = libSize, ""
			}
			out = map[string]any{"onResponseReceivedActions": []any{map[string]any{"appendContinuationItemsAction": map[string]any{"continuationItems": page(from, to, next)}}}}
		case ep == "player":
			id := body["videoId"].(string)
			out = map[string]any{"playabilityStatus": map[string]any{"status": "OK"}, "streamingData": map[string]any{"adaptiveFormats": []any{
				map[string]any{"itag": 140, "mimeType": "audio/mp4; codecs=\"mp4a.40.2\"", "bitrate": 130000, "contentLength": strconv.Itoa(songSize),
					"url": fmt.Sprintf("%s/video/%s?expire=%d", srv.URL, id, time.Now().Add(6*time.Hour).Unix())}}}}
		case ep == "search" && str(body, "context", "client", "clientName") == "WEB":
			if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
				t.Error("youtube.com's search sent the account")
			}
			var items []any
			for n := 500; n < 525; n++ {
				items = append(items, map[string]any{"videoRenderer": map[string]any{"videoId": vid(n),
					"title":      map[string]any{"runs": []any{map[string]any{"text": fmt.Sprintf("Live set %d", n)}}},
					"ownerText":  map[string]any{"runs": []any{map[string]any{"text": "Some Channel"}}},
					"lengthText": map[string]any{"simpleText": "1:02:03"}}})
			}
			out = map[string]any{"contents": items}
		case ep == "next":
			from, _ := strconv.Atoi(strings.TrimPrefix(body["videoId"].(string), "v"))
			radioAsked.Add(1)
			var items []any
			for n := from; n < from+10; n++ {
				items = append(items, map[string]any{"playlistPanelVideoRenderer": map[string]any{"videoId": vid(n),
					"title":          map[string]any{"runs": []any{map[string]any{"text": fmt.Sprintf("Radio %d", n)}}},
					"longBylineText": map[string]any{"runs": []any{map[string]any{"text": "Band"}}},
					"lengthText":     map[string]any{"runs": []any{map[string]any{"text": "3:00"}}}}})
			}
			out = map[string]any{"contents": items}
		case ep == "search":
			tr := ytTrack(9000)
			tr["musicResponsiveListItemRenderer"].(map[string]any)["menu"] = map[string]any{"menuRenderer": map[string]any{"items": []any{
				map[string]any{"toggleMenuServiceItemRenderer": map[string]any{"defaultIcon": map[string]any{"iconType": "BOOKMARK_BORDER"},
					"defaultServiceEndpoint": map[string]any{"feedbackEndpoint": map[string]any{"feedbackToken": "ADD9000"}},
					"toggledServiceEndpoint": map[string]any{"feedbackEndpoint": map[string]any{"feedbackToken": "REM9000"}}}}}}}
			out = map[string]any{"contents": map[string]any{"musicShelfRenderer": map[string]any{"contents": []any{tr}}}}
		case ep == "feedback":
			gotFeedback = append(gotFeedback, body["feedbackTokens"].([]any)[0].(string))
			out = map[string]any{"feedbackResponses": []any{map[string]any{"isProcessed": true}}}
		case ep == "browse" && body["browseId"] == "FEmusic_liked_playlists":
			two := func(id, t string) map[string]any {
				return map[string]any{"musicTwoRowItemRenderer": map[string]any{"title": map[string]any{"runs": []any{map[string]any{"text": t}}},
					"navigationEndpoint": map[string]any{"browseEndpoint": map[string]any{"browseId": id}}}}
			}
			items := []any{two("VLLM", "Liked Music"), two("VLPLroad", "Road Trip")}
			for _, n := range created {
				items = append(items, two("VLPL"+n, n))
			}
			out = map[string]any{"contents": map[string]any{"gridRenderer": map[string]any{"items": items}}}
		case ep == "playlist/create":
			created = append(created, body["title"].(string))
			out = map[string]any{"playlistId": "PL" + body["title"].(string)}
		case ep == "browse/edit_playlist":
			added = append(added, body["playlistId"].(string))
			out = map[string]any{"status": "STATUS_SUCCEEDED"}
		case ep == "like/like" || ep == "like/removelike":
			out = map[string]any{}
		case ep == "visitor_id":
			out = map[string]any{"responseContext": map[string]any{"visitorData": "V"}}
		default:
			t.Errorf("fake YouTube: %s %v", ep, body)
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestMain(m *testing.M) {
	q2.Card = "/nonexistent/card" // no mount point check on the tests' cards
	os.Exit(m.Run())
}

type rig struct {
	t              *testing.T
	d              *daemon
	dir, card, tmp string
}

func newRig(t *testing.T, capsWords string) *rig {
	srv := fakeYT(t)
	root := t.TempDir()
	r := &rig{t: t, card: filepath.Join(root, "card"), tmp: filepath.Join(root, "tmp")}
	r.dir = filepath.Join(r.card, ".youtube")
	os.MkdirAll(r.tmp, 0o755)
	os.MkdirAll(r.dir, 0o755)
	os.WriteFile(filepath.Join(r.tmp, "q2-addon.caps"), []byte(capsWords+"\n"), 0o644)
	r.d = newDaemon(r.dir, r.card, r.tmp)
	r.d.http, r.d.apiBase = srv.Client(), srv.URL
	r.d.online = func() bool { return true }
	r.d.rebuildClient()
	t.Cleanup(r.d.loads.Wait) // else it writes library.json into the next test
	return r
}

func (r *rig) do(op string, args ...string) q2spot.Reply {
	return r.d.handle(q2spot.Request{ID: "1", Op: op, Args: args})
}

func (r *rig) signIn() {
	os.WriteFile(filepath.Join(r.dir, "cookies.txt"), []byte("# Netscape HTTP Cookie File\n.youtube.com\tTRUE\t/\tTRUE\t0\tSAPISID\tabc\n.youtube.com\tTRUE\t/\tTRUE\t0\tSID\tz\n"), 0o644)
	r.do("menu")
	if !r.d.signedIn() {
		r.t.Fatalf("not signed in: %q", r.d.signin.result())
	}
	if _, err := os.Stat(filepath.Join(r.dir, "cookies.txt")); err == nil {
		r.t.Error("cookies.txt left on the card")
	}
	for i := 0; i < 500; i++ {
		r.d.mu.Lock()
		done := !r.d.loading
		r.d.mu.Unlock()
		if done {
			// it is saved after that, in a moment
			if _, err := os.Stat(r.d.path("library.json")); err == nil {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatal("library never loaded")
}

func readQueue(t *testing.T, tmp string) (seq string, start int, ids []string, size int) {
	play, err := os.ReadFile(filepath.Join(tmp, "q2-youtube.play"))
	if err != nil {
		t.Fatal(err)
	}
	seq, path, _ := strings.Cut(string(play), " ")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if !strings.HasPrefix(lines[0], "#Q2URLS/1\tstart=") {
		t.Fatalf("header %q", lines[0])
	}
	start, _ = strconv.Atoi(strings.Split(strings.TrimPrefix(lines[0], "#Q2URLS/1\tstart="), "\t")[0])
	for _, l := range lines[1:] {
		f := strings.Split(l, "\t")
		if len(f) != 6 && len(f) != 8 {
			t.Fatalf("line %q has %d fields", l, len(f))
		}
		id := strings.TrimSuffix(strings.TrimPrefix(f[0], "http://127.0.0.1:2338/s/"), ".m4a")
		ids = append(ids, id)
		if len(f) == 8 && f[6] != id || f[4] != "http://127.0.0.1:2338/c/"+id {
			t.Fatalf("line %q", l)
		}
	}
	return seq, start, ids, len(b)
}

// TestShuffleLibraryOnRepeat: a 3,200-song library shuffles whole, played in chunks that fit
// the firmware's 256 KB, every song once a round, and a new shuffle once the round is over.
func TestShuffleLibraryOnRepeat(t *testing.T) {
	r := newRig(t, "urls now fav pages window progress library")
	r.signIn()
	menu := r.do("menu")
	if menu.Rows[0].Title != "Shuffle Library" || !strings.HasPrefix(menu.Rows[0].Subtitle, "3225 songs") || menu.Rows[1].Kind != "search" {
		t.Fatalf("menu %+v", menu.Rows[:2])
	}
	if rep := r.do("shuffle", "lib 0"); !strings.Contains(rep.Message, "on repeat") {
		t.Fatalf("shuffle: %+v", rep)
	}
	for round := 1; round <= 2; round++ {
		seen := map[string]bool{}
		for chunks := 0; len(seen) < libSize; chunks++ {
			if chunks > 10 {
				t.Fatalf("round %d: %d songs after 10 chunks", round, len(seen))
			}
			seq, start, ids, size := readQueue(t, r.tmp)
			if size > 256<<10 {
				t.Fatalf("queue of %d bytes", size)
			}
			if start != 0 {
				t.Fatalf("chunk starts at %d", start)
			}
			for _, id := range ids {
				if seen[id] {
					t.Fatalf("round %d: %s twice", round, id)
				}
				seen[id] = true
			}
			// the chunk's last song ends: the player stops
			now := fmt.Sprintf("%s\t%d\tstopped\t200\t200", seq, len(ids)-1)
			os.WriteFile(filepath.Join(r.tmp, "q2-youtube.now"), []byte(now), 0o644)
			r.d.q.tick()
			r.d.q.mu.Lock()
			r.d.q.ended = time.Now().Add(-2 * time.Second)
			r.d.q.mu.Unlock()
			r.d.q.tick()
			if s2, _, _, _ := readQueue(t, r.tmp); s2 == seq {
				t.Fatal("no next chunk")
			}
		}
	}
	if r.d.q.rounds != 3 {
		t.Errorf("rounds %d", r.d.q.rounds)
	}
}

func TestPlayingNotChunkedWithoutNow(t *testing.T) {
	r := newRig(t, "urls")
	r.signIn()
	r.do("play", "lib 3000")
	_, start, ids, _ := readQueue(t, r.tmp)
	if ids[start] != vid(3000) {
		t.Fatalf("starts at %s", ids[start])
	}
	if start != 50 {
		t.Errorf("%d songs before it", start)
	}
}

func TestWindowedSongs(t *testing.T) {
	r := newRig(t, "urls pages window")
	r.signIn()
	p := r.do("songs")
	if p.Rows[0].URI != "shuffle" || p.Rows[1].URI != "dlall" || p.Rows[2].Context != "lib 0:"+vid(0) || p.Message != "pages" {
		t.Fatalf("first page %+v", p.Rows[:4])
	}
	// walk the first window as the firmware does, to its Next page row
	cursor, n := p.Cursor, len(p.Rows)-2
	var last q2spot.Row
	for cursor != "" {
		p = r.do("songs", cursor)
		n += len(p.Rows)
		last = p.Rows[len(p.Rows)-1]
		cursor = p.Cursor
	}
	if last.Kind != "page" || last.Context != strconv.Itoa(winRows) || n != winRows+1 {
		t.Fatalf("window end %+v after %d rows", last, n)
	}
	p = r.do("songs", last.Context)
	if p.Rows[0].Kind != "page" || p.Rows[0].URI != "prev" || p.Rows[1].Context != "lib "+strconv.Itoa(winRows)+":"+vid(winRows) {
		t.Fatalf("second window %+v", p.Rows[:2])
	}
}

func TestRelayRanges(t *testing.T) {
	r := newRig(t, "urls")
	r.signIn()
	srv := httptest.NewServer(http.HandlerFunc(r.d.serveRelay))
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/s/"+vid(7)+".m4a", nil)
	req.Header.Set("Range", "bytes=1000-2500000")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 206 || res.Header.Get("Content-Range") != fmt.Sprintf("bytes 1000-2500000/%d", songSize) || len(b) != 2499001 {
		t.Fatalf("%d %v %d bytes", res.StatusCode, res.Header, len(b))
	}
	for i := range b {
		if b[i] != songByte(int64(1000+i)) {
			t.Fatalf("byte %d wrong", 1000+i)
		}
	}
	res, _ = http.Get(srv.URL + "/s/" + vid(7) + ".m4a")
	n, _ := io.Copy(io.Discard, res.Body)
	if res.StatusCode != 200 || n != songSize || res.Header.Get("Content-Type") != "audio/mp4" {
		t.Fatalf("whole song: %d, %d bytes", res.StatusCode, n)
	}
	for _, bad := range []string{"/s/../etc.m4a", "/s/" + vid(7) + ".exe", "/x/" + vid(7)} {
		if res, _ := http.Get(srv.URL + bad); res.StatusCode != 404 {
			t.Errorf("%s: %d", bad, res.StatusCode)
		}
	}
}

func TestDownload(t *testing.T) {
	r := newRig(t, "urls library progress")
	r.signIn()
	fake := filepath.Join(t.TempDir(), "ffmpeg")
	// copies the first input to the output, the last argument, and records its arguments
	os.WriteFile(fake, []byte("#!/bin/sh\necho \"$@\" > \""+fake+".args\"\nin=\nprev=\nfor a; do [ \"$prev\" = -i ] && [ -z \"$in\" ] && in=$a; prev=$a; out=$a; done\ncp \"$in\" \"$out\"\n"), 0o755)
	ffmpegPath = fake
	defer func() { ffmpegPath = "/usr/bin/ffmpeg" }()
	go r.d.dl.run(r.d.stop)
	defer close(r.d.stop)
	if rep := r.do("dlone", "lib 5"); !strings.HasPrefix(rep.Message, "Downloading") {
		t.Fatal(rep)
	}
	want := filepath.Join(r.card, musicFolder, "Artist 5", "Album 5", "Song number 5 with a fairly long title for size.m4a")
	for i := 0; i < 300 && !exists(want); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	b, err := os.ReadFile(want)
	if err != nil || len(b) != songSize || !bytes.Equal(b[:10], []byte{songByte(0), songByte(1), songByte(2), songByte(3), songByte(4), songByte(5), songByte(6), songByte(7), songByte(8), songByte(9)}) {
		t.Fatalf("downloaded %d bytes: %v", len(b), err)
	}
	args, _ := os.ReadFile(fake + ".args")
	if !strings.Contains(string(args), "title=Song number 5") || !strings.Contains(string(args), "artist=Artist 5") {
		t.Errorf("ffmpeg %s", args)
	}
	time.Sleep(100 * time.Millisecond)
	lib, _ := os.ReadFile(filepath.Join(r.tmp, "q2-youtube.library"))
	if !strings.Contains(string(lib), "\nscan\n") {
		t.Errorf("library request %q", lib)
	}
	if rep := r.do("dlone", "lib 5"); rep.Message != "Already on the card" {
		t.Errorf("again: %+v", rep)
	}
	if !strings.Contains(r.d.dl.summary(), "1 song on the card") {
		t.Errorf("summary %q", r.d.dl.summary())
	}
}

func TestHearts(t *testing.T) {
	r := newRig(t, "urls fav")
	r.signIn()
	os.WriteFile(filepath.Join(r.dir, "fav.log"), []byte("\nitem\t1\t"+vid(9)+"\nitem\t0\t"+vid(3210)+"\n"), 0o644)
	r.d.takeFavs()
	if !r.d.liked(vid(9)) || r.d.liked(vid(3210)) {
		t.Error("hearts not applied")
	}
	if _, err := os.Stat(filepath.Join(r.dir, "fav.log.taking")); err == nil {
		t.Error("fav.log.taking left")
	}
}

func TestListArgAndRange(t *testing.T) {
	for in, want := range map[string]string{"lib 3": "lib/3/", "v:blink 182 4:abc-_": "v:blink 182/4/abc-_", "all 0": "all/0/"} {
		k, i, id, ok := listArg(in)
		if !ok || k+"/"+strconv.Itoa(i)+"/"+id != want {
			t.Errorf("%q: %q %d %v", in, k, i, ok)
		}
	}
	if _, _, _, ok := listArg("lib"); ok {
		t.Error("no index")
	}
	for h, want := range map[string]string{"bytes=0-": "0-99", "bytes=10-20": "10-20", "bytes=-5": "95-99", "bytes=90-500": "90-99"} {
		s, e, ok := byteRange(h, 100)
		if !ok || fmt.Sprintf("%d-%d", s, e) != want {
			t.Errorf("%s: %d-%d", h, s, e)
		}
	}
	if _, _, ok := byteRange("bytes=100-", 100); ok {
		t.Error("range past the end")
	}
}

func TestSignedOutMenu(t *testing.T) {
	r := newRig(t, "urls")
	m := r.do("menu")
	var ops []string
	for _, row := range m.Rows {
		ops = append(ops, row.Kind+":"+row.URI)
	}
	if got := strings.Join(ops, " "); got != "list:explore search: list:favs list:downloads list:account list:settings" {
		t.Fatalf("menu %s", got)
	}
	if a := r.do("account"); a.Rows[0].URI != "signin" {
		t.Fatalf("account %+v", a.Rows)
	}
	if rep := r.do("songs"); rep.Status != q2spot.Login {
		t.Errorf("songs signed out: %+v", rep)
	}
}

func TestSongMenuLibraryAndPlaylists(t *testing.T) {
	gotFeedback, created, added = nil, nil, nil
	r := newRig(t, "urls now fav field")
	r.signIn()
	res := r.do("ssongs", "found")
	song := res.Rows[2]
	if song.Context != "s:found 0:"+vid(9000) {
		t.Fatalf("search row %+v", song)
	}
	if rep := r.do("lib", vid(9000)); rep.Message != "Saved to your library" || len(gotFeedback) != 1 || gotFeedback[0] != "ADD9000" {
		t.Fatalf("save: %+v %v", rep, gotFeedback)
	}
	if s := r.do("ssongs", "found").Rows[2].Subtitle; !strings.HasPrefix(s, "In your library") || r.d.lib.Songs[0].ID != vid(9000) {
		t.Errorf("after saving: %q, library starts with %s", s, r.d.lib.Songs[0].ID)
	}
	r.do("play", song.Context)
	page := r.do("npsong")
	if page.Rows[0].Title != "Song number 9000 with a fairly long title for size" || page.Rows[3].Title != "Remove from Library" {
		t.Fatalf("song page %+v", page.Rows)
	}
	if rep := r.do("lib", vid(9000)); rep.Message != "Removed from your library" || gotFeedback[1] != "REM9000" {
		t.Errorf("remove: %+v %v", rep, gotFeedback)
	}
	pls := r.do("playlists")
	if pls.Rows[0].Kind != "field" || pls.Rows[0].URI != "newpl" {
		t.Fatalf("playlists %+v", pls.Rows)
	}
	if rep := r.do("newpl", "Gym"); len(created) != 1 || rep.Rows[len(rep.Rows)-1].Title != "Gym" {
		t.Errorf("new playlist: %v %+v", created, rep.Rows)
	}
	add := r.do("addto", vid(9000))
	if add.Rows[0].Kind != "field" || add.Rows[0].Context != vid(9000) || add.Rows[1].Title != "Road Trip" {
		t.Fatalf("add to %+v", add.Rows)
	}
	if rep := r.do("addpl", add.Rows[1].Context); rep.Message != "Added to Road Trip" || added[0] != "PLroad" {
		t.Errorf("addpl %+v %v", rep, added)
	}
	if rep := r.do("newpl", vid(9000), "Night"); len(created) != 2 || rep.Rows[0].Kind != "field" {
		t.Errorf("new playlist with a song: %v %+v", created, rep)
	}
}

// While the library loads each list counts its own songs: those in both aren't counted twice.
func TestLoadingCounts(t *testing.T) {
	r := newRig(t, "urls")
	r.signIn()
	r.d.mu.Lock()
	r.d.loading, r.d.loadLiked, r.d.loadN = true, true, 40
	r.d.mu.Unlock()
	rows := r.do("menu").Rows[4:] // after the shuffle, Search, Home and Explore
	if rows[0].Title != "Songs" || rows[0].Subtitle != "3200 songs" || rows[1].Subtitle != "Updating… 40" {
		t.Fatalf("Songs %q, Liked Songs %q", rows[0].Subtitle, rows[1].Subtitle)
	}
}

// cookies.txt (Q2 Sync's sign-in) stays on the card when the network fails, goes once YouTube
// answered, whether it took it or not.
func TestCookiesFileKeptWithoutNetwork(t *testing.T) {
	r := newRig(t, "urls")
	good := r.d.apiBase
	r.d.apiBase = "http://127.0.0.1:1" // nothing answers there
	r.d.rebuildClient()
	p := filepath.Join(r.dir, "cookies.txt")
	os.WriteFile(p, []byte("SAPISID=abc; SID=z"), 0o644)
	r.do("menu")
	if _, err := os.Stat(p); err != nil || r.d.signedIn() {
		t.Fatalf("cookies.txt gone without a network (%v)", err)
	}
	r.d.cardTry = time.Time{}
	refuse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	defer refuse.Close()
	r.d.apiBase = refuse.URL
	r.do("menu")
	if _, err := os.Stat(p); err == nil {
		t.Fatal("cookies.txt that YouTube refused is still there")
	}
	r.d.apiBase = good
	r.signIn()
}
