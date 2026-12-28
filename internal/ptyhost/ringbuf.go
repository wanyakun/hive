package ptyhost

import "sync"

const DefaultReplayBytes = 64 * 1024

// RingBuffer is a thread-safe fixed-capacity byte ring buffer for instant terminal screen replay on reconnect.
type RingBuffer struct {
	mu   sync.Mutex
	buf  []byte
	pos  int
	full bool
}

func NewRingBuffer(capacity int) *RingBuffer {
	if capacity <= 0 {
		capacity = DefaultReplayBytes
	}
	return &RingBuffer{buf: make([]byte, capacity)}
}

func (r *RingBuffer) Write(p []byte) {
	if len(p) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	capLen := len(r.buf)
	if len(p) >= capLen {
		copy(r.buf, p[len(p)-capLen:])
		r.pos = 0
		r.full = true
		return
	}
	n := copy(r.buf[r.pos:], p)
	if n < len(p) {
		rem := copy(r.buf, p[n:])
		r.pos = rem
		r.full = true
		return
	}
	r.pos += n
	if r.pos >= capLen {
		r.pos = 0
		r.full = true
	}
}

func (r *RingBuffer) Snapshot() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.full {
		out := make([]byte, r.pos)
		copy(out, r.buf[:r.pos])
		return out
	}
	capLen := len(r.buf)
	out := make([]byte, capLen)
	first := copy(out, r.buf[r.pos:])
	copy(out[first:], r.buf[:r.pos])
	return out
}
