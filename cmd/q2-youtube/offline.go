package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"q2-youtube/internal/q2spot"
	"q2-youtube/internal/yt"
)

// Without Wi-Fi the app plays what it has downloaded. A downloaded song joins the queue by its card
// path, with Wi-Fi too: the firmware plays such a line as a local file, while it starts no URL without
// a link, the relay's neither (q2-pod's docs/internals.md, "Stream mode: URL queues"). Without a link
// a queue holds downloaded songs alone, as the player would stop at the first other one.
// List keys here: "dl" (Downloaded Songs), "dp:<name>" (a downloaded playlist), "ds:<text>" (a search
// of the downloaded songs).

var errOffline = errors.New("no Wi-Fi")

const offlineText = "No Wi-Fi: only downloaded songs play"

// linkWait is how long what needs the network waits for a link: Smart Wi-Fi may have the radio off
// and brings it back as the app's page opens.
var linkWait = 4 * time.Second

func (d *daemon) waitOnline() bool {
	for end := time.Now().Add(linkWait); ; time.Sleep(200 * time.Millisecond) {
		if d.online() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

func isSaved(key string) bool {
	return key == "dl" || strings.HasPrefix(key, "dp:") || strings.HasPrefix(key, "ds:")
}

// savedList is the songs of one of the keys above.
func (d *daemon) savedList(key string) (string, []yt.Track) {
	switch {
	case strings.HasPrefix(key, "dp:"):
		return key[3:], d.dl.playlistTracks(key[3:])
	case strings.HasPrefix(key, "ds:"):
		words := strings.Fields(strings.ToLower(key[3:]))
		return key[3:], slices.DeleteFunc(d.dl.savedTracks(), func(t yt.Track) bool {
			in := strings.ToLower(t.Title + " " + t.Artist + " " + t.Album)
			return slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(in, w) })
		})
	}
	return "Downloaded Songs", d.dl.savedTracks()
}

// onlySaved is tracks without the songs that aren't on the card, and where song i is then.
func (d *daemon) onlySaved(tracks []yt.Track, i int) ([]yt.Track, int) {
	var out []yt.Track
	at := 0
	for k, t := range tracks {
		if d.dl.has(t.ID) {
			if k == i {
				at = len(out)
			}
			out = append(out, t)
		}
	}
	return out, at
}

// path is a downloaded song's file, "" when it isn't on the card.
func (dl *downloader) path(id string) string {
	dl.mu.Lock()
	p := dl.done[id].Path
	dl.mu.Unlock()
	if p == "" || !exists(p) {
		return ""
	}
	return p
}

// savedTracks is the downloaded songs still on the card, the newest first.
func (dl *downloader) savedTracks() []yt.Track {
	dl.mu.Lock()
	all := make([]saved, 0, len(dl.done))
	for _, s := range dl.done {
		all = append(all, s)
	}
	dl.mu.Unlock()
	all = slices.DeleteFunc(all, func(s saved) bool { return s.Title == "" || !exists(s.Path) })
	slices.SortFunc(all, func(a, b saved) int {
		if a.At != b.At {
			return int(min(max(b.At-a.At, -1), 1))
		}
		if c := strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	out := make([]yt.Track, len(all))
	for i, s := range all {
		out[i] = s.Track
	}
	return out
}

// playlistTracks is a downloaded playlist's songs that are on the card, in its order.
func (dl *downloader) playlistTracks(name string) []yt.Track {
	dl.mu.Lock()
	var all []saved
	for _, id := range dl.st.Lists[name] {
		if s, ok := dl.done[id]; ok && s.Title != "" {
			all = append(all, s)
		}
	}
	dl.mu.Unlock()
	var out []yt.Track
	for _, s := range all {
		if exists(s.Path) {
			out = append(out, s.Track)
		}
	}
	return out
}

// playlistRows is a row for each downloaded playlist, by name. Called with dl.mu held.
func (dl *downloader) playlistRows() []q2spot.Row {
	var rows []q2spot.Row
	for name, ids := range dl.st.Lists {
		n := 0
		for _, id := range ids {
			if _, ok := dl.done[id]; ok {
				n++
			}
		}
		if n > 0 {
			rows = append(rows, list("savedpl", name, plural(n, "song"), name))
		}
	}
	slices.SortFunc(rows, func(a, b q2spot.Row) int { return strings.Compare(a.Title, b.Title) })
	return rows
}

// thumbFile is a downloaded song's small picture, kept for its row without Wi-Fi.
func (d *daemon) thumbFile(id string) string { return d.path(filepath.Join("thumbs", id+".jpg")) }

func (d *daemon) keepThumb(id string, jpg []byte) {
	p := d.thumbFile(id)
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, jpg, 0o644) // a cut one doesn't decode, and is fetched again
}

// count is how many songs were downloaded.
func (dl *downloader) count() int { dl.mu.Lock(); defer dl.mu.Unlock(); return len(dl.done) }
