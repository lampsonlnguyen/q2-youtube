package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"q2-youtube/internal/yt"
)

// The relay, on the Q2's loopback only. Stock's Tidal player opens a URL queue's songs itself
// (hciplayer, through its ffmpeg) and the cover thread fetches covers with curl; neither can send
// the headers googlevideo wants or keep up with a stream URL that expires after six hours. So the
// queue names the relay, which resolves the song when it is asked (and again when YouTube refuses
// a URL), and fetches it in ranges, which googlevideo serves at full speed. They are read ahead of
// the player into memory (ahead.go), never at its pace: it reads no faster than it plays, and
// googlevideo drops a connection held open at that pace, which ended songs partway.
//
//	GET or HEAD /s/<videoId>.m4a   AAC in MP4, with HTTP ranges for seeking
//	GET or HEAD /s/<videoId>.webm  Opus in WebM
//	GET or HEAD /s/<videoId>.aac   AAC as ADTS through the Q2's ffmpeg (Compatibility Mode, no seeking)
//	GET /c/<videoId>               the song's cover

const (
	chunk      = 512 << 10 // a download's range
	firstRange = 128 << 10 // a song's first range: small, so it starts soon
	songRange  = 256 << 10 // the next ones: 16 s of 128 kbps
)

var (
	retryPause = time.Second      // before a failed range is tried again, longer each time (4 at most)
	outageMax  = 30 * time.Second // how long a range is tried while the network fails
	stallAfter = 8 * time.Second  // a connection that gives nothing for this long is dropped for a new one
)

// answerWait is how long the first tries wait for a range's first bytes, stallAfter the next ones.
// The Q2's player ends itself, and the music with it, when it waits 6 s for bytes (its own
// watchdog), and after a seek it has none left: so a connection that went dead unnoticed (Wi-Fi
// asleep, the radio with the headphones) must be found out and replaced well before that. The
// waits grow, so a Wi-Fi that is only slow gets its answer in the end.
var answerWait = []time.Duration{2 * time.Second, 5 * time.Second}

const refusals = 4 // how often a range is tried when YouTube refuses the stream's URL

// errChanged is a refused stream whose new URL is of another file (128 kbps for 256): the rest of
// it doesn't fit what the player already has.
var errChanged = errors.New("YouTube changed the stream midway")

// fetchRange hands bytes [pos, end] of id's stream to emit as they come and says how many came: only
// the first part of them when the connection drops or stalls midway (the caller goes on from there). A failed range is tried again for
// outageMax; a refused URL (403, 410) is resolved again, into st, up to refusals times: YouTube now
// and then refuses a good one.
func (d *daemon) fetchRange(ctx context.Context, st *yt.Stream, size int64, id, format string, pos, end int64, emit func([]byte)) (int64, error) {
	c, streams := d.yt()
	began, refused := time.Now(), 0
	for try := 1; ; try++ {
		var n int64
		cctx, cancel := context.WithCancel(ctx)
		wait := stallAfter
		if try <= len(answerWait) {
			wait = min(wait, answerWait[try-1])
		}
		var late atomic.Bool
		first := time.AfterFunc(wait, func() { late.Store(true); cancel() })
		res, err := c.Fetch(cctx, *st, pos, end)
		if err == nil {
			if res.StatusCode != http.StatusPartialContent && pos > 0 {
				err = errors.New("the stream started over") // the whole file, not the range
			} else {
				n, err = readBody(io.LimitReader(res.Body, end-pos+1), cancel, func(p []byte) { first.Stop(); emit(p) })
			}
			if err != nil {
				cancel() // before Close, which may read on
			}
			res.Body.Close()
			if n > 0 {
				cancel()
				if err != nil && ctx.Err() == nil {
					log.Printf("relay %s: dropped at %d, going on: %v", id, pos+n, err)
				}
				return n, nil
			}
			if err == nil {
				err = errors.New("the stream gave nothing")
			}
		}
		first.Stop()
		cancel()
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if late.Load() {
			log.Printf("relay %s at %d: no answer in %v, trying a new connection", id, pos, wait)
			c.HTTP.CloseIdleConnections() // as old as that one, and likely as dead
			if time.Since(began) > outageMax {
				return 0, errStalled
			}
			continue // it waited enough
		}
		var ae *yt.APIError
		if errors.As(err, &ae) && (ae.HTTP == 403 || ae.HTTP == 410) {
			if refused++; refused >= refusals {
				return 0, err
			}
			log.Printf("relay %s at %d: %v (%s, itag %d), asking for a new URL", id, pos, err, st.Client, st.Itag)
			streams.Forget(id)
			next, rerr := streams.Get(ctx, id, format)
			switch {
			case rerr != nil:
				err = rerr
			case next.Itag != st.Itag || next.Size > 0 && next.Size != size:
				err = errChanged
			default:
				*st = next
				if refused == 1 {
					continue // the usual case, a URL that expired: no pause
				}
			}
		}
		pause := time.Duration(min(try, 4)) * retryPause
		if time.Since(began)+pause > outageMax {
			return 0, err
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(pause):
		}
	}
}

