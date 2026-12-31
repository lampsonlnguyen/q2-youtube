package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"q2-youtube/internal/q2spot"
	"q2-youtube/internal/yt"
)

// The Q2's YouTube page over Q2SPOT/1 (q2-pod's docs/librespot.md). A list row's URI is the op it
// opens and its Context the argument. A song row is an action "play" whose Context is
// "<list key> <index>:<videoId>", and a held Play/Pause on it sends its Position, "hold" (a menu) or "dlone",
// with that Context.
// List keys: "fav" (Favorites), "hist" (Recently Played), "v:<search>" (videos), "s:<search>" (YouTube
// Music's songs), "pl:<id>" (a playlist), "al:<id>" (an album), "pod:<id>" (a podcast), "sh:<shelf>" (a
// shelf's songs, explore.go), and with an account "lib" (Songs), "liked" (Liked Songs), "all" (both) and
// "ar:<id>" (a library artist's songs).

func info(title, sub string) q2spot.Row { return q2spot.Row{Kind: "info", Title: title, Subtitle: sub} }
func act(op, title, sub, ctx string) q2spot.Row {
	return q2spot.Row{Kind: "action", URI: op, Title: title, Subtitle: sub, Context: ctx}
}
func list(op, title, sub, ctx string) q2spot.Row {
	return q2spot.Row{Kind: "list", URI: op, Title: title, Subtitle: sub, Context: ctx}
}

var searchRow = q2spot.Row{Kind: "search", Title: "Search", Subtitle: "A song or an artist"}

func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

func ago(t time.Time) string {
	switch d := time.Since(t); {
	case t.IsZero():
		return "never"
	case d < 2*time.Minute:
		return "just now"
	case d < 2*time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d days ago", int(time.Since(t).Hours()/24))
}

func (d *daemon) handle(req q2spot.Request) (r q2spot.Reply) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("panic in %s: %v", req.Op, p)
			r = q2spot.Fail(q2spot.Error, "Something went wrong")
		}
	}()
	d.touch()
	switch req.Op {
	case "menu":
		return d.menu()
	case "account":
		return d.accountPage()
	case "signin":
		d.signin.start()
		return q2spot.Reply{Message: "Press again for the QR code"}
	case "stop":
		return d.stopApp()
	case "settings":
		return d.settingsPage()
	case "fmt", "compat", "find", "autoplay", "pictures", "reload", "signout", "forget":
		return d.settingsOp(req.Op)
	case "downloads":
		return d.dl.page(d.caps())
	case "dlpause", "dlresume", "dlretry", "dlclear", "dlcancel":
		return d.dl.op(req.Op)
	case "saved":
		return d.trackPage("dl", req.Arg(0))
	case "savedpl":
		return d.trackPage("dp:"+req.Arg(0), req.Arg(1))
	case "favs":
		return d.trackPage("fav", req.Arg(0))
	case "recent":
		return d.trackPage("hist", req.Arg(0))
	case "searches":
		return d.searchesPage()
	case "search", "svideos", "ssongs":
		return d.search(req)
	case "play", "shuffle":
		return d.play(req.Op == "shuffle", req.Arg(0))
	case "dlone", "dlall":
		return d.download(req.Op == "dlall", req.Arg(0))
	case "npsong", "hold", "radio", "like", "dlid":
		return d.songOp(req)
	case "home":
		return d.browsePage(yt.HomeID, req.Arg(0))
	case "explore":
		return d.browsePage(yt.ExploreID, req.Arg(0))
	case "page":
		return d.browsePage(req.Arg(0), req.Arg(1))
	case "shelf":
		return d.shelfPage(req.Arg(0), req.Arg(1))
	case "pl":
		if !yt.ValidPlaylistID(req.Arg(0)) {
			return q2spot.Fail(q2spot.Bad, "Bad request")
		}
		return d.trackPage("pl:"+req.Arg(0), req.Arg(1))
	case "album", "podcast":
		if !yt.ValidPage(req.Arg(0), "") {
			return q2spot.Fail(q2spot.Bad, "Bad request")
		}
		key := "al:"
		if req.Op == "podcast" {
			key = "pod:"
		}
		return d.trackPage(key+req.Arg(0), req.Arg(1))
	}
	if !d.signedIn() {
		return q2spot.Fail(q2spot.Login, "Sign in first")
	}
	switch req.Op {
	case "songs":
		return d.trackPage("lib", req.Arg(0))
	case "liked":
		return d.trackPage("liked", req.Arg(0))
	case "playlists":
		return d.playlistsPage()
	case "albums", "artists", "subs", "podcasts":
		return d.sectionPage(req.Op, req.Arg(0))
	case "artist":
		return d.artistPage(req.Arg(0), req.Arg(1))
	case "lib", "addto", "addpl", "newpl":
		return d.songOp(req)
	}
	return q2spot.Fail(q2spot.Unsupported, "Update YouTube")
}

