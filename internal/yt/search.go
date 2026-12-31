package yt

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"unicode"
)

const searchPages = 3 // of about 20 songs each

// SearchSongs is the songs YouTube Music finds for q, official releases only (its Songs, which hold no
// users' videos), without karaoke, tributes and the like. When q is an artist's name ("madonna",
// or "maddona"), it is that artist's songs alone, as the artist's page lists them.
//
// It needs no account: when YouTube refuses the sign-in it goes on without it.
func (c *Client) SearchSongs(ctx context.Context, q string) ([]Track, error) {
	t, err := c.search(ctx, q)
	if errors.Is(err, ErrSignedOut) {
		return c.anonymous().search(ctx, q)
	}
	return t, err
}

func (c *Client) anonymous() *Client {
	a := New(c.HTTP, "", "", "")
	a.Now, a.MusicBase, a.YTBase = c.Now, c.MusicBase, c.YTBase
	return a
}

func (c *Client) search(ctx context.Context, q string) ([]Track, error) {
	resp, err := c.music(ctx, "search", map[string]any{"query": q, "params": searchSongs}, "")
	if err != nil {
		return nil, err
	}
	p := parsePage(resp)
	found := p.tracks
	name, id := artistMeant(q, found)
	if id != "" {
		if t := byArtist(c.artistSongs(ctx, id), name); len(t) > 0 {
			return official(t, q), nil
		}
	}
	for i := 1; i < searchPages; i++ {
		var next map[string]any
		switch {
		case p.next != "":
			next, err = c.music(ctx, "search", map[string]any{"continuation": p.next}, "")
		case p.oldNext != "":
			t := url.QueryEscape(p.oldNext)
			next, err = c.music(ctx, "search", map[string]any{"query": q, "params": searchSongs},
				"ctoken="+t+"&continuation="+t+"&type=next")
		default:
			err = errors.New("no more")
		}
		if err != nil {
			break // what is found so far will do
		}
		p = parsePage(next)
		found = append(found, p.tracks...)
	}
	if name != "" {
		found = byArtist(found, name)
	}
	return official(found, q), nil
}

// artistSongs is every song of an artist's page (its Top songs' whole list), nil when there is none.
func (c *Client) artistSongs(ctx context.Context, id string) []Track {
	resp, err := c.music(ctx, "browse", map[string]any{"browseId": id}, "")
	if err != nil {
		return nil
	}
	list := ""
	walk(resp, func(m map[string]any) bool {
		s := asMap(m["musicShelfRenderer"])
		if s == nil {
			return list == ""
		}
		if b := str(s, "bottomEndpoint", "browseEndpoint", "browseId"); list == "" && strings.HasPrefix(b, "VL") {
			list = b
		}
		return false
	})
	if list == "" {
		return nil
	}
	t, err := c.PlaylistTracks(ctx, list, 300, nil)
	if errors.Is(err, ErrSignedOut) { // YouTube answers old cookies as if there were none
		t, _ = c.anonymous().PlaylistTracks(ctx, list, 300, nil)
	}
	return t
}

// artistMeant is the artist whose name q is, "" when q is something else, such as a title: one who
// sings at least three of the songs found, under q's name, or nearly (a slip or two in a long
// name, unless a song is called just that).
func artistMeant(q string, found []Track) (name, id string) {
	want := fold(q)
	if want == "" {
		return "", ""
	}
	type hit struct {
		n    int
		name string
		id   string
	}
	exact, near := map[string]*hit{}, map[string]*hit{}
	slips := 0
	if n := len([]rune(want)); n >= 7 {
		slips = 2
	} else if n >= 5 {
		slips = 1
	}
	for _, t := range found {
		if fold(t.Title) == want {
			slips = 0
		}
	}
	for _, t := range found {
		for i, a := range t.artists {
			f := fold(a)
			m := exact
			if f != want {
				if slips == 0 || distance(f, want) > slips {
					continue
				}
				m = near
			}
			if m[f] == nil {
				m[f] = &hit{name: a}
			}
			m[f].n++
			if m[f].id == "" {
				m[f].id = t.artistIDs[i]
			}
		}
	}
	for _, m := range []map[string]*hit{exact, near} {
		var best *hit
		for _, h := range m {
			if h.n >= 3 && (best == nil || h.n > best.n) {
				best = h
			}
		}
		if best != nil {
			return best.name, best.id
		}
	}
	return "", ""
}

