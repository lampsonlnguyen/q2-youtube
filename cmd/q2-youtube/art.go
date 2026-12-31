package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"q2-youtube/internal/q2"
	"q2-youtube/internal/q2spot"
	"q2-youtube/internal/yt"
)

// Pictures. A list's row gets one by a JPEG the firmware looks for in /tmp/q2-youtube.art, named by
// the row's uri and context (q2-pod's docs/librespot.md, the "art" word). YouTube's thumbnails are
// 4:3 with bars above and below a 16:9 frame; a song's shows its cover in the middle of the frame.
// So every picture here is the square in the frame's middle.

const (
	artWait  = 2500 * time.Millisecond // how long a list waits for its pictures
	artLoads = 6
	artMax   = 500 // files kept, a window of a long list and a little more; about 3 KB each, in memory
)

type artist struct {
	d *daemon

	mu    sync.Mutex
	files map[string]string // a row's file name → the video it shows
	order []string
	one   chan struct{} // held by the only fetch while a song streams
}

func (a *artist) dir() string { return filepath.Join(a.d.tmp, "q2-"+appID+".art") }

func artKey(uri, context string) string {
	h := fnv.New32a()
	io.WriteString(h, uri+"\t"+context)
	return fmt.Sprintf("%08x", h.Sum32())
}

// pictures gives the rows whose context is in of their pictures.
func (d *daemon) pictures(rows []q2spot.Row, of map[string]yt.Track) {
	if !d.caps().Art || d.settings().NoPictures {
		return
	}
	var shown []q2spot.Row
	var tracks []yt.Track
	for _, row := range rows {
		if t, ok := of[row.Context]; ok && row.URI != "shuffle" && row.URI != "dlall" {
			shown, tracks = append(shown, row), append(tracks, t)
		}
	}
	if len(shown) > 0 {
		d.art.forRows(shown, tracks)
	}
}

// forRows fetches the pictures of a reply's song rows, waiting at most artWait for them. tracks[i] is
// rows[i]'s song. The firmware looks once, as the list is drawn, for which rows have a file, and reads
// each as its row comes on screen: so a row whose picture isn't in yet gets a plain one meanwhile.
func (a *artist) forRows(rows []q2spot.Row, tracks []yt.Track) {
	os.MkdirAll(a.dir(), 0o755)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	sem := make(chan struct{}, artLoads)
	var wg sync.WaitGroup
	for i := range rows {
		key, t := artKey(rows[i].URI, rows[i].Context), tracks[i]
		a.mu.Lock()
		have := a.files[key] == t.ID
		a.mu.Unlock()
		if have {
			continue
		}
		a.plain(key)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if a.d.serving.Load() > 0 { // a song streams: one at a time, so it keeps most of the Wi-Fi
				select {
				case a.one <- struct{}{}:
					defer func() { <-a.one }()
				case <-ctx.Done():
					return
				}
			}
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			if err := a.row(ctx, key, t); err != nil && ctx.Err() == nil {
				log.Printf("picture %s: %v", t.ID, err)
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); cancel(); close(done) }()
	select {
	case <-done:
	case <-time.After(artWait): // the rest come while the list is up
	}
}

func (a *artist) row(ctx context.Context, key string, t yt.Track) error {
	path := filepath.Join(a.dir(), key+".jpg")
	b, err := os.ReadFile(a.d.thumbFile(t.ID))
	if err == nil {
		_, err = square(b, 128)
	}
	if err != nil {
		if !a.d.online() {
			return nil // the next look with Wi-Fi fetches it
		}
		if b, err = a.d.thumb(ctx, t); err != nil {
			return err
		}
		if a.d.dl.has(t.ID) {
			a.d.keepThumb(t.ID, b)
		}
	}
	if err := q2.WriteFile(path, b); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.keep(key, t.ID)
	return nil
}

// plain gives a row without a picture the plain one.
func (a *artist) plain(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	path := filepath.Join(a.dir(), key+".jpg")
	if exists(path) {
		return
	}
	if q2.WriteFile(path, plainCover()) == nil {
		a.keep(key, "")
	}
}

