package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Server talks to the app on the car's screen: one JSON object per line, both ways, on a unix socket.
type Server struct {
	cfg    *Config
	net    *Net
	p      *Player
	l      *Lounge
	res    *Resolver
	find   *Resolver // searches
	yt     *Innertube
	acc    *Account
	check  func() // ends the connection check that runs
	gate   *Gate
	thumbs *Thumbs
	sink   *Sink
	page   *Page

	mu      sync.Mutex
	conns   map[*conn]bool
	lastUse time.Time
	touched time.Time // somebody asked for something (autoupdate.go)
	saved   prefs
	last    lastSeen
	lastT   time.Time // when it was written
	words   []string  // the newest searches
}

// lastSeen is what was watched last and where, to go on with after the car was off.
type lastSeen struct {
	Items []Item  `json:"items"` // the video and what came after it
	At    float64 `json:"at"`
}

func (s *Server) lastFile() string { return filepath.Join(s.cfg.State, "last.json") }

func (s *Server) readLast() {
	readJSON(s.wordsFile(), &s.words)
	var l lastSeen
	if !readJSON(s.lastFile(), &l) {
		return
	}
	for _, it := range l.Items {
		if videoID.MatchString(it.ID) {
			s.last.Items = append(s.last.Items, it)
		} else if len(s.last.Items) == 0 {
			return // not the video At belongs to
		}
	}
	s.last.At = max(0, l.At)
}

// remember is called once a second. It writes once a minute, and when the video changes or stops: it is flash memory.
func (s *Server) remember(n Snapshot) {
	if n.Item == nil || n.State == Loading || n.State == Failed && n.Pos < 1 {
		return
	}
	q := s.p.Queue()
	if n.Index >= len(q) || q[n.Index].ID != n.Item.ID {
		return // it changes just now
	}
	l := lastSeen{Items: q[n.Index:min(len(q), n.Index+30)], At: math.Floor(n.Pos)}
	if n.Duration > 0 && n.Pos > n.Duration-min(15, n.Duration/10) { // seen: the next one, if there is one
		l = lastSeen{Items: l.Items[1:]}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := func(l lastSeen) string {
		if len(l.Items) == 0 {
			return ""
		}
		return l.Items[0].ID
	}
	other := id(l) != id(s.last)
	moved := l.At != s.last.At
	s.last = l
	if other || moved && (n.State != Playing || time.Since(s.lastT) > time.Minute) {
		s.lastT = time.Now()
		writeJSON(s.lastFile(), l)
	}
}

type prefs struct {
	Volume int    `json:"volume"`
	Page   bool   `json:"page,omitempty"`  // the phone page has been asked for
	Key    string `json:"key,omitempty"`   // its key
	Speed  int    `json:"speed,omitempty"` // of the connection the last time, kB/s
	// what YouTube calls this unit: the first video after a start does not wait for it
	Visitor string `json:"visitor,omitempty"`
	Checked int64  `json:"checked,omitempty"` // when the newest yt-dlp was asked for by itself
}

// save changes what is kept between starts.
func (s *Server) save(f func(*prefs)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.saved
	if f(&s.saved); s.saved != was {
		writeJSON(filepath.Join(s.cfg.State, "prefs.json"), s.saved)
	}
}
func (s *Server) used() { s.mu.Lock(); s.lastUse = time.Now(); s.mu.Unlock() }

type conn struct {
	c   net.Conn
	out chan []byte
}

type request struct {
	Op     string   `json:"op"`
	View   bool     `json:"view"`
	T      float64  `json:"t"`
	I      int      `json:"i"`
	ID     string   `json:"id"` // of the video at i
	V      int      `json:"v"`
	Muted  bool     `json:"muted"`
	Q      string   `json:"q"`
	N      int      `json:"n"`
	Item   Item     `json:"item"`
	IDs    []string `json:"ids"`
	At     []int    `json:"at"` // where their previews go
	Cols   int      `json:"cols"`
	Height int      `json:"height"`
	Sound  string   `json:"sound"`
	Auto   string   `json:"auto"` // autoplay: on, off
	Fresh  bool     `json:"fresh"`
}

func (s *Server) event(kind string) {
	switch kind {
	case "state", "volume":
		s.send(nil, s.state())
	case "queue":
		s.send(nil, map[string]any{"ev": "queue", "items": s.p.Queue()})
	}
}

func (s *Server) state() map[string]any {
	linked, phones, _ := s.l.Status()
	if phones == nil {
		phones = []string{}
	}
	n := s.p.Snapshot()
	m := map[string]any{"ev": "state", "p": n, "link": linked, "phones": phones, "online": s.net.Online(), "sound": s.sound(), "quiet": s.p.car.Quiet()}
	if n.Item == nil {
		s.mu.Lock()
		if l := s.last; len(l.Items) > 0 {
			m["last"] = map[string]any{"title": l.Items[0].Title, "channel": l.Items[0].Channel, "at": l.At}
		}
		s.mu.Unlock()
	}
	return m
}

// sound: which way plays now, by the name the setting has for it.
func (s *Server) sound() string {
	if s.p.Snapshot().Car {
		s.p.car.mu.Lock()
		defer s.p.car.mu.Unlock()
		if s.p.car.quiet != "" {
			return ""
		}
		return s.p.car.way
	}
	return s.sink.Name()
}

func (s *Server) send(to *conn, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	b = append(b, '\n')
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		if to != nil && c != to {
			continue
		}
		select {
		case c.out <- b:
		default: // does not read: gone or hung
			c.c.Close()
		}
	}
}

