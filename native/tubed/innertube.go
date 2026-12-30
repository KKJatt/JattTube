package main

// The quick way to YouTube's lists: one request to the address its own web page asks, without a worker in between. What
// it does not understand goes to yt-dlp (py/resolver.py) as before. Each answer also names a visitor, as every browser
// session has one; video lookups that carry it are answered at once instead of being asked to sign in.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Innertube struct {
	hc   *http.Client
	base string

	mu      sync.Mutex
	visitor string
	at      time.Time
	asking  chan struct{}
	seen    map[string]found // searches of the last minutes
}
type found struct {
	items []Item
	at    time.Time
	next  string // how to ask for the ones after them, "": there are none
}

func NewInnertube(hc *http.Client, base string) *Innertube {
	return &Innertube{hc: hc, base: base, seen: map[string]found{}}
}

func (y *Innertube) post(ctx context.Context, what string, q map[string]any) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	client := map[string]any{"clientName": "WEB", "clientVersion": "2.20261201.00.00", "hl": "en"}
	y.mu.Lock()
	if y.visitor != "" {
		client["visitorData"] = y.visitor
	}
	y.mu.Unlock()
	q["context"] = map[string]any{"client": client}
	b, _ := json.Marshal(q)
	req, err := http.NewRequestWithContext(ctx, "POST", y.base+what+"?prettyPrint=false", bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := y.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("YouTube answered %d", res.StatusCode)
	}
	b, err = io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err = json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if v := text(m, "responseContext", "visitorData"); v != "" && len(v) < 600 {
		y.mu.Lock()
		if y.visitor == "" || time.Since(y.at) > 6*time.Hour {
			y.visitor, y.at = v, time.Now()
		}
		y.mu.Unlock()
	}
	return m, nil
}

// Known takes the visitor of the last start, until YouTube names one now.
func (y *Innertube) Known(v string) {
	y.mu.Lock()
	if y.visitor == "" && len(v) < 600 {
		y.visitor = v // y.at stays: the next answer's replaces it
	}
	y.mu.Unlock()
}

// Renew asks for a visitor when none was named lately; the connection is open for the first search then, too.
func (y *Innertube) Renew(ctx context.Context) string {
	y.mu.Lock()
	old := y.visitor != "" && time.Since(y.at) > 6*time.Hour
	y.mu.Unlock()
	if old {
		y.post(ctx, "search", map[string]any{"query": "music", "params": videosOnly})
	}
	return y.Visitor(ctx, false)
}

// Visitor gives the session's visitor, asking for one when there is none yet or a fresh one is wanted. "" when YouTube
// does not say.
func (y *Innertube) Visitor(ctx context.Context, fresh bool) string {
	y.mu.Lock()
	if fresh && time.Since(y.at) > 5*time.Second {
		y.visitor = ""
	}
	v, wait := y.visitor, y.asking
	if v == "" && wait == nil {
		y.asking = make(chan struct{})
	}
	y.mu.Unlock()
	if v != "" {
		return v
	}
	if wait == nil {
		y.post(ctx, "search", map[string]any{"query": "music", "params": videosOnly})
		y.mu.Lock()
		close(y.asking)
		y.asking = nil
		y.mu.Unlock()
	} else {
		select {
		case <-wait:
		case <-ctx.Done():
		}
	}
	y.mu.Lock()
	defer y.mu.Unlock()
	return y.visitor
}

const videosOnly = "EgIQAfABAQ=="

