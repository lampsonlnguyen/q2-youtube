package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"q2-youtube/internal/yt"
)

// badTube puts a googlevideo that misbehaves in front of the rig's fake YouTube: fault answers a
// /video/ request itself (true) or leaves it to the fake.
func badTube(t *testing.T, r *rig, fault func(w http.ResponseWriter, req *http.Request, n int) bool) *httptest.Server {
	back, _ := url.Parse(r.d.apiBase)
	var mu sync.Mutex
	n := 0
	front := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasPrefix(req.URL.Path, "/video/") {
			mu.Lock()
			n++
			k := n
			mu.Unlock()
			if fault(w, req, k) {
				return
			}
		}
		out, _ := http.NewRequest(req.Method, back.String()+req.URL.RequestURI(), req.Body)
		out.Header = req.Header.Clone()
		res, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			w.WriteHeader(502)
			return
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		// the streams' URLs come through here too
		if !strings.HasPrefix(req.URL.Path, "/video/") {
			b = []byte(strings.ReplaceAll(string(b), back.String(), "http://"+req.Host))
		}
		for k, v := range res.Header {
			if k != "Content-Length" {
				w.Header()[k] = v
			}
		}
		w.WriteHeader(res.StatusCode)
		w.Write(b)
	}))
	front.Config.ConnState = smallWrites
	front.Start()
	t.Cleanup(front.Close)
	r.d.apiBase = front.URL
	r.d.http = smallReads()
	r.d.rebuildClient()
	old, oldGentle := retryPause, gentle.Load()
	retryPause = time.Millisecond
	gentle.Store(1000) // the tests' player takes a song in seconds
	t.Cleanup(func() { retryPause = old; gentle.Store(oldGentle) })
	relay := httptest.NewUnstartedServer(http.HandlerFunc(r.d.serveRelay))
	relay.Config.ConnState = smallWrites
	relay.Start()
	t.Cleanup(relay.Close)
	return relay
}

// Small socket buffers, so the pace of who reads reaches who writes, as with the Q2's little memory.
// Not smaller: with 16 KB, less than one packet of the loopback (64 KB), Linux 7.0 on GitHub's machines
// carries only some 150 KB/s, and tests that count on a quick network fail.
const testBuffer = 32 << 10

func smallWrites(c net.Conn, st http.ConnState) {
	if st == http.StateNew {
		c.(*net.TCPConn).SetWriteBuffer(testBuffer)
	}
}

func smallReads() *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err == nil {
			c.(*net.TCPConn).SetReadBuffer(testBuffer)
		}
		return c, err
	}}}
}

func askedRange(req *http.Request) (s, e int64) {
	a, b, _ := strings.Cut(strings.TrimPrefix(req.Header.Get("Range"), "bytes="), "-")
	s, _ = strconv.ParseInt(a, 10, 64)
	e, _ = strconv.ParseInt(b, 10, 64)
	return s, min(e, songSize-1)
}

// part answers with the range's headers but only its first n bytes, then hangs up.
func part(w http.ResponseWriter, req *http.Request, n int64) {
	s, e := askedRange(req)
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", s, e, songSize))
	w.Header().Set("Content-Length", strconv.FormatInt(e-s+1, 10))
	w.WriteHeader(206)
	buf := make([]byte, min(n, e-s+1))
	for i := range buf {
		buf[i] = songByte(s + int64(i))
	}
	w.Write(buf)
	w.(http.Flusher).Flush()
	panic(http.ErrAbortHandler)
}

func wholeSong(t *testing.T, body io.Reader) {
	t.Helper()
	b, err := io.ReadAll(body)
	if err != nil || len(b) != songSize {
		t.Fatalf("the song stopped at %d of %d bytes: %v", len(b), songSize, err)
	}
	for i := range b {
		if b[i] != songByte(int64(i)) {
			t.Fatalf("byte %d wrong", i)
		}
	}
}

// googlevideo dropping a connection midway must not end the song.
func TestRelayDroppedConnection(t *testing.T) {
	r := newRig(t, "urls")
	r.signIn()
	relay := badTube(t, r, func(w http.ResponseWriter, req *http.Request, n int) bool {
		if n%2 == 0 {
			part(w, req, 100_000)
		}
		return false
	})
	res, err := http.Get(relay.URL + "/s/" + vid(7) + ".m4a")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	wholeSong(t, res.Body)
}

// The Q2's player reads no faster than it plays, so a relay that passes googlevideo's bytes
// straight on holds its connection open for the whole range, and googlevideo cuts it.
func TestRelaySlowPlayerCut(t *testing.T) {
	r := newRig(t, "urls")
	r.signIn()
	relay := badTube(t, r, func(w http.ResponseWriter, req *http.Request, n int) bool {
		s, e := askedRange(req)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", s, e, songSize))
		w.Header().Set("Content-Length", strconv.FormatInt(e-s+1, 10))
		w.WriteHeader(206)
		http.NewResponseController(w).SetWriteDeadline(time.Now().Add(300 * time.Millisecond))
		buf := make([]byte, 16<<10)
		for s <= e {
			k := min(int64(len(buf)), e-s+1)
			for i := range buf[:k] {
				buf[i] = songByte(s + int64(i))
			}
			if _, err := w.Write(buf[:k]); err != nil {
				panic(http.ErrAbortHandler)
			}
			s += k
		}
		return true
	})
	res, err := smallReads().Get(relay.URL + "/s/" + vid(7) + ".m4a")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	wholeSong(t, &slowReader{r: res.Body})
}

type slowReader struct {
	r    io.Reader
	read int
}

func (s *slowReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if s.read += n; s.read > 100_000 {
		s.read = 0
		time.Sleep(80 * time.Millisecond)
	}
	return n, err
}

