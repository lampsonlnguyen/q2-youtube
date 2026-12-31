package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"q2-youtube/internal/q2"
	"q2-youtube/internal/q2spot"
	"q2-youtube/internal/yt"
)

// Downloads: songs saved to the card as tagged M4A files in "YouTube/<Channel or Artist>/[<Album>/]",
// where Q2 Pod's library finds them after the scan the app asks for (Library update). A
// downloaded playlist also gets a playlist on the Q2. The queue is downloads.json in the app's
// folder, so a restart carries on; done.json maps each song to its file.

const musicFolder = "YouTube"

var offlineLook = 10 * time.Second // how often the waiting queue looks for Wi-Fi

type job struct {
	yt.Track
	Playlist string `json:"pl,omitempty"` // the playlist it came with, for its .m3u
	Err      string `json:"err,omitempty"`
	Tries    int    `json:"tries,omitempty"` // how often the network dropped it
}

// saved is a song on the card.
type saved struct {
	yt.Track
	Path string `json:"path"`
	At   int64  `json:"at,omitempty"` // when it was saved, Unix seconds
}

type dlState struct {
	Queue  []job               `json:"queue"`
	Failed []job               `json:"failed"`
	Paused bool                `json:"paused"`
	Lists  map[string][]string `json:"lists"` // playlist name → its songs' ids, in order
	Owned  map[string]bool     `json:"owned"` // playlists this app has put on the Q2
}

type downloader struct {
	d *daemon

	mu        sync.Mutex
	st        dlState
	done      map[string]saved // by videoId
	current   *job
	got       int64 // bytes of the current song
	size      int64
	wake      chan struct{}
	cancel    context.CancelFunc
	sinceScan int
	libSeq    int64
}

func newDownloader(d *daemon) *downloader {
	dl := &downloader{d: d, done: map[string]saved{}, wake: make(chan struct{}, 1)}
	readJSON(d.path("downloads.json"), &dl.st)
	readJSON(d.path("done.json"), &dl.done)
	if dl.st.Lists == nil {
		dl.st.Lists = map[string][]string{}
	}
	if dl.st.Owned == nil {
		dl.st.Owned = map[string]bool{}
	}
	return dl
}

func (dl *downloader) save() {
	writeJSON(dl.d.path("downloads.json"), dl.st, 0o644)
}

func (dl *downloader) kick() {
	select {
	case dl.wake <- struct{}{}:
	default:
	}
}

// add queues the songs not on the card yet; how many were queued.
func (dl *downloader) add(tracks []yt.Track, playlist string) int {
	dl.mu.Lock()
	defer dl.mu.Unlock()
	queued := map[string]bool{}
	for _, j := range dl.st.Queue {
		queued[j.ID] = true
	}
	if dl.current != nil {
		queued[dl.current.ID] = true
	}
	n := 0
	var ids []string
	for _, t := range tracks {
		ids = append(ids, t.ID)
		if p, ok := dl.done[t.ID]; ok && exists(p.Path) || queued[t.ID] {
			continue
		}
		queued[t.ID] = true
		dl.st.Queue = append(dl.st.Queue, job{Track: t, Playlist: playlist})
		n++
	}
	if playlist != "" {
		dl.st.Lists[playlist] = ids
	}
	dl.save()
	dl.kick()
	if n == 0 && playlist != "" {
		go dl.writePlaylist(playlist) // all there already: the playlist may still be new
	}
	return n
}

