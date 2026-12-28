package main

import (
	"context"
	"log"
	"time"
)

// The newest yt-dlp by itself, once a day, and never in anybody's way: only while nothing plays and nobody has touched
// anything for a while. The first touch ends it at once, and it begins again at the next quiet moment.
// The button in Settings does the same at once.

var ( // variables for the tests
	quietFor   = time.Minute     // this long nothing played and nobody asked for anything
	quietLook  = 5 * time.Second // how often that is looked at
	updateGive = 5 * time.Minute // a weak line gets this long
)

const (
	updateEvery = 24 * time.Hour
	updateAgain = time.Hour // after a failure; twice as long after each further one, a day at most
)

// touch: somebody uses JattTube now.
func (s *Server) touch() { s.mu.Lock(); s.touched = time.Now(); s.mu.Unlock() }

// quiet: nothing plays or is about to, and it has been so for a while.
func (s *Server) quiet() bool {
	if st := s.p.Snapshot().State; st == Playing || st == Loading {
		s.touch()
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Since(s.touched) >= quietFor
}

// updateDue goes by the date, as the unit is off or asleep most of the day. A last time that lies ahead was a wrong clock.
func (s *Server) updateDue(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := now.Sub(time.Unix(s.saved.Checked, 0))
	return d < 0 || d >= updateEvery
}

func (s *Server) keepUpdated(ctx context.Context) {
	s.touch()
	wait, next := updateAgain, time.Time{}
	look := time.NewTicker(quietLook)
	defer look.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-look.C:
		}
		now := time.Now().Round(0) // the date: the other clock stands still while the unit sleeps
		if d := next.Sub(now); d > 0 && d <= updateEvery { // further off: the clock was wrong
			continue
		}
		if !s.quiet() || !s.updateDue(now) || !s.net.Online() {
			continue
		}
		stopped, err := s.updateQuietly(ctx)
		switch {
		case stopped: // in use again
		case err != nil:
			log.Printf("update by itself: %v", err)
			next = now.Add(wait)
			wait = min(2*wait, updateEvery)
		default:
			wait, next = updateAgain, time.Time{}
			s.save(func(p *prefs) { p.Checked = time.Now().Unix() })
		}
	}
}

// updateQuietly ends as soon as it is no longer quiet; stopped says so.
func (s *Server) updateQuietly(ctx context.Context) (stopped bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, updateGive)
	defer cancel()
	type said struct {
		v   string
		err error
	}
	done := make(chan said, 1)
	was, up := s.res.Version(), s.res.Up()
	go func() { v, err := s.res.Update(ctx, s.net.Client); done <- said{v, err} }()
	look := time.NewTicker(100 * time.Millisecond)
	defer look.Stop()
	for {
		select {
		case x := <-done:
			if x.err != nil {
				return stopped, x.err
			}
			if x.v != was {
				s.find.Stop() // the next search starts with the new one
				if up {
					go s.res.Warm() // as ready as it was
				}
				s.send(nil, map[string]any{"ev": "updated", "engine": x.v})
			}
			return false, nil
		case <-look.C:
			if !stopped && !s.quiet() {
				stopped = true
				cancel()
			}
		}
	}
}