// Search tells the first page as soon as it is there, then all of it. more is called at most once, before it returns.
func (y *Innertube) Search(ctx context.Context, q string, first func([]Item)) ([]Item, error) {
	q = strings.TrimSpace(q)
	y.mu.Lock()
	f, ok := y.seen[q]
	y.mu.Unlock()
	if ok && time.Since(f.at) < 15*time.Minute {
		return f.items, nil
	}
	m, err := y.post(ctx, "search", map[string]any{"query": q, "params": videosOnly})
	if err != nil {
		return nil, err
	}
	items := videos(m, nil)
	if len(items) == 0 {
		return nil, errors.New("no list in the answer")
	}
	tok := continuation(m)
	if tok != "" && len(items) < 28 {
		if first != nil {
			first(items)
		}
		if m, err := y.post(ctx, "search", map[string]any{"continuation": tok}); err == nil {
			items, tok = videos(m, append([]Item{}, items...)), continuation(m)
		}
	}
	y.mu.Lock()
	if len(y.seen) > 40 {
		y.seen = map[string]found{}
	}
	y.seen[q] = found{items, time.Now(), tok}
	y.mu.Unlock()
	return items, nil
}

// More is what a search found after the video last, without what cannot be played; end: nothing is left.
func (y *Innertube) More(ctx context.Context, q, last string) (l []Item, end bool, err error) {
	q = strings.TrimSpace(q)
	y.mu.Lock()
	f, ok := y.seen[q]
	y.mu.Unlock()
	if !ok { // a link, or found by yt-dlp: that was all
		return nil, true, nil
	}
	n := 1 + slices.IndexFunc(f.items, func(i Item) bool { return i.ID == last }) // not there: all of them, the app knows which it has
	if l = playable(f.items[n:]); len(l) > 0 {
		return l, false, nil
	}
	all := f.items
	for i := 0; i < 3 && f.next != "" && len(l) < homeMore; i++ {
		var m map[string]any
		if m, err = y.post(ctx, "search", map[string]any{"continuation": f.next}); err != nil {
			break
		}
		all, f.next = videos(m, append([]Item{}, all...)), continuation(m)
		l = playable(all[n:])
	}
	if len(l) > 0 {
		err = nil
	} else if err == nil {
		f.next = ""
	}
	if len(all) >= homeMost {
		f.next = ""
	}
	f.items = all
	y.mu.Lock()
	y.seen[q] = f
	y.mu.Unlock()
	return l, f.next == "" && err == nil, err
}

// Mix is what YouTube plays after a video.
func (y *Innertube) Mix(ctx context.Context, id string) ([]Item, error) {
	m, err := y.post(ctx, "next", map[string]any{"videoId": id, "playlistId": "RD" + id})
	if err != nil {
		return nil, err
	}
	items := videos(dig(m, "contents", "twoColumnWatchNextResults", "playlist"), nil)
	if len(items) < 2 {
		return nil, errors.New("no mix for this video")
	}
	return items, nil
}

/* ---------------- reading the answers ---------------- */

func dig(v any, path ...string) any {
	for _, k := range path {
		if l, ok := v.([]any); ok {
			if i, err := strconv.Atoi(k); err == nil && i < len(l) {
				v = l[i]
				continue
			}
			return nil
		}
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}
func text(v any, path ...string) string { s, _ := dig(v, path...).(string); return s }

// words is a text of YouTube's: {simpleText}, {runs:[{text}]} or {content}.
func words(v any) string {
	if s := text(v, "simpleText"); s != "" {
		return s
	}
	if s := text(v, "content"); s != "" {
		return s
	}
	l, _ := dig(v, "runs").([]any)
	s := ""
	for _, r := range l {
		s += text(r, "text")
	}
	return s
}

func seconds(s string) (n float64) {
	for _, p := range strings.Split(s, ":") {
		k, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return 0
		}
		n = n*60 + float64(k)
	}
	return
}

