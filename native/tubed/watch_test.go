package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const watchVideo = `{"itag":%d,"url":"https://x.googlevideo.com/v?i=%d%s","mimeType":"video/mp4; codecs=\"%s\"","bitrate":%d,"width":%d,"height":%d,"fps":%d,"contentLength":"1000","approxDurationMs":"%d"}`
const watchSound = `{"itag":%d,"url":"https://x.googlevideo.com/a?i=%d","mimeType":"audio/mp4; codecs=\"%s\"","bitrate":%d,"contentLength":"500","audioChannels":%d,"isDrc":%t,"audioTrack":{"displayName":"%s","audioIsDefault":%t}}`

func watchPage(status, more string, formats ...string) string {
	return fmt.Sprintf(`{"playabilityStatus":{"status":"%s"},"videoDetails":{"videoId":"AAAAAAAAAA1","title":"T","author":"C","lengthSeconds":"100"%s},"streamingData":{"adaptiveFormats":[%s]}}`, status, more, strings.Join(formats, ","))
}

func plainFormats() []string {
	v := func(itag int, codec string, rate, w, h, fps, ms int, q string) string {
		return fmt.Sprintf(watchVideo, itag, itag, q, codec, rate, w, h, fps, ms)
	}
	return []string{v(401, "av01.0", 9e6, 3840, 2160, 60, 100000, ""), v(299, "avc1.64002a", 5e6, 1920, 1080, 60, 100000, ""), v(137, "avc1.640028", 4e6, 1920, 1080, 30, 100000, ""),
		v(298, "avc1.4d4020", 3e6, 1280, 720, 60, 100000, ""), v(136, "avc1.4d401f", 2e6, 1280, 720, 30, 100000, ""), v(135, "avc1.4d401e", 1e6, 854, 480, 30, 100000, ""),
		v(999, "avc1.4d401e", 8e6, 1920, 1080, 60, 100000, "&xtags=sr%3D1"), v(998, "avc1.4d401e", 8e6, 1920, 1080, 60, 9000, ""), v(17, "avc1.4d400c", 1e5, 176, 100, 15, 100000, ""),
		fmt.Sprintf(watchSound, 141, 141, "mp4a.40.2", 256000, 2, false, "German", false), fmt.Sprintf(watchSound, 140, 140, "mp4a.40.2", 128000, 2, true, "English original", true),
		fmt.Sprintf(watchSound, 140, 1140, "mp4a.40.2", 128000, 2, false, "English original", true), fmt.Sprintf(watchSound, 139, 139, "mp4a.40.5", 48000, 2, false, "English original", true),
		fmt.Sprintf(watchSound, 380, 380, "ac-3", 384000, 6, false, "English original", true)}
}

func TestWatchPicks(t *testing.T) {
	pick := func(s string, h int) (*Resolved, error) {
		var w watchAnswer
		if err := json.Unmarshal([]byte(s), &w); err != nil {
			t.Fatal(err)
		}
		return w.pick("AAAAAAAAAA1", h)
	}
	said := func(r *Resolved) (s string) {
		for _, x := range append([]*Stream{r.Video, r.Audio}, r.Lower...) {
			s += x.Format + " "
		}
		return s
	}
	l := plainFormats()
	r, err := pick(watchPage("OK", "", l...), 1080)
	if err != nil || said(r) != "299 140 136 135 " || !strings.Contains(r.Audio.URL, "i=1140") || r.Title != "T" || r.Channel != "C" || r.Duration != 100 ||
		r.Video.W != 1920 || r.Video.Size != 1000 || r.Video.Rate != 5000 || r.Video.VCodec != "avc1.64002a" || r.Audio.ACodec != "mp4a.40.2" {
		t.Fatal(err, r)
	}
	if r, err = pick(watchPage("OK", "", l...), 480); err != nil || said(r) != "135 140 " {
		t.Fatal(err, r)
	}
	for _, bad := range []string{watchPage("LOGIN_REQUIRED", "", l...), watchPage("OK", `,"isLive":true`, l...), watchPage("OK", `,"isUpcoming":true`, l...),
		watchPage("OK", "", l[0], l[9]), watchPage("OK", "", l[1]), watchPage("OK", "", fmt.Sprintf(watchVideo, 1, 1, "&n=abc", "avc1", 1, 640, 360, 30, 100000), l[9]),
		strings.Replace(watchPage("OK", "", l...), "AAAAAAAAAA1", "AAAAAAAAAA2", 1), `{}`} {
		if r, err := pick(bad, 1080); err == nil {
			t.Error("taken: ", r.Title, bad[:60])
		}
	}
}

func FuzzWatch(f *testing.F) {
	f.Add([]byte(watchPage("OK", "", plainFormats()...)))
	f.Fuzz(func(t *testing.T, b []byte) {
		var w watchAnswer
		if json.Unmarshal(b, &w) == nil {
			w.pick("AAAAAAAAAA1", 1080)
		}
	})
}

