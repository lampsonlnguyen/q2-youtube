package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestBluetoothWatch(t *testing.T) {
	var b btWatch
	at, sent := time.Unix(1000, 0), uint32(0xffff0000) // about to wrap
	look := func(linked bool, bytes uint32, song string, sec int) string {
		at, sent = at.Add(7*time.Second), sent+bytes
		return b.check(at, linked, sent, true, song, sec)
	}
	for i, c := range []struct {
		linked bool
		bytes  uint32
		song   string
		sec    int
		want   string
	}{
		{true, 0, "7 1", 0, "linked"},
		{true, 240_000, "7 1", 5, ""}, // music
		{true, 300, "7 1", 10, "no sound leaves"},
		{true, 300, "7 1", 15, ""}, // said once, and once more later
		{true, 300, "7 1", 20, ""},
		{true, 300, "7 1", 25, "still no sound"},
		{true, 300, "7 1", 30, ""},
		{true, 0, "7 2", 0, ""}, // another song, still silent
		{true, 300, "7 2", 5, ""},
		{true, 240_000, "7 2", 10, "leaves again"},
		{true, 0, "", 0, ""}, // paused
		{true, 0, "7 2", 10, ""},
		{true, 240_000, "7 2", 15, ""},
		{false, 0, "7 2", 20, "link went"},
		{false, 0, "7 2", 25, ""}, // on the jack
	} {
		if got := look(c.linked, c.bytes, c.song, c.sec); c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Fatalf("look %d: %q, want %q", i, got, c.want)
		}
	}
}

// With Bluetooth headphones nothing comes at full speed, not even a start or a seek.
func TestBluetoothPacing(t *testing.T) {
	d := &daemon{}
	const kbps256 = 256_000
	if w := d.pacing(32_000, kbps256, true); w != 0 {
		t.Errorf("on the jack a start waits %v", w)
	}
	if w := d.pacing(32_000, kbps256, false); w != time.Second/4 {
		t.Errorf("on the jack, ahead: %v", w)
	}
	d.linked.Store(true)
	if w := d.pacing(32_000, kbps256, true); w != time.Second/8 {
		t.Errorf("with headphones a start: %v", w)
	}
	if w := d.pacing(32_000, kbps256, false); w != time.Second/2 {
		t.Errorf("with headphones, ahead: %v", w)
	}
}

// A song's first bytes are held back too with the headphones linked, and never on the jack.
func TestBluetoothStart(t *testing.T) {
	r := newRig(t, "urls")
	r.signIn()
	badTube(t, r, func(http.ResponseWriter, *http.Request, int) bool { return false })
	gentle.Store(4)
	start := func(n int) time.Duration {
		began := time.Now()
		if _, err := r.d.heads.get(context.Background(), vid(n), "m4a", true); err != nil {
			t.Fatal(err)
		}
		return time.Since(began)
	}
	start(6) // the first song also signs the player in
	jack := start(7)
	r.d.linked.Store(true)
	if linked := start(8); linked < jack+250*time.Millisecond || linked > jack+2*time.Second {
		t.Errorf("a start took %v with headphones, %v on the jack", linked, jack)
	}
}
