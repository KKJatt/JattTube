package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The graphics chip's part, against a stand-in for the car's libraries (native/gpu/test/fakechip.c). KK_MFX: the folder
// with the Media SDK's headers (native/build.sh fetches it). KK_GPU: another kk-gpu than the one in native/tool.
var fakeChip = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "kk-fakechip")
	if err != nil {
		return "", err
	}
	lib := filepath.Join(dir, "libmfxhw64.so")
	b, err := exec.Command("gcc", "-shared", "-fPIC", "-O2", "-I"+os.Getenv("KK_MFX"), "-o", lib, "../gpu/test/fakechip.c", "-lavcodec", "-lavutil").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%v: %s", err, b)
	}
	os.Symlink(lib, filepath.Join(dir, "libva.so.1"))
	os.Symlink(lib, filepath.Join(dir, "libva-drm.so.1"))
	return dir, nil
})

// putChip puts a kk-gpu into dir; how (a file) says what goes wrong, and may change.
func putChip(t *testing.T, dir string) (how func(string)) {
	if os.Getenv("KK_MFX") == "" {
		t.Skip("KK_MFX not set")
	}
	lib, err := fakeChip()
	if err != nil {
		t.Fatal(err)
	}
	gpu := os.Getenv("KK_GPU")
	if gpu == "" {
		gpu, _ = filepath.Abs("../tool/kk-gpu")
	}
	said := filepath.Join(dir, "chip-how")
	os.WriteFile(said, nil, 0o644)
	// the loader named in the program is where the head unit has it
	script := fmt.Sprintf("#!/bin/sh\necho \"$@\" >> %[1]s/chip-runs\ncase $4 in *cache/chip.*) h=$(cat %[2]s-test 2>/dev/null);; *) h=$(cat %[2]s);; esac\n[ \"$h\" = missing ] && L=/nonexistent || L=%[3]s\n"+
		"export LD_LIBRARY_PATH=$L KK_FAKE=$h KK_GPU_NODE=${KK_NODE:-/dev/null} KK_GPU_VP9=$L/libmfxhw64.so\n[ \"$h\" = node ] && export KK_GPU_NODE=/nonexistent\nexec /lib64/ld-linux-x86-64.so.2 %[4]s \"$@\"\n", dir, said, lib, gpu)
	os.WriteFile(filepath.Join(dir, "kk-gpu"), []byte(script), 0o755)
	return func(s string) {
		what, test, both := strings.Cut(s, "+") // "crash:9+init": this in the video, that in the test
		os.WriteFile(said, []byte(what), 0o644)
		if both {
			os.WriteFile(said+"-test", []byte(test), 0o644)
		} else {
			os.Remove(said + "-test")
		}
	}
}

func TestChipIsAsked(t *testing.T) {
	dir := t.TempDir()
	how := putChip(t, dir)
	for _, x := range []struct {
		how       string
		h264, vp9 bool
		why       string
	}{{"", true, true, ""}, {"print", true, true, ""}, {"old", true, true, ""}, {"plugin", true, false, "VP9"}, {"init", false, false, "MFXInitEx"}, {"missing", false, false, "libmfxhw64.so"}, {"node", false, false, "/nonexistent"},
		{"device", false, false, "vaInitialize"}, {"partial", false, false, "processor"}, {"green", false, false, "wrong picture"}, {"crash:9", false, false, "crashed"},
		{"error:9", false, false, "-17"}} {
		t.Run(x.how, func(t *testing.T) {
			how("+" + x.how)
			c := NewChip(dir, filepath.Join(dir, "cache"))
			c.Test()
			if a, b := c.Use("h264", "x"), c.Use("vp9", "x"); a != x.h264 || b != x.vp9 || !strings.Contains(c.why, x.why) {
				t.Errorf("%v %v: %s", a, b, c.why)
			}
			t.Log(c.Report())
		})
	}
	t.Run("hang", func(t *testing.T) {
		how("+hang:9")
		c := NewChip(dir, filepath.Join(dir, "cache"))
		if t0 := time.Now(); true {
			c.Test()
			if d := time.Since(t0); c.Use("h264", "x") || d > 25*time.Second {
				t.Error("used, or it took ", d)
			}
		}
	})
	for v, want := range map[string]string{"avc1.64002a": "h264", "vp9": "vp9", "vp09.00.40.08": "vp9", "vp9.2": "", "vp09.02.51.10": "", "av01.0.08M.08": "", "none": ""} {
		if g := codecOf(v); g != want {
			t.Errorf("%s: %q", v, g)
		}
	}
}

