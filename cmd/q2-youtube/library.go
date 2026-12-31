package main

import (
	"context"
	"fmt"
	"log"
	"runtime/debug"
	"time"

	"q2-youtube/internal/q2spot"
	"q2-youtube/internal/yt"
)

// The library's Albums, Artists, Subscriptions and Podcasts. One can be dozens of pages of YouTube's, more than
// a reply can wait for, so each is fetched in the background: the list says how far it is the first
// time, and after that opens at once with what it had while it is fetched again.

type section struct {
	items   []yt.Item
	at      time.Time // when items came; zero until then
	loading bool
	n       int // fetched so far
	err     string
}

// sectionWait is how long a section's first page waits for the fetch before it says "Loading".
var sectionWait = 1500 * time.Millisecond

var sectionIDs = map[string]string{"albums": yt.LibAlbums, "artists": yt.LibArtists, "subs": yt.LibSubscriptions, "podcasts": yt.LibPodcasts}

var sectionEmpty = map[string]string{"albums": "No albums in your library", "artists": "No artists in your library",
	"subs": "You follow no artists", "podcasts": "No podcasts in your library"}

// loadSection is section op as it is now, and a fetch of it started if it is due.
func (d *daemon) loadSection(op string) section {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sections == nil {
		d.sections = map[string]*section{}
	}
	s := d.sections[op]
	if s == nil {
		s = &section{}
		d.sections[op] = s
	}
	if !s.loading && time.Since(s.at) >= listTTL {
		s.loading, s.n, s.err = true, 0, ""
		d.loads.Add(1)
		go d.fetchSection(op, s, d.client)
	}
	return *s
}

func (d *daemon) fetchSection(op string, s *section, c *yt.Client) {
	defer d.loads.Done()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	items, err := c.LibraryItems(ctx, sectionIDs[op], func(n int) {
		d.mu.Lock()
		s.n = n
		gone := d.sections[op] != s
		d.mu.Unlock()
		if gone { // signed out, or refreshed
			cancel()
		} else if d.serving.Load() > 0 { // a song that streams comes first
			time.Sleep(loadPause)
		}
	})
	d.mu.Lock()
	s.loading = false
	gone := d.sections[op] != s
	if err != nil {
		s.err = errText(err)
	} else {
		s.items, s.at = items, time.Now()
	}
	d.mu.Unlock()
	if gone {
		return
	}
	if err != nil {
		d.noteErr(err)
		log.Printf("%s: %v", op, err)
		return
	}
	debug.FreeOSMemory()
	log.Printf("%s: %d", op, len(items))
}

func (d *daemon) forgetSections() { d.mu.Lock(); d.sections = nil; d.mu.Unlock() }

// sectionCount is a section's size for the menu, once it is known.
func (d *daemon) sectionCount(op, one string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if s := d.sections[op]; s != nil && !s.at.IsZero() {
		return plural(len(s.items), one)
	}
	return ""
}

func (d *daemon) sectionPage(op, cursor string) q2spot.Reply {
	d.mu.Lock()
	old := d.sections[op]
	failed := cursor == "" && old != nil && !old.loading && old.at.IsZero() && old.err != ""
	msg := ""
	if failed { // said once; opened again, it is tried again
		msg, old.err = old.err, ""
	}
	d.mu.Unlock()
	if failed {
		return q2spot.Reply{Rows: []q2spot.Row{info("Couldn't load this list", msg)}}
	}
	s := d.loadSection(op)
	for end := time.Now().Add(sectionWait); s.at.IsZero() && s.loading && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
		d.mu.Lock()
		if now := d.sections[op]; now != nil {
			s = *now
		}
		d.mu.Unlock()
	}
	if s.at.IsZero() {
		sub := ""
		if s.n > 0 {
			sub = fmt.Sprint(s.n)
		}
		return q2spot.Reply{Message: "refresh", Rows: []q2spot.Row{info("Loading…", sub)}}
	}
	if len(s.items) == 0 {
		return q2spot.Reply{Rows: []q2spot.Row{info(sectionEmpty[op], "Add them in YouTube Music")}}
	}
	var rows []q2spot.Row
	of := map[string]yt.Track{}
	for _, it := range s.items {
		if row, ok := d.itemRow(it); ok {
			if yt.CoverURL(it.Thumb, 120) != it.Thumb {
				of[row.Context] = yt.Track{ID: it.ID, Thumb: it.Thumb}
			}
			rows = append(rows, row)
		}
	}
	r := d.paged(nil, rows, cursor)
	d.pictures(r.Rows, of)
	return r
}

// artistPage is a library artist: the library's songs of theirs, or without any the artist's own page.
func (d *daemon) artistPage(id, cursor string) q2spot.Reply {
	if !yt.LibraryArtistID(id) {
		return q2spot.Fail(q2spot.Bad, "Bad request")
	}
	_, t, err := d.tracks("ar:" + id)
	if err != nil {
		if cursor != "" {
			return q2spot.Fail(q2spot.Error, errText(err))
		}
		return q2spot.Reply{Rows: []q2spot.Row{info("Couldn't load this list", errText(err))}}
	}
	if len(t) == 0 {
		return d.browsePage(id[len("MPLA"):], cursor)
	}
	return d.trackPage("ar:"+id, cursor)
}

// nameOf is the title a section showed id with.
func (d *daemon) nameOf(id, without string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, s := range d.sections {
		for _, it := range s.items {
			if it.ID == id {
				return it.Title
			}
		}
	}
	return without
}
