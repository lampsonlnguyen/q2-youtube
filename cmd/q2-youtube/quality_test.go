package main

import (
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The icon and the song's page say what the player got.
func TestQualityShownIsTheOneReceived(t *testing.T) {
	r := newRig(t, "urls now")
	r.signIn()
	relay := badTube(t, r, func(http.ResponseWriter, *http.Request, int) bool { return false })
	r.do("play", "lib 0")
	seq, _, ids, _ := readQueue(t, r.tmp)
	now := func(state string) {
		os.WriteFile(filepath.Join(r.tmp, "q2-youtube.now"), []byte(seq+"\t0\t"+state+"\t1\t200"), 0o644)
		r.d.showQuality()
	}
	shown := func() string {
		b, _ := os.ReadFile(filepath.Join(r.tmp, "q2-youtube.state"))
		return string(b)
	}
	now("playing")
	if strings.Contains(shown(), "bar=") {
		t.Errorf("an icon before anything was received: %q", shown())
	}
	res, err := http.Get(relay.URL + "/s/" + ids[0] + ".m4a")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	now("playing")
	if !strings.Contains(shown(), "bar=128\n") {
		t.Errorf("icon %q, want 128", shown())
	}
	rows := r.do("npsong").Rows
	if last := rows[len(rows)-1]; last.Title != "Received: 128 kbps AAC" || !strings.Contains(last.Subtitle, "on average") {
		t.Errorf("page %+v", last)
	}
	now("stopped")
	if strings.Contains(shown(), "bar=") {
		t.Errorf("an icon after the music stopped: %q", shown())
	}
}

// The firmware takes an icon of 40 x 20 px at most, and beside Wi-Fi, Bluetooth and the battery
// only 27 px are left before the clock (BATT_ROOM).
func TestQualityIcons(t *testing.T) {
	for _, n := range []string{"128", "opus"} {
		f, err := os.Open("../../packaging/bar-" + n + ".png")
		if err != nil {
			t.Fatal(err)
		}
		c, err := png.DecodeConfig(f)
		f.Close()
		if err != nil || c.Width > 27 || c.Height > 20 {
			t.Errorf("%s: %dx%d %v", n, c.Width, c.Height, err)
		}
	}
}
