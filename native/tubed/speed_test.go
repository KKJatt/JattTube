package main

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// songRig: videos of so many seconds over a line of so many bytes a second with a round trip time.
func songRig(t *testing.T, length int, rate float64, rtt time.Duration) (*carRig, *viewer) {
	c := newCarRig(t, true, nil)
	dir := t.TempDir()
	flags := "+frag_keyframe+empty_moov+default_base_moof+global_sidx"
	run := func(a ...string) {
		if b, err := exec.Command("ffmpeg", append([]string{"-loglevel", "error", "-y"}, a...)...).CombinedOutput(); err != nil {
			t.Fatal(string(b))
		}
	}
	for _, h := range []string{"1080", "720", "480", "240"} {
		run("-stream_loop", "-1", "-i", filepath.Join(filmDir(), "n"+h+".mp4"), "-c", "copy", "-t", fmt.Sprint(length), "-movflags", flags, filepath.Join(dir, "n"+h+".mp4"))
	}
	run("-f", "lavfi", "-i", fmt.Sprintf("sine=440:d=%d", length), "-c:a", "aac", "-b:a", "128k", "-f", "mp4", "-frag_duration", "10000000", "-movflags", "+empty_moov+default_base_moof+global_sidx", filepath.Join(dir, "long.m4a"))
	l := &line{rate: rate, free: time.Now()}
	files := http.FileServer(http.Dir(dir))
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(rtt)
		files.ServeHTTP(slowWriter{w, l, r}, r)
	}))
	t.Cleanup(web.CloseClientConnections)
	old, _ := os.ReadFile(c.res.script)
	s := strings.Replace(replaceHost(string(old), web.URL), "duration=60,", fmt.Sprintf("duration=%d,", length), 1)
	os.WriteFile(c.res.script, []byte(s), 0o644)
	c.p.related = nil
	c.park()
	c.res.Warm()
	c.p.streams.Expect(rate)
	return c, look(t, c.rig)
}

// first: how long after t0 the first picture and the sound came.
func first(c *carRig, v *viewer, t0 time.Time) (picture, sound float64) {
	c.playing()
	sound = time.Since(t0).Seconds()
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, s := range v.sight {
		if s.at.After(t0) && s.n >= 0 {
			return s.at.Sub(t0).Seconds(), sound
		}
	}
	return -1, sound
}

func TestQuickStart(t *testing.T) {
	c, v := songRig(t, 200, 7.5*1000*kbit, 80*time.Millisecond)
	t0 := time.Now()
	c.p.Open(Item{ID: "ladderaaaaa"})
	pic, snd := first(c, v, t0)
	t.Logf("picture %.2f s, sound %.2f s", pic, snd)
	if snd > 3.7 { // it was a fixed 4 s
		t.Errorf("the sound took %.2f s", snd)
	}
}

func TestQuickNext(t *testing.T) {
	c, v := songRig(t, 120, 12*1000*kbit, 80*time.Millisecond)
	c.p.readyIn = 100 * time.Millisecond
	c.p.SetQueue([]Item{{ID: "ladderaaaaa"}, {ID: "ladderbbbbb"}}, 0, 0, "", "")
	c.playing()
	until(t, "ready", 30*time.Second, func() bool {
		c.p.mu.Lock()
		defer c.p.mu.Unlock()
		return c.p.next.id == "ladderbbbbb" && c.p.next.r != nil
	})
	time.Sleep(10 * time.Second) // its picture too
	t0 := time.Now()
	c.p.Next()
	until(t, "the next", 5*time.Second, func() bool { return c.p.Snapshot().Index == 1 })
	pic, snd := first(c, v, t0)
	n := len(c.plays())
	t.Logf("picture %.2f s, sound %.2f s, file of %.0f s", pic, snd, c.plays()[n-1].Ms/1000)
	if snd > 1.5 { // it was 5 s
		t.Errorf("a video that was ready took %.2f s", snd)
	}
	if c.plays()[n-1].Ms < 115000 {
		t.Error("the car did not get the whole song")
	}
}

