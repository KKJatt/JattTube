package main

// The head unit's graphics chip decodes the picture where it can (native/gpu/kk-gpu.c), the main processor (kk-ffmpeg)
// where it cannot. Which formats a car's chip takes is not assumed but tried: two short clips whose pictures are known.
// Whatever goes wrong with the chip in the middle of a video, kk-ffmpeg goes on at the same picture.

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed chip.mp4
var clipH264 []byte

//go:embed chip.webm
var clipVP9 []byte

var chipClips = []struct {
	codec, name, file string
	clip              []byte
}{{"h264", "H.264", "chip.mp4", clipH264}, {"vp9", "VP9", "chip.webm", clipVP9}}

const (
	chipFine  = 5400             // pictures, three minutes: then the bad videos before do not count
	chipTests = 5                // failed ones in a row, then no more until the player starts again
	chipBad   = 3                // the same for videos in a row that it did not get through
	chipRest  = 10 * time.Minute // it was too slow: probably busy with something else
)

var errChipHangs = errors.New("it hangs")

type Chip struct {
	dir, tmp string
	off      bool // never used, nor tested (Config.Chip)

	mu      sync.Mutex
	testing bool
	can     map[string]bool // by the last test; nil: not tested, or not since something went wrong
	why     string          // it is not used
	next    time.Time       // no test before this
	tests   int             // failed in a row
	rest    time.Time       // not used before this
	bad     map[string]bool // videos it did not get through: not tried again
	row     int             // such videos in a row
	last    string          // what decoded last
}

func NewChip(dir, tmp string) *Chip {
	return &Chip{dir: dir, tmp: tmp, bad: map[string]bool{}, why: "not tested yet"}
}

// codecOf: what the chip would have to take, "" when it is nothing for it (AV1, HDR).
func codecOf(vcodec string) string {
	v := strings.ToLower(vcodec)
	switch {
	case strings.HasPrefix(v, "avc1"):
		return "h264"
	case v == "vp9" || strings.HasPrefix(v, "vp9.0") || strings.HasPrefix(v, "vp09.00"):
		return "vp9"
	}
	return ""
}

// Use: the chip takes this video now.
func (c *Chip) Use(codec, id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.off || codec == "" || c.bad[id] || c.row >= chipBad || time.Now().Before(c.rest) {
		return false
	}
	if c.can == nil {
		if !c.testing && c.tests < chipTests && !time.Now().Before(c.next) {
			c.testing = true
			go c.test()
		}
		return false
	}
	return c.can[codec]
}

// Test tries the clips; the first time right after the start, so that the first video finds the answer.
func (c *Chip) Test() {
	c.mu.Lock()
	go_ := !c.testing
	c.testing = true
	c.mu.Unlock()
	if go_ {
		c.test()
	}
}

