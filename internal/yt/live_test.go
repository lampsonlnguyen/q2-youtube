package yt

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"testing"
	"time"
)

// TestLivePages asks the real YouTube Music, without an account, when Q2YTM_LIVE is set.
func TestLivePages(t *testing.T) {
	if os.Getenv("Q2YTM_LIVE") == "" {
		t.Skip("Q2YTM_LIVE not set")
	}
	c := New(&http.Client{Timeout: 30 * time.Second}, "", "", "")
	ctx := context.Background()
	show := func(id, params string) []Shelf {
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		at := time.Now()
		s, err := c.BrowsePage(ctx, id, params)
		if err != nil || len(s) == 0 {
			t.Fatalf("%s: %d shelves, %v", id, len(s), err)
		}
		runtime.ReadMemStats(&b)
		fmt.Printf("== %s %s (%v, %d MB allocated)\n", id, params, time.Since(at).Round(time.Millisecond), (b.TotalAlloc-a.TotalAlloc)>>20)
		for _, x := range s {
			i := x.Items[0]
			fmt.Printf("   %-32q %3d  more=%v  first: %s %q / %q %s\n", x.Title, len(x.Items), x.More != nil, i.Kind, i.Title, i.Subtitle, i.Track.Artist)
		}
		return s
	}
	show(HomeID, "")
	seen := map[string]bool{}
	var open func(s []Shelf, depth int)
	open = func(s []Shelf, depth int) {
		for _, x := range s {
			its := x.Items[:1]
			if x.Title == "" && depth == 0 {
				its = x.Items
			}
			if x.More != nil {
				its = append(append([]Item{}, its...), *x.More)
			}
			for _, i := range its {
				k := i.Kind
				if k == KindPage {
					k = i.ID
				}
				if seen[k] || depth > 2 {
					continue
				}
				seen[k] = true
				switch i.Kind {
				case KindPage, KindArtist:
					open(show(i.ID, i.Params), depth+1)
				case KindAlbum:
					title, tr, err := c.AlbumTracks(ctx, i.ID)
					if err != nil || len(tr) == 0 || tr[0].Artist == "" || tr[0].Album == "" || tr[0].Thumb == "" {
						t.Errorf("album %s: %q %+v %v", i.ID, title, tr, err)
					}
				case KindPlaylist:
					tr, err := c.PlaylistTracks(ctx, i.ID, 100, nil)
					if err != nil || len(tr) == 0 {
						t.Errorf("playlist %s: %d %v", i.ID, len(tr), err)
					}
				}
			}
		}
	}
	open(show(ExploreID, ""), 0)
	fmt.Println(seen)
}

// TestLivePodcast opens a podcast without an account.
func TestLivePodcast(t *testing.T) {
	if os.Getenv("Q2YTM_LIVE") == "" {
		t.Skip("Q2YTM_LIVE not set")
	}
	c := New(&http.Client{Timeout: 30 * time.Second}, "", "", "")
	tr, err := c.PodcastTracks(context.Background(), "MPSPPLxq_lXOUlvQDUNyoBYLkN8aVt5yAwEtG9")
	if err != nil || len(tr) == 0 || tr[0].Thumb == "" {
		t.Fatalf("%d episodes, %v", len(tr), err)
	}
	fmt.Printf("%d episodes, first %+v\n", len(tr), tr[0])
}
