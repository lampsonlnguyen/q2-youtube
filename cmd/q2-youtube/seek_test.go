package main

import (
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// playerDies is how long the Q2's player may wait for bytes: its command thread ends it once its
// main loop hasn't passed for 6 s (q2-pod's docs/internals.md, "hciplayer's loops").
const playerDies = 6 * time.Second

// seekTo asks for the song from a byte on, as the player does after the progress bar is moved, and
// says how long its first bytes took.
func seekTo(t *testing.T, relay, id string, from int64) (io.ReadCloser, time.Duration) {
	t.Helper()
	req, _ := http.NewRequest("GET", relay+"/s/"+id+".m4a", nil)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-", from))
	req.Header.Set("Connection", "close")
	began := time.Now()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 206 {
		t.Fatalf("status %d", res.StatusCode)
	}
	b := make([]byte, 4096)
	if _, err := io.ReadFull(res.Body, b); err != nil {
		t.Fatal(err)
	}
	took := time.Since(began)
	for i := range b {
		if b[i] != songByte(from+int64(i)) {
			t.Fatalf("byte %d after a seek to %d is wrong", i, from)
		}
	}
	return res.Body, took
}

// A connection that went dead without a word (Wi-Fi asleep, the radio with the headphones) answers
// nothing, not even headers. A seek over it must still get its bytes before the player gives up.
func TestSeekDeadConnection(t *testing.T) {
	r := newRig(t, "urls")
	r.signIn()
	var dead atomic.Bool
	relay := badTube(t, r, func(w http.ResponseWriter, req *http.Request, n int) bool {
		if dead.CompareAndSwap(true, false) {
			<-req.Context().Done()
			return true
		}
		return false
	})
	res, err := http.Get(relay.URL + "/s/" + vid(7) + ".m4a")
	if err != nil {
		t.Fatal(err)
	}
	io.ReadFull(res.Body, make([]byte, 100_000))
	res.Body.Close()
	time.Sleep(200 * time.Millisecond)
	dead.Store(true)
	body, took := seekTo(t, relay.URL, vid(7), 2_700_000)
	body.Close()
	if took >= playerDies-time.Second {
		t.Fatalf("the seek's first bytes took %v", took)
	}
}

// What the relay already had of the song isn't asked of YouTube again: a seek back, or a little ahead.
func TestSeekWithinWhatCame(t *testing.T) {
	r := newRig(t, "urls")
	r.signIn()
	var asked atomic.Int32
	var gone atomic.Bool
	relay := badTube(t, r, func(w http.ResponseWriter, req *http.Request, n int) bool {
		if gone.Load() {
			asked.Add(1)
			<-req.Context().Done()
			return true
		}
		return false
	})
	res, err := http.Get(relay.URL + "/s/" + vid(7) + ".m4a")
	if err != nil {
		t.Fatal(err)
	}
	io.ReadFull(res.Body, make([]byte, 700_000))
	time.Sleep(500 * time.Millisecond) // it reads ahead
	gone.Store(true)
	res.Body.Close()
	// how far it got is the kernel's buffers' doing: the ends and the middle of what is still kept
	r.d.heard.mu.Lock()
	kept := r.d.heard.pieces
	last := kept[len(kept)-1]
	lo, hi := kept[0].off, last.off+int64(len(last.data))
	r.d.heard.mu.Unlock()
	if hi-lo < 900_000 {
		t.Fatalf("only %d to %d is kept", lo, hi)
	}
	for _, at := range []int64{lo + 1, hi - 5000, (lo + hi) / 2} {
		body, took := seekTo(t, relay.URL, vid(7), at)
		body.Close()
		if took > 500*time.Millisecond {
			t.Fatalf("a seek to %d took %v", at, took)
		}
	}
}

// Seeks one after another, each before the last one's bytes are read, leave the song right and whole.
func TestSeekManyTimes(t *testing.T) {
	r := newRig(t, "urls")
	r.signIn()
	relay := badTube(t, r, func(http.ResponseWriter, *http.Request, int) bool { return false })
	for _, at := range []int64{2_000_000, 10, 1_000_003, 2_900_000, 512 << 10, 77_777, 2_000_001, 1_500_000} {
		body, _ := seekTo(t, relay.URL, vid(7), at)
		if at != 77_777 {
			body.Close()
			continue
		}
		b, err := io.ReadAll(body)
		body.Close()
		if err != nil || int64(len(b)) != songSize-at-4096 {
			t.Fatalf("%d bytes after a seek to %d: %v", len(b), at, err)
		}
		for i := range b {
			if b[i] != songByte(at+4096+int64(i)) {
				t.Fatalf("byte %d after a seek to %d is wrong", i+4096, at)
			}
		}
	}
}

// Right after a seek the next songs aren't made ready: the song playing has Wi-Fi and the CPU first.
func TestSettleAfterSeek(t *testing.T) {
	r := newRig(t, "urls")
	r.d.serving.Add(1)
	defer r.d.serving.Add(-1)
	stop := make(chan struct{})
	timed := func() time.Duration {
		began := time.Now()
		if !r.d.settle(stop) {
			t.Fatal("stopped")
		}
		return time.Since(began)
	}
	r.d.ahead.Store(aheadMax)
	r.d.asked.Store(time.Now().UnixMilli())
	if d := timed(); d < calm-200*time.Millisecond {
		t.Fatalf("ready after %v", d)
	}
	r.d.ahead.Store(0)
	time.AfterFunc(500*time.Millisecond, func() { r.d.whole.Store(true) })
	if d := timed(); d < 300*time.Millisecond || d > 2*time.Second {
		t.Fatalf("with little in memory: ready after %v", d)
	}
}
