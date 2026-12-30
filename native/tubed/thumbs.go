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

// The previews are one "video" frame for the renderer: a sheet with 6 rows of up to 7 places. Row r of a page of videos has
// its place in row r % 6, so a page that scrolls changes only rows nobody sees; the app shows each row where its cards
// are. (A frame is at most 2048 x 2048, and all of an app's may take 12 MB of the renderer, twice their size: with
// the video's 1920 x 1080 this one has room for these 6 rows and no more.)
const (
	thumbW, thumbH = 280, 158
	thumbCols      = 7
	thumbRows      = 6
	pitchX, pitchY = 294, 160
	sheetW         = pitchX*(thumbCols-1) + thumbW
	sheetH         = pitchY * thumbRows
	thumbsKept     = 120 // ready to be shown, 66 KB each
	jpegsKept      = 600 // as they came, 10 KB each: scrolled back to, nothing is fetched twice
)

type Thumbs struct {
	n     *Net
	host  string
	gate  *Gate
	out   *Frames
	told  func(n int, in []string) // what the sheet has now, for question n
	mu    sync.Mutex
	cache map[string]*image.YCbCr
	order []string
	jpegs map[string][]byte
	came  []string

	q      int
	cols   int
	want   []place // the first ones first
	in     []string
	sheet  []byte
	busy   map[string]context.CancelFunc
	failed map[string]bool
	soon   bool
}

type place struct {
	id string
	at int
}

// Show puts these at their places, what is most urgent first. The other places keep what they have, and what is on its
// way and still wanted is not asked for again.
func (t *Thumbs) Show(q int, ids []string, at []int, cols int) {
	cols = min(max(cols, 1), thumbCols)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.want, t.failed = nil, map[string]bool{}
	wanted := map[string]bool{}
	if t.gate.Alive() {
		for i, id := range ids {
			if i < len(at) && at[i] >= 0 && at[i] < cols*thumbRows && videoID.MatchString(id) {
				t.want = append(t.want, place{id, at[i]})
				wanted[id] = true
			}
		}
	}
	for id, stop := range t.busy {
		if !wanted[id] {
			stop()
		}
	}
	if len(t.want) == 0 {
		t.sheet = nil
		t.out.Blank()
		return
	}
	t.q = q
	if t.sheet == nil || t.cols != cols {
		t.cols, t.in = cols, make([]string, cols*thumbRows)
		w := t.width()
		t.sheet = make([]byte, frameBytes(w, sheetH))
		for i := range t.sheet {
			t.sheet[i] = 128
			if i < w*sheetH {
				t.sheet[i] = 30
			}
		}
	}
	for _, p := range t.want {
		if im := t.cache[p.id]; im != nil && t.in[p.at] != p.id {
			t.put(p, im)
		}
	}
	t.show()
	t.fetch()
}

func (t *Thumbs) width() int { return pitchX*(t.cols-1) + thumbW }

// show gives the sheet to the renderer, then tells the app. (mu is held, as in all of these)
func (t *Thumbs) show() {
	if t.sheet == nil || !t.gate.Alive() {
		return
	}
	t.out.Put(t.sheet, t.width(), sheetH)
	if t.told != nil {
		t.told(t.q, append([]string{}, t.in...))
	}
}

// fetch gets what is wanted and not here, one row at a time.
func (t *Thumbs) fetch() {
	if t.busy == nil {
		t.busy = map[string]context.CancelFunc{}
	}
	for _, p := range t.want {
		if len(t.busy) >= thumbCols {
			return
		}
		if t.busy[p.id] != nil || t.failed[p.id] || t.in[p.at] == p.id {
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		t.busy[p.id] = cancel
		go func() {
			im := t.get(ctx, p.id)
			t.mu.Lock()
			defer t.mu.Unlock()
			delete(t.busy, p.id)
			if im == nil && ctx.Err() == nil {
				t.failed[p.id] = true
			}
			cancel()
			for _, w := range t.want {
				if im != nil && w.id == p.id {
					t.put(w, im)
					if !t.soon { // those that come together are shown together
						t.soon = true
						time.AfterFunc(25*time.Millisecond, func() {
							t.mu.Lock()
							defer t.mu.Unlock()
							t.soon = false
							t.show()
						})
					}
				}
			}
			t.fetch()
		}()
	}
}

func (t *Thumbs) put(p place, im *image.YCbCr) {
	w := t.width()
	Y, U, V := t.sheet[:w*sheetH], t.sheet[w*sheetH:w*sheetH*5/4], t.sheet[w*sheetH*5/4:]
	x0, y0 := p.at%t.cols*pitchX, p.at/t.cols*pitchY
	for y := 0; y < thumbH; y++ {
		copy(Y[(y0+y)*w+x0:], im.Y[y*im.YStride:y*im.YStride+thumbW])
		if y&1 == 0 {
			o, s := (y0+y)/2*(w/2)+x0/2, y/2*im.CStride
			copy(U[o:], im.Cb[s:s+thumbW/2])
			copy(V[o:], im.Cr[s:s+thumbW/2])
		}
	}
	t.in[p.at] = p.id
}

func (t *Thumbs) get(ctx context.Context, id string) *image.YCbCr {
	t.mu.Lock()
	im, b := t.cache[id], t.jpegs[id]
	t.mu.Unlock()
	if im != nil {
		return im
	}
	var err error
	had := b != nil
	if !had {
		b, err = fetch(ctx, t.n.Client, t.host+id+"/mqdefault.jpg", 1<<20)
	}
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
	if !had {
		if t.jpegs == nil {
			t.jpegs = map[string][]byte{}
		}
		if len(t.came) >= jpegsKept {
			delete(t.jpegs, t.came[0])
			t.came = t.came[1:]
		}
		t.jpegs[id] = b
		t.came = append(t.came, id)
	}
	if len(t.order) >= thumbsKept {
		delete(t.cache, t.order[0])
		t.order = t.order[1:]
	}
	t.cache[id] = im
	t.order = append(t.order, id)
	t.mu.Unlock()
	return im
}
