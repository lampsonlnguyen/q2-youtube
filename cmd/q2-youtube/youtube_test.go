package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"q2-youtube/internal/q2spot"
)

var (
	videoFault atomic.Pointer[func(w http.ResponseWriter, r *http.Request) bool]
	radioAsked atomic.Int32
)

const allCaps = "urls now fav wake pages window progress library field art switch options"

// testJPEG is a 4:3 thumbnail as YouTube makes them: a red 16:9 frame between black bars.
func testJPEG(w, h int) []byte {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	bar := (h - w*9/16) / 2
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{220, 20, 20, 255}
			if y < bar || y >= h-bar {
				c = color.RGBA{0, 0, 0, 255}
			}
			m.SetRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	jpeg.Encode(&b, m, nil)
	return b.Bytes()
}

func fault(t *testing.T, f func(w http.ResponseWriter, r *http.Request) bool) {
	videoFault.Store(&f)
	t.Cleanup(func() { videoFault.Store(nil) })
}

func (r *rig) now(seq string, n int, state string, sec, length int) {
	os.WriteFile(filepath.Join(r.tmp, "q2-youtube.now"), []byte(fmt.Sprintf("%s\t%d\t%s\t%d\t%d\n", seq, n, state, sec, length)), 0o644)
	r.d.q.tick()
}

func wait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("never: %s", what)
}

// TestWithoutAccount is the whole of it signed out: search, pictures, play, radio, favorites.
func TestWithoutAccount(t *testing.T) {
	r := newRig(t, allCaps)
	res := r.do("search", "  live   set ")
	if res.Rows[0].Kind != "search" || res.Rows[1].URI != "ssongs" || res.Rows[1].Context != "live set" || len(res.Rows) != 27 {
		t.Fatalf("%d rows, %+v", len(res.Rows), res.Rows[:3])
	}
	row := res.Rows[4]
	if row.Title != "Live set 502" || row.Subtitle != "Some Channel · 1:02:03" || row.Context != "v:live set 2:"+vid(502) || row.Position != "hold" {
		t.Fatalf("row %+v", row)
	}
	b, err := os.ReadFile(filepath.Join(r.tmp, "q2-youtube.art", artKey(row.URI, row.Context)+".jpg"))
	if err != nil {
		t.Fatal("no picture: ", err)
	}
	if c, err := jpeg.DecodeConfig(bytes.NewReader(b)); err != nil || c.Width != 67 || c.Height != 67 {
		t.Errorf("picture %+v %v", c, err)
	}
	if rep := r.do("play", row.Context); rep.Message != "Playing Live set 502" {
		t.Fatalf("play %+v", rep)
	}
	seq, start, ids, _ := readQueue(t, r.tmp)
	if start != 0 || len(ids) != 10 || ids[0] != vid(502) || ids[1] != vid(503) {
		t.Fatalf("radio queue %d %v", start, ids)
	}
	// Recently Played, and a row drawn before it changed still plays its own song
	r.now(seq, 0, "playing", 1, 180)
	wait(t, "history", func() bool { return len(r.d.store.history()) == 1 })
	old := r.do("recent").Rows[1]
	r.now(seq, 1, "playing", 1, 180)
	wait(t, "history", func() bool { return len(r.d.store.history()) == 2 })
	if _, _, l, i, _ := r.d.pick(old.Context); l[i].ID != vid(502) {
		t.Errorf("a stale row picks %s", l[i].ID)
	}
	// the heart
	os.WriteFile(filepath.Join(r.dir, "fav.log"), []byte("\nitem\t1\t"+vid(503)+"\n"), 0o644)
	r.d.takeFavs()
	if f := r.do("favs"); len(f.Rows) != 3 || f.Rows[2].Title != "Radio 503" {
		t.Fatalf("favorites %+v", f.Rows)
	}
	// all of it survives a restart
	d2 := newDaemon(r.dir, r.card, r.tmp)
	if !d2.liked(vid(503)) || len(d2.store.history()) != 2 || d2.store.searches()[0] != "live set" {
		t.Error("not kept")
	}
	if m := r.do("menu"); m.Rows[2].Subtitle != "live set" {
		t.Errorf("recent searches %+v", m.Rows[2])
	}
}