// Needed: the phone link is up while the app runs or something plays, and ten minutes on.
func (s *Server) Needed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.conns) > 0 {
		s.lastUse = time.Now()
	}
	return time.Since(s.lastUse) < 10*time.Minute
}

func (s *Server) Serve(ln net.Listener) {
	go func() {
		now := time.Now()
		d := &drive{slept: asleep(), gone: now, idle: now}
		for t := range time.Tick(250 * time.Millisecond) {
			s.newDrive(d, t)
		}
	}()
	go func() {
		k := 0
		for range time.Tick(time.Second) {
			if k++; k%60 == 0 { // seldom: it is flash memory
				v := int(s.p.streams.Usual() / 1000)
				s.mu.Lock()
				was := s.saved.Speed
				s.mu.Unlock()
				if v > 0 && (v > was*3/2 || v < was*2/3) {
					s.save(func(p *prefs) { p.Speed = v })
				}
			}
			n := s.p.Snapshot()
			s.remember(n)
			if n.State != Idle {
				s.mu.Lock()
				s.lastUse = time.Now()
				s.mu.Unlock()
			}
			s.send(nil, s.state())
		}
	}()
	// closing the gate clears the previews too
	go func() {
		for {
			ch := s.gate.Changed()
			if !s.gate.Alive() {
				s.thumbs.Show(0, nil, nil, 0)
			}
			select {
			case <-ch:
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		cn := &conn{c: c, out: make(chan []byte, 64)}
		s.mu.Lock()
		s.conns[cn] = true
		s.mu.Unlock()
		go func() {
			for b := range cn.out {
				c.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if _, err := c.Write(b); err != nil {
					c.Close()
				}
			}
		}()
		go s.serve(cn)
	}
}

func (s *Server) serve(c *conn) {
	s.touch()
	go s.warm()
	defer func() {
		s.mu.Lock()
		delete(s.conns, c)
		close(c.out)
		s.mu.Unlock()
		c.c.Close()
		s.gate.Close()
	}()
	s.send(c, map[string]any{"ev": "hello", "version": version, "engine": s.res.Version()})
	s.send(c, s.state())
	s.send(c, map[string]any{"ev": "queue", "items": s.p.Queue()})
	if s.acc != nil {
		s.send(c, s.acc.said())
	}
	sc := bufio.NewScanner(c.c)
	sc.Buffer(make([]byte, 16<<10), 1<<20)
	for sc.Scan() {
		var r request
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			s.do(c, r)
		}
	}
}

func (s *Server) do(c *conn, r request) {
	if r.Op != "hb" {
		s.touch()
	}
	bg, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	async := func(f func()) { go func() { defer cancel(); f() }() }
	switch r.Op {
	case "search":
		async(func() {
			items, err := s.search(bg, r.Q, func(l []Item) {
				s.send(c, map[string]any{"ev": "results", "n": r.N, "q": r.Q, "items": l, "more": true})
			})
			if items == nil {
				items = []Item{}
			}
			m := map[string]any{"ev": "results", "n": r.N, "q": r.Q, "items": items}
			if err != nil {
				m["error"] = err.Error()
			}
			s.send(c, m)
		})
		return
	case "home":
		async(func() {
			l, err := s.acc.Home(bg, r.Fresh)
			m := map[string]any{"ev": "home", "n": r.N, "items": append([]Item{}, l...)}
			if err != nil {
				log.Printf("Home: %v", err)
				m["error"] = plain(err)
			}
			s.send(c, m)
		})
		return
	case "more":
		async(func() {
			var l []Item
			end := true
			var err error
			if r.Q == "" {
				l, end, err = s.acc.More(bg, r.I, r.ID)
			} else if s.yt != nil {
				l, end, err = s.yt.More(bg, r.Q, r.ID)
			}
			m := map[string]any{"ev": "more", "n": r.N, "q": r.Q, "items": append([]Item{}, l...), "end": end}
			if err != nil {
				log.Printf("more: %v", err)
				m["error"] = plain(err)
			}
			s.send(c, m)
		})
		return
	case "signin":
		cancel()
		s.acc.SignIn()
		return
	case "signcancel":
		cancel()
		s.acc.Cancel()
		return
	case "signout":
		cancel()
		s.acc.SignOut()
		return
	case "suggest":
		async(func() {
			s.send(c, map[string]any{"ev": "suggest", "n": r.N, "q": r.Q, "items": s.suggest(bg, r.Q)})
		})
		return
	case "page":
		cancel()
		go func() {
			s.save(func(p *prefs) { p.Page = true })
			s.page.Want()
			s.send(c, s.page.said())
		}()
		return
	case "code":
		async(func() {
			code, err := s.l.Code(bg)
			m := map[string]any{"ev": "code", "code": code}
			if err != nil {
				log.Printf("TV code: %v", err)
				m["error"] = plain(err)
			}
			s.send(c, m)
		})
		return
	case "netcheck":
		cancel()
		ctx, stop := context.WithTimeout(context.Background(), 150*time.Second) // all its steps at their slowest
		s.mu.Lock()
		if s.check != nil { // asked again: only the newest one talks
			s.check()
		}
		s.check = stop
		s.mu.Unlock()
		go func() {
			defer stop()
			s.netCheck(ctx, func(t string) {
				if ctx.Err() == nil {
					s.send(c, map[string]any{"ev": "netcheck", "text": t})
				}
			})
		}()
		return
	case "update":
		async(func() {
			v, err := s.res.Update(bg, s.net.Client)
			s.find.Stop() // the next search starts with the new one
			m := map[string]any{"ev": "updated", "engine": v}
			if err != nil {
				log.Printf("update: %v", err)
				m["error"] = plain(err)
			}
			s.send(c, m)
		})
		return
	}
	defer cancel()
	switch r.Op {
	case "hb":
		s.gate.Beat(r.View)
	case "toggle":
		s.p.Toggle()
	case "play":
		s.p.Play(true)
	case "pause":
		s.p.Play(false)
	case "next":
		s.p.Next()
	case "prev":
		s.p.Prev()
	case "stop":
		s.p.Stop()
	case "seek":
		s.p.Seek(r.T)
	case "volume":
		s.p.SetVolume(r.V, r.Muted)
	case "open", "add", "addnext":
		if !videoID.MatchString(r.Item.ID) {
			return
		}
		switch r.Op {
		case "open":
			s.p.Open(r.Item)
		case "add":
			s.p.Add(r.Item)
		default:
			s.p.AddNext(r.Item)
		}
	case "jump":
		s.p.Jump(s.p.Where(r.I, r.ID))
	case "resume": // the last time's video, where it was
		s.mu.Lock()
		l := lastSeen{Items: append([]Item{}, s.last.Items...), At: s.last.At}
		s.mu.Unlock()
		if len(l.Items) > 0 {
			s.p.SetQueue(l.Items, 0, max(0, l.At-3), "", "")
		}
	case "remove":
		s.p.Remove(s.p.Where(r.I, r.ID))
	case "thumbs":
		s.thumbs.Show(r.N, r.IDs, r.At, r.Cols)
	case "unlink":
		s.l.Forget()
		if s.page != nil {
			go func() { k := s.page.Renew(); s.save(func(p *prefs) { p.Key = k }) }()
		}
	case "set":
		if r.Height != 0 {
			s.p.SetHeight(r.Height)
		}
		if r.Auto != "" {
			s.p.SetAuto(r.Auto == "on")
		}
		if r.Sound != "" {
			s.p.SetSound(r.Sound)
		}
	case "soundcheck":
		s.send(c, map[string]any{"ev": "soundcheck", "text": s.p.car.Report() + "\n\n" + soundReport(s.sink)})
	}
}

// warm: what a first search or video would wait for is made ready when the app opens.
func (s *Server) warm() {
	s.p.car.Warm()
	go s.res.Warm()
	if s.acc != nil && s.acc.SignedIn() {
		go func() { // Home is there when it is opened
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			s.acc.Home(ctx, false)
		}()
	}
	if s.yt != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		s.mu.Lock()
		v := s.saved.Visitor
		s.mu.Unlock()
		s.yt.Known(v)
		go s.likely()
		if v = s.yt.Renew(ctx); v != "" {
			s.save(func(p *prefs) { p.Visitor = v })
		}
		return
	}
	s.find.Warm()
	s.likely()
}

