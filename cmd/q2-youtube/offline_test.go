package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"q2-youtube/internal/q2spot"
	"q2-youtube/internal/yt"
)

// offlineRig is a rig whose Wi-Fi the test switches, with songs 1, 3 and 5 of a playlist of 1 to 5 on
// the card.
func offlineRig(t *testing.T) (*rig, *atomic.Bool) {
	r := newRig(t, "urls now fav pages window art progress")
	up := &atomic.Bool{}
	r.d.online = up.Load
	wait, look := linkWait, offlineLook
	linkWait, offlineLook = 0, 10*time.Millisecond
	t.Cleanup(func() { linkWait, offlineLook = wait, look })
	for n := 1; n <= 5; n++ {
		tr := yt.Track{ID: vid(n), Title: "Song " + string(rune('A'+n)), Artist: "Group", Seconds: 200}
		r.d.store.setFav(tr, true)
		r.d.dl.st.Lists["Road Trip"] = append(r.d.dl.st.Lists["Road Trip"], tr.ID)
		if n%2 == 1 {
			p := filepath.Join(r.card, musicFolder, "Group", tr.Title+".m4a")
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.WriteFile(p, []byte("x"), 0o644)
			r.d.dl.done[tr.ID] = saved{Track: tr, Path: p, At: int64(n)}
		}
	}
	return r, up
}