// Both ways give the same pictures at the same places.
func TestChipSamePictures(t *testing.T) {
	ff := os.Getenv("KK_FFMPEG")
	if ff == "" {
		t.Skip("KK_FFMPEG not set")
	}
	dir := t.TempDir()
	putChip(t, dir)
	for _, x := range []struct {
		name, rate string
		fps        float64
		enc        []string
	}{{"a.mp4", "30", 30, []string{"-c:v", "libx264", "-bf", "3"}}, {"b.mp4", "60", 30, []string{"-c:v", "libx264", "-bf", "3"}}, {"c.mp4", "24000/1001", 24, []string{"-c:v", "libx264"}},
		{"d.webm", "30", 30, []string{"-c:v", "libvpx-vp9", "-deadline", "realtime", "-cpu-used", "8", "-auto-alt-ref", "1", "-lag-in-frames", "16"}}} {
		t.Run(x.name, func(t *testing.T) {
			t.Parallel()
			f := filepath.Join(dir, x.name)
			if b, err := exec.Command("ffmpeg", append(append([]string{"-loglevel", "error", "-y", "-f", "lavfi", "-i", "testsrc2=s=640x360:d=6:r=" + x.rate, "-g", "75", "-pix_fmt", "yuv420p"}, x.enc...), f)...).CombinedOutput(); err != nil {
				t.Fatal(err, string(b))
			}
			for _, from := range []string{"0.000", "2.000", "4.500"} {
				a, err := exec.Command(filepath.Join(dir, "kk-gpu"), from, fmt.Sprint(x.fps), "640x360", f).Output()
				if err != nil {
					t.Fatal(err)
				}
				b, _ := exec.Command(ff, "-loglevel", "error", "-ss", from, "-i", f, "-vf", fmt.Sprintf("fps=%.3f,scale=640:360:flags=fast_bilinear,format=yuv420p", x.fps), "-f", "rawvideo", "pipe:1").Output()
				if n := frameBytes(640, 360); len(a) < n*30 || !bytes.Equal(a, b) {
					same := 0
					for i := 0; i+n <= min(len(a), len(b)); i += n {
						if bytes.Equal(a[i:i+n], b[i:i+n]) {
							same++
						}
					}
					t.Errorf("from %s: %d pictures and %d, %d the same", from, len(a)/n, len(b)/n, same)
				}
			}
		})
	}
}

func chipRig(t *testing.T, how string) (*carRig, *line, *viewer, func(string)) {
	c, l, v := ladderRig(t, 12000*kbit)
	set := putChip(t, c.dir)
	set(how)
	c.p.chip.Test()
	return c, l, v, set
}

func (c *Chip) by() string { c.mu.Lock(); defer c.mu.Unlock(); return c.last }

