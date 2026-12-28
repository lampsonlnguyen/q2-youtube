package main

import (
	"os"
	"strings"
	"time"
)

// The app ends by itself once nothing has used it for a while, so its memory goes back to the Q2:
// its page starts it again, and so does a queued song on firmware with the "wake" word. Without that
// word it stays, as a song of its queue couldn't play.

const idleAfter = 20 * time.Minute

func (d *daemon) touch() { d.used.Store(time.Now().UnixNano()) }

func (d *daemon) idle(now time.Time) bool {
	if now.Sub(time.Unix(0, d.used.Load())) < idleAfter || d.serving.Load() > 0 || d.signin.active() || !d.caps().Wake {
		return false
	}
	d.dl.mu.Lock()
	busy := d.dl.current != nil || len(d.dl.st.Queue) > 0 && !d.dl.st.Paused && d.online()
	d.dl.mu.Unlock()
	d.mu.Lock()
	busy = busy || d.loading
	d.mu.Unlock()
	if busy {
		return false
	}
	b, _ := os.ReadFile(d.q.nowFile())
	f := strings.Split(strings.TrimSpace(string(b)), "\t")
	return len(f) < 3 || f[2] == "stopped"
}