func byArtist(t []Track, name string) []Track {
	want := fold(name)
	var out []Track
	for _, x := range t {
		for _, a := range x.artists {
			if fold(a) == want {
				out = append(out, x)
				break
			}
		}
	}
	return out
}

// imitations mark a recording that isn't the artist's own, in its title, artist or album.
var imitations = []string{"karaoke", "tribute", "tributo a", "tributo al", "originally performed", "in the style of", "made famous by",
	"made popular by", "as made famous", "backing track", "pista musical", "sing along", "singalong", "cover version", "cover by", "cover de",
	"cover band", "covers", "lullaby version", "lullaby renditions", "music box version", "8 bit version", "8 bit"}

// official drops karaoke, tributes and covers that say so, and repeats, unless q asks for them.
func official(t []Track, q string) []Track {
	asked := " " + fold(q) + " "
	seen := map[string]bool{}
	var out []Track
next:
	for _, x := range t {
		if seen[x.ID] {
			continue
		}
		seen[x.ID] = true
		title := strings.ToLower(x.Title)
		if !strings.Contains(asked, " cover ") && (strings.Contains(title, "(cover") || strings.Contains(title, "[cover") || strings.Contains(title, "cover)") || strings.Contains(title, "cover]")) {
			continue
		}
		text := " " + fold(x.Title) + " | " + fold(x.Artist) + " | " + fold(x.Album) + " "
		for _, w := range imitations {
			if strings.Contains(text, " "+w+" ") && !strings.Contains(asked, " "+w+" ") {
				continue next
			}
		}
		out = append(out, x)
	}
	return out
}

var accents = strings.NewReplacer("á", "a", "à", "a", "â", "a", "ä", "a", "ã", "a", "å", "a", "é", "e", "è", "e", "ê", "e", "ë", "e",
	"í", "i", "ì", "i", "î", "i", "ï", "i", "ó", "o", "ò", "o", "ô", "o", "ö", "o", "õ", "o", "ø", "o", "ú", "u", "ù", "u", "û", "u", "ü", "u",
	"ñ", "n", "ç", "c", "ý", "y", "&", " and ")

// fold is s to compare names by: lower case, no accents or punctuation, no article in front.
func fold(s string) string {
	s = accents.Replace(strings.ToLower(s))
	f := strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if len(f) > 1 {
		switch f[0] {
		case "the", "los", "las", "el", "la":
			f = f[1:]
		}
	}
	return strings.Join(f, " ")
}

// distance is the edits (a letter more, less or other) between a and b.
func distance(a, b string) int {
	x, y := []rune(a), []rune(b)
	row := make([]int, len(y)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(x); i++ {
		diag := row[0]
		row[0] = i
		for j := 1; j <= len(y); j++ {
			d := diag
			if x[i-1] != y[j-1] {
				d = 1 + min(diag, row[j], row[j-1])
			}
			diag, row[j] = row[j], d
		}
	}
	return row[len(y)]
}

// WithLibraryTokens is t with the tokens that save it to the library and take it out, asked of the
// song's own page when the list it came from had none (one read without the sign-in).
func (c *Client) WithLibraryTokens(ctx context.Context, t Track) (Track, error) {
	if t.LibAdd != "" && t.LibRemove != "" {
		return t, nil
	}
	resp, err := c.music(ctx, "next", map[string]any{"videoId": t.ID, "isAudioOnly": true, "enablePersistentPlaylistPanel": true}, "")
	if err != nil {
		return t, err
	}
	if known, in := loggedIn(resp); known && !in {
		return t, ErrSignedOut
	}
	walk(resp, func(m map[string]any) bool {
		r := asMap(m["playlistPanelVideoRenderer"])
		if r == nil {
			return true
		}
		if str(r, "videoId") == t.ID {
			libraryTokens(r["menu"], &t)
		}
		return false
	})
	return t, nil
}