// retryable is a failure of the network or the server, not of the song.
func retryable(err error) bool {
	var ae *yt.APIError
	if errors.As(err, &ae) {
		return ae.HTTP == 429 || ae.HTTP >= 500
	}
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, io.ErrUnexpectedEOF)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// run downloads the queue, one song at a time, until stop.
func (dl *downloader) run(stop <-chan struct{}) {
	for {
		online := dl.d.online() // without Wi-Fi the queue waits, holding nothing awake
		dl.mu.Lock()
		var j *job
		if online && !dl.st.Paused && len(dl.st.Queue) > 0 {
			j = &dl.st.Queue[0]
			cp := *j
			dl.current, dl.got, dl.size = &cp, 0, 0
		}
		dl.mu.Unlock()
		if j == nil {
			dl.idle()
			look := time.Minute
			if !online {
				look = offlineLook
			}
			select {
			case <-stop:
				return
			case <-dl.wake:
			case <-time.After(look):
			}
			continue
		}
		dl.d.setState("dl", map[string]string{"hold": "1", "wifi_hold": "1"})
		ctx, cancel := context.WithCancel(context.Background())
		dl.mu.Lock()
		dl.cancel = cancel
		cur := *dl.current
		dl.mu.Unlock()
		path, err := dl.fetch(ctx, cur)
		cancel()
		if errors.Is(err, context.Canceled) {
			select {
			case <-stop: // the app is ending: the song stays first in downloads.json for the next start
				return
			default:
			}
		}
		dl.mu.Lock()
		dl.cancel = nil
		pause := time.Duration(0)
		gone := len(dl.st.Queue) == 0 // Cancel All
		if len(dl.st.Queue) > 0 && dl.st.Queue[0].ID == cur.ID {
			dl.st.Queue = dl.st.Queue[1:]
		}
		switch {
		case err == nil:
			dl.done[cur.ID] = saved{Track: plain(cur.Track), Path: path, At: time.Now().Unix()}
			writeJSON(dl.d.path("done.json"), dl.done, 0o644)
			dl.sinceScan++
		case errors.Is(err, context.Canceled):
			// cancelled or paused: back to the front unless cancelled for good
			if dl.st.Paused && !gone {
				dl.st.Queue = append([]job{cur}, dl.st.Queue...)
			}
		case !dl.d.online(): // it waits for the Wi-Fi, and that is no failure of its own
			dl.st.Queue = append([]job{cur}, dl.st.Queue...)
		case retryable(err) && cur.Tries < 5:
			// the Wi-Fi went: the song waits its turn again rather than the whole queue failing
			cur.Tries++
			dl.st.Queue = append([]job{cur}, dl.st.Queue...)
			pause = time.Duration(cur.Tries) * 15 * time.Second
			log.Printf("download %s: %v (again in %v)", cur.ID, err, pause)
		default:
			cur.Err = errText(err)
			dl.st.Failed = append(dl.st.Failed, cur)
			log.Printf("download %s: %v", cur.ID, err)
		}
		dl.current = nil
		dl.save()
		scan := dl.sinceScan >= 25 || len(dl.st.Queue) == 0 && dl.sinceScan > 0
		pl := ""
		if cur.Playlist != "" && !dl.queued(cur.Playlist) {
			pl = cur.Playlist
		}
		dl.mu.Unlock()
		if pl != "" {
			dl.writePlaylist(pl)
		} else if scan {
			dl.requestLibrary("")
		}
		select {
		case <-stop:
			return
		case <-time.After(pause):
		}
	}
}

// queued is whether songs of playlist are still waiting. Called with dl.mu held.
func (dl *downloader) queued(playlist string) bool {
	for _, j := range dl.st.Queue {
		if j.Playlist == playlist {
			return true
		}
	}
	return false
}

func (dl *downloader) idle() { dl.d.setState("dl", nil) }

// clean is a name for a FAT/exFAT folder or file: no reserved characters, no trailing dots or
// spaces, at most 80 bytes.
func clean(s, fallback string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, s)
	if len(s) > 80 {
		s = strings.ToValidUTF8(s[:80], "")
	}
	s = strings.TrimRight(strings.TrimSpace(s), ". ")
	if s == "" || s == "." || s == ".." {
		return fallback
	}
	return s
}

// target is where a song goes on the card.
func (dl *downloader) target(t yt.Track) string {
	artist := t.Artist
	if i := strings.Index(artist, ", "); i > 0 {
		artist = artist[:i] // the first artist's folder
	}
	dir := filepath.Join(dl.d.card, musicFolder, clean(artist, "Unknown"))
	if t.Album != "" {
		dir = filepath.Join(dir, clean(t.Album, "Unknown"))
	}
	p := filepath.Join(dir, clean(t.Title, t.ID)+".m4a")
	if exists(p) {
		p = filepath.Join(dir, clean(t.Title, t.ID)+" ["+t.ID+"].m4a")
	}
	return p
}

func (dl *downloader) fetch(ctx context.Context, j job) (string, error) {
	if !q2.CardMounted() && q2.OnCard(dl.d.card) {
		return "", q2.ErrNoCard
	}
	c, streams := dl.d.yt()
	st, err := streams.Get(ctx, j.ID, "m4a")
	if err != nil {
		return "", err
	}
	tmpDir := dl.d.path("tmp")
	os.MkdirAll(tmpDir, 0o755)
	part := filepath.Join(tmpDir, j.ID+".part")
	defer os.Remove(part)
	if err := dl.fetchTo(ctx, c, st, j.ID, part); err != nil {
		return "", err
	}
	cover := filepath.Join(tmpDir, j.ID+".jpg")
	defer os.Remove(cover)
	if b, err := dl.d.art.cover(ctx, j.ID, j.Thumb); err != nil || os.WriteFile(cover, b, 0o644) != nil {
		cover = ""
	}
	if b, err := dl.d.thumb(ctx, j.Track); err == nil {
		dl.d.keepThumb(j.ID, b)
	}
	dst := dl.target(j.Track)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	if cover != "" && j.Album != "" { // the album folder's picture, which the Q2 shows for songs without one
		if fj := filepath.Join(filepath.Dir(dst), "cover.jpg"); !exists(fj) {
			if b, err := os.ReadFile(cover); err == nil {
				q2.WriteFile(fj, b)
			}
		}
	}
	tmpOut := dst + ".tmp"
	defer os.Remove(tmpOut)
	if err := tag(ctx, part, cover, tmpOut, j.Track); err != nil {
		log.Printf("download %s: tagging: %v (saved without tags)", j.ID, err)
		if err := copyFile(part, tmpOut); err != nil {
			return "", err
		}
	}
	if err := os.Rename(tmpOut, dst); err != nil {
		return "", err
	}
	return dst, nil
}

