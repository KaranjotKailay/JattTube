package main

import (
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// Frames is a video file for the renderer (kit/renderd/PROTOCOL.md, "Video"): a 64-byte header and 3 I420 frames.
type Frames struct {
	mu     sync.Mutex
	f      *os.File
	m      []byte
	head   []uint32
	w, h   int
	max    int
	matrix uint32 // 0 BT.601 (pictures), 1 BT.709 (video)
	filled bool   // the newest frame is a picture, not black
}

const frameSlots = 3

func frameBytes(w, h int) int { return w * h * 3 / 2 }

// createFrames makes the file (as root, on the unit): the renderer takes one owned by root, gid may write it.
func createFrames(path string, w, h, gid int) error {
	os.Remove(path)
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o660)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	if gid >= 0 {
		if err = f.Chown(0, gid); err != nil {
			return err
		}
	}
	if err = f.Chmod(0o660); err != nil {
		return err
	}
	return f.Truncate(int64(64 + frameSlots*frameBytes(w, h)))
}

func openFrames(path string) (*Frames, error) {
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	m, err := syscall.Mmap(int(f.Fd()), 0, int(st.Size()), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		return nil, err
	}
	fr := &Frames{f: f, m: m, head: unsafe.Slice((*uint32)(unsafe.Pointer(&m[0])), 16), max: (len(m) - 64) / frameSlots}
	fr.Blank()
	return fr, nil
}

// Put shows one I420 frame.
func (f *Frames) Put(b []byte, w, h int) { f.mu.Lock(); f.put(b, w, h); f.filled = true; f.mu.Unlock() }

func (f *Frames) put(b []byte, w, h int) {
	n := frameBytes(w, h)
	if n > f.max || len(b) < n || w&1 != 0 || h&1 != 0 {
		return
	}
	slot := (f.head[5] + 1) % frameSlots
	if f.w != w || f.h != h { // the renderer keeps what it has while there is no header, and never reads a mix of two
		atomic.StoreUint32(&f.head[0], 0)
		time.Sleep(time.Millisecond)
	}
	copy(f.m[64+int(slot)*n:], b[:n])
	f.head[1], f.head[2], f.head[3], f.head[6], f.head[7], f.head[8] = 1, uint32(w), uint32(h), frameSlots, f.matrix, 0
	atomic.StoreUint32(&f.head[5], slot)
	atomic.AddUint32(&f.head[4], 1)
	atomic.StoreUint32(&f.head[0], 0x4656474d)
	f.w, f.h = w, h
}

// Blank shows black, in the size of the picture before.
func (f *Frames) Blank() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.filled && f.w != 0 {
		return
	}
	w, h := f.w, f.h
	if w == 0 {
		w, h = 16, 16
	}
	b := make([]byte, frameBytes(w, h))
	for i := range b {
		b[i] = 128
		if i < w*h {
			b[i] = 16
		}
	}
	f.put(b, w, h)
	f.filled = false
}
