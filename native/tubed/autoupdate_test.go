package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// index is a stand-in for PyPI with one new version; hold keeps its download back.
func index(t *testing.T, r *rig) (asks, loads *atomic.Int32, hold *atomic.Bool) {
	asks, loads, hold = new(atomic.Int32), new(atomic.Int32), new(atomic.Bool)
	var web *httptest.Server
	page := func(name, ver, needs string) string {
		f := name + "-" + ver + "-py3-none-any.whl"
		return fmt.Sprintf(`{"info":{"version":%q,"requires_dist":[%s]},"urls":[{"filename":%q,"url":%q,"digests":{"sha256":"%x"}}]}`,
			ver, needs, f, web.URL+"/files/"+f, sha256.Sum256([]byte(f)))
	}
	web = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		switch p := q.URL.Path; {
		case p == "/yt-dlp/json":
			asks.Add(1)
			fmt.Fprint(w, page("yt_dlp", "2027.1.1", `"yt-dlp-ejs==1.0.0; extra == 'default'"`))
		case p == "/yt-dlp-ejs/1.0.0/json":
			fmt.Fprint(w, page("yt_dlp_ejs", "1.0.0", ""))
		case strings.HasPrefix(p, "/files/"):
			loads.Add(1)
			for hold.Load() {
				select {
				case <-q.Context().Done():
					return
				case <-time.After(20 * time.Millisecond):
				}
			}
			fmt.Fprint(w, filepath.Base(p))
		default:
			http.NotFound(w, q)
		}
	}))
	t.Cleanup(web.Close)
	r.res.index = web.URL + "/"
	os.MkdirAll(r.res.shipped, 0o755)
	os.WriteFile(filepath.Join(r.res.shipped, "yt_dlp-2026.12.12-py3-none-any.whl"), nil, 0o644)
	r.res.engine = filepath.Join(r.dir, "newer") // the rig has one folder for both
	q, l := quietFor, quietLook
	quietFor, quietLook = 700*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { quietFor, quietLook = q, l })
	return
}

// Not while a video plays; a touch ends it at once; then it is done once, and the worker is as ready as before.
func TestUpdatesItselfInQuiet(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	asks, loads, hold := index(t, r)
	app := &conn{out: make(chan []byte, 1000)}
	r.mu.Lock()
	r.conns[app] = true
	r.mu.Unlock()
	r.res.Warm()
	r.p.SetQueue([]Item{{ID: "AAAAAAAAAA1"}}, 0, 0, "", "")
	until(t, "playing", 15*time.Second, func() bool { return r.State() == Playing })
	hold.Store(true)
	ctx, end := context.WithCancel(context.Background())
	over := make(chan struct{})
	go func() { r.keepUpdated(ctx); close(over) }()
	defer func() { end(); <-over }()
	time.Sleep(3 * time.Second)
	if n := asks.Load(); n != 0 {
		t.Fatal("asked while a video played: ", n)
	}

	r.p.Play(false)
	until(t, "the download", 5*time.Second, func() bool { return loads.Load() == 1 })
	r.do(nil, request{Op: "play"}) // in the middle of it
	time.Sleep(300 * time.Millisecond)
	if !r.res.upd.TryLock() {
		t.Fatal("it goes on beside the video")
	}
	r.res.upd.Unlock()
	if v := r.res.Version(); v != "2026.12.12" || len(wheels(r.res.engine+".new")) != 0 {
		t.Error("something is left of it: ", v)
	}
	time.Sleep(time.Second)
	if n := asks.Load(); n != 1 || r.State() != Playing {
		t.Error("asked again while it played: ", n, r.State())
	}

	hold.Store(false)
	r.do(nil, request{Op: "stop"})
	until(t, "the new version", 8*time.Second, func() bool { return r.res.Version() == "2027.1.1" })
	until(t, "the worker again", 5*time.Second, r.res.Up)
	until(t, "the date", 2*time.Second, func() bool { return !r.updateDue(time.Now()) })
	told := false
	for len(app.out) > 0 {
		told = strings.Contains(string(<-app.out), `"updated"`) || told
	}
	if !told {
		t.Error("the app was not told")
	}
	n := asks.Load()
	time.Sleep(2 * time.Second)
	if asks.Load() != n {
		t.Error("asked again the same day")
	}
}

func TestUpdateDue(t *testing.T) {
	now := time.Now()
	for ago, want := range map[time.Duration]bool{time.Hour: false, 25 * time.Hour: true, -time.Hour: true} {
		s := &Server{saved: prefs{Checked: now.Add(-ago).Unix()}}
		if s.updateDue(now) != want {
			t.Errorf("%v ago: %v", ago, !want)
		}
	}
	if !(&Server{}).updateDue(now) {
		t.Error("never asked, and not due")
	}
}