// sources is each queued song's first field.
func sources(t *testing.T, r *rig) (start string, src []string) {
	b, err := os.ReadFile(filepath.Join(r.tmp, "q2-youtube.urls"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	for _, l := range lines[1:] {
		s, _, _ := strings.Cut(l, "\t")
		src = append(src, s)
	}
	return strings.Split(lines[0], "\t")[1], src
}

func TestOfflinePlaysDownloads(t *testing.T) {
	r, _ := offlineRig(t)
	m := r.do("menu")
	if m.Rows[1].URI != "saved" || !strings.HasPrefix(m.Rows[1].Subtitle, "No Wi-Fi") {
		t.Fatalf("menu %+v", m.Rows)
	}
	p := r.do("saved")
	if len(p.Rows) != 4 || p.Rows[0].URI != "shuffle" || p.Rows[1].Title != "Song F" {
		t.Fatalf("saved %+v", p.Rows)
	}
	// Favorites are newest first, 5 to 1: song 3 is played among the ones on the card
	if rep := r.do("play", "fav 2:"+vid(3)); rep.Status != "" {
		t.Fatalf("play %+v", rep)
	}
	start, src := sources(t, r)
	if start != "start=1" || len(src) != 3 {
		t.Fatalf("%s %v", start, src)
	}
	for _, s := range src {
		if !strings.HasPrefix(s, r.card+"/") || !exists(s) {
			t.Errorf("%s isn't a card path", s)
		}
	}
	os.Remove(filepath.Join(r.tmp, "q2-youtube.play"))
	if rep := r.do("play", "fav 1:"+vid(4)); rep.Status != q2spot.Offline || rep.Message != offlineText {
		t.Errorf("a song not on the card: %+v", rep)
	}
	if exists(filepath.Join(r.tmp, "q2-youtube.play")) {
		t.Error("it touched the player")
	}
	if rep := r.do("shuffle", "fav 0"); !strings.HasPrefix(rep.Message, "Shuffling 3 songs") {
		t.Errorf("shuffle %+v", rep)
	}
	// a file deleted from the card is no longer offered
	os.Remove(r.d.dl.done[vid(5)].Path)
	if p := r.do("saved"); len(p.Rows) != 3 {
		t.Errorf("after a delete: %+v", p.Rows)
	}
}

func TestOfflineListsAndSearch(t *testing.T) {
	r, _ := offlineRig(t)
	d := r.do("downloads")
	var pl q2spot.Row
	for _, row := range d.Rows {
		if row.URI == "savedpl" {
			pl = row
		}
	}
	if pl.Title != "Road Trip" || pl.Subtitle != "3 songs" {
		t.Fatalf("downloads %+v", d.Rows)
	}
	p := r.do("savedpl", pl.Context)
	if len(p.Rows) != 4 || p.Rows[1].Title != "Song B" || p.Rows[1].Context != "dp:Road Trip 0:"+vid(1) {
		t.Fatalf("playlist %+v", p.Rows)
	}
	if rep := r.do("play", p.Rows[2].Context); rep.Message != "Playing Song D" {
		t.Errorf("play %+v", rep)
	}
	s := r.do("search", "group song d")
	if len(s.Rows) != 3 || s.Rows[2].Title != "Song D" {
		t.Fatalf("search %+v", s.Rows)
	}
	if rep := r.do("play", s.Rows[2].Context); rep.Message != "Playing Song D" {
		t.Errorf("play a found song %+v", rep)
	}
	if s := r.do("search", "zzz"); s.Rows[len(s.Rows)-1].Title != "Nothing found" {
		t.Errorf("search %+v", s.Rows)
	}
	if rep := r.do("radio", vid(1)); rep.Status != q2spot.Offline {
		t.Errorf("radio %+v", rep)
	}
}

// With Wi-Fi the whole list plays, the downloaded songs still from the card.
func TestOnlineMixesCardAndStream(t *testing.T) {
	r, up := offlineRig(t)
	up.Store(true)
	r.do("play", "fav 1:"+vid(4))
	start, src := sources(t, r)
	if start != "start=1" || len(src) != 5 {
		t.Fatalf("%s %v", start, src)
	}
	for i, s := range src { // songs 5, 4, 3, 2, 1
		if card := strings.HasPrefix(s, r.card+"/"); card != (i%2 == 0) {
			t.Errorf("song %d plays from %s", 5-i, s)
		}
	}
	if p := r.do("favs"); !strings.HasPrefix(p.Rows[2].Subtitle, "Downloaded · ") || strings.HasPrefix(p.Rows[3].Subtitle, "Downloaded") {
		t.Errorf("marks %+v", p.Rows)
	}
}

// Downloads asked for without Wi-Fi wait for it, however long, and nothing counts as failed; the
// song's small picture is kept for its row.
func TestDownloadsWaitForWifi(t *testing.T) {
	r, up := offlineRig(t)
	ffmpegPath = "/nonexistent"
	defer func() { ffmpegPath = "/usr/bin/ffmpeg" }()
	if rep := r.do("dlone", "fav 1:"+vid(4)); rep.Message != "Downloads once there is Wi-Fi" {
		t.Fatalf("%+v", rep)
	}
	over := make(chan struct{})
	go func() { r.d.dl.run(r.d.stop); close(over) }()
	defer func() { close(r.d.stop); <-over }()
	time.Sleep(200 * time.Millisecond)
	r.d.dl.mu.Lock()
	q, f, tries := len(r.d.dl.st.Queue), len(r.d.dl.st.Failed), r.d.dl.st.Queue[0].Tries
	r.d.dl.mu.Unlock()
	if q != 1 || f != 0 || tries != 0 || !strings.HasPrefix(r.d.dl.summary(), "Waiting for Wi-Fi") {
		t.Fatalf("queue %d, failed %d, tries %d, %q", q, f, tries, r.d.dl.summary())
	}
	if b, _ := os.ReadFile(filepath.Join(r.tmp, "q2-youtube.state")); strings.Contains(string(b), "hold=1") {
		t.Errorf("kept awake while waiting: %q", b)
	}
	up.Store(true)
	wait(t, "the download", func() bool { return r.d.dl.has(vid(4)) })
	if !exists(r.d.thumbFile(vid(4))) {
		t.Error("no picture kept")
	}
	up.Store(false)
	p := r.do("saved")
	if p.Rows[1].Title != "Song E" || !exists(filepath.Join(r.d.art.dir(), artKey("play", p.Rows[1].Context)+".jpg")) {
		t.Errorf("newest first, with its picture: %+v", p.Rows[1])
	}
}

func TestOfflineKeepsCookies(t *testing.T) {
	r, _ := offlineRig(t)
	p := filepath.Join(r.dir, "cookies.txt")
	os.WriteFile(p, []byte("SAPISID=abc; SID=z"), 0o644)
	r.do("menu")
	if !exists(p) {
		t.Error("cookies.txt deleted before YouTube could be asked")
	}
}
