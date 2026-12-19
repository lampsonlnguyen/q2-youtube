package main

import (
	"log"
	"os"
	"strings"
	"sync"

	"q2-youtube/internal/yt"
)

// What the app keeps without a YouTube account: favorites, what was played and what was searched
// for, in userdata/ on the card.

const (
	historyMax  = 200
	searchesMax = 20
)

type store struct {
	d *daemon

	mu       sync.Mutex
	Favs     []yt.Track // newest first
	History  []yt.Track // newest first
	Searches []string   // newest first
}

func newStore(d *daemon) *store {
	s := &store{d: d}
	readJSON(d.path("favorites.json"), &s.Favs)
	readJSON(d.path("history.json"), &s.History)
	readJSON(d.path("searches.json"), &s.Searches)
	return s
}

func (s *store) write(name string, v any) {
	if err := writeJSON(s.d.path(name), v, 0o644); err != nil {
		log.Printf("%s: %v", name, err)
	}
}

func without(l []yt.Track, id string) []yt.Track {
	out := make([]yt.Track, 0, len(l)+1)
	for _, t := range l {
		if t.ID != id {
			out = append(out, t)
		}
	}
	return out
}

// plain is a track without its account's library tokens, which expire.
func plain(t yt.Track) yt.Track { t.LibAdd, t.LibRemove, t.InLib = "", "", false; return t }

func (s *store) favs() []yt.Track    { s.mu.Lock(); defer s.mu.Unlock(); return s.Favs }
func (s *store) history() []yt.Track { s.mu.Lock(); defer s.mu.Unlock(); return s.History }
func (s *store) searches() []string  { s.mu.Lock(); defer s.mu.Unlock(); return s.Searches }

func (s *store) isFav(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.Favs {
		if t.ID == id {
			return true
		}
	}
	return false
}

func (s *store) setFav(t yt.Track, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	was := len(s.Favs)
	l := without(s.Favs, t.ID)
	if on {
		l = append([]yt.Track{plain(t)}, l...)
	} else if len(l) == was {
		return
	}
	s.Favs = l
	s.write("favorites.json", l)
}

func (s *store) played(t yt.Track) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.History) > 0 && s.History[0].ID == t.ID {
		return
	}
	l := append([]yt.Track{plain(t)}, without(s.History, t.ID)...)
	s.History = l[:min(len(l), historyMax)]
	s.write("history.json", s.History)
}

func (s *store) searched(q string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.Searches) > 0 && s.Searches[0] == q {
		return
	}
	l := []string{q}
	for _, o := range s.Searches {
		if !strings.EqualFold(o, q) && len(l) < searchesMax {
			l = append(l, o)
		}
	}
	s.Searches = l
	s.write("searches.json", l)
}

func (s *store) clearHistory() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.History, s.Searches = nil, nil
	os.Remove(s.d.path("history.json"))
	os.Remove(s.d.path("searches.json"))
}
