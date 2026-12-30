package main

// The pictures of the video that plays: decoded a few ahead, shown when the sound is there, in the best quality the
// connection and the head unit manage. The last one stays on the screen until the next comes: never a black one between.

import (
	"context"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

type level struct {
	st   *Stream
	url  string
	need float64 // bytes a second
}

// ladder: the video as chosen, then its smaller versions.
func (p *Player) ladder(r *Resolved) (l []*level) {
	for _, st := range append([]*Stream{r.Video}, r.Lower...) {
		n := st.Rate * 125
		if st.Size > 0 && r.Duration > 0 {
			n = float64(st.Size) / r.Duration
		}
		if n <= 0 { // not told: about what H.264 takes
			n = float64(max(st.W*st.H, 1)) * 0.25
		}
		l = append(l, &level{st: st, need: n})
	}
	return
}

// limit: no higher picture than this for now; 0: any. The head unit may only have been busy for a moment.
func (p *Player) limit() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Since(p.mostT) > 10*time.Minute {
		p.most = 0
	}
	return p.most
}

// choose: the best that plays without waiting, from what is known by now.
func (p *Player) choose(l []*level) int {
	speed, known := p.streams.Speed(), p.streams.Known()
	most := p.limit()
	for k, v := range l {
		if k == len(l)-1 || (!known || v.need*safe <= speed) && (most == 0 || v.st.H <= most) {
			return k
		}
	}
	return 0
}

// film is one decoder and its next pictures.
type film struct {
	k         int
	from, fps float64
	w, h      int
	ch, free  chan []byte
	head      []byte
	n         int // of head
	cancel    context.CancelFunc
	born      time.Time
	timed     bool
	over      bool
	chip      atomic.Bool // the graphics chip decodes it
	byChip    bool        // or did at its start
}

const filmAhead = 6

func (f *film) ready() bool {
	if f.head == nil && !f.over {
		select {
		case b, ok := <-f.ch:
			f.head, f.over = b, !ok
		default:
		}
	}
	return f.head != nil
}
func (f *film) pts() float64 { return f.from + float64(f.n)/f.fps }
func (f *film) pop()         { f.free <- f.head; f.head = nil; f.n++ }

func (p *Player) roll(ctx context.Context, r *Resolved, v *level, k int, from float64) *film {
	w, h := fit(v.st.W, v.st.H, 1080)
	if frameBytes(w, h) > p.frames.max {
		w, h = fit(v.st.W, v.st.H, 720)
	}
	fps := v.st.FPS
	if fps < 5 || fps > 30 {
		fps = 30
	}
	fctx, cancel := context.WithCancel(ctx)
	f := &film{k: k, from: from, fps: fps, w: w, h: h, ch: make(chan []byte, filmAhead), free: make(chan []byte, filmAhead+1), cancel: cancel, born: time.Now()}
	for i := 0; i <= filmAhead; i++ {
		f.free <- nil
	}
	pass := func(out io.Reader) error { // one picture
		var b []byte
		select {
		case b = <-f.free:
		case <-fctx.Done():
			return fctx.Err()
		}
		if b == nil {
			b = make([]byte, frameBytes(w, h))
		}
		if _, err := io.ReadFull(out, b); err != nil {
			f.free <- b
			return err
		}
		select {
		case f.ch <- b:
			return nil
		case <-fctx.Done():
			return fctx.Err()
		}
	}
	codec := codecOf(v.st.VCodec)
	f.byChip = p.chip.Use(codec, r.ID)
	f.chip.Store(f.byChip)
	go func() {
		defer close(f.ch)
		defer cancel()
		at := from
		if f.chip.Load() {
			log.Printf("picture: %dp %s from %.1f s on the graphics chip", v.st.H, codec, from)
			p.chip.used("graphics chip")
			n, more := p.chipPictures(fctx, r.ID, v.url, from, r.Duration, fps, w, h, pass)
			if !more {
				return
			}
			f.chip.Store(false)
			if n > 0 { // a little before that picture: right on it, rounding would leave it out
				at += float64(n)/fps - 0.003
			}
		}
		log.Printf("picture: %dp %s from %.1f s on the main processor", v.st.H, v.st.VCodec, at)
		p.chip.used("main processor")
		c, out, err := p.ffmpeg(fctx, "-threads", "3", "-fpsprobesize", "0", "-ss", secs(at), "-i", v.url, "-an", "-sn",
			"-vf", fmt.Sprintf("fps=%.3f,scale=%d:%d:flags=fast_bilinear,format=yuv420p", fps, w, h), "-f", "rawvideo", "pipe:1")
		if err != nil {
			log.Printf("decoder: %v", err)
			return
		}
		if o, ok := out.(*os.File); ok {
			bigPipe(o)
		}
		defer func() { cancel(); out.Close(); c.Wait() }()
		for pass(out) == nil {
		}
	}()
	return f
}