func TestHoldMenu(t *testing.T) {
	r := newRig(t, allCaps)
	row := r.do("search", "x").Rows[2]
	m := r.do("hold", row.Context)
	if m.Message != "options" || len(m.Rows) != 3 || m.Rows[0].URI != "radio" || m.Rows[1].Title != "Add to Favorites" || m.Rows[2].URI != "dlid" {
		t.Fatalf("%+v", m)
	}
	for _, o := range m.Rows {
		if o.Kind != "action" || len(o.URI) > 15 || len(o.Context) > 159 {
			t.Errorf("not an option the firmware takes: %+v", o)
		}
	}
	r.do("like", m.Rows[1].Context)
	if m = r.do("hold", row.Context); m.Rows[1].Title != "Remove from Favorites" {
		t.Errorf("%+v", m.Rows[1])
	}
	r.do("like", m.Rows[1].Context)
	if len(r.d.store.favs()) != 0 {
		t.Error("still a favorite")
	}
}

func TestRadioGoesOn(t *testing.T) {
	r := newRig(t, allCaps)
	r.do("play", r.do("search", "x").Rows[2].Context)
	seq, _, ids, _ := readQueue(t, r.tmp)
	r.now(seq, len(ids)-3, "playing", 1, 180)
	wait(t, "more radio", func() bool { r.d.q.mu.Lock(); defer r.d.q.mu.Unlock(); return len(r.d.q.all) == 19 })
	if s, _, _, _ := readQueue(t, r.tmp); s != seq {
		t.Fatal("the queue changed under the song")
	}
	r.now(seq, len(ids)-1, "stopped", 176, 180)
	r.d.q.mu.Lock()
	r.d.q.ended = time.Now().Add(-2 * time.Second)
	r.d.q.mu.Unlock()
	r.d.q.tick()
	s2, start, next, _ := readQueue(t, r.tmp)
	if s2 == seq || start != 0 || next[0] != vid(510) {
		t.Fatalf("next chunk %d %v", start, next)
	}
}

// TestOtherMusicKeepsThePlayer: "stopped" halfway through the queue's last song is the user
// starting something else.
func TestOtherMusicKeepsThePlayer(t *testing.T) {
	r := newRig(t, allCaps)
	r.signIn()
	r.do("shuffle", "liked 0")
	seq, _, ids, _ := readQueue(t, r.tmp)
	r.now(seq, len(ids)-1, "playing", 60, 200)
	r.now(seq, len(ids)-1, "stopped", 60, 200)
	time.Sleep(1100 * time.Millisecond)
	r.d.q.tick()
	r.d.q.tick()
	if s, _, _, _ := readQueue(t, r.tmp); s != seq {
		t.Fatal("took the player back")
	}
}

func TestNoAutoplayPlaysResults(t *testing.T) {
	r := newRig(t, allCaps)
	r.do("autoplay")
	if s := r.do("settings").Rows[1]; s.Kind != "switch" || s.Subtitle != "off" {
		t.Fatalf("%+v", s)
	}
	r.do("play", r.do("search", "x").Rows[4].Context)
	_, start, ids, _ := readQueue(t, r.tmp)
	if len(ids) != 25 || ids[start] != vid(502) {
		t.Fatalf("%d %v", start, ids)
	}
}

