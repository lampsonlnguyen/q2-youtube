package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The Q2 has 117 MB of RAM for everything and no swap; /tmp is in it. When it runs out the kernel
// throws programs' own pages away and reads them back from flash over and over: the Q2 crawls, and
// the sound for Bluetooth headphones stops. So the app holds little, and gives back what it can do
// without while memory is short.

const (
	memLow   = 15              // MB a program could still get: below it everything that can be fetched again goes
	memTold  = 2 * time.Minute // between two log lines of low memory
	listsMax = 3000            // songs of opened lists kept
)

// tuneMemory: garbage is collected at 40% over what is in use, not at double.
func tuneMemory() {
	debug.SetGCPercent(40)
	debug.SetMemoryLimit(20 << 20)
}

type memWatch struct{ freed, told time.Time }

// watchMemory is one look at the memory left, avail in MB.
func (d *daemon) watchMemory(m *memWatch, avail int, now time.Time) {
	if avail < 0 || avail >= memLow {
		return
	}
	if now.Sub(m.freed) >= 20*time.Second {
		m.freed = now
		d.heard.drop()
		d.mu.Lock()
		d.lists = map[string]*cachedList{}
		d.mu.Unlock()
		debug.FreeOSMemory()
	}
	if now.Sub(m.told) >= memTold {
		m.told = now
		d.cardLog("memory low: %s", d.memUse())
	}
}

// memUse is who has the memory, for the card's log.
func (d *daemon) memUse() string {
	return fmt.Sprintf("%d MB free; in use:%s; the app's files in /tmp %.1f MB, all of /tmp and shared %d MB",
		memFree(), biggest(), float64(d.tmpUse())/(1<<20), memInfo("Shmem:"))
}

// biggest is the processes that hold the most memory of their own, in MB: not the program's file,
// which the kernel can drop.
func biggest() string {
	type use struct {
		name string
		kb   int
	}
	var all []use
	files, _ := filepath.Glob("/proc/[0-9]*/status")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if kb := kbOf(string(b), "RssAnon:"); kb >= 1<<10 {
			name, _, _ := strings.Cut(strings.TrimPrefix(string(b), "Name:"), "\n")
			all = append(all, use{strings.TrimSpace(name), kb})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].kb > all[j].kb })
	s := ""
	for _, u := range all[:min(6, len(all))] {
		s += fmt.Sprintf(" %s %.1f", u.name, float64(u.kb)/1024)
	}
	return s
}

// tmpUse is the bytes of the app's files in /tmp.
func (d *daemon) tmpUse() (n int64) {
	files, _ := filepath.Glob(filepath.Join(d.tmp, "q2-"+appID+"*"))
	for _, f := range files {
		filepath.WalkDir(f, func(_ string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() {
				if i, err := e.Info(); err == nil {
					n += i.Size()
				}
			}
			return nil
		})
	}
	return n
}

// kbOf is the kB after key in a /proc text, -1 without it.
func kbOf(text, key string) int {
	_, s, ok := strings.Cut(text, key)
	f := strings.Fields(s)
	if !ok || len(f) == 0 {
		return -1
	}
	n, err := strconv.Atoi(f[0])
	if err != nil {
		return -1
	}
	return n
}

// memInfo is a line of /proc/meminfo in MB, -1 when it can't be read.
func memInfo(key string) int {
	b, _ := os.ReadFile("/proc/meminfo")
	if n := kbOf(string(b), key); n >= 0 {
		return n >> 10
	}
	return -1
}

// memFree is the memory a program could still get, in MB.
func memFree() int { return memInfo("MemAvailable:") }

// keepList keeps an opened list's songs; the older lists go when they are many. Called with d.mu held.
func (d *daemon) keepList(key string, l *cachedList) {
	n := len(l.tracks)
	for k, o := range d.lists {
		if k != key {
			n += len(o.tracks)
		}
	}
	if len(d.lists) > 30 || n > listsMax {
		d.lists = map[string]*cachedList{}
	}
	d.lists[key] = l
}