// videos adds the videos found anywhere in v to l, in the page's order, each once.
func videos(v any, l []Item) []Item {
	have := map[string]bool{}
	for _, i := range l {
		have[i.ID] = true
	}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				if !strings.HasPrefix(k, "adSlot") && !strings.HasPrefix(k, "promoted") {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			for _, k := range keys {
				var it Item
				r := x[k]
				switch k {
				case "videoRenderer", "playlistPanelVideoRenderer":
					it = Item{ID: text(r, "videoId"), Title: words(dig(r, "title")), Channel: words(dig(r, "longBylineText")), Duration: seconds(words(dig(r, "lengthText")))}
					if it.Channel == "" {
						it.Channel = words(dig(r, "ownerText"))
					}
					it.Live = it.Duration == 0 && dig(r, "lengthText") == nil && strings.Contains(fmt.Sprint(dig(r, "badges"), dig(r, "thumbnailOverlays"), dig(r, "upcomingEventData")), "LIVE") || dig(r, "upcomingEventData") != nil
				case "lockupViewModel":
					if text(r, "contentType") != "LOCKUP_CONTENT_TYPE_VIDEO" {
						continue
					}
					md := dig(r, "metadata", "lockupMetadataViewModel")
					it = Item{ID: text(r, "contentId"), Title: words(dig(md, "title")),
						Channel: words(dig(md, "metadata", "contentMetadataViewModel", "metadataRows", "0", "metadataParts", "0", "text"))}
					badge(dig(r, "contentImage"), &it)
				case "tileRenderer":
					it = tile(r)
				default:
					walk(r)
					continue
				}
				if videoID.MatchString(it.ID) && !have[it.ID] {
					have[it.ID] = true
					l = append(l, it)
				}
			}
		}
	}
	walk(v)
	return l
}

// tile is a video on YouTube's pages for televisions; other kinds of tiles come back without an ID.
func tile(r any) (it Item) {
	if k := text(r, "contentType"); k != "" && k != "TILE_CONTENT_TYPE_VIDEO" || dig(r, "onSelectCommand", "reelWatchEndpoint") != nil {
		return
	}
	var md any
	short := false
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			if m, ok := x["tileMetadataRenderer"]; ok && md == nil {
				md = m // large tiles have it in their header
			}
			if o, ok := x["thumbnailOverlayTimeStatusRenderer"]; ok && it.Duration == 0 {
				it.Duration = seconds(words(dig(o, "text")))
			}
			switch s, _ := x["style"].(string); {
			case s == "SHORTS":
				short = true
			case s == "LIVE", s == "UPCOMING", strings.HasSuffix(s, "_LIVE_NOW"), strings.HasSuffix(s, "_MEMBERS_ONLY"):
				it.Live = true // not to be played here either way
			}
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(dig(r, "metadata"))
	walk(dig(r, "header"))
	if short {
		return Item{}
	}
	if it.ID = text(r, "contentId"); it.ID == "" {
		it.ID = text(r, "onSelectCommand", "watchEndpoint", "videoId")
	}
	it.Title = words(dig(md, "title"))
	parts, _ := dig(md, "lines", "0", "lineRenderer", "items").([]any)
	for _, p := range parts {
		if it.Channel = strings.TrimSpace(words(dig(p, "lineItemRenderer", "text"))); it.Channel != "" {
			break
		}
	}
	return
}

// badge reads the length, or LIVE, on a picture.
func badge(v any, it *Item) {
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			badge(e, it)
		}
	case map[string]any:
		if b, ok := x["thumbnailBadgeViewModel"]; ok {
			t := text(b, "text")
			if n := seconds(t); n > 0 {
				it.Duration = n
			} else if strings.EqualFold(t, "live") || strings.EqualFold(t, "upcoming") {
				it.Live = true
			}
			return
		}
		for _, e := range x {
			badge(e, it)
		}
	}
}

func continuation(v any) (tok string) {
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			if t := continuation(e); t != "" {
				tok = t
			}
		}
	case map[string]any:
		if c, ok := x["continuationItemRenderer"]; ok {
			return text(c, "continuationEndpoint", "continuationCommand", "token")
		}
		for k, e := range x {
			if k == "contents" || k == "onResponseReceivedCommands" || k == "appendContinuationItemsAction" || k == "continuationItems" || strings.HasSuffix(k, "Renderer") || strings.HasSuffix(k, "Contents") {
				if t := continuation(e); t != "" {
					tok = t
				}
			}
		}
	}
	return
}