func (d *daemon) menu() q2spot.Reply {
	if !d.signedIn() {
		d.cardSignIn()
	}
	var rows []q2spot.Row
	msg, favs, in := "", d.store.favs(), d.signedIn()
	var lib libCache
	var songs, liked string
	if in {
		d.signin.stop()
		lib = d.library()
		d.mu.Lock()
		loading, n, onLiked, lerr := d.loading, d.loadN, d.loadLiked, d.loadErr
		d.mu.Unlock()
		all := everything(lib)
		sub := plural(len(all), "song") + " · Songs and Liked"
		songs, liked = plural(len(lib.Songs), "song"), plural(len(lib.Liked), "song")
		switch {
		case lerr != "":
			sub = lerr
		case loading && len(all) == 0 && onLiked:
			sub = fmt.Sprintf("Loading Liked Songs… %d", n)
		case loading && len(all) == 0:
			sub = fmt.Sprintf("Loading your library… %d", n)
		}
		if loading {
			msg = "refresh"
			if onLiked {
				liked = fmt.Sprintf("Updating… %d", n)
			} else {
				songs = fmt.Sprintf("Updating… %d", n)
				if lib.At.IsZero() && len(lib.Liked) == 0 {
					liked = "After Songs"
				}
			}
		}
		rows = append(rows, act("shuffle", "Shuffle Library", sub, "all 0"))
	}
	n, on := d.dl.count(), d.online()
	switch {
	case in:
	case n > 0 && !on:
		rows = append(rows, list("saved", "Downloaded Songs", "No Wi-Fi: these still play", ""))
	default:
		rows = append(rows, list("explore", "Explore", "New releases, charts, moods & genres", ""))
	}
	// Search second: as the first row, the firmware shows it only as a small glass in the title bar
	rows = append(rows, searchRow)
	if n := len(d.store.searches()); n > 0 {
		rows = append(rows, list("searches", "Recent Searches", d.store.searches()[0], ""))
	}
	if n > 0 && (in || on) {
		sub := plural(n, "song")
		if !on {
			sub = "No Wi-Fi: these still play"
		}
		rows = append(rows, list("saved", "Downloaded Songs", sub, ""))
	}
	if in {
		rows = append(rows, list("home", "Home", "Picked for you", ""),
			list("explore", "Explore", "New releases, charts, moods & genres", ""),
			list("songs", "Songs", songs, ""),
			list("liked", "Liked Songs", liked, ""),
			list("playlists", "Playlists", "From your account", ""),
			list("albums", "Albums", d.sectionCount("albums", "album"), ""),
			list("artists", "Artists", d.sectionCount("artists", "artist"), ""),
			list("subs", "Subscriptions", "Artists you follow", ""),
			list("podcasts", "Podcasts", d.sectionCount("podcasts", "podcast"), ""))
	}
	if !in || len(favs) > 0 {
		sub := plural(len(favs), "song")
		if len(favs) == 0 {
			sub = "Tap the heart on Now Playing"
		}
		rows = append(rows, list("favs", "Favorites", sub, ""))
	}
	if h := d.store.history(); len(h) > 0 {
		rows = append(rows, list("recent", "Recently Played", h[0].Title, ""))
	}
	rows = append(rows, list("downloads", "Downloads", d.dl.summary(), ""))
	if !in {
		rows = append(rows, list("account", "Account", "Optional: your library and playlists", ""))
	}
	rows = append(rows, list("settings", "Settings", "", ""))
	return q2spot.Reply{Message: msg, Rows: rows}
}