func (c *Chip) test() {
	can, no := map[string]bool{}, []string{}
	os.MkdirAll(c.tmp, 0o700)
	var err error
	for _, x := range chipClips {
		file := filepath.Join(c.tmp, x.file)
		if err == errChipHangs { // no second go at that
		} else if err = os.WriteFile(file, x.clip, 0o600); err == nil {
			err = c.try(file)
		}
		os.Remove(file)
		if can[x.codec] = err == nil; err != nil {
			no = append(no, x.name+": "+err.Error())
			log.Printf("graphics chip: no %s: %v", x.name, err)
		} else {
			log.Printf("graphics chip: %s works", x.name)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.testing, c.why = false, strings.Join(no, "\n")
	if can["h264"] || can["vp9"] {
		c.can, c.tests = can, 0
		return
	}
	c.tests++
	c.next = time.Now().Add(time.Duration(c.tests) * 2 * time.Minute)
}

// try decodes a clip and looks at every picture: right number, right colours. From its 7th on, as after a jump.
func (c *Chip) try(file string) error {
	const w, h, from, to = 1920, 1080, 6, 15
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d, err := c.start(ctx, secs(from/30.0), 30, w, h, file)
	if err != nil {
		return err
	}
	defer d.stop()
	stop := context.AfterFunc(ctx, d.stop)
	defer stop()
	b := make([]byte, frameBytes(w, h))
	for n := from; n < to; n++ {
		if _, err := io.ReadFull(d.out, b); err != nil {
			if ctx.Err() != nil {
				return errChipHangs
			}
			if _, why := d.end(); why != "" {
				return errors.New(why)
			}
			return fmt.Errorf("it gave %d pictures of %d", n-from, to-from)
		}
		near := func(what string, got byte, want int) {
			if g := int(got); err == nil && (g < want-16 || g > want+16) {
				err = fmt.Errorf("a wrong picture (%d: %s %d, not %d)", n, what, g, want)
			}
		}
		for i := 0; i < 4; i++ {
			near("number", b[h/8*w+(2*i+1)*w/8], 16+n>>i&1*219)
		}
		u, v := w*h+h*3/8*(w/2), w*h*5/4+h*3/8*(w/2)
		near("light", b[h*3/4*w+w/4], 90)
		near("light", b[h*3/4*w+w*3/4], 170)
		near("blue", b[u+w/8], 200)
		near("blue", b[u+w*3/8], 80)
		near("red", b[v+w/8], 60)
		near("red", b[v+w*3/8], 190)
		if err != nil {
			return err
		}
	}
	return nil
}

// failed: it did not get through this video. Whether that was the chip or the video, the clips say.
func (c *Chip) failed(id, why string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.bad[id] {
		if len(c.bad) > 200 {
			clear(c.bad)
		}
		c.bad[id] = true
		c.row++
	}
	c.can, c.why = nil, why
	if c.row >= chipBad {
		c.why = "off until the head unit restarts, after " + why
		return
	}
	if !c.testing {
		c.testing = true
		go c.test()
	}
}

// fine: it decoded for some minutes, or to a video's end.
func (c *Chip) fine() { c.mu.Lock(); c.row = 0; c.mu.Unlock() }

// slow: the pictures came too late.
func (c *Chip) slow() {
	log.Print("graphics chip: too slow, the main processor goes on")
	c.mu.Lock()
	c.rest = time.Now().Add(chipRest)
	c.mu.Unlock()
}

func (c *Chip) used(what string) { c.mu.Lock(); c.last = what; c.mu.Unlock() }

// Report is for the Connection check.
func (c *Chip) Report() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var l []string
	for _, x := range chipClips {
		if c.can[x.codec] {
			l = append(l, x.name)
		}
	}
	s := "main processor. Graphics chip: " + c.why
	switch {
	case c.off:
		s = "main processor. Graphics chip: turned off"
	case c.row >= chipBad:
	case len(l) > 0 && time.Now().Before(c.rest):
		s = "main processor for some minutes. The graphics chip was too slow"
	case len(l) > 0:
		s = "graphics chip, for " + strings.Join(l, " and ")
	case c.testing:
		s = "main processor. The graphics chip is being tested"
	}
	if c.last != "" {
		s += ". The last video: " + c.last
	}
	return s
}

// chipRun is one kk-gpu at work.
type chipRun struct {
	cmd  *exec.Cmd
	out  *os.File
	said lastLine
	gone chan struct{}
}

type lastLine struct {
	mu sync.Mutex
	b  []byte
}

func (l *lastLine) Write(b []byte) (int, error) {
	l.mu.Lock()
	l.b = append(l.b, b...)
	l.b = l.b[max(0, len(l.b)-600):]
	l.mu.Unlock()
	return len(b), nil
}
func (l *lastLine) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := strings.TrimSpace(string(l.b))
	return strings.TrimPrefix(s[strings.LastIndexByte(s, '\n')+1:], "graphics chip: ")
}

func (c *Chip) start(ctx context.Context, from string, fps float64, w, h int, url string) (*chipRun, error) {
	r, wr, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	d := &chipRun{out: r, gone: make(chan struct{})}
	d.cmd = exec.CommandContext(ctx, filepath.Join(c.dir, "kk-gpu"), from, fmt.Sprintf("%.3f", fps), fmt.Sprintf("%dx%d", w, h), url)
	d.cmd.Env = os.Environ() // the car may say there where its driver is
	d.cmd.Stdout, d.cmd.Stderr, d.cmd.WaitDelay = wr, &d.said, time.Second
	err = d.cmd.Start()
	wr.Close()
	if err != nil {
		r.Close()
		return nil, err
	}
	bigPipe(r)
	go func() { d.cmd.Wait(); close(d.gone) }()
	return d, nil
}

