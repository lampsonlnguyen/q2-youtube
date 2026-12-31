package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"

	"q2-youtube/internal/yt"
)

// The quality on screen: the stream the relay really gave the player for a song, not the one that
// was asked for. While one of the app's songs plays, a small icon beside Wi-Fi says it (q2-pod's
// docs/librespot.md, "bar="), and Now Playing's ⋯ says it in full.

// quality is a stream the player got.
type quality struct {
	Kbps  int
	Codec string
	Size  int64 // the whole stream, in bytes
}

func qualityOf(st yt.Stream, size int64) quality {
	q := quality{Kbps: (st.Bitrate + 500) / 1000, Codec: "AAC", Size: size}
	if strings.Contains(st.Mime, "opus") || strings.Contains(st.Mime, "webm") {
		q.Codec = "Opus"
	}
	switch st.Itag { // YouTube's bitrate is the stream's peak: 130 or so for its 128 kbps
	case 140:
		q.Kbps = 128
	}
	return q
}

func (q quality) String() string {
	if q.Kbps == 0 {
		return q.Codec
	}
	return fmt.Sprintf("%d kbps %s", q.Kbps, q.Codec)
}

// measured is the bitrate the stream's length and the song's give, which no label can get wrong.
func (q quality) measured(seconds int) string {
	if seconds <= 0 || q.Size <= 0 {
		return ""
	}
	return fmt.Sprintf("%.1f MB, %d kbps on average", float64(q.Size)/1e6, q.Size*8/int64(seconds)/1000)
}

// icon is the bar-<icon>.png that says it, "" for a quality without one.
func (q quality) icon() string {
	switch {
	case q.Codec == "Opus":
		return "opus"
	case q.Kbps == 128:
		return strconv.Itoa(q.Kbps)
	}
	return ""
}

// qualities is the last stream each song was played from.
type qualities struct {
	mu sync.Mutex
	m  map[string]quality
}

func (s *qualities) note(id string, st yt.Stream, size int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil || len(s.m) > 200 {
		s.m = map[string]quality{}
	}
	s.m[id] = qualityOf(st, size)
}

func (s *qualities) of(id string) (quality, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.m[id]
	return q, ok
}

// loaded is the queue's song the player has, playing or paused, from the firmware's .now.
func (q *queuer) loaded() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	b, err := os.ReadFile(q.nowFile())
	if err != nil {
		return ""
	}
	f := strings.Split(strings.TrimSpace(string(b)), "\t")
	if len(f) < 3 || f[0] != q.seq || f[2] != "playing" && f[2] != "paused" {
		return ""
	}
	n, err := strconv.Atoi(f[1])
	if err != nil || n < 0 || q.lo+n >= q.hi {
		return ""
	}
	return q.all[q.lo+n].ID
}

// showQuality keeps the status bar's icon on the playing song's quality.
func (d *daemon) showQuality() {
	icon := ""
	if q, ok := d.quality.of(d.q.loaded()); ok {
		icon = q.icon()
	}
	if icon == "" {
		d.setState("bar", nil)
		return
	}
	d.setState("bar", map[string]string{"bar": icon})
}