// fetchTo saves the stream to path, a range at a time.
func (dl *downloader) fetchTo(ctx context.Context, c *yt.Client, st yt.Stream, id, path string) error {
	size, err := dl.d.streamSize(ctx, c, st)
	if err != nil {
		return err
	}
	dl.mu.Lock()
	dl.size = size
	dl.mu.Unlock()
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var buf bytes.Buffer
	for pos := int64(0); pos < size; {
		buf.Reset()
		n, err := dl.d.fetchRange(ctx, &st, size, id, "m4a", pos, min(pos+chunk-1, size-1), func(p []byte) { buf.Write(p) })
		if err != nil {
			return err
		}
		if _, err := f.Write(buf.Bytes()); err != nil {
			return err
		}
		pos += n
		dl.mu.Lock()
		dl.got = pos
		dl.mu.Unlock()
	}
	return f.Sync()
}

// tag writes in with its tags (and cover, when the Q2's ffmpeg can) to out as plain MP4, which
// also undoes YouTube's fragmenting.
func tag(ctx context.Context, in, cover, out string, t yt.Track) error {
	if !haveFFmpeg() {
		return errors.New("no ffmpeg on this Q2")
	}
	album := t.Album
	if album == "" {
		album = "YouTube"
	}
	meta := []string{"-metadata", "title=" + t.Title, "-metadata", "artist=" + t.Artist,
		"-metadata", "album=" + album, "-metadata", "album_artist=" + strings.Split(t.Artist, ", ")[0],
		"-metadata", "comment=youtube:" + t.ID}
	try := func(withCover bool) error {
		args := []string{"-nostdin", "-loglevel", "error", "-y", "-i", in}
		if withCover {
			args = append(args, "-i", cover, "-map", "0:a", "-map", "1:v", "-c", "copy", "-disposition:v:0", "attached_pic")
		} else {
			args = append(args, "-map", "0:a", "-c", "copy")
		}
		args = append(args, meta...)
		args = append(args, "-movflags", "+faststart", "-f", "mp4", out)
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		b, err := exec.CommandContext(cctx, ffmpegPath, args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(b)))
		}
		return nil
	}
	if cover != "" {
		if err := try(true); err == nil {
			return nil
		}
	}
	return try(false)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// writePlaylist puts a downloaded playlist on the Q2: an .m3u of the songs on the card, in its
// order, imported by Q2 Pod's Library update.
func (dl *downloader) writePlaylist(name string) {
	dl.mu.Lock()
	ids := dl.st.Lists[name]
	var paths []string
	for _, id := range ids {
		if p, ok := dl.done[id]; ok {
			paths = append(paths, p.Path)
		}
	}
	dl.mu.Unlock()
	if len(paths) == 0 {
		dl.requestLibrary("")
		return
	}
	file := clean(name, "YouTube")
	if len(file) > 60 { // the firmware's playlist names are at most 63 bytes
		file = strings.ToValidUTF8(file[:60], "")
	}
	m3u := filepath.Join(dl.d.card, "_explaylist_data", file+".m3u")
	os.MkdirAll(filepath.Dir(m3u), 0o755)
	body := "#EXTM3U\n" + strings.Join(paths, "\n") + "\n"
	if err := q2.WriteFile(m3u, []byte(body)); err != nil {
		log.Printf("playlist %s: %v", name, err)
		return
	}
	dl.requestLibrary(m3u)
}

// requestLibrary asks Q2 Pod to scan the card and, with m3u, import that playlist: "import" for
// one this app put there before, "add" (which leaves a user's playlist of the name alone) else.
func (dl *downloader) requestLibrary(m3u string) {
	if !dl.d.caps().Library {
		return
	}
	dl.mu.Lock()
	dl.sinceScan = 0
	dl.libSeq = max(dl.libSeq+1, time.Now().Unix())
	seq := dl.libSeq
	body := strconv.FormatInt(seq, 10) + "\nscan\n"
	if m3u != "" {
		name := strings.TrimSuffix(filepath.Base(m3u), ".m3u")
		if dl.st.Owned[name] {
			body += "import " + m3u + "\n"
		} else {
			body += "add " + m3u + "\n"
			dl.st.Owned[name] = true
			dl.save()
		}
	}
	dl.mu.Unlock()
	if err := q2.WriteFile(filepath.Join(dl.d.tmp, "q2-"+appID+".library"), []byte(body)); err != nil {
		log.Printf("library request: %v", err)
	}
}