// The car has just started: the passenger watches without sound, then the sound comes in where the picture is.
func TestSoundJoinsThePicture(t *testing.T) {
	c, v := songRig(t, 100, 25*1000*kbit, 20*time.Millisecond)
	up := filepath.Join(c.dir, "uptime")
	os.WriteFile(up, []byte("100.0 1"), 0o644)
	t.Setenv("KK_CARSOUND_UPTIME", up)
	t.Setenv("KK_CARSOUND_TIMES", `{"start":700,"connect":1500,"settle":150,"quiet":200}`)
	c.p.Open(Item{ID: "ladderaaaaa"})
	until(t, "the picture runs", 12*time.Second, func() bool { return c.p.Snapshot().State == Playing })
	time.Sleep(12 * time.Second)
	was := c.p.clock.Pos()
	os.WriteFile(up, []byte("149.4 1"), 0o644) // the last wait tells less than a second, again and again
	time.Sleep(1500 * time.Millisecond)
	os.WriteFile(up, []byte("151.0 1"), 0o644)
	until(t, "the sound", 8*time.Second, func() bool { return len(c.plays()) > 0 && c.p.car.Quiet() == "" && c.p.Snapshot().Car })
	at, now := time.Now(), c.p.clock.Pos()
	time.Sleep(5 * time.Second)
	if now < was {
		t.Errorf("the video went back from %.1f to %.1f s", was, now)
	}
	n, worst := 0, 0.0
	v.mu.Lock()
	for _, s := range v.sight {
		if s.at.After(at.Add(2 * time.Second)) {
			n++
			worst = math.Max(worst, math.Abs(s.off))
		}
	}
	v.mu.Unlock()
	t.Logf("%.1f s, then sound at %.1f s; %d pictures in the last 3 s, at most %.3f s off; %d files", was, now, n, worst, len(c.plays()))
	if n < 60 || worst > 0.3 || len(c.plays()) > 3 {
		t.Error("sound and picture did not come together")
	}
}

// A car that is always slow: the sound is cut anew once, not for ever, and the picture goes with it.
func TestSlowCarStillPlays(t *testing.T) {
	c, v := songRig(t, 100, 25*1000*kbit, 20*time.Millisecond)
	c.behave(map[string]any{"slow": 7000})
	t.Setenv("KK_CARSOUND_TIMES", `{"start":9000,"connect":1500,"settle":0,"quiet":200}`)
	c.p.Open(Item{ID: "ladderaaaaa"})
	time.Sleep(22 * time.Second)
	at := time.Now()
	time.Sleep(4 * time.Second)
	n, worst := 0, 0.0
	v.mu.Lock()
	for _, s := range v.sight {
		if s.at.After(at) {
			n++
			worst = math.Max(worst, math.Abs(s.off))
		}
	}
	v.mu.Unlock()
	t.Logf("%d files, %d pictures in 4 s, at most %.3f s off", len(c.plays()), n, worst)
	if len(c.plays()) > 2 || n < 90 || worst > 0.3 || !c.p.Snapshot().Car {
		t.Error("the sound never settled")
	}
}

// The car gives no sound for long: its files do not pile up.
func TestFilesDoNotPileUp(t *testing.T) {
	c, _ := songRig(t, 200, 25*1000*kbit, 20*time.Millisecond)
	c.behave(map[string]any{"nofocus": []string{"DynamicMediaPlayerTempMedia", "DynamicMediaPlayerMedia", "DynamicMediaPlayerTempLumMedia"}})
	c.p.Open(Item{ID: "ladderaaaaa"})
	most := 0
	for t0 := time.Now(); time.Since(t0) < 35*time.Second; time.Sleep(200 * time.Millisecond) {
		l, _ := os.ReadDir(c.cfg.Media)
		most = max(most, len(l))
	}
	if t.Logf("at most %d files", most); most > 2 || most == 0 {
		t.Error("files pile up")
	}
}

// The car's library hangs: the helper is ended and a new one plays.
func TestHungHelperIsEnded(t *testing.T) {
	out := &strings.Builder{}
	dir := t.TempDir()
	hang := filepath.Join(dir, "hang.sh")
	os.WriteFile(hang, []byte("#!/bin/sh\necho $$ >> "+dir+"/pids\nexec sleep 100\n"), 0o755)
	r, w, _ := os.Pipe()
	done := make(chan bool)
	go func() {
		rootSide(&Config{Node: hang, Dir: dir, Socket: filepath.Join(dir, "s")}, r, out, func(...string) (string, error) { return "", nil })
		close(done)
	}()
	pids := func() []string { b, _ := os.ReadFile(dir + "/pids"); return strings.Fields(string(b)) }
	fmt.Fprintln(w, `{"op":"play","n":1}`)
	until(t, "a helper", 5*time.Second, func() bool { return len(pids()) == 1 })
	time.Sleep(2100 * time.Millisecond)
	fmt.Fprintln(w, `{"op":"again"}`)
	pid, _ := strconv.Atoi(pids()[0])
	until(t, "its end", 3*time.Second, func() bool { return syscall.Kill(pid, 0) != nil })
	fmt.Fprintln(w, `{"op":"again"}`) // nothing runs: nothing happens
	w.Close()
	<-done
}