// accountPage is the sign-in's: nothing else needs it.
func (d *daemon) accountPage() q2spot.Reply {
	if d.signedIn() {
		d.mu.Lock()
		name := d.au.Account
		d.mu.Unlock()
		return q2spot.Reply{Rows: []q2spot.Row{info("Signed in", name), act("signout", "Sign Out", "", "")}}
	}
	row := act("signin", "Sign In", "From a computer on this Wi-Fi", "")
	if d.signin.active() {
		row = q2spot.Row{Kind: "remote", Title: "Sign In", Subtitle: "Shows the address and PIN"}
	} else if msg := d.signin.result(); msg != "" {
		row.Subtitle = msg
	}
	return q2spot.Reply{Message: "refresh", Rows: []q2spot.Row{row,
		info("Or copy cookies.txt to the card's", ".youtube folder and open YouTube again"),
		info("Search, Favorites and Downloads", "work without an account")}}
}

func (d *daemon) search(req q2spot.Request) q2spot.Reply {
	q := strings.Join(strings.Fields(req.Arg(0)), " ")
	if q == "" {
		return q2spot.Reply{Rows: []q2spot.Row{searchRow}}
	}
	songs := req.Op == "ssongs" || req.Op == "search" && d.settings().Songs
	if req.Arg(1) == "" {
		d.store.searched(q)
	}
	if !d.waitOnline() {
		return d.trackPage("ds:"+q, req.Arg(1))
	}
	if songs {
		return d.trackPage("s:"+q, req.Arg(1))
	}
	return d.trackPage("v:"+q, req.Arg(1))
}

func (d *daemon) searchesPage() q2spot.Reply {
	rows := []q2spot.Row{searchRow}
	for _, q := range d.store.searches() {
		rows = append(rows, list("search", q, "", q))
	}
	return q2spot.Reply{Rows: rows}
}

func isSearch(key string) bool { return strings.HasPrefix(key, "v:") || strings.HasPrefix(key, "s:") }

