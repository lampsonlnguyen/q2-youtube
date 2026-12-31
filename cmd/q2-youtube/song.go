package main

import (
	"context"
	"strings"
	"time"

	"q2-youtube/internal/q2spot"
	"q2-youtube/internal/yt"
)

// A song's own page: Radio, Favorite and Download, and with an account Save to Library and Add to
// Playlist. It opens from Now Playing's ⋯ for the song playing (q2app's more=npsong). A held
// Play/Pause on a song of any list offers the same as a menu ("hold").
// New Playlist is a field row: Q2 Pod's own keyboard (the stock T9 keyboard every text box
// opens) types the name and the app gets the text.

// findTrack is the song with videoId id as some list the app has holds it.
func (d *daemon) findTrack(id string) (yt.Track, bool) {
	d.q.mu.Lock()
	for _, t := range d.q.all {
		if t.ID == id {
			d.q.mu.Unlock()
			return t, true
		}
	}
	d.q.mu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, l := range d.lists {
		for _, t := range l.tracks {
			if t.ID == id && t.Title != "" {
				return t, true
			}
		}
	}
	if s, ok := d.dl.savedTrack(id); ok {
		return s, true
	}
	for _, l := range [][]yt.Track{d.store.favs(), d.store.history(), d.lib.Songs, d.lib.Liked} {
		for _, t := range l {
			if t.ID == id {
				return t, true
			}
		}
	}
	return yt.Track{}, false
}

// inLibrary is whether the song is in the library, as far as the app knows.
func (d *daemon) inLibrary(t yt.Track) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if v, ok := d.inLib[t.ID]; ok {
		return v
	}
	if t.InLib {
		return true
	}
	for _, s := range d.lib.Songs {
		if s.ID == t.ID {
			return true
		}
	}
	return false
}

// current is the queue's song playing, from the firmware's .now (or the one pressed, without it).
func (q *queuer) current() (yt.Track, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if i, _, _, _, ok := q.now(); ok {
		return q.all[i], true
	}
	if q.from >= 0 && q.from < len(q.all) {
		return q.all[q.from], true
	}
	return yt.Track{}, false
}

func (d *daemon) songOp(req q2spot.Request) q2spot.Reply {
	switch req.Op {
	case "npsong":
		t, ok := d.q.current()
		if !ok {
			return q2spot.Reply{Rows: []q2spot.Row{info("Nothing from YouTube is playing", "")}}
		}
		return d.songPage(t)
	case "song":
		t, ok := d.findTrack(req.Arg(0))
		if !ok {
			return q2spot.Fail(q2spot.Unavailable, "Song not found")
		}
		return d.songPage(t)
	case "hold":
		_, _, tracks, i, fail := d.pick(req.Arg(0))
		if fail != nil {
			return *fail
		}
		// up to 6 rows, all actions (q2-pod's docs/librespot.md, the "options" word)
		return q2spot.Reply{Message: "options", Rows: d.songActions(tracks[i])}
	case "radio":
		t, ok := d.findTrack(req.Arg(0))
		if !ok {
			return q2spot.Fail(q2spot.Unavailable, "Song not found")
		}
		return d.startRadio(t, nil)
	case "lib":
		t, ok := d.findTrack(req.Arg(0))
		if !ok {
			return q2spot.Fail(q2spot.Unavailable, "Song not found")
		}
		return d.setLibrary(t, !d.inLibrary(t))
	case "like":
		t, ok := d.findTrack(req.Arg(0))
		if !ok {
			return q2spot.Fail(q2spot.Unavailable, "Song not found")
		}
		on := !d.liked(t.ID)
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		if err := d.heart(ctx, t, on); err != nil {
			return q2spot.Fail(q2spot.Error, errText(err))
		}
		where := "Favorites"
		if d.signedIn() {
			where = "Liked Songs"
		}
		if on {
			return q2spot.Reply{Message: "Added to " + where}
		}
		return q2spot.Reply{Message: "Removed from " + where}
	case "addto":
		return d.addToPage(req.Arg(0))
	case "addpl":
		pl, id, _ := strings.Cut(req.Arg(0), " ")
		if !yt.ValidPlaylistID(pl) || !yt.ValidID(id) {
			return q2spot.Fail(q2spot.Bad, "Bad request")
		}
		title := d.playlistTitle(pl)
		c, _ := d.yt()
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		if err := c.AddToPlaylist(ctx, pl, id); err != nil {
			return q2spot.Fail(q2spot.Error, errText(err))
		}
		d.mu.Lock()
		delete(d.lists, "pl:"+pl)
		delete(d.lists, "playlists")
		d.mu.Unlock()
		return q2spot.Reply{Message: "Added to " + q2spot.Cut(title, 90)}
	case "newpl":
		// "newpl <name>" from Playlists, "newpl <song> <name>" from Add to Playlist
		id, name := "", req.Arg(0)
		if len(req.Args) >= 2 {
			id, name = req.Arg(0), req.Arg(1)
		}
		name = strings.TrimSpace(name)
		if name == "" || id != "" && !yt.ValidID(id) {
			return q2spot.Fail(q2spot.Bad, "Type a name")
		}
		var ids []string
		if id != "" {
			ids = []string{id}
		}
		c, _ := d.yt()
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		if _, err := c.CreatePlaylist(ctx, name, ids); err != nil {
			return q2spot.Fail(q2spot.Error, errText(err))
		}
		d.mu.Lock()
		delete(d.lists, "playlists")
		d.mu.Unlock()
		// a field's reply is its level's rows: the page again, the new playlist in it
		if id != "" {
			return d.addToPage(id)
		}
		return d.playlistsPage()
	case "dlid":
		t, ok := d.findTrack(req.Arg(0))
		if !ok {
			return q2spot.Fail(q2spot.Unavailable, "Song not found")
		}
		if d.dl.add([]yt.Track{t}, "") == 0 {
			return q2spot.Reply{Message: "Already on the card"}
		}
		return q2spot.Reply{Message: "Downloading " + q2spot.Cut(t.Title, 90)}
	}
	return q2spot.Fail(q2spot.Unsupported, "Update YouTube")
}

