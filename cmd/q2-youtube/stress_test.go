//go:build stress

// Stress tests: go test -tags stress -run Stress -v ./cmd/q2-youtube
// They drive the relay and the queue against a fake YouTube that misbehaves at random.
package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var want [32]byte

func init() {
	b := make([]byte, songSize)
	for i := range b {
		b[i] = songByte(int64(i))
	}
	want = sha256.Sum256(b)
}

type faults struct{ abort, e503, e403, slow, ok atomic.Int64 }

// flaky makes a share of googlevideo's answers fail: a body cut off midway, a 503, a 403 (an expired
// link) or a slow start.
func flaky(t *testing.T, rate float64) *faults {
	f := &faults{}
	var mu sync.Mutex
	rnd := rand.New(rand.NewSource(1))
	fault(t, func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		x := rnd.Float64() / rate
		mu.Unlock()
		switch {
		case x < 0.45:
			f.abort.Add(1)
			w.Header().Set("Content-Range", "bytes 0-1/2")
			w.WriteHeader(206)
			w.Write(make([]byte, 1000)) // wrong bytes, then the cut: must never reach the player
			panic(http.ErrAbortHandler)
		case x < 0.7:
			f.e503.Add(1)
			w.WriteHeader(503)
		case x < 0.85:
			f.e403.Add(1)
			w.WriteHeader(403)
		case x < 1:
			f.slow.Add(1)
			time.Sleep(150 * time.Millisecond)
			return false
		default:
			f.ok.Add(1)
			return false
		}
		return true
	})
	return f
}

func (f *faults) String() string {
	return fmt.Sprintf("cut %d, 503 %d, 403 %d, slow %d, clean %d", f.abort.Load(), f.e503.Load(), f.e403.Load(), f.slow.Load(), f.ok.Load())
}

// heap samples the Go heap while a test runs; its peak in MB.
func heap(stop chan struct{}) *atomic.Uint64 {
	var peak atomic.Uint64
	go func() {
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			runtime.ReadMemStats(&m)
			if m.HeapInuse > peak.Load() {
				peak.Store(m.HeapInuse)
			}
		}
	}()
	return &peak
}

// play reads a whole song as the player would, in small reads; whether every byte was right.
func play(url string) (bool, error) {
	res, err := http.Get(url)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	h := sha256.New()
	if _, err := io.CopyBuffer(h, res.Body, make([]byte, 16<<10)); err != nil {
		return false, err
	}
	var got [32]byte
	copy(got[:], h.Sum(nil))
	return got == want, nil
}

func TestStressListening(t *testing.T) {
	retryPause, outageMax = 20*time.Millisecond, 600*time.Millisecond
	defer func() { retryPause, outageMax = time.Second, 30*time.Second }()
	r := newRig(t, "urls")
	f := flaky(t, 0.15)
	base := relayOf(t, r)
	stop := make(chan struct{})
	peak := heap(stop)
	const songs = 300
	var good, corrupt, failed atomic.Int32
	start := time.Now()
	var wg sync.WaitGroup
	sem := make(chan struct{}, 2) // the song playing and the next one fetched ahead
	for n := 0; n < songs; n++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(n int) {
			defer wg.Done()
			defer func() { <-sem }()
			ok, err := play(fmt.Sprintf("%s/s/%s.m4a", base, vid(n)))
			switch {
			case err != nil:
				failed.Add(1)
				t.Logf("song %d: %v", n, err)
			case !ok:
				corrupt.Add(1)
			default:
				good.Add(1)
			}
		}(n)
	}
	wg.Wait()
	close(stop)
	t.Logf("%d songs (%d MB) in %v: %d whole, %d corrupt, %d cut off", songs, songs*songSize>>20, time.Since(start).Round(time.Millisecond),
		good.Load(), corrupt.Load(), failed.Load())
	t.Logf("googlevideo: %v", f)
	t.Logf("heap peak %.1f MB", float64(peak.Load())/(1<<20))
	if corrupt.Load() > 0 {
		t.Error("wrong bytes reached the player")
	}
	if failed.Load() > songs/100 {
		t.Error("too many songs cut off")
	}
}

