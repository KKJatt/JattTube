package main

// The quick way to a video's streams: the one short request yt-dlp's first choice comes down to (py/resolver.py, CLIENTS),
// over a connection that is open already and without Python, which costs the head unit more than the request does. Only the
// plain case is taken here: H.264 with AAC at addresses that work as they are. Everything else, and every refusal, goes to
// yt-dlp as before, which also knows best what is wrong.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const watchAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 15_7_3) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Safari/605.1.15"

type format struct {
	Itag     int             `json:"itag"`
	URL      string          `json:"url"`
	Mime     string          `json:"mimeType"`
	Bitrate  float64         `json:"bitrate"`
	Average  float64         `json:"averageBitrate"`
	W        int             `json:"width"`
	H        int             `json:"height"`
	FPS      float64         `json:"fps"`
	Size     string          `json:"contentLength"`
	Ms       string          `json:"approxDurationMs"`
	Type     string          `json:"type"`
	Target   float64         `json:"targetDurationSec"`
	DRM      json.RawMessage `json:"drmFamilies"`
	DRC      bool            `json:"isDrc"`
	Channels int             `json:"audioChannels"`
	Track    *struct {
		Name    string `json:"displayName"`
		Default bool   `json:"audioIsDefault"`
	} `json:"audioTrack"`
}

type watchAnswer struct {
	Can struct {
		Status string `json:"status"`
	} `json:"playabilityStatus"`
	Data struct {
		Formats []format `json:"adaptiveFormats"`
	} `json:"streamingData"`
	Video struct {
		ID       string `json:"videoId"`
		Title    string `json:"title"`
		Author   string `json:"author"`
		Seconds  string `json:"lengthSeconds"`
		Live     bool   `json:"isLive"`
		Upcoming bool   `json:"isUpcoming"`
		PostLive bool   `json:"isPostLiveDvr"`
	} `json:"videoDetails"`
}

var errPlainOnly = errors.New("not a plain video")

// Watch looks a video up. visitor: from Visitor, without one YouTube refuses.
func (y *Innertube) Watch(ctx context.Context, id, visitor string, height int) (*Resolved, error) {
	b, _ := json.Marshal(map[string]any{
		"context": map[string]any{"client": map[string]any{"clientName": "VISIONOS", "clientVersion": "1.02", "deviceMake": "Apple",
			"deviceModel": "RealityDevice17,1", "userAgent": watchAgent, "osName": "visionOS", "osVersion": "26.5.23O471", "hl": "en",
			"timeZone": "UTC", "utcOffsetMinutes": 0}},
		"videoId": id, "contentCheckOk": true, "racyCheckOk": true,
		"playbackContext": map[string]any{"contentPlaybackContext": map[string]any{"html5Preference": "HTML5_PREF_WANTS"}}})
	req, err := http.NewRequestWithContext(ctx, "POST", y.base+"player?prettyPrint=false", bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	for k, v := range map[string]string{"Content-Type": "application/json", "X-Youtube-Client-Name": "101", "X-Youtube-Client-Version": "1.02",
		"Origin": "https://www.youtube.com", "X-Goog-Visitor-Id": visitor, "User-Agent": watchAgent} {
		req.Header.Set(k, v)
	}
	res, err := y.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("YouTube answered %d", res.StatusCode)
	}
	if b, err = io.ReadAll(io.LimitReader(res.Body, 8<<20)); err != nil {
		return nil, err
	}
	var w watchAnswer
	if err = json.Unmarshal(b, &w); err != nil {
		return nil, err
	}
	return w.pick(id, height)
}

