package main

import (
	"bytes"
	"debug/elf"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"q2-youtube/internal/q2"
)

// The app runs from /tmp, so a new version copied to the card would wait for the Q2 to restart: the
// launcher leaves a running app alone. The updater sees the card's program differ from the one
// running and changes to it, in the same process (exec), so the launcher's loop goes on with it.

type updater struct {
	card, running string // the program on the card, and its copy in /tmp
	exec          func(path string) error
	mounted       func() bool

	away bool  // the card was away (USB storage): its files may be others now
	size int64 // of the card's program when it was last compared
	seen time.Time
	want bool // a new version waits for the music and the downloads to stop
}

func (d *daemon) newUpdater() *updater {
	u := &updater{card: filepath.Join(d.dir, "q2-"+appID), running: filepath.Join(d.tmp, "q2-"+appID+".bin"),
		mounted: func() bool { return !q2.OnCard(d.dir) || q2.CardMounted() },
		exec:    func(p string) error { return syscall.Exec(p, append([]string{p}, os.Args[1:]...), os.Environ()) }}
	// what the launcher has just copied is what runs
	if st, err := os.Stat(u.card); err == nil {
		u.size, u.seen = st.Size(), st.ModTime()
	}
	return u
}

// check compares the programs when the card has been away or its program changed, and changes to
// the card's once idle says nothing would be cut off.
func (u *updater) check(idle func() bool, stop func()) {
	if !u.mounted() {
		u.away = true
		return
	}
	st, err := os.Stat(u.card)
	if err != nil || !st.Mode().IsRegular() {
		return
	}
	if u.away || st.Size() != u.size || !st.ModTime().Equal(u.seen) {
		if time.Since(st.ModTime()) < 5*time.Second && time.Since(st.ModTime()) >= 0 {
			return // perhaps still being copied
		}
		same, err := sameFile(u.card, u.running)
		if err != nil {
			return
		}
		u.away, u.size, u.seen, u.want = false, st.Size(), st.ModTime(), !same
	}
	if !u.want || !idle() {
		return
	}
	u.want = false // one try: a copy that fails isn't tried every few seconds
	next := u.running + ".new"
	if err := copyProgram(u.card, next); err != nil {
		log.Printf("update: %v", err)
		os.Remove(next)
		return
	}
	if err := os.Rename(next, u.running); err != nil {
		log.Printf("update: %v", err)
		return
	}
	log.Print("update: starting the card's new version")
	stop()
	err = u.exec(u.running)
	log.Printf("update: %v", err)
	os.Exit(1) // the launcher's loop starts what is in /tmp now
}

func sameFile(a, b string) (bool, error) {
	fa, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer fb.Close()
	ba, bb := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		na, ea := io.ReadFull(fa, ba)
		nb, eb := io.ReadFull(fb, bb)
		if !bytes.Equal(ba[:na], bb[:nb]) {
			return false, nil
		}
		if ea != nil || eb != nil {
			if (ea == io.EOF || ea == io.ErrUnexpectedEOF) && (eb == io.EOF || eb == io.ErrUnexpectedEOF) {
				return true, nil
			}
			if ea != nil && ea != io.EOF && ea != io.ErrUnexpectedEOF {
				return false, ea
			}
			return false, eb
		}
	}
}

// copyProgram copies src, a whole program for this machine (a cut copy would leave no app), to dst.
func copyProgram(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return wholeELF(dst)
}

// wholeELF fails for a program cut short.
func wholeELF(path string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	f, err := elf.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Off+p.Filesz > uint64(st.Size()) {
			return errors.New("the program on the card is cut short")
		}
	}
	return nil
}

// canRestart is whether the app can start again unnoticed: no song plays or is paused (its queue would
// be lost), nothing downloads and nobody is signing in.
func (d *daemon) canRestart() bool {
	if d.serving.Load() > 0 || d.signin.active() {
		return false
	}
	d.q.mu.Lock()
	seq := d.q.seq
	d.q.mu.Unlock()
	if b, err := os.ReadFile(d.q.nowFile()); err == nil && seq != "" {
		if f := strings.Split(strings.TrimSpace(string(b)), "\t"); len(f) >= 3 && f[0] == seq && f[2] != "stopped" {
			return false
		}
	}
	d.dl.mu.Lock()
	defer d.dl.mu.Unlock()
	return d.dl.cancel == nil
}
