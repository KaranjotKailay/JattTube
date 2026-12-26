package main

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"log"
	"sync"
	"time"
)

// The previews on a page of results are one "video" frame for the renderer: a sheet with 2 rows of up to 7 places. The
// app draws it where the page's cards are and covers the gaps between them. (A frame is at most 2048 wide.)
const (
	thumbW, thumbH = 280, 158
	thumbCols      = 7
	thumbRows      = 2
	pitchX, pitchY = 294, 220
	sheetW         = pitchX*(thumbCols-1) + thumbW
	sheetH         = pitchY*(thumbRows-1) + thumbH
)

type Thumbs struct {
	n      *Net
	host   string
	gate   *Gate
	out    *Frames
	mu     sync.Mutex
	cancel context.CancelFunc
	cache  map[string]*image.YCbCr
	order  []string
}

// Show draws these; next are the ones a page on, fetched after them so that they are there at once.
func (t *Thumbs) Show(ids []string, cols int, next ...string) {
	cols = min(max(cols, 1), thumbCols)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cancel != nil {
		t.cancel()
	}
	if len(ids) == 0 || !t.gate.Parked() {
		t.out.Blank()
		return
	}
	if len(ids) > cols*thumbRows {
		ids = ids[:cols*thumbRows]
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.cancel = cancel
	go func() {
		t.draw(ctx, ids, cols)
		for _, id := range next[:min(len(next), thumbCols*thumbRows)] {
			if ctx.Err() == nil && videoID.MatchString(id) {
				t.get(ctx, id)
			}
		}
	}()
}

func (t *Thumbs) get(ctx context.Context, id string) *image.YCbCr {
	t.mu.Lock()
	im := t.cache[id]
	t.mu.Unlock()
	if im != nil {
		return im
	}
	b, err := fetch(ctx, t.n.Client, t.host+id+"/mqdefault.jpg", 1<<20)
	for i := 1; err != nil && i < 4; i++ { // a weak connection: no card stays empty for it
		select {
		case <-time.After(time.Duration(i) * time.Second):
		case <-ctx.Done():
			return nil
		}
		b, err = fetch(ctx, t.n.Client, t.host+id+"/mqdefault.jpg", 1<<20)
	}
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("preview: %v", err)
		}
		return nil
	}
	if c, err := jpeg.DecodeConfig(bytes.NewReader(b)); err != nil || c.Width > 2000 || c.Height > 2000 || c.Width < 16 || c.Height < 16 {
		return nil
	}
	d, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		return nil
	}
	s, ok := d.(*image.YCbCr)
	if !ok {
		return nil
	}
	im = image.NewYCbCr(image.Rect(0, 0, thumbW, thumbH), image.YCbCrSubsampleRatio420)
	W, H := s.Rect.Dx(), s.Rect.Dy()
	lim := func(v uint8) uint8 { return uint8(16 + int(v)*219/255) } // JPEG's full range to the video's
	for y := 0; y < thumbH; y++ {
		for x := 0; x < thumbW; x++ {
			// mean of the 4 nearest: enough for 320 -> 280
			fx, fy := (x*W*16+W*8)/thumbW, (y*H*16+H*8)/thumbH
			sx, sy := min(max(fx/16, 0), W-1), min(max(fy/16, 0), H-1)
			sx1, sy1 := min(sx+1, W-1), min(sy+1, H-1)
			v := (int(s.Y[s.YOffset(sx, sy)]) + int(s.Y[s.YOffset(sx1, sy)]) + int(s.Y[s.YOffset(sx, sy1)]) + int(s.Y[s.YOffset(sx1, sy1)])) / 4
			im.Y[y*im.YStride+x] = lim(uint8(v))
			if x&1 == 0 && y&1 == 0 {
				c, o := s.COffset(sx, sy), (y/2)*im.CStride+x/2
				im.Cb[o] = uint8(128 + (int(s.Cb[c])-128)*224/255)
				im.Cr[o] = uint8(128 + (int(s.Cr[c])-128)*224/255)
			}
		}
	}
	t.mu.Lock()
	if len(t.order) >= 60 {
		delete(t.cache, t.order[0])
		t.order = t.order[1:]
	}
	t.cache[id] = im
	t.order = append(t.order, id)
	t.mu.Unlock()
	return im
}

func (t *Thumbs) draw(ctx context.Context, ids []string, cols int) {
	sheetW := pitchX*(cols-1) + thumbW
	sheet := make([]byte, frameBytes(sheetW, sheetH))
	Y, U, V := sheet[:sheetW*sheetH], sheet[sheetW*sheetH:sheetW*sheetH*5/4], sheet[sheetW*sheetH*5/4:]
	for i := range Y {
		Y[i] = 30
	}
	for i := range U {
		U[i], V[i] = 129, 127
	}
	var mu sync.Mutex
	put := func() {
		if ctx.Err() == nil && t.gate.Parked() {
			t.out.Put(sheet, sheetW, sheetH)
		}
	}
	put()
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, id := range ids {
		if !videoID.MatchString(id) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			im := t.get(ctx, id)
			if im == nil {
				return
			}
			x0, y0 := i%cols*pitchX, i/cols*pitchY
			mu.Lock()
			defer mu.Unlock()
			for y := 0; y < thumbH; y++ {
				copy(Y[(y0+y)*sheetW+x0:], im.Y[y*im.YStride:y*im.YStride+thumbW])
				if y&1 == 0 {
					o, s := (y0+y)/2*(sheetW/2)+x0/2, y/2*im.CStride
					copy(U[o:], im.Cb[s:s+thumbW/2])
					copy(V[o:], im.Cr[s:s+thumbW/2])
				}
			}
			put()
		}()
	}
	wg.Wait()
}