// Whatever happens to the chip in the middle of a video, the main processor goes on where it was, and the sound never
// runs on alone (the viewer's report compares each picture with the clock).
func TestChipGivesUp(t *testing.T) {
	for _, x := range []struct {
		how   string
		stand float64 // seconds it may stand still
		test  bool    // the chip is fine for other videos
	}{{"", 0.3, true}, {"crash:90", 1.5, true}, {"error:90", 1.5, true}, {"hang:90", 4.5, true}, {"crash:1", 0.5, true}, {"hang:1", 0.5, true}, {"init", 0.5, true}, {"missing", 0.5, true}, {"node", 0.5, true}} {
		t.Run(x.how, func(t *testing.T) {
			c, _, v, set := chipRig(t, x.how)
			if !c.p.chip.Use("h264", "other") {
				t.Fatal(c.p.chip.Report())
			}
			t0 := time.Now()
			c.p.Open(Item{ID: "ladder00001"})
			until(t, "playing", 14*time.Second, func() bool { return c.State() == Playing })
			began := time.Now()
			start := began.Sub(t0)
			time.Sleep(11 * time.Second)
			worst, usual, stand, h := v.report(t, "chip "+x.how, began)
			by := c.p.chip.by()
			t.Logf("start %.1f s, worst %.2f, usual %.3f, stood %.1f s, %dp, %s", start.Seconds(), worst, usual, stand, h, by)
			if x.how == "" && by != "graphics chip" || x.how != "" && by != "main processor" {
				t.Error("decoded by the ", by)
			}
			if stand > x.stand || worst > 0.6 {
				t.Errorf("stood still for %.1f s, %.2f s from the sound at worst", stand, worst)
			}
			if x.how == "" {
				return
			}
			until(t, "the chip to be tried again", 10*time.Second, func() bool { return c.p.chip.Use("h264", "other") })
			if c.p.chip.Use("h264", "ladder00001") {
				t.Error("this video goes back to it")
			}
			set("")
		})
	}
}

// Early in a video too: where the chip gives nothing or too little, the sound stops with the picture, and a slow chip is
// left for the main processor.
func TestChipNeverTheSoundAlone(t *testing.T) {
	for _, how := range []string{"hang:5", "hang:30", "slow:120", "slow:40"} {
		t.Run(how, func(t *testing.T) {
			c, _, v, _ := chipRig(t, how+"+")
			if !c.p.chip.Use("h264", "other") {
				t.Fatal(c.p.chip.Report())
			}
			c.p.Open(Item{ID: "ladder00001"})
			until(t, "playing", 20*time.Second, func() bool { return c.State() == Playing })
			began, worst := time.Now(), 0.0
			for time.Since(began) < 12*time.Second {
				time.Sleep(10 * time.Millisecond)
				run, pos := c.p.clock.Runs(), c.p.clock.Pos()
				v.mu.Lock()
				if n := len(v.sight); n > 0 && run {
					worst = max(worst, pos-float64(v.sight[n-1].n)/30)
				}
				v.mu.Unlock()
			}
			_, _, stand, h := v.report(t, how, began)
			t.Logf("the sound %.2f s ahead of the picture at worst, stood %.1f s, %dp, %s", worst, stand, h, c.p.chip.by())
			most := 0.7
			if how == "slow:40" { // pictures come, ever later: held once 0.35 s behind for 0.7 s, as with the main processor
				most = 1.3
			}
			if worst > most || c.p.chip.by() != "main processor" || c.State() != Playing || h != 1080 {
				t.Errorf("%.2f s, %s, %s, %dp", worst, c.p.chip.by(), c.State(), h)
			}
		})
	}
}

// What a library prints does not get into the pictures.
func TestChipThatTalks(t *testing.T) {
	dir := t.TempDir()
	how := putChip(t, dir)
	f, _ := filepath.Abs("chip.mp4")
	var got [2][]byte
	for i, h := range []string{"", "print"} {
		how(h)
		got[i], _ = exec.Command(filepath.Join(dir, "kk-gpu"), "0", "30", "1920x1080", f).Output()
	}
	if len(got[0]) != 15*frameBytes(1920, 1080) || !bytes.Equal(got[0], got[1]) {
		t.Errorf("%d bytes and %d", len(got[0]), len(got[1]))
	}
}