func TestStressSkipAndSeek(t *testing.T) {
	retryPause, outageMax = 20*time.Millisecond, 600*time.Millisecond
	defer func() { retryPause, outageMax = time.Second, 30*time.Second }()
	r := newRig(t, "urls")
	f := flaky(t, 0.1)
	base := relayOf(t, r)
	runtime.GC()
	before := runtime.NumGoroutine()
	rnd := rand.New(rand.NewSource(2))
	var bad, errs int
	for i := 0; i < 1500; i++ {
		url := fmt.Sprintf("%s/s/%s.m4a", base, vid(rnd.Intn(40)))
		req, _ := http.NewRequest("GET", url, nil)
		var s, e int64 = 0, songSize - 1
		switch rnd.Intn(4) {
		case 0: // skip: read a bit, hang up
		case 1:
			s = rnd.Int63n(songSize)
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", s))
		case 2:
			s = rnd.Int63n(songSize)
			e = min(songSize-1, s+rnd.Int63n(800_000))
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", s, e))
		case 3:
			n := 1 + rnd.Int63n(100_000)
			s = songSize - n
			req.Header.Set("Range", fmt.Sprintf("bytes=-%d", n))
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			errs++
			continue
		}
		limit := e - s + 1
		if rnd.Intn(2) == 0 {
			limit = min(limit, rnd.Int63n(300_000)) // hung up early
		}
		b, err := io.ReadAll(io.LimitReader(res.Body, limit))
		res.Body.Close()
		if err != nil {
			errs++
			t.Logf("request %d (bytes %d-%d): %v", i, s, e, err)
		}
		for j := range b {
			if b[j] != songByte(s+int64(j)) {
				bad++
				break
			}
		}
	}
	time.Sleep(500 * time.Millisecond)
	runtime.GC()
	after := runtime.NumGoroutine()
	t.Logf("1500 skips and seeks: %d with wrong bytes, %d cut off; googlevideo: %v", bad, errs, f)
	t.Logf("goroutines %d before, %d after; songs being served %d", before, after, r.d.serving.Load())
	if bad > 0 {
		t.Error("wrong bytes")
	}
	if r.d.serving.Load() != 0 || after > before+10 {
		t.Error("leak")
	}
}

// TestStressWifiOutage: the Wi-Fi gone for 3 s in the middle of a song.
func TestStressWifiOutage(t *testing.T) {
	for _, outage := range []time.Duration{3 * time.Second, 12 * time.Second, 25 * time.Second, 40 * time.Second} {
		t.Run(outage.String(), func(t *testing.T) { outageTest(t, outage) })
	}
}

func outageTest(t *testing.T, outage time.Duration) {
	r := newRig(t, "urls")
	var down atomic.Bool
	fault(t, func(w http.ResponseWriter, _ *http.Request) bool {
		if down.Load() {
			panic(http.ErrAbortHandler)
		}
		return false
	})
	res, err := http.Get(relayOf(t, r) + "/s/" + vid(1) + ".m4a")
	if err != nil {
		t.Fatal(err)
	}
	// down as soon as the song starts: only its first range is in
	down.Store(true)
	go func() { time.Sleep(outage); down.Store(false) }()
	start := time.Now()
	var b bytes.Buffer
	buf := make([]byte, 16<<10)
	var longest time.Duration
	for {
		at := time.Now()
		n, err := res.Body.Read(buf)
		longest = max(longest, time.Since(at))
		b.Write(buf[:n])
		if err != nil {
			break
		}
		time.Sleep(5 * time.Millisecond) // a player reading in time
	}
	ok := sha256.Sum256(b.Bytes()) == want
	t.Logf("%v outage: song whole", outage)
	t.Logf("song whole %v after %v; longest wait for data %v", ok, time.Since(start).Round(time.Millisecond), longest.Round(time.Millisecond))
	if !ok && outage < outageMax {
		t.Error("the song didn't survive")
	}
	if ok && outage > outageMax {
		t.Error("waited past outageMax")
	}
}

// TestStressQueue plays 300 songs through the firmware's queue: chunks, radio, never a gap.
func TestStressQueue(t *testing.T) {
	r := newRig(t, allCaps)
	r.do("play", r.do("search", "x").Rows[2].Context)
	played := map[string]bool{}
	chunks := 0
	for len(played) < 300 {
		seq, _, ids, _ := readQueue(t, r.tmp)
		chunks++
		for n, id := range ids {
			played[id] = true
			r.now(seq, n, "playing", 1, 180)
			r.now(seq, n, "playing", 170, 180)
		}
		// the radio adds more while the chunk's last songs play
		wait(t, "radio", func() bool { r.d.q.mu.Lock(); defer r.d.q.mu.Unlock(); return !r.d.q.adding })
		r.now(seq, len(ids)-1, "stopped", 178, 180)
		r.d.q.mu.Lock()
		r.d.q.ended = time.Now().Add(-2 * time.Second)
		r.d.q.mu.Unlock()
		r.d.q.tick()
		if s, _, _, _ := readQueue(t, r.tmp); s == seq {
			t.Fatalf("music stopped after %d songs", len(played))
		}
	}
	t.Logf("%d songs in %d queue chunks, history %d, radio asked %d times", len(played), chunks, len(r.d.store.history()), radioAsked.Load())
	if b, _ := os.ReadFile(filepath.Join(r.dir, "userdata", "history.json")); len(b) > 200_000 {
		t.Errorf("history file %d bytes", len(b))
	}
}