func relayOf(t *testing.T, r *rig) string {
	srv := httptest.NewServer(http.HandlerFunc(r.d.serveRelay))
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestRelaySlowPlayer: a player that reads no faster than it plays outlasts the client's timeout
// for one request. Each range must already be here by then.
func TestRelaySlowPlayer(t *testing.T) {
	r := newRig(t, "urls")
	r.d.http.Timeout = 300 * time.Millisecond
	// a player's small socket buffers: loopback's own would take in the whole song at once
	srv := httptest.NewUnstartedServer(http.HandlerFunc(r.d.serveRelay))
	srv.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		c.(*net.TCPConn).SetWriteBuffer(16 << 10)
		return ctx
	}
	srv.Start()
	defer srv.Close()
	player := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, n, a string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, n, a)
		if err == nil {
			c.(*net.TCPConn).SetReadBuffer(16 << 10)
		}
		return c, err
	}}}
	res, err := player.Get(srv.URL + "/s/" + vid(1) + ".m4a")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	n, buf := 0, make([]byte, 100_000)
	for {
		m, err := io.ReadFull(res.Body, buf)
		n += m
		if err != nil {
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	if n != songSize {
		t.Fatalf("%d of %d bytes", n, songSize)
	}
}

// TestRelaySurvivesTheNetwork: dropped connections, a server error and a refused URL midway.
func TestRelaySurvivesTheNetwork(t *testing.T) {
	retryPause, outageMax = time.Millisecond, 30*time.Millisecond
	defer func() { retryPause, outageMax = time.Second, 30*time.Second }()
	r := newRig(t, "urls")
	var n atomic.Int32
	fault(t, func(w http.ResponseWriter, _ *http.Request) bool {
		switch n.Add(1) {
		case 2:
			panic(http.ErrAbortHandler)
		case 3:
			w.WriteHeader(503)
		case 5:
			w.WriteHeader(403)
		default:
			return false
		}
		return true
	})
	res, err := http.Get(relayOf(t, r) + "/s/" + vid(1) + ".m4a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(res.Body)
	if err != nil || len(b) != songSize {
		t.Fatalf("%d bytes, %v", len(b), err)
	}
	for i := range b {
		if b[i] != songByte(int64(i)) {
			t.Fatalf("byte %d wrong", i)
		}
	}
}

func TestProblemShown(t *testing.T) {
	r := newRig(t, "urls")
	fault(t, func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(403); return true })
	r.do("search", "x")
	if res, err := http.Get(relayOf(t, r) + "/s/" + vid(500) + ".m4a"); err == nil {
		if _, err := io.ReadAll(res.Body); err == nil && res.StatusCode == 200 {
			t.Error("a song with no bytes ended well")
		}
	}
	var found bool
	for _, row := range r.do("settings").Rows {
		found = found || row.Title == "Last playback problem" && strings.HasPrefix(row.Subtitle, "Live set 500: ")
	}
	if !found {
		t.Error("not in Settings")
	}
}

func TestDownloadWaitsForTheNetwork(t *testing.T) {
	if !retryable(io.ErrUnexpectedEOF) || retryable(os.ErrPermission) {
		t.Fatal("retryable")
	}
	r := newRig(t, "urls library")
	row := r.do("search", "x").Rows[2]
	if rep := r.do("dlone", row.Context); rep.Message != "Downloading Live set 500" {
		t.Fatal(rep)
	}
	ffmpegPath = "/nonexistent"
	defer func() { ffmpegPath = "/usr/bin/ffmpeg" }()
	go r.d.dl.run(r.d.stop)
	defer close(r.d.stop)
	want := filepath.Join(r.card, "YouTube", "Some Channel", "Live set 500.m4a")
	wait(t, want, func() bool { return r.d.dl.has(vid(500)) && exists(want) })
	if tr, ok := r.d.findTrack(vid(500)); !ok || tr.Artist != "Some Channel" {
		t.Errorf("%+v", tr)
	}
}

func TestIdle(t *testing.T) {
	r := newRig(t, allCaps)
	later := time.Now().Add(idleAfter + time.Minute)
	if r.d.idle(time.Now()) || !r.d.idle(later) {
		t.Error("idle by time")
	}
	r.do("play", r.do("search", "x").Rows[2].Context)
	seq, _, _, _ := readQueue(t, r.tmp)
	r.now(seq, 0, "paused", 5, 180)
	if r.d.idle(later) {
		t.Error("ended under a paused song")
	}
	os.WriteFile(filepath.Join(r.tmp, "q2-addon.caps"), []byte("urls now\n"), 0o644)
	r.now(seq, 0, "stopped", 5, 180)
	if r.d.idle(later) {
		t.Error("ended where the firmware can't start it again")
	}
}

func TestReplyLimits(t *testing.T) {
	r := newRig(t, allCaps)
	q := strings.Repeat("é", 31)
	rep := r.do("search", q)
	for _, row := range rep.Rows {
		if len(row.Context) > 159 {
			t.Errorf("context of %d bytes", len(row.Context))
		}
	}
	if _, n := rep.Encode("1"); n != len(rep.Rows) || n > q2spot.MaxRows {
		t.Errorf("%d of %d rows", n, len(rep.Rows))
	}
}
