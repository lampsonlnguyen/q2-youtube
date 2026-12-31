package main

import (
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"q2-youtube/internal/q2"
	"q2-youtube/internal/q2spot"
)

// Stop YouTube, in Settings: the app ends and all its memory is free (its own and, as the launcher's loop ends with an exit of 0, its files in /tmp). "stop" is the op
// Q2 Pod reserves for it (docs/librespot.md): once it is answered ok the firmware leaves the page and
// counts the app as stopped. Its row in Streaming starts it again.
//
// Its music is paused first: a song cut off by the app's end reads as finished, and the firmware
// starts the app again ("wake") to serve the next one.

var (
	pauseWait = 3 * time.Second        // the firmware looks for a .sleep every half second
	replyWait = 300 * time.Millisecond // for the answer to reach the firmware
	stopWait  = 2 * time.Second        // for the app to put things away
)

func (d *daemon) sockFile() string { return filepath.Join(d.tmp, "q2-"+appID+".browse.sock") }

func (d *daemon) stopApp() q2spot.Reply {
	if !d.pauseMusic() {
		return q2spot.Fail(q2spot.Error, "Pause the music first, then stop the app")
	}
	go func() {
		time.Sleep(replyWait)
		d.cardLog("stopped from Settings")
		done := make(chan struct{})
		go func() { d.shutdown(); close(done) }()
		select {
		case <-done:
		case <-time.After(stopWait): // something hangs: end all the same
		}
		os.Remove(d.sockFile())
		d.exit()
	}()
	return q2spot.Reply{}
}

// pauseMusic pauses the app's own music, through the firmware's sleep timer set to now; whether none
// of it plays any more. Music from elsewhere (the card, another app) is left alone.
func (d *daemon) pauseMusic() bool {
	if !d.playing() {
		return true
	}
	if !d.caps().Sleep {
		return false
	}
	p := filepath.Join(d.tmp, "q2-"+appID+".sleep")
	if err := q2.WriteFile(p, []byte("until "+strconv.FormatInt(time.Now().Unix(), 10)+"\n")); err != nil {
		log.Printf("stop: %v", err)
		return false
	}
	for end := time.Now().Add(pauseWait); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if !d.playing() {
			return true
		}
	}
	os.Remove(p) // not taken: it mustn't pause something later
	return false
}

// playing is whether the player plays the app's queue. The queue may be one from before the app
// last started, so its seq isn't compared: only the app's own queues are told in its .now.
func (d *daemon) playing() bool {
	if !d.caps().Now {
		return d.serving.Load() > 0
	}
	b, _ := os.ReadFile(d.q.nowFile())
	f := strings.Split(strings.TrimSpace(string(b)), "\t")
	return len(f) >= 3 && f[2] == "playing"
}