// likely: the video "Continue" on the first page would play is looked up already.
func (s *Server) likely() {
	s.mu.Lock()
	id := ""
	if len(s.last.Items) > 0 {
		id = s.last.Items[0].ID
	}
	s.mu.Unlock()
	if time.Sleep(time.Second); id != "" { // the app says first which picture quality is wanted
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		s.p.MakeReady(ctx, id)
	}
}

/* ---------------- words to search for ---------------- */

func (s *Server) wordsFile() string { return filepath.Join(s.cfg.State, "searches.json") }

// searched keeps the newest searches that found something.
func (s *Server) searched(q string) {
	if q = strings.Join(strings.Fields(q), " "); q == "" || len(q) > 80 || strings.Contains(q, "://") {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.words) > 0 && s.words[0] == q {
		return
	}
	l := []string{q}
	for _, w := range s.words {
		if !strings.EqualFold(w, q) && len(l) < 8 {
			l = append(l, w)
		}
	}
	s.words = l
	writeJSON(s.wordsFile(), l)
}

// suggest: how what is typed may go on; before anything is typed, the newest searches.
func (s *Server) suggest(ctx context.Context, q string) []string {
	if q = strings.TrimSpace(q); q == "" {
		s.mu.Lock()
		defer s.mu.Unlock()
		return append([]string{}, s.words...)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out := []string{}
	b, err := fetch(ctx, s.net.Client, s.cfg.Suggest+"?client=firefox&ds=yt&hl=en&ie=utf-8&oe=utf-8&q="+url.QueryEscape(q), 1<<20)
	var a []json.RawMessage // ["typed", ["one", "two"], ...]
	var l []string
	if err == nil && json.Unmarshal(b, &a) == nil && len(a) > 1 && json.Unmarshal(a[1], &l) == nil {
		for _, w := range l {
			if w = strings.TrimSpace(w); w != "" && w != q && len(w) <= 80 && len(out) < 8 {
				out = append(out, w)
			}
		}
	}
	return out
}

var linkID = regexp.MustCompile(`(?:[?&]v=|youtu\.be/|/shorts/|/embed/|/live/)([0-9A-Za-z_-]{11})(?:[^0-9A-Za-z_-]|$)`)

// playable leaves out live streams: this player cannot play them.
func playable(l []Item) []Item {
	out := make([]Item, 0, len(l))
	for _, it := range l {
		if !it.Live {
			out = append(out, it)
		}
	}
	return out
}

// search: a link is that video; else a search, without what cannot be played.
func (s *Server) search(ctx context.Context, q string, first func([]Item)) ([]Item, error) {
	s.touch()
	if strings.Contains(q, "youtu.be/") || strings.Contains(q, "youtube.com/") {
		if m := linkID.FindStringSubmatch(q); m != nil {
			it := Item{ID: m[1]}
			if s.p.title != nil {
				c, cancel := context.WithTimeout(ctx, 6*time.Second)
				defer cancel()
				if x, err := s.p.title(c, it.ID); err == nil {
					it.Title, it.Channel = x.Title, x.Channel
				}
			}
			return []Item{it}, nil
		}
	}
	some := first
	if first != nil {
		some = func(l []Item) {
			if l = playable(l); len(l) > 0 {
				first(l)
			}
		}
	}
	if s.res != nil {
		go s.res.Warm() // a video is chosen next
	}
	l, err := s.lookFor(ctx, q, some)
	p := playable(l)
	if len(p) > 0 {
		s.searched(q)
	}
	if err == nil && len(l) > 0 && len(p) == 0 {
		err = errors.New("Only live streams were found. JattTube cannot play those")
	}
	return p, err
}

// lookFor: the quick way, else yt-dlp. first gets what is there already while the rest comes.
func (s *Server) lookFor(ctx context.Context, q string, first func([]Item)) ([]Item, error) {
	if s.yt != nil && !strings.Contains(q, "://") && !strings.Contains(q, "youtu.be/") && !strings.Contains(q, "youtube.com/") {
		if l, err := s.yt.Search(ctx, q, first); err == nil {
			return l, nil
		} else if ctx.Err() == nil {
			log.Printf("search: %v: asking yt-dlp", err)
		}
	}
	l, err := s.find.Search(ctx, q)
	if err != nil && ctx.Err() == nil && s.res != nil { // the worker that finds the videos to play: it may well be the healthier one
		log.Printf("search: %v: asking the other worker", err)
		if m, e := s.res.Search(ctx, q); e == nil {
			return m, nil
		}
	}
	return l, err
}

// oembed gives a video's title from its id.
func oembed(cfg *Config, n *Net) func(ctx context.Context, id string) (Item, error) {
	return func(ctx context.Context, id string) (Item, error) {
		b, err := fetch(ctx, n.Client, cfg.OEmbed+"?format=json&url="+url.QueryEscape("https://www.youtube.com/watch?v="+id), 1<<20)
		if err != nil {
			return Item{}, err
		}
		var r struct {
			Title  string `json:"title"`
			Author string `json:"author_name"`
		}
		err = json.Unmarshal(b, &r)
		return Item{ID: id, Title: r.Title, Channel: r.Author}, err
	}
}

/* ---------------- log ---------------- */

type lineLog struct {
	prefix string
	buf    []byte
}

// logWriter passes a program's messages on to our log, line by line, without addresses of streams in them.
func logWriter(prefix string) *lineLog { return &lineLog{prefix: prefix} }
func (l *lineLog) Write(b []byte) (int, error) {
	l.buf = append(l.buf, b...)
	for {
		i := strings.IndexByte(string(l.buf), '\n')
		if i < 0 {
			if len(l.buf) > 4096 {
				l.buf = l.buf[:0]
			}
			return len(b), nil
		}
		if t := strings.TrimSpace(string(l.buf[:i])); t != "" && !strings.Contains(t, "Broken pipe") {
			if len(t) > 300 {
				t = t[:300]
			}
			log.Print(l.prefix + t)
		}
		l.buf = l.buf[i+1:]
	}
}

func listen(path string) (net.Listener, error) {
	os.Remove(path)
	return net.Listen("unix", path)
}
