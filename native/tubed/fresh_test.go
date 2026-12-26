package main

import (
	"encoding/json"
	"testing"
	"time"
)

// The car was off: whether the video ran or was paused, nothing plays afterwards, and it is there to go on with.
func TestNewDriveIsFresh(t *testing.T) {
	was := asleep
	defer func() { asleep = was }()
	z := time.Duration(0)
	asleep = func() time.Duration { return z }
	for _, paused := range []bool{false, true} {
		r := newRig(t, "http://127.0.0.1:1")
		watched(t, r)
		now := time.Now()
		d := &drive{slept: z, gone: now, idle: now}
		r.p.SetQueue([]Item{{ID: "AAAAAAAAAA1"}, {ID: "AAAAAAAAAA2"}}, 0, 0, "", "")
		until(t, "playing", 15*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Pos > 3 })
		if paused {
			r.p.Play(false)
			until(t, "paused", 5*time.Second, func() bool { return r.State() == Paused })
		}
		z += 2 * time.Second // no more than a hiccup
		r.newDrive(d, now)
		if r.p.Snapshot().Item == nil {
			t.Fatal("stopped for nothing")
		}
		z += 9 * time.Hour
		r.newDrive(d, now)
		time.Sleep(1500 * time.Millisecond)
		r.newDrive(d, now.Add(time.Second))
		if s := r.p.Snapshot(); s.Item != nil || s.State != Idle || s.Want || len(r.p.Queue()) != 0 || r.picture() {
			t.Errorf("paused %v: %+v", paused, s)
		}
		l, _ := r.state()["last"].(map[string]any)
		if l == nil || l["at"].(float64) < 2 {
			t.Errorf("nothing to go on with: %v", l)
		}
		r.do(nil, request{Op: "resume"}) // only when somebody wants it
		until(t, "the last one again", 15*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Item.ID == "AAAAAAAAAA1" })
	}
}

// The unit closed the app but did not sleep; and a video left paused.
func TestLeftBehind(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	now := time.Now()
	d := &drive{slept: asleep(), gone: now, idle: now}
	play := func() {
		r.p.SetQueue([]Item{{ID: "AAAAAAAAAA1"}}, 0, 0, "", "")
		until(t, "playing", 15*time.Second, func() bool { return r.State() == Playing })
	}
	app := &conn{out: make(chan []byte, 1000)}
	in := func(on bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if delete(r.conns, app); on {
			r.conns[app] = true
		}
	}
	at := func(m time.Duration, there bool, what string) {
		t.Helper()
		r.newDrive(d, now.Add(m))
		if (r.p.Snapshot().Item != nil) != there {
			t.Errorf("%s: %+v", what, r.p.Snapshot())
		}
	}
	in(true)
	play()
	at(0, true, "the app is there")
	at(5*time.Hour, true, "a long drive")
	in(false)
	at(5*time.Hour+time.Minute, true, "the app starts anew")
	in(true)
	at(5*time.Hour+3*time.Minute, true, "it is back")
	in(false)
	at(5*time.Hour+6*time.Minute, false, "it is gone")
	play() // from a phone
	at(5*time.Hour+7*time.Minute, true, "a phone's choice")
	at(6*time.Hour, true, "a phone's choice plays on")
	in(true)
	r.p.Play(false)
	until(t, "paused", 5*time.Second, func() bool { return r.State() == Paused })
	at(6*time.Hour+20*time.Minute, true, "a break")
	at(6*time.Hour+31*time.Minute, false, "forgotten")
}

// A linked phone gives the last video back when the link comes up: that is nobody's wish. Later, or another one, is.
func TestPhoneDoesNotBringItBack(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	r.l.before = r.before
	r.last = lastSeen{Items: []Item{{ID: "AAAAAAAAAA1"}}, At: 40}
	ask := func(id string) bool {
		b, _ := json.Marshal(map[string]string{"videoIds": id, "videoId": id, "currentIndex": "0", "currentTime": "40"})
		r.l.handle("setPlaylist", b)
		return r.p.Snapshot().Item != nil
	}
	r.l.upT = time.Now()
	if ask("AAAAAAAAAA1") {
		t.Error("it came back by itself")
	}
	if !ask("AAAAAAAAAA2") {
		t.Error("another video was left out")
	}
	r.p.Stop()
	r.l.mu.Lock()
	r.l.upT = time.Now().Add(-time.Minute)
	r.l.mu.Unlock()
	if !ask("AAAAAAAAAA1") {
		t.Error("someone chose it")
	}
}

func TestSleepClock(t *testing.T) {
	a := asleep()
	time.Sleep(300 * time.Millisecond)
	if d := asleep() - a; a < -time.Millisecond || d > 20*time.Millisecond || d < -20*time.Millisecond {
		t.Errorf("%v, then %v more", a, d)
	}
}