// What was made ready for the next video is made ready again when something came between.
func TestNextIsReadyAgain(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	r.p.readyIn = 300 * time.Millisecond
	ready := func(id string) func() bool {
		return func() bool { r.p.mu.Lock(); defer r.p.mu.Unlock(); return r.p.next.id == id && r.p.next.r != nil }
	}
	r.p.SetQueue([]Item{{ID: "AAAAAAAAAA1"}, {ID: "AAAAAAAAAA2"}}, 0, 0, "", "")
	until(t, "ready", 15*time.Second, ready("AAAAAAAAAA2"))
	r.p.Open(Item{ID: "AAAAAAAAAA3"})
	until(t, "the chosen one", 15*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Item.ID == "AAAAAAAAAA3" })
	until(t, "ready again", 6*time.Second, ready("AAAAAAAAAA2"))
	// a jump while it is looked up
	r.p.SetQueue([]Item{{ID: "AAAAAAAAAA4"}, {ID: "waitwaitwai"}}, 0, 0, "", "")
	until(t, "playing", 15*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Item.ID == "AAAAAAAAAA4" })
	time.Sleep(700 * time.Millisecond)
	r.p.Seek(5)
	until(t, "ready after a jump", 9*time.Second, ready("waitwaitwai"))
}

// A video is chosen while the next one's lookup takes for ever: it does not wait, and the worker stays.
func TestChosenVideoDoesNotWait(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	r.p.readyIn = 300 * time.Millisecond
	r.p.SetQueue([]Item{{ID: "AAAAAAAAAA1"}, {ID: "slowslowslo"}}, 0, 0, "", "")
	until(t, "playing", 15*time.Second, func() bool { return r.State() == Playing })
	time.Sleep(700 * time.Millisecond)
	pid := func() int { r.res.mu.Lock(); defer r.res.mu.Unlock(); return r.res.cmd.Process.Pid }
	was, t0 := pid(), time.Now()
	r.p.Open(Item{ID: "AAAAAAAAAA3"})
	until(t, "the chosen one", 15*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Item.ID == "AAAAAAAAAA3" })
	if d := time.Since(t0); d > 1500*time.Millisecond || pid() != was { // it was 3 s and a new worker
		t.Errorf("%v, the same worker: %v", d, pid() == was)
	}
	// many given up in a row: whoever comes next still gets an answer
	for i := 0; i < 9; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
		r.res.Resolve(ctx, "slowslowslo", 100+i, 0)
		cancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if x, err := r.res.Resolve(ctx, "AAAAAAAAAA5", 1080, 0); err != nil || x.ID != "AAAAAAAAAA5" {
		t.Error("after many given up:", err)
	}
}

// "Continue" is looked up when the app opens; tapped in the middle of that, it is not asked for twice.
func TestContinueIsReady(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	r.res.Warm()
	r.last = lastSeen{Items: []Item{{ID: "waitwaitwai"}}, At: 5}
	go r.likely()
	time.Sleep(1500 * time.Millisecond) // it waits one second, and the lookup takes another
	t0 := time.Now()
	r.do(nil, request{Op: "resume"})
	until(t, "playing or on to its streams", 5*time.Second, func() bool { r.p.mu.Lock(); defer r.p.mu.Unlock(); return r.p.cur != nil })
	if d := time.Since(t0); d > 900*time.Millisecond {
		t.Errorf("asked twice: %v", d)
	}
	r.p.Stop()
	r.likely()
	t0 = time.Now()
	r.do(nil, request{Op: "resume"})
	until(t, "at once", time.Second, func() bool { r.p.mu.Lock(); defer r.p.mu.Unlock(); return r.p.cur != nil })
	if d := time.Since(t0); d > 200*time.Millisecond {
		t.Errorf("it was not ready: %v", d)
	}
}