func (dl *downloader) summary() string {
	dl.mu.Lock()
	defer dl.mu.Unlock()
	n := len(dl.st.Queue)
	switch {
	case n > 0 && dl.st.Paused:
		return fmt.Sprintf("Paused · %d to go", n)
	case n > 0 && !dl.d.online():
		return fmt.Sprintf("Waiting for Wi-Fi · %d to go", n)
	case n > 0:
		return fmt.Sprintf("%d to go", n)
	case len(dl.st.Failed) > 0:
		return fmt.Sprintf("%d on the card · %d failed", len(dl.done), len(dl.st.Failed))
	}
	return plural(len(dl.done), "song") + " on the card"
}

func (dl *downloader) page(c caps) q2spot.Reply {
	dl.mu.Lock()
	defer dl.mu.Unlock()
	var rows []q2spot.Row
	if cur := dl.current; cur != nil {
		pml := 0
		if dl.size > 0 {
			pml = int(dl.got * 1000 / dl.size)
		}
		right := fmt.Sprintf("%d%%", pml/10)
		if len(dl.st.Queue) > 1 {
			right += fmt.Sprintf(" · %d to go", len(dl.st.Queue)-1)
		}
		if c.Progress {
			rows = append(rows, q2spot.Row{Kind: "progress", Title: cur.Title, Subtitle: right, Position: strconv.Itoa(pml)})
		} else {
			rows = append(rows, info(cur.Title, right))
		}
	} else if len(dl.st.Queue) > 0 {
		why := "Paused"
		if !dl.st.Paused {
			why = "Starting…"
			if !dl.d.online() {
				why = "Waiting for Wi-Fi"
			}
		}
		rows = append(rows, info(fmt.Sprintf("%d to go", len(dl.st.Queue)), why))
	}
	if len(dl.st.Queue) > 0 {
		if dl.st.Paused {
			rows = append(rows, act("dlresume", "Resume", "", ""))
		} else {
			rows = append(rows, act("dlpause", "Pause", "Carries on where it stopped", ""))
		}
		rows = append(rows, act("dlcancel", "Cancel All", "Songs already on the card stay", ""))
	}
	if n := len(dl.st.Failed); n > 0 {
		rows = append(rows, act("dlretry", "Retry Failed", plural(n, "song")+": "+dl.st.Failed[n-1].Err, ""),
			act("dlclear", "Clear Failed", "", ""))
	}
	if n := len(dl.done); n > 0 {
		rows = append(rows, list("saved", "Downloaded Songs", plural(n, "song")+" · also in your Library", ""))
		rows = append(rows, dl.playlistRows()...)
	} else {
		rows = append(rows, info("Nothing downloaded yet", "Downloaded songs play without Wi-Fi"))
	}
	msg := ""
	if len(dl.st.Queue) > 0 {
		msg = "refresh"
	}
	return q2spot.Reply{Message: msg, Rows: rows}
}

func (dl *downloader) op(op string) q2spot.Reply {
	dl.mu.Lock()
	defer dl.mu.Unlock()
	msg := ""
	switch op {
	case "dlpause":
		dl.st.Paused = true
		if dl.cancel != nil {
			dl.cancel()
		}
		msg = "Paused"
	case "dlresume":
		dl.st.Paused = false
		msg = "Resumed"
	case "dlcancel":
		dl.st.Queue = nil
		if dl.cancel != nil {
			dl.cancel()
		}
		msg = "Cancelled"
	case "dlretry":
		for _, j := range dl.st.Failed {
			j.Err = ""
			dl.st.Queue = append(dl.st.Queue, j)
		}
		dl.st.Failed = nil
		msg = "Trying again"
	case "dlclear":
		dl.st.Failed = nil
	}
	dl.save()
	dl.kick()
	return q2spot.Reply{Message: msg}
}

// pathID is the song a card path holds, for a heart pressed on a downloaded song.
func (dl *downloader) pathID(p string) string {
	dl.mu.Lock()
	defer dl.mu.Unlock()
	for id, q := range dl.done {
		if q.Path == p {
			return id
		}
	}
	return ""
}

func (dl *downloader) has(id string) bool {
	dl.mu.Lock()
	defer dl.mu.Unlock()
	s, ok := dl.done[id]
	return ok && exists(s.Path)
}

func (dl *downloader) savedTrack(id string) (yt.Track, bool) {
	dl.mu.Lock()
	defer dl.mu.Unlock()
	s, ok := dl.done[id]
	return s.Track, ok && s.Title != ""
}
