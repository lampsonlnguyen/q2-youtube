package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"q2-youtube/internal/yt"
)

// Hearts (q2-pod's docs/internals.md, "Hearts"): a tap on Now Playing's heart for one of this
// app's streamed songs appends "item<TAB><0|1><TAB><videoId>" to the card's .youtube/fav.log, and
// for a downloaded song (under "YouTube", q2app's favdir) "path<TAB><0|1><TAB><path>". The
// app takes the file by renaming it and puts each song in Favorites, or likes it on the account.

func (d *daemon) takeFavs() {
	if d.signedIn() && !d.online() {
		return // the account takes them once there is Wi-Fi
	}
	logf := filepath.Join(d.dir, "fav.log")
	aside := logf + ".taking"
	if _, err := os.Stat(aside); err != nil {
		if os.Rename(logf, aside) != nil {
			return
		}
		time.Sleep(200 * time.Millisecond) // a write the firmware had begun
	}
	b, err := os.ReadFile(aside)
	if err != nil {
		return
	}
	last := map[string]bool{}
	var order []string
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(strings.TrimRight(line, "\r"), "\t")
		if len(f) != 3 || f[1] != "0" && f[1] != "1" {
			continue
		}
		id := f[2]
		if f[0] == "path" {
			id = d.dl.pathID(f[2])
		} else if f[0] != "item" {
			continue
		}
		if id == "" {
			continue
		}
		if _, seen := last[id]; !seen {
			order = append(order, id)
		}
		last[id] = f[1] == "1"
	}
	for _, id := range order {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		t, ok := d.findTrack(id)
		if !ok {
			t = yt.Track{ID: id, Title: id}
		}
		err := d.heart(ctx, t, last[id])
		cancel()
		if err != nil {
			log.Printf("heart %s: %v", id, err)
			return // the file stays aside; the next tick tries again
		}
	}
	os.Remove(aside)
}