// The quick way answers without the worker; refused, dead or slow, the worker does.
func TestWatchThenWorker(t *testing.T) {
	var way atomic.Value
	var asks atomic.Int32
	f := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/player") {
			fmt.Fprint(w, `{"responseContext":{"visitorData":"V1"}}`)
			return
		}
		asks.Add(1)
		if r.Header.Get("X-Goog-Visitor-Id") != "V1" {
			t.Error("no visitor")
		}
		switch way.Load() {
		case "refused":
			fmt.Fprint(w, watchPage("LOGIN_REQUIRED", ""))
		case "dead":
			io.Copy(io.Discard, r.Body) // only then its end is seen
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
		case "slow":
			time.Sleep(600 * time.Millisecond)
			fallthrough
		default:
			fmt.Fprint(w, watchPage("OK", "", plainFormats()...))
		}
	}))
	defer f.Close()
	dir := t.TempDir()
	py := func(name, body string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("import json,sys\nfor l in sys.stdin:\n r=json.loads(l)\n print(json.dumps(dict("+body+",n=r['n_'])),flush=True)\n"), 0o644)
		return p
	}
	good, bad := py("good.py", "ok=True,id=r['id'],title='worker'"), py("bad.py", "ok=False,error='nothing'")
	ask := func(how, script string, try int) (string, float64, error) {
		way.Store(how)
		r := NewResolver(&Config{Dir: dir, State: dir, Python: "python3"}, "")
		r.script, r.yt, r.hedge = script, NewInnertube(&http.Client{}, f.URL+"/"), 200*time.Millisecond
		defer r.Stop()
		t0 := time.Now()
		x, err := r.Resolve(context.Background(), "AAAAAAAAAA1", 1080, try)
		if err != nil {
			return "", time.Since(t0).Seconds(), err
		}
		return x.Title, time.Since(t0).Seconds(), nil
	}
	for _, c := range []struct {
		how, script string
		try         int
		want        string
	}{{"ok", "/nonexistent", 0, "T"}, {"refused", good, 0, "worker"}, {"dead", good, 0, "worker"}, {"slow", bad, 0, "T"}, {"slow", good, 0, "worker"}, {"ok", good, 1, "worker"}} {
		if s, d, err := ask(c.how, c.script, c.try); err != nil || s != c.want || d > 5 {
			t.Errorf("%s, %s, try %d: %q %v after %.1f s", c.how, filepath.Base(c.script), c.try, s, err, d)
		}
	}
	if _, _, err := ask("refused", bad, 0); err == nil || err.Error() != "nothing" { // the worker says what is wrong
		t.Error(err)
	}
	if n := asks.Load(); n != 6 {
		t.Error("asked ", n)
	}
}

// With KK_LIVE set: both ways choose the same from the real YouTube, and how long each takes.
func TestWatchForReal(t *testing.T) {
	if os.Getenv("KK_LIVE") == "" {
		t.Skip("KK_LIVE not set")
	}
	tool, _ := filepath.Abs("../tool")
	hc := &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}
	r := NewResolver(&Config{Dir: tool, State: t.TempDir(), Python: "python3"}, os.Getenv("HTTPS_PROXY"))
	r.script, r.ca, r.yt = "py/resolver.py", os.Getenv("SSL_CERT_FILE"), NewInnertube(hc, "https://www.youtube.com/youtubei/v1/")
	defer r.Stop()
	r.Warm()
	ctx := context.Background()
	v := r.yt.Visitor(ctx, false)
	for _, h := range []int{1080, 480} {
		for _, id := range strings.Fields("dQw4w9WgXcQ 9bZkp7q19f0 jNQXAC9IVRw kJQP7kiw5Fk aqz-KE-bpKQ M7lc1UVf-VE LXb3EKWsInQ") {
			t0 := time.Now()
			q, err := r.yt.Watch(ctx, id, v, h)
			t1 := time.Now()
			a, err2 := r.once(ctx, map[string]any{"op": "resolve", "id": id, "height": h, "try": 0, "visitor": v})
			t2 := time.Now()
			if err == errPlainOnly { // refused this way: the worker is asked, as in quickly
				t.Logf("%s: the worker's (%v)", id, err2)
				continue
			}
			if err != nil || err2 != nil {
				t.Errorf("%s: %v / %v", id, err, err2)
				continue
			}
			say := func(r *Resolved) (s string) {
				for _, x := range append([]*Stream{r.Video, r.Audio}, r.Lower...) {
					s += fmt.Sprintf("%s:%dx%d@%.0f,%d,%.0f ", x.Format, x.W, x.H, x.FPS, x.Size, math.Round(x.Rate))
				}
				return fmt.Sprintf("%s %s%.0f", r.Title, s, r.Duration)
			}
			t.Logf("%s %d: %.0f ms, yt-dlp %.0f ms; %q %q", id, h, t1.Sub(t0).Seconds()*1000, t2.Sub(t1).Seconds()*1000, q.Channel, a.Channel)
			if x, y := say(q), say(&a.Resolved); x != y {
				t.Errorf("\n%s\n%s", x, y)
			}
		}
	}
}