// cardSignIn takes a cookies.txt (or a pasted Cookie header in it) copied to the app's folder.
func (d *daemon) cardSignIn() {
	p := filepath.Join(d.dir, "cookies.txt")
	b, err := os.ReadFile(p)
	if err != nil || !d.online() { // it stays there until YouTube can be asked
		return
	}
	d.mu.Lock()
	wait := time.Since(d.cardTry) < cardRetry // the menu asks every 2 s
	d.mu.Unlock()
	if wait {
		return
	}
	cookie, err := yt.NormalizeCookie(string(b))
	if err != nil {
		d.signin.fail("cookies.txt: " + err.Error())
		os.Remove(p)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if name, err := d.trySignIn(ctx, auth{Cookie: cookie, AuthUser: "0"}); err != nil {
		if !errors.Is(err, yt.ErrSignedOut) { // no Wi-Fi yet, say: the cookies may be good, so they stay
			d.mu.Lock()
			d.cardTry = time.Now()
			d.mu.Unlock()
			d.signin.fail("Trying again soon: " + errText(err))
			return
		}
		d.signin.fail("cookies.txt: " + errText(err))
	} else {
		log.Printf("signed in from cookies.txt as %s", name)
	}
	os.Remove(p) // the cookies are in auth.json now, or no good
}

// trySignIn checks a sign-in with YouTube and saves it; the account's name on success.
func (d *daemon) trySignIn(ctx context.Context, a auth) (string, error) {
	c := d.newClient(a)
	name, err := c.Account(ctx)
	if err != nil {
		return "", err
	}
	a.Account = name
	if err := d.setAuth(a); err != nil {
		return "", err
	}
	d.reloadLibrary()
	return name, nil
}

// tracks is a list's songs and title: the library's from the cache, a playlist's or a search's
// fetched (and kept listTTL).
func (d *daemon) tracks(key string) (string, []yt.Track, error) {
	switch key {
	case "fav":
		return "Favorites", d.store.favs(), nil
	case "hist":
		return "Recently Played", d.store.history(), nil
	}
	if isSaved(key) {
		title, t := d.savedList(key)
		return title, t, nil
	}
	lib := d.library()
	switch key {
	case "all":
		return "Library", everything(lib), nil
	case "lib":
		return "Songs", lib.Songs, nil
	case "liked":
		return "Liked Songs", lib.Liked, nil
	}
	if strings.HasPrefix(key, "sh:") {
		return d.shelfTracks(key[3:])
	}
	d.mu.Lock()
	if l, ok := d.lists[key]; ok && time.Since(l.at) < listTTL {
		d.mu.Unlock()
		return l.title, l.tracks, nil
	}
	c := d.client
	d.mu.Unlock()
	if !d.waitOnline() {
		return "", nil, errOffline
	}
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Second)
	defer cancel()
	var title string
	var t []yt.Track
	var err error
	switch {
	case strings.HasPrefix(key, "pl:"):
		id := key[3:]
		title = d.playlistTitle(id)
		t, err = c.PlaylistTracks(ctx, id, 5000, nil)
		if errors.Is(err, yt.ErrSignedOut) { // a public one opens without the sign-in
			if pub, perr := c.Anonymous().PlaylistTracks(ctx, id, 5000, nil); perr == nil && len(pub) > 0 {
				t, err = pub, nil
			}
		}
	case strings.HasPrefix(key, "al:"):
		title, t, err = c.AlbumTracks(ctx, key[3:])
		if errors.Is(err, yt.ErrSignedOut) {
			title, t, err = c.Anonymous().AlbumTracks(ctx, key[3:])
		}
	case strings.HasPrefix(key, "ar:"):
		title = d.nameOf(key[3:], "Artist")
		t, err = c.ArtistTracks(ctx, key[3:])
	case strings.HasPrefix(key, "pod:"):
		title = d.nameOf(key[4:], "Podcast")
		t, err = c.PodcastTracks(ctx, key[4:])
		for i := range t { // the rows don't say whose they are
			if t[i].Artist == "" {
				t[i].Artist = title
			}
		}
	case strings.HasPrefix(key, "v:"):
		title = key[2:]
		t, err = c.SearchVideos(ctx, key[2:])
	case strings.HasPrefix(key, "s:"):
		title = key[2:]
		t, err = c.SearchSongs(ctx, key[2:])
	default:
		return "", nil, fmt.Errorf("no list %q", key)
	}
	if err != nil {
		d.noteErr(err)
		return title, nil, err
	}
	d.mu.Lock()
	if len(t) > 0 { // an empty answer isn't kept: the next look asks again
		d.keepList(key, &cachedList{title: title, tracks: t, at: time.Now()})
	}
	d.mu.Unlock()
	return title, t, nil
}

func (d *daemon) playlistTitle(id string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if l, ok := d.lists["playlists"]; ok {
		for _, t := range l.tracks {
			if t.ID == id {
				return t.Title
			}
		}
	}
	if id == "LM" {
		return "Liked Music"
	}
	if t := d.names[id]; t != "" {
		return t
	}
	return "Playlist"
}

// playlists is the library's playlists (kept as tracks: id, title and subtitle are all the pages
// need), fetched again after listTTL or once a playlist was made.
func (d *daemon) playlists() ([]yt.Track, error) {
	d.mu.Lock()
	l, ok := d.lists["playlists"]
	c := d.client
	d.mu.Unlock()
	if ok && time.Since(l.at) < listTTL {
		return l.tracks, nil
	}
	if !d.waitOnline() {
		return nil, errOffline
	}
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Second)
	defer cancel()
	pls, err := c.Playlists(ctx)
	if err != nil {
		d.noteErr(err)
		return nil, err
	}
	l = &cachedList{at: time.Now()}
	for _, p := range pls {
		l.tracks = append(l.tracks, yt.Track{ID: p.ID, Title: p.Title, Artist: p.Subtitle})
	}
	d.mu.Lock()
	d.lists["playlists"] = l
	d.mu.Unlock()
	return l.tracks, nil
}

