package main

import (
	"bytes"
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
	"time"

	"q2-youtube/internal/yt"
)

// The relay, on the Q2's loopback only. Stock's Tidal player opens a URL queue's songs itself
// (hciplayer, through its ffmpeg) and the cover thread fetches covers with curl; neither can send
// the headers googlevideo wants or keep up with a stream URL that expires after six hours. So the
// queue names the relay, which resolves the song when it is asked (and again when YouTube refuses
// a URL), and fetches it in ranges, which googlevideo serves at full speed. Each range is read whole
// before it goes to the player: the player reads no faster than it plays, and a connection to
// googlevideo held open that long would be cut.
//
//	GET or HEAD /s/<videoId>.m4a   AAC in MP4, with HTTP ranges for seeking
//	GET or HEAD /s/<videoId>.webm  Opus in WebM
//	GET or HEAD /s/<videoId>.aac   AAC as ADTS through the Q2's ffmpeg (Compatibility Mode, no seeking)
//	GET /c/<videoId>               the song's cover

const (
	firstChunk = 128 << 10 // the first range is small, so a song starts sooner
	chunk      = 512 << 10 // about 30 s of 128 kbps audio
)

// fetchRange reads bytes [pos, end] of id's stream into buf. A refused URL (403, 410) is resolved
// again once, through st; a dropped connection is tried again, with pauses, for outageMax.
func (d *daemon) fetchRange(ctx context.Context, st *yt.Stream, id, format string, pos, end int64, buf *bytes.Buffer) error {
	c, streams := d.yt()
	refused := false
	var down time.Time // when the network first failed this range
	for try := 1; ; try++ {
		buf.Reset()
		res, err := c.Fetch(ctx, *st, pos, end)
		if err == nil {
			_, err = io.Copy(buf, io.LimitReader(res.Body, end-pos+1))
			res.Body.Close()
			if err == nil && buf.Len() == 0 {
				err = errors.New("the stream stalled")
			}
			if err == nil || buf.Len() > 0 { // a part of it is good: the next range goes on from there
				return nil
			}
		}
		var ae *yt.APIError
		if errors.As(err, &ae) && (ae.HTTP == 403 || ae.HTTP == 410) {
			if refused {
				return err
			}
			refused = true
			streams.Forget(id)
			size := st.Size
			if *st, err = streams.Get(ctx, id, format); err != nil {
				return err
			}
			if size > 0 && st.Size > 0 && st.Size != size && pos > 0 {
				return errors.New("YouTube changed the stream")
			}
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if down.IsZero() {
			down = time.Now()
		}
		pause := min(time.Duration(try), 4) * retryPause
		if time.Since(down)+pause > outageMax {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

var (
	retryPause = time.Second
	// A range the network dropped is tried again for this long, the player waiting meanwhile: long
	// enough for a walk back into the Wi-Fi's range.
	outageMax = 30 * time.Second
)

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
	c, streams := d.yt()
	st, err := streams.Get(ctx, id, format)
	if err != nil {
		log.Printf("relay %s: %v", id, err)
		d.setProblem(id, err)
		http.Error(w, "unavailable", http.StatusBadGateway)
		return
	}
	size, err := d.streamSize(ctx, c, st)
	if err != nil {
		streams.Forget(id)
		log.Printf("relay %s: %v", id, err)
		http.Error(w, "unavailable", http.StatusBadGateway)
		return
	}
	start, end := int64(0), size-1
	status := http.StatusOK
	if h := r.Header.Get("Range"); h != "" {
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
	var buf bytes.Buffer
	n := int64(firstChunk)
	for pos := start; pos <= end; {
		if err := d.fetchRange(ctx, &st, id, format, pos, min(pos+n-1, end), &buf); err != nil {
			if ctx.Err() == nil {
				log.Printf("relay %s at %d: %v", id, pos, err)
				d.setProblem(id, err)
			}
			panic(http.ErrAbortHandler) // a short body, so the player knows it isn't the song's end
		}
		pos += int64(buf.Len())
		if _, err := w.Write(buf.Bytes()); err != nil {
			return // the player hung up: a seek, the next song
		}
		n = chunk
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
