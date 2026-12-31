package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"q2-youtube/internal/yt"
)

// What the app holds of the Q2's memory, by hand: Q2MEM=1 go test -run TestMemoryUse -v.
func TestMemoryUse(t *testing.T) {
	if os.Getenv("Q2MEM") == "" {
		t.Skip("by hand")
	}
	tuneMemory()
	r := newRig(t, "urls")
	peak := func() func() int {
		stop, max, done := make(chan bool), 0, make(chan bool)
		go func() {
			defer close(done)
			for {
				select {
				case <-stop:
					return
				case <-time.After(5 * time.Millisecond):
				}
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				if n := int(m.Sys-m.HeapReleased) >> 10; n > max {
					max = n
				}
			}
		}()
		return func() int { close(stop); <-done; return max }
	}
	say := func(what string, p int) {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		held := int(m.Sys-m.HeapReleased) >> 10
		live := m.HeapAlloc
		runtime.GC()
		runtime.ReadMemStats(&m)
		fmt.Printf("%-34s peak %6d KB  now %6d KB  heap %6d KB  live %6d KB\n", what, p, held, live>>10, m.HeapAlloc>>10)
	}
	say("start", 0)
	p := peak()
	r.signIn()
	r.d.loads.Wait()
	say("library loaded", p())
	relay := badTube(t, r, func(http.ResponseWriter, *http.Request, int) bool { return false })
	debug.FreeOSMemory()
	p = peak()
	r.do("act", "shuffle", "lib")
	for n := 1; n <= 7; n++ {
		r.d.heads.get(context.Background(), vid(n), "m4a", false)
	}
	say("heads ready", p())
	p = peak()
	res, err := http.Get(relay.URL + "/s/" + vid(7) + ".m4a")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	say("a song played", p())
	p = peak()
	r.d.reloadLibrary()
	r.d.loads.Wait()
	say("library again while it is kept", p())
}

func TestMemoryLow(t *testing.T) {
	r := newRig(t, "urls")
	d := r.d
	now := time.Now()
	fill := func() {
		d.heard.put("k", 0, []byte("abc"))
		d.lists["pl:x"] = &cachedList{tracks: make([]yt.Track, 5), at: now}
	}
	fill()
	m := &memWatch{}
	d.watchMemory(m, 2*memLow, now)
	d.watchMemory(m, memLow, now)
	if d.heard.at("k", 0) == nil || len(d.lists) != 1 {
		t.Fatal("let go with memory to spare")
	}
	d.watchMemory(m, memLow-1, now)
	if d.heard.at("k", 0) != nil || len(d.lists) != 0 {
		t.Fatal("kept with little memory")
	}
	d.watchMemory(m, 3, now.Add(30*time.Second))
	b, _ := os.ReadFile(d.path("log.txt"))
	if n := strings.Count(string(b), "memory low: "); n != 1 {
		t.Errorf("%d lines in the log: %s", n, b)
	}
	if !strings.Contains(string(b), "in use:") {
		t.Errorf("no processes in %s", b)
	}
	d.keepList("a", &cachedList{tracks: make([]yt.Track, listsMax-1)})
	d.keepList("b", &cachedList{tracks: make([]yt.Track, 1)})
	if len(d.lists) != 2 {
		t.Error("lists that fit were dropped")
	}
	d.keepList("c", &cachedList{tracks: make([]yt.Track, 10)})
	if len(d.lists) != 1 || d.lists["c"] == nil {
		t.Error("the lists grow past their limit")
	}
}