// stop does not wait: a process that hangs in the driver may not even be ended.
func (d *chipRun) stop() { d.cmd.Process.Kill(); d.out.Close() }

// end: how it ended, and what it said; -1 when it did not end by itself.
func (d *chipRun) end() (int, string) {
	select {
	case <-d.gone:
	case <-time.After(time.Second):
		return -1, errChipHangs.Error()
	}
	code, s := d.cmd.ProcessState.ExitCode(), d.said.String()
	if s == "" && code != 0 {
		s = "it ended: " + d.cmd.ProcessState.String()
	}
	return code, s
}

func bigPipe(o *os.File) { // a picture in two goes, not in twenty
	if rc, err := o.SyscallConn(); err == nil {
		rc.Control(func(fd uintptr) { syscall.Syscall(syscall.SYS_FCNTL, fd, 1031 /* F_SETPIPE_SZ */, 1<<20) })
	}
}

const (
	chipFirst = 5 * time.Second         // for its first picture, once the file is there
	chipHangs = 2500 * time.Millisecond // for each one after it
)

// chipPictures hands on what the chip decodes. true: kk-ffmpeg has to go on, after n pictures.
func (p *Player) chipPictures(ctx context.Context, id, url string, from, length, fps float64, w, h int, pass func(io.Reader) error) (n int, more bool) {
	d, err := p.chip.start(ctx, secs(from), fps, w, h, url)
	if err != nil {
		p.chip.failed(id, err.Error())
		return 0, true
	}
	defer d.stop()
	var mu sync.Mutex
	asked, hung := time.Now(), false // asked: since when it has all it needs and owes a picture; zero: it does not
	over := make(chan struct{})
	defer close(over)
	go func() {
		t := time.NewTicker(200 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-over:
				return
			case <-ctx.Done():
				d.stop()
				return
			case <-t.C:
			}
			mu.Lock()
			at := from + float64(n)/fps
			mu.Unlock()
			ready, all := p.streams.Stock(url, at, length) // not by who reads: a hanging one still has its buffers filled
			mu.Lock()
			most := chipHangs
			if n == 0 {
				most = chipFirst
			}
			if ready < 1.5 && !all && !asked.IsZero() { // the connection is what it waits for
				asked = time.Now()
			}
			hung = !asked.IsZero() && time.Since(asked) > most
			stop := hung
			mu.Unlock()
			if stop {
				d.stop()
				return
			}
		}
	}()
	owes := reading{d.out, func(on bool) {
		mu.Lock()
		if asked = (time.Time{}); on {
			asked = time.Now()
		}
		mu.Unlock()
	}}
	for {
		if err = pass(owes); err != nil {
			break
		}
		mu.Lock()
		n++
		mu.Unlock()
		if n == chipFine {
			p.chip.fine()
		}
	}
	if ctx.Err() != nil {
		return n, false
	}
	mu.Lock()
	stuck := hung
	mu.Unlock()
	code, why := -1, "it gives no more pictures"
	if !stuck {
		code, why = d.end()
	}
	if ctx.Err() != nil {
		return n, false
	}
	switch {
	case code == 0 && p.nearEnd(from+float64(n)/fps):
		if n > 300 {
			p.chip.fine()
		}
		return n, false
	case code == 4: // the file, not the chip
		return n, p.streams.FailedAt(url) == nil
	case code == 0:
		why = "it ended too early"
	}
	log.Printf("graphics chip: %s: %s after %d pictures: the main processor goes on", id, why, n)
	p.chip.failed(id, why)
	return n, true
}

// reading tells when a picture is being waited for.
type reading struct {
	r  io.Reader
	on func(bool)
}

func (x reading) Read(b []byte) (int, error) {
	x.on(true)
	defer x.on(false)
	return x.r.Read(b)
}
