package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"q2-youtube/internal/yt"
)

// Home, Explore and what they open need no account.
func TestExploreWithoutAccount(t *testing.T) {
	r := newRig(t, allCaps)
	ex := r.open(row(t, r.do("menu"), "Explore"))
	songs := r.open(row(t, ex, "Charts"))
	if songs.Rows[0].URI != "pl" {
		t.Fatalf("charts %+v", songs.Rows)
	}
	album := r.do("album", "MPREb_a")
	s := album.Rows[2]
	if s.Position != "hold" || s.Context != "al:MPREb_a 0:"+vid(8300) {
		t.Fatalf("album %+v", album.Rows)
	}
	if m := r.do("hold", s.Context); m.Message != "options" || m.Rows[0].URI != "radio" {
		t.Errorf("held %+v", m)
	}
	for _, op := range []string{"albums", "artists", "subs", "podcasts"} {
		if rep := r.do(op); rep.Status != "login" {
			t.Errorf("%s signed out: %+v", op, rep)
		}
	}
}

// A song from the card isn't asked of the relay: the songs after it are still made ready, and one
// that is on the card itself is passed over.
func TestReadyAfterADownloadedSong(t *testing.T) {
	r := newRig(t, allCaps)
	file := filepath.Join(r.card, "a.m4a")
	os.WriteFile(file, []byte("x"), 0o644)
	r.d.dl.mu.Lock()
	for _, n := range []int{1, 2} {
		r.d.dl.done[vid(n)] = saved{Track: yt.Track{ID: vid(n), Title: "x"}, Path: file}
	}
	r.d.dl.mu.Unlock()
	var q []yt.Track
	for n := 0; n < 6; n++ {
		q = append(q, yt.Track{ID: vid(n), Title: "s"})
	}
	if err := r.d.q.start(q, 0, false, false); err != nil {
		t.Fatal(err)
	}
	r.now(r.d.q.seq, 1, "playing", 5, 200)
	if id, _, _, ok := r.d.q.nextToReady(); !ok || id != vid(3) {
		t.Fatalf("next to ready %s %v", id, ok)
	}
	r.d.online = func() bool { return false }
	if _, _, _, ok := r.d.q.nextToReady(); ok {
		t.Error("made ready without Wi-Fi")
	}
}

// A row whose picture is late has the plain one, so the firmware leaves room for it.
func TestPlainPictureFirst(t *testing.T) {
	r := newRig(t, allCaps)
	key := artKey("play", "x 0")
	os.MkdirAll(r.d.art.dir(), 0o755)
	r.d.art.plain(key)
	p := filepath.Join(r.d.art.dir(), key+".jpg")
	b, _ := os.ReadFile(p)
	if len(b) < 100 {
		t.Fatalf("%d bytes", len(b))
	}
	if err := r.d.art.row(context.Background(), key, yt.Track{ID: vid(1)}); err != nil {
		t.Fatal(err)
	}
	if now, _ := os.ReadFile(p); string(now) == string(b) {
		t.Error("the picture never came")
	}
}

func TestStopRowAndLog(t *testing.T) {
	r := newRig(t, allCaps)
	row(t, r.do("settings"), "Stop YouTube")
	r.d.cardLog("hello %d", 1)
	if b, _ := os.ReadFile(filepath.Join(r.dir, "userdata", "log.txt")); !strings.Contains(string(b), "hello 1") {
		t.Errorf("log %q", b)
	}
}