// hold stops the clock, and with it the sound, while there is no picture to go on with; both go on together.
func (p *Player) hold(gen int, on bool) {
	p.mu.Lock()
	ch := gen == p.gen && p.held != on
	if ch {
		p.held = on
		switch {
		case on && p.state == Playing:
			p.state = Loading
			p.clock.Run(false)
		case !on && p.state == Loading && !p.carOn:
			p.state = Paused
			if p.want {
				p.state = Playing
				p.clock.Run(true)
			}
		}
	}
	p.mu.Unlock()
	if ch {
		p.emit("state")
	}
}

// put shows a picture of session gen.
func (p *Player) put(gen int, f *film, v *level) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if gen != p.gen {
		return false
	}
	p.frames.Put(f.head, f.w, f.h)
	p.seen, p.seenURL = v.st.H, v.url
	if p.idx >= 0 && p.idx < len(p.queue) {
		p.shownID = p.queue[p.idx].ID
	}
	return true
}

const (
	stopFor   = 200 * time.Millisecond // no picture there for this long: the sound stops with it
	dryFor    = 700 * time.Millisecond // the same for one that only runs late
	lateMost  = 0.35                   // seconds the picture may be behind
	dryMost   = 10 * time.Second       // waiting for more after the picture that is there: no longer than this
	slowFor   = 2500 * time.Millisecond
	heavyFor  = 600 * time.Millisecond // all is there and still late for this long: a smaller one, before lateMost stops both
	riseLeast = 8 * time.Second        // between two steps up (Shaka Player's switchInterval)

	// The rules of the open players: as hls.js does it, a version is taken when it needs 0.7 of the connection at most, and
	// left when the picture would run out, not once it has.
	safe     = 1.4
	runsOut  = 12.0 // seconds until the picture runs out: a smaller one is loaded now
	riseFrom = 16.0 // seconds ready before a better one is tried
	riseIn   = 6.0  // and it is loaded this long before its turn
	riseHas  = 4.0  // what it must have ready then: else the smaller one, still there, goes on
)