func (d *daemon) songPage(t yt.Track) q2spot.Reply {
	rows := append([]q2spot.Row{info(t.Title, subtitle(t))}, d.songActions(t)...)
	if d.signedIn() {
		rows = append(rows, list("addto", "Add to Playlist…", "", t.ID))
	}
	if q, ok := d.quality.of(t.ID); ok {
		rows = append(rows, info("Received: "+q.String(), q.measured(t.Seconds)))
	}
	return q2spot.Reply{Rows: rows}
}

// songActions is what can be done with a song at a press.
func (d *daemon) songActions(t yt.Track) []q2spot.Row {
	add, remove := "Add to Favorites", "Remove from Favorites"
	if d.signedIn() {
		add, remove = "Like", "Remove Like"
	}
	like := act("like", add, "", t.ID)
	if d.liked(t.ID) {
		like.Title = remove
	}
	rows := []q2spot.Row{act("radio", "Start Radio", "Music like this", t.ID), like}
	if d.signedIn() {
		lib := act("lib", "Save to Library", "", t.ID)
		if d.inLibrary(t) {
			lib.Title = "Remove from Library"
		}
		rows = append(rows, lib)
	}
	if !d.dl.has(t.ID) {
		rows = append(rows, act("dlid", "Download", "To the card, for playing offline", t.ID))
	}
	return rows
}

// setLibrary saves the song to the library or takes it out, with the list's token for it.
func (d *daemon) setLibrary(t yt.Track, on bool) q2spot.Reply {
	c, _ := d.yt()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	t, err := c.WithLibraryTokens(ctx, t)
	if err != nil {
		d.noteErr(err)
		return q2spot.Fail(q2spot.Error, errText(err))
	}
	tok := t.LibRemove
	if on {
		tok = t.LibAdd
	}
	if tok == "" {
		return q2spot.Fail(q2spot.Unavailable, "YouTube Music offers no library button for this song")
	}
	if err := c.Feedback(ctx, tok); err != nil {
		return q2spot.Fail(q2spot.Error, errText(err))
	}
	d.mu.Lock()
	if d.inLib == nil {
		d.inLib = map[string]bool{}
	}
	d.inLib[t.ID] = on
	songs := make([]yt.Track, 0, len(d.lib.Songs)+1) // in Songs and the shuffle at once
	if on {
		songs = append(songs, t)
	}
	for _, x := range d.lib.Songs {
		if x.ID != t.ID {
			songs = append(songs, x)
		}
	}
	d.lib.Songs = songs
	d.lib.At = time.Time{} // Songs is fetched again the next time it is shown
	d.mu.Unlock()
	if on {
		return q2spot.Reply{Message: "Saved to your library"}
	}
	return q2spot.Reply{Message: "Removed from your library"}
}

// addToPage lists the playlists a song can go into, New Playlist first.
func (d *daemon) addToPage(id string) q2spot.Reply {
	if !yt.ValidID(id) {
		return q2spot.Fail(q2spot.Bad, "Bad request")
	}
	pls, err := d.playlists()
	if err != nil {
		return q2spot.Fail(q2spot.Error, errText(err))
	}
	var rows []q2spot.Row
	if d.caps().Field {
		rows = append(rows, q2spot.Row{Kind: "field", URI: "newpl", Title: "New Playlist", Subtitle: "Type its name", Context: id})
	}
	for _, p := range pls {
		if p.ID == "LM" || p.ID == "SE" { // Liked Music and Episodes for Later: not playlists one adds to
			continue
		}
		rows = append(rows, act("addpl", p.Title, p.Artist, p.ID+" "+id))
	}
	if len(rows) == 0 {
		rows = append(rows, info("No playlists to add to", "Make one in YouTube Music"))
	}
	return q2spot.Reply{Rows: rows}
}
