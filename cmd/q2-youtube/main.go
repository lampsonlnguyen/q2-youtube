// q2-youtube is a Q2 Pod card app (q2-pod's docs/apps.md): YouTube as a music player for the
// Shanling Q2. It finds any video or YouTube Music song, streams its audio through stock's player
// and saves it to the card, with no computer and no account needed. It runs from the card's .youtube
// folder (copied to /tmp first, so the card is never kept busy) and draws its pages over Q2SPOT/1.
// Its design and much of its code are q2-ytmusic's (MIT; see NOTICE).
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"q2-youtube/internal/q2"
	"q2-youtube/internal/q2spot"
)

const version = "2.0.0"

func main() {
	dir := flag.String("dir", "/mnt/mmc/.youtube", "the app's folder on the card")
	card := flag.String("card", "/mnt/mmc", "the card's root")
	tmp := flag.String("tmp", "/tmp", "where the firmware's files and the socket live")
	flag.Parse()
	tuneMemory()
	q2.SetupLog("q2-" + appID)
	q2.Card = *card
	log.Print("start ", version)
	keepCrash(*dir, *tmp)
	os.Remove(filepath.Join(*dir, "companion-url")) // 1.x's PC companion, gone in 2.0

	d := newDaemon(*dir, *card, *tmp)
	d.cardLog("started")
	sock := d.sockFile()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() { <-sig; d.shutdown(); os.Remove(sock); os.Exit(0) }()

	// The relay first: Q2 Pod's "wake" starts the app for a queued song and waits for the socket,
	// so the relay must already listen once the socket answers.
	d.linked.Store(btLinked()) // known before the first song
	d.startRelay()
	go d.dl.run(d.stop)
	go d.getReady(d.stop)
	go q2.Every(2*time.Second, d.stop, d.q.tick)
	go q2.Every(time.Second, d.stop, d.showQuality)
	bt := &btWatch{}
	go q2.Every(2*time.Second, d.stop, func() { d.watchBluetooth(bt) })
	mem := &memWatch{}
	go q2.Every(3*time.Second, d.stop, func() { d.watchMemory(mem, memFree(), time.Now()) })
	go q2.Every(5*time.Second, d.stop, d.takeFavs)
	go q2.Every(30*time.Second, d.stop, func() {
		if d.idle(time.Now()) {
			log.Print("idle: ending")
			d.shutdown()
			os.Remove(sock)
			os.Exit(0)
		}
	})
	up := d.newUpdater()
	go q2.Every(3*time.Second, d.stop, func() {
		up.check(d.canRestart, d.shutdown)
	})
	log.Fatal(q2spot.Serve(sock, d.handle))
}

func (d *daemon) shutdown() {
	select {
	case <-d.stop:
	default:
		close(d.stop)
	}
	d.signin.stop()
	d.dl.mu.Lock()
	if d.dl.cancel != nil {
		d.dl.cancel()
	}
	d.dl.mu.Unlock()
	d.state.Remove()
}

// keepCrash moves the launcher's record of a crash into the card's userdata/log.txt, where the user can
// find it.
func keepCrash(dir, tmp string) {
	p := filepath.Join(tmp, "q2-"+appID+".crash")
	b, err := os.ReadFile(p)
	if err != nil {
		return
	}
	dir = filepath.Join(dir, "userdata")
	os.MkdirAll(dir, 0o755)
	f, err := os.OpenFile(filepath.Join(dir, "log.txt"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err == nil {
		f.WriteString(time.Now().UTC().Format(time.RFC3339) + " crash:\n")
		f.Write(b)
		f.Close()
	}
	os.Remove(p)
}

const cardLogMax = 64 << 10

// cardLog adds a line to the card's log.txt, where the user can find it: why a song stopped or was
// slow to start. Never an address or a cookie. Past cardLogMax the file starts again.
func (d *daemon) cardLog(format string, args ...any) {
	p := d.path("log.txt")
	if q2.OnCard(p) && !q2.CardMounted() {
		return
	}
	mode := os.O_WRONLY | os.O_CREATE | os.O_APPEND
	if st, err := os.Stat(p); err == nil && st.Size() > cardLogMax {
		mode = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	f, err := os.OpenFile(p, mode, 0o644)
	if err != nil {
		return
	}
	fmt.Fprintf(f, "%s %s "+format+"\n", append([]any{time.Now().UTC().Format(time.RFC3339), version}, args...)...)
	f.Close()
}

// noAddress is err without the address a failed request's error carries (a stream's holds the Q2's IP).
func noAddress(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Op + ": " + ue.Err.Error()
	}
	return err.Error()
}