// A chip that is broken for good is not asked again and again; one bad video does not turn it off.
func TestChipEndsForGood(t *testing.T) {
	dir := t.TempDir()
	how := putChip(t, dir)
	c := NewChip(dir, filepath.Join(dir, "cache"))
	c.Test()
	ready := func() bool { c.mu.Lock(); defer c.mu.Unlock(); return !c.testing }
	for i := 0; i < 6; i++ { // the same one
		c.failed("bad", "it hangs")
		until(t, "the test", 20*time.Second, ready)
	}
	if c.Use("h264", "bad") || !c.Use("h264", "good") {
		t.Error("after one bad video: ", c.Report())
	}
	c.fine()
	how("+init")
	c.failed("bad2", "it hangs")
	until(t, "the test", 20*time.Second, ready)
	if c.Use("h264", "good") {
		t.Error("used though the test failed")
	}
	runs := func() int { b, _ := os.ReadFile(filepath.Join(dir, "chip-runs")); return bytes.Count(b, []byte("\n")) }
	n := runs()
	for i := 0; i < 50; i++ {
		c.Use("h264", "good")
	}
	time.Sleep(300 * time.Millisecond)
	if runs() != n {
		t.Error("asked at once again")
	}
	how("")
	c.mu.Lock()
	c.next = time.Now()
	c.mu.Unlock()
	until(t, "a later test", 20*time.Second, func() bool { return c.Use("h264", "good") })
	for i := 0; i < chipBad; i++ {
		c.failed(fmt.Sprint("v", i), "it hangs")
		until(t, "the test", 20*time.Second, ready)
	}
	if c.Use("h264", "good") || !strings.Contains(c.Report(), "until the head unit restarts") {
		t.Error("still on: ", c.Report())
	}
}

// Too slow a chip: the main processor in the same quality, before the quality goes down.
func TestChipTooSlow(t *testing.T) {
	c, _, v, _ := chipRig(t, "slow:45")
	t0 := time.Now()
	c.p.Open(Item{ID: "ladder00001"})
	until(t, "the main processor", 30*time.Second, func() bool { return c.p.chip.by() == "main processor" })
	time.Sleep(6 * time.Second)
	_, _, stand, h := v.report(t, "slow chip", t0)
	if h != 1080 || c.State() != Playing {
		t.Errorf("%dp, %s, stood %.1f s", h, c.State(), stand)
	}
	if c.p.chip.Use("h264", "ladder00001") {
		t.Error(c.p.chip.Report())
	}
}

// A connection that goes away is not the chip's fault.
func TestChipThroughATunnel(t *testing.T) {
	c, l, _, _ := chipRig(t, "")
	c.p.Open(Item{ID: "ladder00001"})
	until(t, "playing", 14*time.Second, func() bool { return c.State() == Playing })
	l.set(0)
	time.Sleep(16 * time.Second)
	l.set(12000 * kbit)
	until(t, "playing again", 15*time.Second, func() bool { return c.State() == Playing })
	time.Sleep(2 * time.Second)
	c.p.chip.mu.Lock()
	defer c.p.chip.mu.Unlock()
	if len(c.p.chip.bad) > 0 || c.p.chip.last != "graphics chip" {
		t.Error("blamed: ", c.p.chip.why)
	}
}

func TestChipGroups(t *testing.T) {
	var st syscall.Stat_t
	syscall.Stat("/dev/tty", &st)
	got := chipGroups("/dev/tty")
	if st.Gid > 0 && (len(got) == 0 || got[0] != int(st.Gid)) {
		t.Error(got)
	}
	for _, g := range got {
		if g == 0 {
			t.Error("root's group")
		}
	}
}

// As the head unit runs it: the chip is neither used nor tested, and videos play as before it.
func TestChipOff(t *testing.T) {
	if defaults().Chip {
		t.Error("on by itself")
	}
	c, _, v := ladderRig(t, 12000*kbit)
	runs := filepath.Join(c.dir, "chip-ran")
	os.WriteFile(filepath.Join(c.dir, "kk-gpu"), []byte("#!/bin/sh\ntouch "+runs+"\nsleep 60\n"), 0o755)
	c.p.chip.off = true
	t0 := time.Now()
	c.p.Open(Item{ID: "ladder00001"})
	until(t, "playing", 14*time.Second, func() bool { return c.State() == Playing })
	time.Sleep(4 * time.Second)
	if _, _, _, h := v.report(t, "chip off", t0); h == 0 || c.p.chip.by() != "main processor" {
		t.Errorf("%dp by the %s", h, c.p.chip.by())
	}
	if _, err := os.Stat(runs); err == nil {
		t.Error("kk-gpu was started")
	}
	if r := c.p.chip.Report(); !strings.Contains(r, "turned off") {
		t.Error(r)
	}
}
