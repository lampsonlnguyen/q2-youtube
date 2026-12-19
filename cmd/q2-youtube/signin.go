package main

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"q2-youtube/internal/q2"
	"q2-youtube/internal/qr"
	"q2-youtube/internal/yt"
)

//go:embed signin.html
var signinHTML []byte

const (
	signinPort    = 2339
	signinTimeout = 10 * time.Minute
)

// signin is the page a phone or computer on the Q2's Wi-Fi opens to paste the YouTube Music
// cookies. It listens only while the QR page is up (ten minutes at most), behind a one-time key
// in the QR code or the six-digit PIN the Q2 shows, for a browser where the code can't be scanned.
type signin struct {
	d *daemon

	mu       sync.Mutex
	srv      *http.Server
	key, pin string
	deadline time.Time
	fails    int
	msg      string // the last result, for the menu
}

func (s *signin) active() bool    { s.mu.Lock(); defer s.mu.Unlock(); return s.srv != nil }
func (s *signin) result() string  { s.mu.Lock(); defer s.mu.Unlock(); return s.msg }
func (s *signin) fail(msg string) { s.mu.Lock(); s.msg = msg; s.mu.Unlock() }

func (s *signin) start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv != nil {
		return
	}
	var ln net.Listener
	port := 0
	for p := signinPort; p < signinPort+10 && ln == nil; p++ {
		if l, err := net.Listen("tcp4", fmt.Sprintf(":%d", p)); err == nil {
			ln, port = l, p
		}
	}
	if ln == nil {
		s.msg = "Couldn't open the sign-in page"
		return
	}
	s.key, s.pin, s.fails = q2.Key(16), q2.PIN(6), 0
	s.deadline = time.Now().Add(signinTimeout)
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.index)
	mux.HandleFunc("/api/signin", s.submit)
	s.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	go s.srv.Serve(ln)
	go s.watch()
	kv := map[string]string{"pin": s.pin, "note": "Scan with your phone, or open the address on a computer"}
	ip := q2.LocalIP()
	if ip == "" {
		kv["addr"], kv["qr"], kv["qrsize"], kv["note"] = "", "", "0", "Connect the Q2 to Wi-Fi"
	} else {
		kv["addr"] = fmt.Sprintf("%s:%d", ip, port)
		kv["qr"], kv["qrsize"] = "", "0"
		if c, err := qr.Encode([]byte(fmt.Sprintf("http://%s/?k=%s", kv["addr"], s.key))); err == nil {
			kv["qr"], kv["qrsize"] = c.Hex(), fmt.Sprint(c.Size)
		}
	}
	s.d.setState("qr", kv)
}

func (s *signin) watch() {
	for {
		time.Sleep(time.Second)
		s.mu.Lock()
		done := s.srv == nil
		late := !done && time.Now().After(s.deadline)
		if late {
			s.msg = "Sign-in timed out"
		}
		s.mu.Unlock()
		if done {
			return
		}
		if late {
			s.stop()
			return
		}
	}
}

func (s *signin) stop() {
	s.mu.Lock()
	srv := s.srv
	s.srv = nil
	s.mu.Unlock()
	if srv == nil {
		return
	}
	s.d.setState("qr", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	srv.Shutdown(ctx)
}

// allowed checks the key from the QR code or the PIN; ten wrong guesses close the page.
func (s *signin) allowed(got string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if got != "" && (subtle.ConstantTimeCompare([]byte(got), []byte(s.key)) == 1 || subtle.ConstantTimeCompare([]byte(got), []byte(s.pin)) == 1) {
		return true
	}
	if s.fails++; s.fails >= 10 {
		s.msg = "Too many wrong PINs: try again"
		go s.stop()
	}
	return false
}

func (s *signin) index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Write(signinHTML)
}

func (s *signin) submit(w http.ResponseWriter, r *http.Request) {
	reply := func(code int, ok bool, msg string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]any{"ok": ok, "msg": msg})
	}
	if r.Method != "POST" || r.Header.Get("X-Q2") != "1" {
		reply(http.StatusForbidden, false, "Bad request")
		return
	}
	var in struct{ Key, Cookie, AuthUser string }
	b, _ := io.ReadAll(io.LimitReader(r.Body, 256<<10))
	if json.Unmarshal(b, &in) != nil {
		reply(http.StatusBadRequest, false, "Bad request")
		return
	}
	if !s.allowed(in.Key) {
		reply(http.StatusForbidden, false, "Wrong PIN: use the one on the Q2's screen")
		return
	}
	cookie, err := yt.NormalizeCookie(in.Cookie)
	if err != nil {
		reply(http.StatusBadRequest, false, "That isn't the Cookie header: "+err.Error())
		return
	}
	if in.AuthUser == "" {
		in.AuthUser = "0"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	name, err := s.d.trySignIn(ctx, auth{Cookie: cookie, AuthUser: in.AuthUser})
	if err != nil {
		log.Printf("sign-in: %v", err)
		reply(http.StatusOK, false, errText(err))
		return
	}
	s.fail("")
	reply(http.StatusOK, true, "Signed in as "+name+". Press Return on the Q2.")
	go func() { time.Sleep(2 * time.Second); s.stop() }()
}
