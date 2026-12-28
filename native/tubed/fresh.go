package main

import (
	"log"
	"syscall"
	"time"
	"unsafe"
)

// Turning the car off seldom ends this program: the head unit closes the app and sleeps, and on the next drive everything
// goes on where it was. Nobody wants yesterday's video then. A new drive begins with nothing playing; the first page
// offers what was played last.

const (
	sleptFor  = 10 * time.Second // the unit slept this long: the car was off
	appGone   = 2 * time.Minute  // the app was closed and did not come back: the same without sleep
	pausedFor = 30 * time.Minute // forgotten
)

// asleep: how long the unit has slept since its start. A variable for the tests.
var asleep = func() time.Duration {
	at := func(id uintptr) time.Duration {
		var t syscall.Timespec
		if _, _, e := syscall.Syscall(syscall.SYS_CLOCK_GETTIME, id, uintptr(unsafe.Pointer(&t)), 0); e != 0 {
			return 0
		}
		return time.Duration(t.Nano())
	}
	return at(7) - at(1) // CLOCK_BOOTTIME goes on in its sleep, CLOCK_MONOTONIC stands still
}

type drive struct {
	slept      time.Duration
	gone, idle time.Time // since when: no app, nothing plays
	hadApp     bool
}

// newDrive is asked several times a second; it ends what was left from before.
func (s *Server) newDrive(d *drive, now time.Time) {
	if z := asleep(); z-d.slept >= sleptFor {
		log.Printf("the unit slept %v: a fresh start", (z - d.slept).Round(time.Second))
		d.slept = z
		s.touch()
		s.fresh()
		if s.acc != nil {
			s.acc.Old()
			s.acc.Cancel() // nobody holds that code any more
		}
		s.send(nil, map[string]any{"ev": "fresh"})
		s.l.Again()
		s.mu.Lock()
		app := len(s.conns) > 0
		s.mu.Unlock()
		if app {
			go s.warm()
		}
		d.gone, d.idle = now, now
		return
	} else { // the two clocks are not read at the very same moment
		d.slept = z
	}
	s.mu.Lock()
	app := len(s.conns) > 0
	s.mu.Unlock()
	if app {
		d.hadApp, d.gone = true, now
	} else if d.hadApp && now.Sub(d.gone) >= appGone { // once: a phone may begin something after that
		d.hadApp = false
		if s.p.Snapshot().Item != nil {
			log.Printf("the app is gone: a fresh start")
			s.fresh()
		}
	}
	if n := s.p.Snapshot(); n.Item == nil || n.State == Playing || n.State == Loading {
		d.idle = now
	} else if now.Sub(d.idle) >= pausedFor {
		d.idle = now
		log.Printf("nothing played for long: a fresh start")
		s.fresh()
	}
}

// fresh: nothing plays, and nothing found out before is used again: addresses do not last.
func (s *Server) fresh() {
	s.remember(s.p.Snapshot())
	s.p.Stop()
	s.p.mu.Lock()
	s.p.next = ahead{}
	s.p.mu.Unlock()
	if s.res != nil {
		s.res.mu.Lock()
		s.res.left = leftover{}
		s.res.mu.Unlock()
	}
	if s.net != nil && s.net.Client != nil {
		s.net.Client.CloseIdleConnections()
	}
}

// before: this video is among those of the last time.
func (s *Server) before(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, it := range s.last.Items {
		if it.ID == id {
			return true
		}
	}
	return false
}