// Two phones: a tap means the video that was seen there, also when the list has moved on.
func TestTapsMeanTheVideo(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	r.p.SetQueue([]Item{{ID: "AAAAAAAAAA1"}, {ID: "AAAAAAAAAA2"}, {ID: "AAAAAAAAAA3"}, {ID: "AAAAAAAAAA4"}}, 0, 0, "", "")
	r.do(nil, request{Op: "remove", I: 1, ID: "AAAAAAAAAA2"})
	r.do(nil, request{Op: "remove", I: 1, ID: "AAAAAAAAAA2"}) // the other phone, a moment later
	r.do(nil, request{Op: "remove", I: 3, ID: "AAAAAAAAAA4"})
	r.do(nil, request{Op: "addnext", Item: Item{ID: "AAAAAAAAAA5"}})
	r.do(nil, request{Op: "add", Item: Item{ID: "AAAAAAAAAA6"}})
	l := ""
	for _, it := range r.p.Queue() {
		l += it.ID[10:]
	}
	if l != "1536" || r.p.Snapshot().Index != 0 {
		t.Error("the queue is", l)
	}
	r.do(nil, request{Op: "jump", I: 0, ID: "AAAAAAAAAA3"})
	if i := r.p.Snapshot().Index; i != 2 {
		t.Error("went to", i)
	}
}

func TestWordsToSearchFor(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Query().Get("q") != "drive & chill" {
			w.WriteHeader(500)
			return
		}
		fmt.Fprint(w, `["drive & chill",["drive & chill","drive & chill mix",""," drive \u0026 chill 2 "],[],{"x":1}]`)
	}))
	defer web.Close()
	r.cfg.Suggest = web.URL
	if l := r.suggest(context.Background(), " drive & chill"); strings.Join(l, "|") != "drive & chill mix|drive & chill 2" {
		t.Errorf("%q", l)
	}
	if l := r.suggest(context.Background(), "broken"); l == nil || len(l) != 0 {
		t.Errorf("%q", l)
	}
	for _, q := range []string{"one", "two", "ONE ", "https://youtu.be/dQw4w9WgXcQ", "3", "4", "5", "6", "7", "8", "9"} {
		r.search(context.Background(), q, nil)
	}
	if l := r.suggest(context.Background(), ""); strings.Join(l, "|") != "9|8|7|6|5|4|3|ONE" {
		t.Errorf("%q", l)
	}
	r.words = nil
	if r.readLast(); len(r.words) != 8 {
		t.Errorf("not kept: %q", r.words)
	}
}

// One piece is refused while the one beside it still arrives: the stream has failed, it did not just end.
func TestRefusalIsRemembered(t *testing.T) {
	data := make([]byte, 200<<10)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Range"), "bytes=0-") {
			w.WriteHeader(403)
			return
		}
		time.Sleep(300 * time.Millisecond)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(data)))
	}))
	defer web.Close()
	s, err := NewStreams(NewNet("/nonexistent"))
	if err != nil {
		t.Fatal(err)
	}
	u := s.Add("x", true, &Stream{URL: web.URL})
	x := s.at(u)
	x.mu.Lock()
	x.load(&piece{at: 0, end: 50<<10 - 1})
	x.load(&piece{at: 50 << 10, end: 100<<10 - 1})
	x.mu.Unlock()
	time.Sleep(800 * time.Millisecond)
	if s.FailedAt(u) == nil {
		t.Error("the refusal is forgotten")
	}
}

// The video is asked for anew in the middle: its last picture stays on the screen all the while.
func TestPictureStaysWhileItTriesAgain(t *testing.T) {
	defer allow()
	r := newRig(t, "http://127.0.0.1:1")
	watched(t, r)
	r.p.SetQueue([]Item{{ID: "aaaaaaaaaaa"}, {ID: "bbbbbbbbbbb"}}, 0, 0, "", "")
	until(t, "a picture", 12*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Picture && s.Pos > 1 })
	r.p.mu.Lock()
	gen := r.p.gen
	r.p.mu.Unlock()
	r.p.finish(gen, fmt.Errorf(notSent+" (403)"))
	if s := r.p.Snapshot(); s.State != Failed || !s.Picture {
		t.Errorf("%+v", s)
	}
	for t0 := time.Now(); time.Since(t0) < 3*time.Second; time.Sleep(5 * time.Millisecond) {
		if s := r.p.Snapshot(); !s.Picture || !r.picture() || s.Index != 0 {
			t.Fatalf("after %v: %+v", time.Since(t0), s)
		}
	}
	if s := r.p.Snapshot(); s.State != Playing {
		t.Errorf("%+v", s)
	}
}

// A fast connection after a weak one: its pieces are too short to tell alone, and still it is known for what it is. It
// was taken for the weak one, and the picture stayed small.
func TestFastLineIsKnown(t *testing.T) {
	s := &Streams{}
	s.Expect(200 * 1000)
	for range 20 {
		s.meter.add(1, 0)
		time.Sleep(50 * time.Millisecond)
		s.meter.add(-1, 1<<20)
	}
	if v := s.Speed(); v < 5e6 {
		t.Errorf("20 MB a second are taken for %.1f", v/1e6)
	}
}
