package main

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"q2-youtube/internal/q2spot"
	"q2-youtube/internal/yt"
)

// Home and Explore: a page of YouTube Music is a list with a row per shelf, and a shelf a list of
// its songs, albums, playlists, artists and further pages. A page's argument is "<id>|<params>", a
// shelf's "<id>|<params>|<title>": Home is another one at each fetch, so its place would not do.

type cachedPage struct {
	shelves []yt.Shelf
	at      time.Time
}

const pagesMax = 12

var errShelfGone = errors.New("This list has changed: go back and open it again")

// page is a page's shelves. As its shelves are opened and paged through it stays as it was shown;
// fresh fetches one older than listTTL again.
func (d *daemon) page(id, params string, fresh bool) ([]yt.Shelf, error) {
	key := id + "|" + params
	d.mu.Lock()
	p, ok := d.pages[key]
	c := d.client
	d.mu.Unlock()
	if ok && (!fresh || time.Since(p.at) < listTTL) {
		return p.shelves, nil
	}
	if !d.waitOnline() {
		return nil, errOffline
	}
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Second)
	defer cancel()
	shelves, err := c.BrowsePage(ctx, id, params)
	if err != nil {
		d.noteErr(err)
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client != c { // signed out, or in as another, meanwhile
		return shelves, nil
	}
	if d.pages == nil {
		d.pages = map[string]*cachedPage{}
	}
	for len(d.pages) >= pagesMax && d.pages[key] == nil {
		oldest := ""
		for k, v := range d.pages {
			if oldest == "" || v.at.Before(d.pages[oldest].at) {
				oldest = k
			}
		}
		delete(d.pages, oldest)
	}
	d.pages[key] = &cachedPage{shelves: shelves, at: time.Now()}
	return shelves, nil
}

// browsePage is the page arg ("<id>" or "<id>|<params>"): its shelves, those without a title, or
// the only one, opened out.
func (d *daemon) browsePage(arg, cursor string) q2spot.Reply {
	id, params, _ := strings.Cut(arg, "|")
	if !yt.ValidPage(id, params) {
		return q2spot.Fail(q2spot.Bad, "Bad request")
	}
	shelves, err := d.page(id, params, cursor == "")
	if err != nil {
		if cursor != "" {
			return q2spot.Fail(q2spot.Error, errText(err))
		}
		return q2spot.Reply{Rows: []q2spot.Row{info("Couldn't load this page", errText(err))}}
	}
	if len(shelves) == 0 {
		return q2spot.Reply{Rows: []q2spot.Row{info("Nothing here", "")}}
	}
	if len(shelves) == 1 {
		return d.showShelf(id+"|"+params+"|"+shelves[0].Title, shelves[0], cursor)
	}
	var rows []q2spot.Row
	linked := map[string]bool{} // Explore links to pages it also shows the start of
	for _, s := range shelves {
		key := id + "|" + params + "|" + s.Title
		if s.Title == "" {
			rows = append(rows, d.shelfRows(key, s)...)
			for _, it := range s.Items {
				linked[it.Kind+it.ID+it.Params] = true
			}
			continue
		}
		if m := s.More; m != nil && linked[m.Kind+m.ID+m.Params] {
			continue
		}
		var names []string
		for _, it := range s.Items[:min(3, len(s.Items))] {
			names = append(names, it.Title)
		}
		rows = append(rows, list("shelf", s.Title, strings.Join(names, ", "), key))
	}
	return d.paged(nil, rows, cursor)
}

// shelf finds the shelf arg names.
func (d *daemon) shelf(arg string) (yt.Shelf, error) {
	f := strings.SplitN(arg, "|", 3)
	if len(f) != 3 || !yt.ValidPage(f[0], f[1]) {
		return yt.Shelf{}, errShelfGone
	}
	shelves, err := d.page(f[0], f[1], false)
	if err != nil {
		return yt.Shelf{}, err
	}
	for _, s := range shelves {
		if s.Title == f[2] {
			return s, nil
		}
	}
	return yt.Shelf{}, errShelfGone
}