// keep notes that the row's file shows the video id. Called with a.mu held.
func (a *artist) keep(key, id string) {
	if _, ok := a.files[key]; !ok {
		a.order = append(a.order, key)
	}
	a.files[key] = id
	for len(a.order) > artMax {
		old := a.order[0]
		a.order = a.order[1:]
		delete(a.files, old)
		os.Remove(filepath.Join(a.dir(), old+".jpg"))
	}
}

// thumb is a song's small square picture, from YouTube.
func (d *daemon) thumb(ctx context.Context, t yt.Track) ([]byte, error) {
	u := "https://i.ytimg.com/vi/" + t.ID + "/default.jpg"
	if c := yt.CoverURL(t.Thumb, 120); c != t.Thumb {
		u = c // YouTube Music's own square cover
	}
	b, err := d.get(ctx, u, 1<<20)
	if err != nil {
		return nil, err
	}
	return square(b, 128)
}

// cover is a song's large picture, for Now Playing and downloads.
func (a *artist) cover(ctx context.Context, id, thumb string) ([]byte, error) {
	if u := yt.CoverURL(thumb, 544); u != thumb {
		if b, err := a.d.get(ctx, u, 4<<20); err == nil {
			return b, nil
		}
	}
	b, err := a.d.get(ctx, "https://i.ytimg.com/vi/"+id+"/hqdefault.jpg", 4<<20)
	if err != nil {
		return nil, err
	}
	return square(b, 544)
}

// square is the square in the middle of a picture, without a 4:3 thumbnail's bars. One already
// square and no larger than max is returned as it came.
func square(b []byte, max int) ([]byte, error) {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if cfg.Width > 2000 || cfg.Height > 2000 {
		return nil, errors.New("picture too large")
	}
	if cfg.Width == cfg.Height && cfg.Width <= max {
		return b, nil
	}
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	w, h := cfg.Width, cfg.Height
	side := min(w, h)
	if w*3 == h*4 {
		side = w * 9 / 16
	}
	from := image.Pt((w-side)/2, (h-side)/2).Add(img.Bounds().Min)
	out := image.NewRGBA(image.Rect(0, 0, side, side))
	draw.Draw(out, out.Bounds(), img, from, draw.Src)
	for side > max { // not met by YouTube's sizes; halving keeps it under the firmware's limit
		half := image.NewRGBA(image.Rect(0, 0, side/2, side/2))
		for y := 0; y < side/2; y++ {
			for x := 0; x < side/2; x++ {
				half.SetRGBA(x, y, out.RGBAAt(2*x, 2*y))
			}
		}
		out, side = half, side/2
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 88}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// get is what u holds, at most max bytes of it.
func (d *daemon) get(ctx context.Context, u string, max int64) ([]byte, error) {
	if d.apiBase != "" { // the tests' fake has the pictures too
		u = d.apiBase + "/pic/" + strings.TrimPrefix(u, "https://")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	res, err := d.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return io.ReadAll(io.LimitReader(res.Body, max))
}

func (a *artist) clear() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.files, a.order = map[string]string{}, nil
	os.RemoveAll(a.dir())
}

// plainCover stands for a cover that isn't in yet: a grey square with a note, for light and dark themes.
var plainCover = sync.OnceValue(func() []byte {
	const coverPx = 64
	img := image.NewRGBA(image.Rect(0, 0, coverPx, coverPx))
	in := func(x, y, cx, cy int) bool { // a note's head
		dx, dy := x-cx, y-cy
		return dx*dx*4+dy*dy*9 <= 144
	}
	for y := 0; y < coverPx; y++ {
		for x := 0; x < coverPx; x++ {
			c := color.RGBA{0x6e, 0x6e, 0x73, 255}
			if in(x, y, 23, 44) || in(x, y, 41, 41) || // two heads, their stems and the beam
				x >= 26 && x < 29 && y >= 20 && y < 44 || x >= 44 && x < 47 && y >= 17 && y < 41 ||
				x >= 26 && x < 47 && y >= 20-(x-26)/7 && y < 26-(x-26)/7 {
				c = color.RGBA{0xc7, 0xc7, 0xcc, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	jpeg.Encode(&b, img, &jpeg.Options{Quality: 88})
	return b.Bytes()
})