var errStalled = errors.New("the connection stalled")

// readBody hands body to emit piece by piece, and calls hangUp when none comes for stallAfter.
func readBody(body io.Reader, hangUp func(), emit func([]byte)) (n int64, err error) {
	var stalled atomic.Bool
	t := time.AfterFunc(stallAfter, func() { stalled.Store(true); hangUp() })
	defer t.Stop()
	piece := make([]byte, 16<<10)
	for {
		k, err := body.Read(piece)
		t.Stop()
		if k > 0 {
			n += int64(k)
			emit(piece[:k])
		}
		if err == io.EOF {
			return n, nil
		}
		if stalled.Load() {
			return n, errStalled
		}
		if err != nil {
			return n, err
		}
		t.Reset(stallAfter)
	}
}

func (d *daemon) startRelay() *http.Server {
	ln, err := net.Listen("tcp4", relayAddr)
	if err != nil {
		log.Printf("relay: %v", err)
		return nil
	}
	srv := &http.Server{Handler: http.HandlerFunc(d.serveRelay), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	return srv
}

func (d *daemon) serveRelay(w http.ResponseWriter, r *http.Request) {
	kind, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	id, ext, _ := strings.Cut(name, ".")
	if r.Method != "GET" && r.Method != "HEAD" || !yt.ValidID(id) {
		http.NotFound(w, r)
		return
	}
	switch {
	case kind == "c":
		d.serveCover(w, r, id)
	case kind == "s" && (ext == "m4a" || ext == "webm"):
		format := "m4a"
		if ext == "webm" {
			format = "opus"
		}
		d.serveSong(w, r, id, format)
	case kind == "s" && ext == "aac":
		d.serveADTS(w, r, id)
	default:
		http.NotFound(w, r)
	}
}

// byteRange reads a Range header "bytes=a-b", "bytes=a-" or "bytes=-n" against size.
func byteRange(h string, size int64) (start, end int64, ok bool) {
	spec, found := strings.CutPrefix(h, "bytes=")
	if !found || strings.Contains(spec, ",") {
		return 0, 0, false
	}
	a, b, _ := strings.Cut(strings.TrimSpace(spec), "-")
	switch {
	case a == "" && b != "":
		n, err := strconv.ParseInt(b, 10, 64)
		if err != nil || n <= 0 {
			return 0, 0, false
		}
		return max(0, size-n), size - 1, size > 0
	case a != "":
		s, err := strconv.ParseInt(a, 10, 64)
		if err != nil || s < 0 || s >= size {
			return 0, 0, false
		}
		e := size - 1
		if b != "" {
			if e, err = strconv.ParseInt(b, 10, 64); err != nil || e < s {
				return 0, 0, false
			}
			e = min(e, size-1)
		}
		return s, e, true
	}
	return 0, 0, false
}

// streamSize is the stream's length, asking googlevideo for its first byte when the player API
// didn't say.
func (d *daemon) streamSize(ctx context.Context, c *yt.Client, st yt.Stream) (int64, error) {
	if st.Size > 0 {
		return st.Size, nil
	}
	res, err := c.Fetch(ctx, st, 0, 0)
	if err != nil {
		return 0, err
	}
	res.Body.Close()
	cr := res.Header.Get("Content-Range") // bytes 0-0/123456
	if i := strings.LastIndexByte(cr, '/'); i >= 0 {
		if n, err := strconv.ParseInt(cr[i+1:], 10, 64); err == nil {
			return n, nil
		}
	}
	return 0, errors.New("no stream length")
}

func (d *daemon) serveSong(w http.ResponseWriter, r *http.Request, id, format string) {
	d.touch()
	d.serving.Add(1)
	defer func() { d.serving.Add(-1); d.touch() }()
	ctx := r.Context()
	d.q.asked(id)
	h, err := d.heads.get(ctx, id, format, true) // heads.go: mostly ready since the song before
	if err != nil {
		d.setProblem(id, err)
		http.Error(w, "unavailable", http.StatusBadGateway)
		return
	}
	st, size, ranged := h.st, h.size, r.Header.Get("Range")
	start, end := int64(0), size-1
	status := http.StatusOK
	if h := ranged; h != "" {
		var ok bool
		if start, end, ok = byteRange(h, size); !ok {
			w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(size, 10))
			http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		status = http.StatusPartialContent
		w.Header().Set("Content-Range", "bytes "+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(end, 10)+"/"+strconv.FormatInt(size, 10))
	}
	mime, _, _ := strings.Cut(st.Mime, ";")
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	w.WriteHeader(status)
	if r.Method == "HEAD" {
		return
	}
	d.quality.note(id, st, size)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var have []byte
	if start < int64(len(h.data)) {
		have = h.data[start:min(int64(len(h.data)), end+1)]
	}
	a := newAhead(have)
	d.ahead.Store(a.size())
	d.whole.Store(false)
	d.asked.Store(time.Now().UnixMilli())
	asked, waiting := time.Now(), start > 0
	defer func() {
		if waiting { // hung up with nothing: the player gave up, or another seek
			d.cardLog("seek: song %s, to %d%%: hung up after %.1f s with nothing", id, start*100/size, time.Since(asked).Seconds())
		}
	}()
	go d.readAhead(ctx, a, st, size, id, format, start+int64(len(have)), end)
	for {
		p, err := a.take(ctx)
		if err == io.EOF || ctx.Err() != nil {
			return
		}
		if err != nil {
			panic(http.ErrAbortHandler) // a short answer: the player can tell it from the song's end
		}
		if waiting {
			d.cardLog("seek: song %s, to %d%%: first bytes after %.1f s", id, start*100/size, time.Since(asked).Seconds())
		}
		waiting = false
		d.ahead.Store(a.size())
		if _, err := w.Write(p); err != nil {
			return // the player hung up: a seek, the next song
		}
		d.given.Add(int64(len(p)))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
}

// ffmpegPath is the Q2's ffmpeg (Q2 Pod's FFmpeg 4.2.11).
var ffmpegPath = "/usr/bin/ffmpeg"

func haveFFmpeg() bool { _, err := os.Stat(ffmpegPath); return err == nil }

// serveADTS is the song's AAC repackaged as ADTS by the Q2's ffmpeg: a plain stream any player
// takes, for a firmware whose player won't open YouTube's fragmented MP4.
func (d *daemon) serveADTS(w http.ResponseWriter, r *http.Request, id string) {
	if !haveFFmpeg() {
		http.Error(w, "no ffmpeg", http.StatusNotImplemented)
		return
	}
	w.Header().Set("Content-Type", "audio/aac")
	if r.Method == "HEAD" {
		w.WriteHeader(http.StatusOK)
		return
	}
	cmd := exec.CommandContext(r.Context(), ffmpegPath, "-nostdin", "-loglevel", "error",
		"-i", "http://"+relayAddr+"/s/"+id+".m4a", "-vn", "-c:a", "copy", "-f", "adts", "pipe:1")
	cmd.Stdout = w
	var stderr strings.Builder
	cmd.Stderr = &stderr
	w.WriteHeader(http.StatusOK)
	if err := cmd.Run(); err != nil && r.Context().Err() == nil {
		log.Printf("relay %s adts: %v %s", id, err, strings.TrimSpace(stderr.String()))
	}
}

// serveCover is the song's cover for Now Playing, square.
func (d *daemon) serveCover(w http.ResponseWriter, r *http.Request, id string) {
	b, err := d.art.cover(r.Context(), id, d.q.thumb(id))
	if err != nil {
		http.Error(w, "unavailable", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	if r.Method == "GET" {
		w.Write(b)
	}
}