func (d *daemon) shelfPage(arg, cursor string) q2spot.Reply {
	s, err := d.shelf(arg)
	if err != nil {
		return q2spot.Fail(q2spot.Error, errText(err))
	}
	return d.showShelf(arg, s, cursor)
}

func (d *daemon) showShelf(key string, s yt.Shelf, cursor string) q2spot.Reply {
	var lead []q2spot.Row
	if s.More != nil {
		if row, ok := d.itemRow(*s.More); ok {
			row.Title, row.Subtitle = "Show All", ""
			lead = append(lead, row)
			d.nameList(s.More.ID, s.Title)
		}
	}
	if songs := shelfSongs(s); len(songs) == len(s.Items) {
		lead = append(lead, act("shuffle", "Shuffle", plural(len(songs), "song"), "sh:"+key+" 0"))
	}
	r := d.paged(lead, d.shelfRows(key, s), cursor)
	of, n := map[string]yt.Track{}, 0
	for _, t := range shelfSongs(s) {
		of["sh:"+key+" "+strconv.Itoa(n)+":"+t.ID] = t
		n++
	}
	d.pictures(r.Rows, of)
	return r
}

// shelfTracks are a shelf's songs, for the queue.
func (d *daemon) shelfTracks(arg string) (string, []yt.Track, error) {
	s, err := d.shelf(arg)
	return s.Title, shelfSongs(s), err
}

func shelfSongs(s yt.Shelf) []yt.Track {
	var t []yt.Track
	for _, it := range s.Items {
		if it.Kind == yt.KindSong {
			t = append(t, it.Track)
		}
	}
	return t
}

// shelfRows are a shelf's items. A song plays the shelf's songs from it.
func (d *daemon) shelfRows(key string, s yt.Shelf) []q2spot.Row {
	mine := d.librarySet()
	var rows []q2spot.Row
	n := 0
	for _, it := range s.Items {
		if it.Kind == yt.KindSong {
			rows = append(rows, d.songRow("sh:"+key, n, it.Track, d.holdOp(), mine))
			n++
		} else if row, ok := d.itemRow(it); ok {
			rows = append(rows, row)
		}
	}
	return rows
}

// itemRow is the row that opens an item that isn't a song.
func (d *daemon) itemRow(it yt.Item) (q2spot.Row, bool) {
	switch it.Kind {
	case yt.KindPlaylist:
		d.nameList(it.ID, it.Title)
		return list("pl", it.Title, it.Subtitle, it.ID), true
	case yt.KindAlbum:
		return list("album", it.Title, it.Subtitle, it.ID), true
	case yt.KindPodcast:
		return list("podcast", it.Title, it.Subtitle, it.ID), true
	case yt.KindArtist, yt.KindPage:
		if yt.LibraryArtistID(it.ID) {
			return list("artist", it.Title, it.Subtitle, it.ID), true
		}
		return list("page", it.Title, it.Subtitle, it.ID+"|"+it.Params), true
	}
	return q2spot.Row{}, false
}

// nameList remembers a playlist's title for its downloads: its own page is opened by id.
func (d *daemon) nameList(id, title string) {
	if title == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.names == nil || len(d.names) > 2000 {
		d.names = map[string]string{}
	}
	d.names[id] = title
}

// librarySet is the ids of the library's songs, with the changes made here.
func (d *daemon) librarySet() map[string]bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	mine := make(map[string]bool, len(d.lib.Songs))
	for _, t := range d.lib.Songs {
		mine[t.ID] = true
	}
	for id, in := range d.inLib {
		mine[id] = in
	}
	return mine
}

// songRow is song i of the list key.
func (d *daemon) songRow(key string, i int, t yt.Track, hold string, mine map[string]bool) q2spot.Row {
	sub := subtitle(t)
	if mine[t.ID] {
		sub = "In your library · " + sub
	}
	if !isSaved(key) && d.dl.has(t.ID) {
		sub = "Downloaded · " + sub
	}
	return q2spot.Row{Kind: "action", URI: "play", Title: t.Title, Subtitle: sub,
		Context: key + " " + strconv.Itoa(i) + ":" + t.ID, Position: hold}
}
