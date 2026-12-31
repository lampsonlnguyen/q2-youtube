package main

import "sync"

// What came of the song playing, kept a while. A move of the progress bar opens the song again at
// another byte; one to a part that already came (back, or a little ahead) is answered from here at
// once, without asking YouTube. The pieces are the ones the reading ahead holds (ahead.go), not copies.

const heardMax = 2 << 20 // what is read ahead, and some 30 s of 256 kbps that already played

type piece struct {
	off  int64
	data []byte
}

type heard struct {
	mu     sync.Mutex
	key    string // the stream they belong to
	pieces []piece
	n      int
}

// put keeps p, which must not change afterwards, as key's bytes from off on. Another stream's are
// dropped, then the oldest past heardMax.
func (h *heard) put(key string, off int64, p []byte) {
	if len(p) == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if key != h.key {
		h.key, h.pieces, h.n = key, nil, 0
	}
	h.pieces = append(h.pieces, piece{off, p})
	h.n += len(p)
	for h.n > heardMax {
		h.n -= len(h.pieces[0].data)
		h.pieces[0].data = nil
		h.pieces = h.pieces[1:]
	}
}

// drop lets go of it all.
func (h *heard) drop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.key, h.pieces, h.n = "", nil, 0
}

// at is key's bytes from pos on, as many as one piece has; nil when they aren't here.
func (h *heard) at(key string, pos int64) []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	if key != h.key {
		return nil
	}
	for i := len(h.pieces) - 1; i >= 0; i-- {
		if p := h.pieces[i]; pos >= p.off && pos < p.off+int64(len(p.data)) {
			return p.data[pos-p.off:]
		}
	}
	return nil
}