// pick chooses as resolver.py's formats and lower do.
func (w *watchAnswer) pick(id string, height int) (*Resolved, error) {
	v := w.Video
	length, _ := strconv.ParseFloat(v.Seconds, 64)
	if w.Can.Status != "OK" || v.ID != id || v.Title == "" || v.Live || v.Upcoming || v.PostLive || length <= 0 {
		return nil, errPlainOnly
	}
	var pics, snds []format
	for _, f := range w.Data.Formats {
		u, err := url.Parse(f.URL)
		ms, _ := strconv.ParseFloat(f.Ms, 64)
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || f.Target > 0 || f.Type == "FORMAT_STREAM_TYPE_OTF" || len(f.DRM) > 0 && string(f.DRM) != "null" ||
			ms > 0 && ms/1000 < float64(int(length)/2) { // cut short by accident
			continue
		}
		q := u.Query()
		if q.Get("n") != "" { // slowed down until its code is run: yt-dlp can
			return nil, errPlainOnly
		}
		switch {
		case strings.HasPrefix(f.Mime, "video/mp4") && strings.Contains(f.Mime, `"avc1`) && !strings.Contains(f.Mime, ",") && f.H > 0 && !strings.Contains(q.Get("xtags"), "sr=1"):
			pics = append(pics, f)
		case strings.HasPrefix(f.Mime, "audio/mp4") && strings.Contains(f.Mime, `"mp4a`) && f.Channels <= 2:
			snds = append(snds, f)
		}
	}
	sort.SliceStable(pics, func(i, j int) bool {
		a, b := pics[i], pics[j]
		if a.H != b.H {
			return a.H > b.H
		}
		if a.FPS != b.FPS {
			return a.FPS > b.FPS
		}
		return a.rate() > b.rate()
	})
	sort.SliceStable(snds, func(i, j int) bool {
		a, b := snds[i], snds[j]
		if x, y := a.language(), b.language(); x != y {
			return x > y
		}
		if a.DRC != b.DRC {
			return b.DRC
		}
		return a.rate() > b.rate()
	})
	for len(pics) > 0 && pics[0].H > height {
		pics = pics[1:]
	}
	if len(pics) == 0 || len(snds) == 0 {
		return nil, errPlainOnly
	}
	r := &Resolved{Item: Item{ID: id, Title: v.Title, Channel: v.Author, Duration: length}, Video: pics[0].stream(), Audio: snds[0].stream()}
	best := map[int]format{}
	for _, f := range pics {
		if b, ok := best[f.H]; f.H >= 140 && f.H < r.Video.H && (!ok || f.FPS <= 30 && b.FPS > 30) { // a size with fewer pictures a second is the lighter one
			best[f.H] = f
		}
	}
	for _, f := range best {
		r.Lower = append(r.Lower, f.stream())
	}
	sort.Slice(r.Lower, func(i, j int) bool { return r.Lower[i].H > r.Lower[j].H })
	return r, nil
}

func (f *format) rate() float64 {
	if f.Average > 0 {
		return f.Average
	}
	return f.Bitrate
}

// language: the video's own one before a dubbed one, a description of the picture last.
func (f *format) language() int {
	if f.Track == nil {
		return 0
	}
	n := strings.ToLower(f.Track.Name)
	switch {
	case strings.Contains(n, "descriptive"):
		return -10
	case strings.Contains(n, "original"):
		return 10
	case f.Track.Default:
		return 5
	}
	return -1
}

func (f *format) stream() *Stream {
	s := &Stream{URL: f.URL, Headers: map[string]string{"User-Agent": watchAgent}, W: f.W, H: f.H, FPS: f.FPS, VCodec: "none", ACodec: "none",
		Rate: f.rate() / 1000, Format: strconv.Itoa(f.Itag)}
	if f.DRC {
		s.Format += "-drc"
	}
	s.Size, _ = strconv.ParseInt(f.Size, 10, 64)
	_, c, _ := strings.Cut(f.Mime, `codecs="`)
	if c = strings.TrimSuffix(c, `"`); f.H > 0 {
		s.VCodec = c
	} else {
		s.ACodec = c
	}
	return s
}

// quickly asks the quick way first and the worker when that does not do, or beside it when it takes long (a connection that
// went dead unnoticed): whichever has the video first.
func (r *Resolver) quickly(ctx context.Context, req map[string]any) (answer, error) {
	v, _ := req["visitor"].(string)
	if r.yt == nil || v == "" || req["op"] != "resolve" || req["try"] != 0 {
		return r.once(ctx, req)
	}
	id, _ := req["id"].(string)
	h, _ := req["height"].(int)
	quick := make(chan *Resolved, 1)
	go func() { // whoever asked may go, as with the worker: the answer is kept (leftover)
		c, stop := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
		defer stop()
		x, err := r.yt.Watch(c, id, v, h)
		if err != nil {
			x = nil
		}
		quick <- x
	}()
	ok := func(x *Resolved) (answer, error) { return answer{Resolved: *x, OK: true}, nil }
	t := time.NewTimer(r.hedge)
	defer t.Stop()
	select {
	case x := <-quick:
		if x != nil {
			return ok(x)
		}
		quick = nil
	case <-t.C:
	}
	if quick == nil {
		return r.once(ctx, req)
	}
	c, stop := context.WithCancel(ctx)
	defer stop()
	type said struct {
		a   answer
		err error
	}
	slow := make(chan said, 1)
	req = maps.Clone(req) // the worker writes its own into it
	go func() { a, err := r.once(c, req); slow <- said{a, err} }()
	var no *said
	for {
		select {
		case x := <-quick:
			if x != nil {
				return ok(x)
			}
			if quick = nil; no != nil {
				return no.a, no.err
			}
		case s := <-slow:
			if s.err == nil || quick == nil {
				return s.a, s.err
			}
			no, slow = &s, nil
		}
	}
}