// video shows the pictures while the gate is open, and only then. ctx ends it. first: closed once the first one is on
// the screen and enough after it is there.
func (p *Player) video(ctx context.Context, gen int, r *Resolved, first chan struct{}) {
	l := p.ladder(r)
	k := p.choose(l)
	var cur, nx *film
	look, opened, wait := time.Now(), time.Now(), 500*time.Millisecond
	shut := func() {
		for _, f := range []*film{cur, nx} {
			if f != nil {
				f.cancel()
			}
		}
		cur, nx = nil, nil
	}
	defer shut()
	defer p.hold(gen, false)
	defer p.streams.most.Store(0)
	running := func() (bool, float64) {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.state == Playing, p.clock.Pos()
	}
	open := func(to int, more float64) {
		if nx != nil {
			nx.cancel()
		}
		v := l[to]
		v.url = p.streams.Add(r.ID, false, v.st) // the same one while it is there
		p.mu.Lock()
		if gen == p.gen {
			p.shownURL = v.url
		}
		lead := p.lead
		p.mu.Unlock()
		run, at := running()
		if run {
			at += lead + more
		}
		if r.Duration > 0 { // a decoder started after the end has no picture
			at = min(at, max(0, r.Duration-3))
		}
		if to != k {
			log.Printf("picture: %dp now (the connection gives %.0f kB/s)", l[to].st.H, p.streams.Speed()/1000)
		}
		if to != k && l[k].url != "" { // the connection is this one's now
			p.streams.Rest(l[k].url)
		}
		k, opened = to, time.Now()
		nx = p.roll(ctx, r, v, to, math.Max(0, at))
	}
	// how long there are pictures from now on: what is ready of the one that takes over counts from its turn on
	stock := func() (float64, bool) {
		_, at := running()
		at = math.Max(0, at)
		from := at
		if nx != nil {
			from = max(at, nx.from)
		}
		s, all := p.streams.Stock(l[k].url, from, r.Duration)
		return s + from - at, all
	}
	// left: what the shown one still has
	left := func() float64 {
		if cur == nil || l[cur.k].url == "" {
			return 0
		}
		_, at := running()
		s, _ := p.streams.Stock(l[cur.k].url, math.Max(0, at), r.Duration)
		return s
	}
	var dry, late, held, shown, last time.Time
	begun, fresh, flow := false, false, 0
	short, shortT := 0, time.Time{}      // how often the chip gave too little lately, and since when
	rise, rose := riseLeast, time.Time{} // a better picture is tried after this long; when the last one was
	spare := -1                          // the smaller one that played before, with what it still has
	// back is where to go when this one runs short: to that one while it reaches further, else to one that the connection manages.
	back := func() int {
		to := max(k+1, p.choose(l))
		if spare > k && l[spare].url != "" {
			_, at := running()
			if s, all := p.streams.Stock(l[spare].url, math.Max(0, at), r.Duration); all || s > left()+riseHas {
				to = spare
			}
		}
		return min(to, len(l)-1)
	}
	stay := func() { // the better one does not come fast enough: the smaller one goes on, with all it has
		nx.cancel()
		p.streams.Drop(l[k].url)
		nx, k = nil, cur.k
		u := p.streams.Add(r.ID, false, l[k].st)
		p.mu.Lock()
		if gen == p.gen {
			p.shownURL = u
		}
		p.mu.Unlock()
		look, opened = time.Now(), time.Now()
		rise = min(rise*2, 4*time.Minute)
		log.Printf("picture: stays at %dp", l[k].st.H)
	}
	begin := func() {
		if !begun {
			begun = true
			close(first)
		}
	}
	for ctx.Err() == nil {
		if !p.gate.Open() { // nobody looks
			shut()
			p.hold(gen, false)
			dry, late, held = time.Time{}, time.Time{}, time.Time{}
			flow = 0 // somebody looks again: the picture joins the sound, which does not stop for it
			ch := p.gate.Changed()
			if !p.gate.Open() {
				select {
				case <-ch:
				case <-time.After(300 * time.Millisecond):
				case <-ctx.Done():
				}
			}
			continue
		}
		if cur == nil && nx == nil {
			open(k, 0)
		}
		run, now := running()
		if nx != nil && nx.ready() {
			if !nx.timed {
				nx.timed = true
				p.mu.Lock()
				p.lead = min(3, max(0.15, p.lead*0.5+time.Since(nx.born).Seconds()*0.6))
				p.mu.Unlock()
			}
			if cur != nil && nx.k < cur.k && run && nx.pts() <= now+0.005 && !cur.over {
				if s, all := stock(); !all && s < riseHas {
					stay()
					continue
				}
			}
			if cur == nil || !run && nx.pts() <= now+0.5 || run && nx.pts() <= now+0.005 || cur.over {
				if cur != nil {
					cur.cancel()
				}
				spare = -1
				if cur != nil && nx.k < cur.k {
					spare = cur.k
				}
				for i, v := range l { // the ones given up on the way too
					if i != nx.k && i != spare && v.url != "" {
						p.streams.Drop(v.url)
						v.url = ""
					}
				}
				cur, nx, fresh, wait = nx, nil, true, 500*time.Millisecond
			}
		}
		for _, f := range []*film{cur, nx} { // one that ended
			if f == nil || f.ready() || !f.over {
				continue
			}
			err := p.streams.FailedAt(l[f.k].url)
			if f == cur && nx != nil {
				break
			}
			if f == nx && cur != nil && err == nil && !p.nearEnd(now) {
				shut()
				break
			}
			if (f.n > 0 || p.nearEnd(now)) && (err == nil || p.nearEnd(now)) { // the video's end
				begin()
				return
			}
			if err != nil && strings.HasPrefix(err.Error(), notSent) { // only a new address helps
				p.mu.Lock()
				tired := p.again >= len(retryAfter)
				p.mu.Unlock()
				if !tired {
					p.finish(gen, err)
				}
				begin()
				return // or the sound alone
			}
			shut()
			select {
			case <-time.After(wait):
				wait = min(wait*2, 4*time.Second)
			case <-ctx.Done():
				return
			}
		}

		// the first picture is there, the sound is not: its turn on the connection
		most := int64(0)
		if begun && !run && held.IsZero() {
			most = int64(l[k].need * 4)
		}
		p.streams.most.Store(most)
		// the first picture is there: enough after it too?
		if !begun && !shown.IsZero() {
			if s, all := stock(); all || s >= 2 || time.Since(shown) > 2500*time.Millisecond {
				begin()
			}
		}
		// nothing to show where the sound is
		if !run && cur != nil && cur.ready() && cur.pts() < now-1.2/cur.fps && !fresh { // it catches up while the sound waits
			cur.pop()
			continue
		}
		if run && (cur == nil || cur.pts() < now && !cur.ready() || cur.pts() < now-lateMost) && !shown.IsZero() {
			if dry.IsZero() {
				dry = time.Now()
			}
			most := dryFor
			if cur == nil || !cur.ready() {
				most = stopFor
			}
			if time.Since(dry) > most && held.IsZero() && (flow > 30 || flow > 0 && cur != nil && cur.byChip) { // a chip can stop at any picture
				held, flow = time.Now(), 0
				p.mu.Lock()
				p.weak = cur == nil || !cur.ready()
				p.mu.Unlock()
				p.hold(gen, true)
				if nx != nil { // from where the sound stands now
					open(k, 0)
				}
				if s, all := stock(); nx == nil && cur != nil && cur.chip.Load() && (all || s >= 1.5) { // it has all it needs
					if time.Since(shortT) > 30*time.Second {
						short, shortT = 0, time.Now()
					}
					if short++; short >= 2 {
						short = 0
						p.chip.slow()
						open(k, 0)
					}
				}
				if _, _, waits := p.streams.Ahead(l[k].url); !waits && nx == nil && cur != nil && cur.ready() && time.Since(opened) > 4*time.Second {
					if cur.chip.Load() { // all is there but late: first the other way to decode it
						p.chip.slow()
						open(k, 0)
					} else if k < len(l)-1 { // too much for the head unit
						p.mu.Lock()
						p.most, p.mostT = l[k+1].st.H, time.Now()
						p.mu.Unlock()
						open(k+1, 0)
					}
				}
			}
		} else {
			dry = time.Time{}
		}
		if !held.IsZero() {
			f := cur
			if nx != nil {
				f = nx
			}
			s, all := stock()
			if f != nil && f.ready() && (all || s >= 4 || s >= 2 && p.streams.Speed() >= l[k].need*safe || time.Since(held) > dryMost) { // never the sound alone
				held = time.Time{}
				p.hold(gen, false)
			}
		}
		// the connection is too slow for this one
		if time.Since(opened) > 1200*time.Millisecond && (k < len(l)-1 || nx != nil && cur != nil && k < cur.k) {
			if s, all := stock(); !all {
				v, need := p.streams.Speed(), l[k].need
				out, least := s < 2, need*1.1 // a paused one has time
				if !begun {                   // nothing plays yet, and what is loaded first decides how well a gap is got over
					least = need * safe
				}
				if run && v < need {
					out = s/(1-v/need) < runsOut
				}
				switch {
				case !out || v >= least || !p.streams.Known():
				case nx != nil && cur != nil && k < cur.k:
					stay()
				default:
					look = time.Now()
					if !rose.IsZero() && time.Since(rose) < time.Minute { // it was too early
						rise = min(rise*2, 4*time.Minute)
					}
					p.mu.Lock()
					lead := p.lead
					p.mu.Unlock()
					open(back(), max(0, left()-lead-1)) // first what is ready of this one
				}
			}
		}
		// the smaller one of before is of no more use
		if spare >= 0 && nx == nil && cur != nil && spare > cur.k {
			if s, all := stock(); all || s > riseFrom {
				_, at := running()
				if t, _ := p.streams.Stock(l[spare].url, math.Max(0, at), r.Duration); all || t < s {
					p.streams.Drop(l[spare].url)
					l[spare].url, spare = "", -1
				}
			}
		}
		// a better one, once the connection has long been good enough
		if run && k > 0 && nx == nil && cur != nil && time.Since(look) > rise && (r.Duration <= 0 || r.Duration-now > 20) {
			look = time.Now()
			if s, all := stock(); all || s > riseFrom {
				if to := p.choose(l); to < k {
					if rose = time.Now(); rose.Sub(opened) > 2*time.Minute { // steady for long
						rise = riseLeast
					}
					open(to, riseIn)
				}
			}
		}

		if cur == nil || !cur.ready() {
			t := time.NewTimer(8 * time.Millisecond)
			var a, b chan []byte
			if cur != nil && cur.head == nil && !cur.over {
				a = cur.ch
			}
			if nx != nil && nx.head == nil && !nx.over {
				b = nx.ch
			}
			select {
			case x, ok := <-a:
				cur.head, cur.over = x, !ok
			case x, ok := <-b:
				nx.head, nx.over = x, !ok
			case <-t.C:
			case <-ctx.Done():
			}
			t.Stop()
			continue
		}
		d := cur.pts() - now
		if run && nx == nil && d > 4 { // the sound went back: the picture with it
			open(k, 0)
			continue
		}
		if !(fresh && !run) { // a paused video, or one just moved, shows its picture at once
			if !run || d > 0.002 {
				w := 10 * time.Millisecond
				if run {
					w = min(w, time.Duration(d*float64(time.Second)))
				}
				select {
				case <-time.After(w):
				case <-ctx.Done():
				}
				continue
			}
			if d > -0.1 {
				late = time.Time{}
			} else if late.IsZero() {
				late = time.Now()
			}
			if d < -1.2/cur.fps { // behind the sound: left out, with one now and then so that it moves
				gap := time.Second
				if d > -0.2 {
					gap = time.Duration(2.5 / cur.fps * float64(time.Second))
				}
				_, _, waits := p.streams.Ahead(l[k].url)
				most := slowFor
				if !waits && k < len(l)-1 && !cur.chip.Load() {
					most = heavyFor
				}
				if !late.IsZero() && nx == nil && (d < -2 || time.Since(late) > most) {
					late = time.Time{}
					switch {
					case waits || d < -2: // it was held up: on from where the sound is
						open(k, 0)
					case cur.chip.Load():
						p.chip.slow()
						open(k, 0)
					case k < len(l)-1: // too much for the head unit
						p.mu.Lock()
						p.most, p.mostT = l[k+1].st.H, time.Now()
						p.mu.Unlock()
						open(k+1, 0)
					default:
						p.mu.Lock()
						p.slow = true
						p.mu.Unlock()
					}
				}
				if time.Since(last) < gap {
					cur.pop()
					continue
				}
			}
		}
		if !p.gate.Open() || !p.put(gen, cur, l[cur.k]) {
			continue
		}
		cur.pop()
		last, fresh = time.Now(), false
		flow++
		if shown.IsZero() {
			shown = last
			p.setShowing(gen, true)
		}
	}
}