// YouTube refuses good URLs now and then: more than one refusal in a song must not end it.
func TestRelayRefusedTwice(t *testing.T) {
	r := newRig(t, "urls")
	r.signIn()
	relay := badTube(t, r, func(w http.ResponseWriter, req *http.Request, n int) bool {
		if n == 2 || n == 3 || n == 5 {
			w.WriteHeader(403)
			return true
		}
		return false
	})
	res, err := http.Get(relay.URL + "/s/" + vid(7) + ".m4a")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	wholeSong(t, res.Body)
}

// A song that can't go on ends as a failure, not as a whole song, and the card's log says why.
func TestRelayGivesUp(t *testing.T) {
	r := newRig(t, "urls")
	r.signIn()
	relay := badTube(t, r, func(w http.ResponseWriter, req *http.Request, n int) bool {
		if n > 1 {
			w.WriteHeader(403)
			return true
		}
		return false
	})
	res, err := http.Get(relay.URL + "/s/" + vid(7) + ".m4a")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if n, err := io.Copy(io.Discard, res.Body); err == nil {
		t.Fatalf("%d bytes and no error", n)
	}
	b, _ := os.ReadFile(r.d.path("log.txt"))
	if s := string(b); !strings.Contains(s, vid(7)) || !strings.Contains(s, "403") || strings.Contains(s, "http://") {
		t.Fatalf("log.txt: %q", s)
	}
}

// slowly answers with the whole range at 16 KB every pause.
func slowly(w http.ResponseWriter, req *http.Request, pause time.Duration) {
	s, e := askedRange(req)
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", s, e, songSize))
	w.Header().Set("Content-Length", strconv.FormatInt(e-s+1, 10))
	w.WriteHeader(206)
	buf := make([]byte, 16<<10)
	for s <= e {
		k := min(int64(len(buf)), e-s+1)
		for i := range buf[:k] {
			buf[i] = songByte(s + int64(i))
		}
		if _, err := w.Write(buf[:k]); err != nil {
			panic(http.ErrAbortHandler)
		}
		w.(http.Flusher).Flush()
		s += k
		time.Sleep(pause)
	}
}

// gapReader keeps the longest wait for the song's next bytes.
type gapReader struct {
	r    io.Reader
	last time.Time
	max  time.Duration
}

func (g *gapReader) Read(p []byte) (int, error) {
	began := time.Now()
	n, err := g.r.Read(p)
	g.max = max(g.max, time.Since(began))
	return n, err
}

// Wi-Fi gets slow while the Q2's one radio also carries Bluetooth headphones. Bytes that have come
// must reach the player, not wait for the rest of their range.
func TestRelaySlowWiFi(t *testing.T) {
	r := newRig(t, "urls")
	r.signIn()
	relay := badTube(t, r, func(w http.ResponseWriter, req *http.Request, n int) bool {
		slowly(w, req, 25*time.Millisecond) // a 512 KB range in 0.8 s
		return true
	})
	res, err := smallReads().Get(relay.URL + "/s/" + vid(7) + ".m4a")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	g := &gapReader{r: res.Body}
	wholeSong(t, g)
	if g.max > 400*time.Millisecond {
		t.Fatalf("the player waited %v for bytes the relay had", g.max)
	}
}

// A connection that stops giving bytes without closing must not stop the song.
func TestRelayStalledConnection(t *testing.T) {
	old := stallAfter
	stallAfter = time.Second
	t.Cleanup(func() { stallAfter = old })
	r := newRig(t, "urls")
	r.signIn()
	relay := badTube(t, r, func(w http.ResponseWriter, req *http.Request, n int) bool {
		if n != 3 {
			return false
		}
		s, e := askedRange(req)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", s, e, songSize))
		w.Header().Set("Content-Length", strconv.FormatInt(e-s+1, 10))
		w.WriteHeader(206)
		w.Write([]byte{songByte(s), songByte(s + 1)})
		w.(http.Flusher).Flush()
		<-req.Context().Done()
		return true
	})
	c := &http.Client{Timeout: 15 * time.Second}
	res, err := c.Get(relay.URL + "/s/" + vid(7) + ".m4a")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	wholeSong(t, res.Body)
}

// The relay keeps ahead of the player, so Wi-Fi that goes quiet for a while isn't heard.
func TestRelayReadsAhead(t *testing.T) {
	r := newRig(t, "urls")
	r.signIn()
	relay := badTube(t, r, func(w http.ResponseWriter, req *http.Request, n int) bool {
		if n == 5 {
			time.Sleep(700 * time.Millisecond)
		}
		return false
	})
	res, err := smallReads().Get(relay.URL + "/s/" + vid(7) + ".m4a")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	g := &gapReader{r: res.Body}
	wholeSong(t, &slowReader{r: g})
	if g.max > 300*time.Millisecond {
		t.Fatalf("the player waited %v", g.max)
	}
}

// Past its first seconds a song comes at a gentle pace, not in bursts of a whole range.
func TestRelayGentle(t *testing.T) {
	r := newRig(t, "urls")
	a := newAhead(make([]byte, aheadLow))
	began := time.Now()
	badTube(t, r, func(http.ResponseWriter, *http.Request, int) bool { return false })
	gentle.Store(4)
	st := yt.Stream{URL: r.d.apiBase + "/video/" + vid(7) + "?itag=140", Itag: 140, Bitrate: 1_000_000}
	r.d.readAhead(context.Background(), a, st, songSize, vid(7), "m4a", 0, 250_000-1) // 500 KB/s
	if d := time.Since(began); a.err != io.EOF || d < 400*time.Millisecond || d > 3*time.Second {
		t.Fatalf("250 KB in %v: %v", d, a.err)
	}
}