func (d *daemon) playlistsPage() q2spot.Reply {
	pls, err := d.playlists()
	if err != nil {
		return q2spot.Fail(q2spot.Error, errText(err))
	}
	var rows []q2spot.Row
	if d.caps().Field {
		rows = append(rows, q2spot.Row{Kind: "field", URI: "newpl", Title: "New Playlist", Subtitle: "Type its name"})
	}
	if len(pls) == 0 {
		rows = append(rows, info("No playlists yet", "Make one here or in YouTube Music"))
	}
	for _, p := range pls {
		rows = append(rows, list("pl", p.Title, p.Artist, p.ID))
	}
	return q2spot.Reply{Rows: rows}
}

func subtitle(t yt.Track) string {
	parts := []string{}
	for _, s := range []string{t.Artist, t.Album} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	if t.Seconds > 0 {
		parts = append(parts, clock(t.Seconds))
	}
	return strings.Join(parts, " · ")
}

func clock(s int) string {
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// trackPage is a list's songs from cursor (a row offset) on, its Shuffle and Download All rows (a
// search's: the other kind of search) first on the first page.
func (d *daemon) trackPage(key, cursor string) q2spot.Reply {
	_, tracks, err := d.tracks(key)
	if err != nil {
		if cursor != "" {
			return q2spot.Fail(q2spot.Error, errText(err))
		}
		return q2spot.Reply{Rows: []q2spot.Row{info("Couldn't load this list", errText(err))}}
	}
	var lead []q2spot.Row
	if isSearch(key) {
		other := list("ssongs", "Songs", "The same search on YouTube Music", key[2:])
		if key[0] == 's' {
			other = list("svideos", "Videos", "The same search on all of YouTube", key[2:])
		}
		lead = []q2spot.Row{searchRow, other}
	} else if strings.HasPrefix(key, "ds:") {
		lead = []q2spot.Row{searchRow, info("No Wi-Fi", "Found in your downloaded songs")}
	}
	if len(tracks) == 0 {
		d.mu.Lock()
		loading := d.loading
		d.mu.Unlock()
		switch {
		case loading && (key == "lib" || key == "liked"):
			return q2spot.Reply{Message: "refresh", Rows: []q2spot.Row{info("Loading your library…", "")}}
		case isSearch(key) || strings.HasPrefix(key, "ds:"):
			return q2spot.Reply{Rows: append(lead, info("Nothing found", ""))}
		case key == "fav":
			return q2spot.Reply{Rows: []q2spot.Row{info("No favorites yet", "Tap the heart on Now Playing")}}
		}
		return q2spot.Reply{Rows: []q2spot.Row{info("No songs here", "")}}
	}
	hold := d.holdOp()
	var mine map[string]bool
	if isSearch(key) && d.signedIn() {
		mine = d.librarySet()
	}
	rows := make([]q2spot.Row, len(tracks))
	for i, t := range tracks {
		rows[i] = d.songRow(key, i, t, hold, mine)
	}
	if !isSearch(key) && !strings.HasPrefix(key, "ds:") {
		lead = []q2spot.Row{act("shuffle", "Shuffle", plural(len(tracks), "song"), key+" 0")}
		if key != "hist" && !isSaved(key) {
			lead = append(lead, act("dlall", "Download All", "To the card, for playing offline", key+" 0"))
		}
	}
	if id, ok := strings.CutPrefix(key, "ar:"); ok {
		lead = append(lead, list("page", "Artist's Page", "Albums, top songs and more", strings.TrimPrefix(id, "MPLA")))
	}
	r := d.paged(lead, rows, cursor)
	of := map[string]yt.Track{}
	for _, row := range r.Rows {
		if _, i, _, ok := listArg(row.Context); ok && row.URI == "play" && i < len(tracks) {
			of[row.Context] = tracks[i]
		}
	}
	d.pictures(r.Rows, of)
	return r
}

// holdOp is what a held Play/Pause on a song asks for: its menu, where the firmware shows one.
func (d *daemon) holdOp() string {
	if d.caps().Options {
		return "hold"
	}
	return "dlone"
}

// Long lists: on Q2 Pod with "window" a window of winRows rows at a time (the firmware fetches its
// pages itself), else pages with More…. The lead rows are only on the list's first page.
const (
	winReply = 45
	winRows  = 10 * winReply
)

func (d *daemon) paged(lead, rows []q2spot.Row, cursor string) q2spot.Reply {
	c := d.caps()
	off, _ := strconv.Atoi(cursor)
	off = max(0, min(off, len(rows)))
	var r q2spot.Reply
	if off == 0 {
		r.Rows = append(r.Rows, lead...)
	}
	if c.Window && off > 0 && off%winRows == 0 {
		prev := ""
		if off > winRows {
			prev = strconv.Itoa(off - winRows)
		}
		r.Rows = append(r.Rows, q2spot.Row{Kind: "page", URI: "prev", Title: "Previous page", Context: prev})
	}
	room := q2spot.MaxRows - len(r.Rows) - 1
	if c.Window {
		room = min(room, winRows-off%winRows)
	}
	end := min(off+room, len(rows))
	r.Rows = append(r.Rows, rows[off:end]...)
	if n := fit(r.Rows); n < len(r.Rows) {
		end -= len(r.Rows) - n
		r.Rows = r.Rows[:n]
	}
	if end < len(rows) {
		if c.Window && end%winRows == 0 {
			r.Rows = append(r.Rows, q2spot.Row{Kind: "page", URI: "next", Title: "Next page", Context: strconv.Itoa(end)})
		} else {
			r.Cursor = strconv.Itoa(end)
		}
	}
	if c.Pages && r.Cursor != "" {
		r.Message = "pages"
	}
	return r
}

// fit is how many of rows one reply carries in 64 KiB.
func fit(rows []q2spot.Row) int {
	r := q2spot.Reply{Message: strings.Repeat("x", q2spot.MaxMessage), Cursor: "9999999999", Rows: rows}
	_, kept := r.Encode("99999999999999999999")
	return max(kept, 1)
}

// listArg splits "<key> <index>" or "<key> <index>:<videoId>": the index is after the last space, as
// a search's key may hold spaces (and end in a number).
func listArg(arg string) (key string, i int, id string, ok bool) {
	j := strings.LastIndexByte(arg, ' ')
	if j <= 0 {
		return "", 0, "", false
	}
	n, id, _ := strings.Cut(arg[j+1:], ":")
	v, err := strconv.Atoi(n)
	if err != nil || v < 0 {
		return "", 0, "", false
	}
	return arg[:j], v, id, true
}

// pick is the list a row's Context names and the row's place in it. The list may have changed since
// it was drawn (Recently Played does with every song), so a row goes by its video, not its index.
func (d *daemon) pick(arg string) (key, title string, tracks []yt.Track, i int, fail *q2spot.Reply) {
	no := func(status, msg string) *q2spot.Reply { r := q2spot.Fail(status, msg); return &r }
	key, i, id, ok := listArg(arg)
	if !ok {
		return "", "", nil, 0, no(q2spot.Bad, "Bad request")
	}
	title, tracks, err := d.tracks(key)
	if err != nil {
		if t, ok := d.dl.savedTrack(id); ok && d.dl.has(id) {
			return key, title, []yt.Track{t}, 0, nil // its list needs the network, the song doesn't
		}
		return "", "", nil, 0, no(q2spot.Error, errText(err))
	}
	if id != "" && (i >= len(tracks) || tracks[i].ID != id) {
		i = slices.IndexFunc(tracks, func(t yt.Track) bool { return t.ID == id })
		if i < 0 {
			t, ok := d.findTrack(id)
			if !ok {
				return "", "", nil, 0, no(q2spot.Unavailable, "Song not found")
			}
			tracks, i = []yt.Track{t}, 0
		}
	}
	if i >= len(tracks) {
		return "", "", nil, 0, no(q2spot.Unavailable, "No songs here")
	}
	return key, title, tracks, i, nil
}

func (d *daemon) play(shuffle bool, arg string) q2spot.Reply {
	if !d.caps().URLs {
		return q2spot.Fail(q2spot.Unsupported, "Needs Q2 Pod 1.7.3 or later")
	}
	key, _, tracks, i, fail := d.pick(arg)
	if fail != nil {
		return *fail
	}
	if !d.online() && (shuffle || !d.dl.has(tracks[i].ID)) {
		d.waitOnline()
	}
	if !d.online() {
		if !shuffle && !d.dl.has(tracks[i].ID) {
			return q2spot.Fail(q2spot.Offline, offlineText)
		}
		if tracks, i = d.onlySaved(tracks, i); len(tracks) == 0 {
			return q2spot.Fail(q2spot.Offline, "No Wi-Fi, and none of these are downloaded")
		}
	} else if !shuffle && isSearch(key) && !d.settings().NoAutoplay {
		// the next results are mostly the same song again: music like it follows instead
		return d.startRadio(tracks[i], tracks[i+1:])
	}
	if shuffle {
		tracks = shuffled(tracks)
		i = 0
	}
	if err := d.q.start(tracks, i, shuffle, false); err != nil {
		return q2spot.Fail(q2spot.Error, errText(err))
	}
	if shuffle {
		if d.caps().Now {
			return q2spot.Reply{Message: "Shuffling " + plural(len(tracks), "song") + ", on repeat"}
		}
		return q2spot.Reply{Message: "Shuffling " + plural(len(tracks), "song")}
	}
	return q2spot.Reply{Message: "Playing " + q2spot.Cut(tracks[i].Title, 100)}
}

// startRadio plays t and then music like it, as YouTube Music's radio of t has it; instead follows
// when YouTube has no radio for it.
func (d *daemon) startRadio(t yt.Track, instead []yt.Track) q2spot.Reply {
	if !d.caps().URLs {
		return q2spot.Fail(q2spot.Unsupported, "Needs Q2 Pod 1.7.3 or later")
	}
	if !d.waitOnline() {
		return q2spot.Fail(q2spot.Offline, "Start Radio needs Wi-Fi")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _ := d.yt()
	if !d.dl.has(t.ID) {
		go func() { // it gets ready meanwhile, so the wait for the radio costs nothing
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			d.heads.get(ctx, t.ID, d.settings().stream(), false)
		}()
	}
	more, err := c.Radio(ctx, t.ID)
	if err != nil {
		log.Printf("radio of %s: %v", t.ID, err)
	}
	more = without(more, t.ID)
	radio := len(more) > 0
	if !radio {
		more = instead
	}
	if err := d.q.start(append([]yt.Track{t}, more...), 0, false, radio); err != nil {
		return q2spot.Fail(q2spot.Error, errText(err))
	}
	return q2spot.Reply{Message: "Playing " + q2spot.Cut(t.Title, 100)}
}

func (d *daemon) download(all bool, arg string) q2spot.Reply {
	key, title, tracks, i, fail := d.pick(arg)
	if fail != nil {
		return *fail
	}
	if !all {
		n := d.dl.add([]yt.Track{tracks[i]}, "")
		if n == 0 {
			return q2spot.Reply{Message: "Already on the card"}
		}
		if !d.online() {
			return q2spot.Reply{Message: "Downloads once there is Wi-Fi"}
		}
		return q2spot.Reply{Message: "Downloading " + q2spot.Cut(tracks[i].Title, 90)}
	}
	playlist := ""
	if strings.HasPrefix(key, "pl:") || key == "liked" || key == "fav" {
		playlist = title
		if key == "fav" {
			playlist = "YouTube Favorites"
		}
	}
	n := d.dl.add(tracks, playlist)
	if n == 0 {
		return q2spot.Reply{Message: "All on the card already"}
	}
	return q2spot.Reply{Message: "Downloading " + plural(n, "song")}
}

// toggle is an on/off setting: a switch where the firmware draws them.
func toggle(c caps, op, title string, on bool) q2spot.Row {
	v := "Off"
	if on {
		v = "On"
	}
	r := act(op, title, v, "")
	if c.Switch {
		r.Kind, r.Subtitle = "switch", strings.ToLower(v)
	}
	return r
}

func (d *daemon) settingsPage() q2spot.Reply {
	s, c := d.settings(), d.caps()
	d.mu.Lock()
	a, lib, problem := d.au, d.lib, d.problem
	d.mu.Unlock()
	format, find := "AAC (m4a)", "Videos: all of YouTube"
	if s.Format == "opus" {
		format = "Opus (WebM)"
	}
	if s.Songs {
		find = "Songs: YouTube Music"
	}
	rows := []q2spot.Row{act("find", "Search Finds", find, ""),
		toggle(c, "autoplay", "Autoplay Similar Music", !s.NoAutoplay)}
	if c.Art {
		rows = append(rows, toggle(c, "pictures", "Thumbnails", !s.NoPictures))
	}
	rows = append(rows, act("fmt", "Stream Format", format, ""), toggle(c, "compat", "Compatibility Mode", s.Compat))
	if a.Cookie != "" {
		rows = append(rows, act("reload", "Refresh Library", plural(len(lib.Songs), "song")+" · "+ago(lib.At), ""),
			act("signout", "Sign Out", a.Account, ""))
	}
	rows = append(rows, act("forget", "Clear History", "Recently Played and Recent Searches", ""),
		act("stop", "Stop YouTube", "Pauses its music and frees its memory", ""))
	if problem != "" {
		rows = append(rows, info("Last playback problem", problem))
	}
	rows = append(rows, info("Version", version))
	return q2spot.Reply{Rows: rows}
}

// again is whether op was pressed within the last 5 seconds: what can't be undone takes two presses.
func (d *daemon) again(op string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	second := d.pressed == op && time.Since(d.pressedAt) < 5*time.Second
	d.pressed, d.pressedAt = op, time.Now()
	return second
}

func (d *daemon) settingsOp(op string) q2spot.Reply {
	s := d.settings()
	msg := "Applies to the next songs you play"
	switch op {
	case "fmt":
		if s.Format == "opus" {
			s.Format = "m4a"
		} else {
			s.Format = "opus"
		}
	case "compat":
		s.Compat = !s.Compat
		if s.Compat {
			msg = "On from the next song. Seeking won't work"
		}
	case "find":
		s.Songs, msg = !s.Songs, ""
	case "autoplay":
		s.NoAutoplay, msg = !s.NoAutoplay, ""
	case "pictures":
		s.NoPictures, msg = !s.NoPictures, ""
		if s.NoPictures {
			d.art.clear()
		}
	case "forget":
		if !d.again(op) {
			return q2spot.Reply{Message: "Press again to clear"}
		}
		d.store.clearHistory()
		return q2spot.Reply{Message: "History cleared"}
	case "reload":
		if !d.signedIn() {
			return q2spot.Fail(q2spot.Login, "Sign in first")
		}
		if !d.waitOnline() {
			return q2spot.Fail(q2spot.Offline, "Needs Wi-Fi")
		}
		d.forgetSections()
		d.reloadLibrary()
		return q2spot.Reply{Message: "Refreshing your library"}
	case "signout":
		if !d.again(op) {
			return q2spot.Reply{Message: "Press again to sign out"}
		}
		d.setAuth(auth{})
		return q2spot.Reply{Message: "Signed out"}
	}
	if err := d.saveSettings(s); err != nil {
		log.Printf("settings: %v", err)
		return q2spot.Fail(q2spot.Error, "Couldn't save to the card")
	}
	return q2spot.Reply{Message: msg}
}
