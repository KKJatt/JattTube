package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeTV answers as YouTube's pages for televisions do (their shapes are from the real ones, 2026-12-27).
type fakeTV struct {
	*httptest.Server
	mu      sync.Mutex
	polls   []string // what the next questions for the key get
	home    []string // and Home
	homes   int
	codes   int
	revoked string
	refresh string // the answer to a refresh, "" is a good one
	inPage  bool   // the names are in the page, not in its script
	keys    int
	slow    chan struct{}
}

const secrets = "THE-SECRET refresh-1 refresh-2 access- device-"

func vidTile(id, title, line, overlay string) string {
	return `{"tileRenderer":{"style":"TILE_STYLE_YTLR_DEFAULT","header":{"tileHeaderRenderer":{"thumbnailOverlays":[` + overlay + `]}},"metadata":{"tileMetadataRenderer":{"title":{"simpleText":"` + title + `"},"lines":[{"lineRenderer":{"items":[{"lineItemRenderer":{"text":{"runs":[{"text":"` + line + `"}]}}}]}},{"lineRenderer":{"items":[{"lineItemRenderer":{"text":{"simpleText":"24K views"}}}]}}]}},"onSelectCommand":{"watchEndpoint":{"videoId":"` + id + `"}},"contentId":"` + id + `","contentType":"TILE_CONTENT_TYPE_VIDEO"}}`
}
func timeTag(text, style string) string {
	return `{"thumbnailOverlayTimeStatusRenderer":{"text":{"simpleText":"` + text + `"},"style":"` + style + `"}}`
}
func shelf(tiles ...string) string {
	return `{"shelfRenderer":{"content":{"horizontalListRenderer":{"items":[` + strings.Join(tiles, ",") + `],"continuations":[{"nextContinuationData":{"continuation":"ONLY-THIS-SHELF"}}]}}}}`
}
func homePage(more string, shelves ...string) string {
	return `{"contents":{"tvBrowseRenderer":{"content":{"tvSurfaceContentRenderer":{"content":{"sectionListRenderer":{"contents":[` + strings.Join(shelves, ",") + `]` + more + `}}}}}}}`
}

func newTV(t *testing.T) (*fakeTV, *Account) {
	f := &fakeTV{}
	names := `var pa={clientId:"111-tv.apps.googleusercontent.com",u:"THE-SECRET"},qa={clientId:"222-other.apps.googleusercontent.com",u:"OTHER-1"};`
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var q map[string]any
		json.Unmarshal(b, &q)
		f.mu.Lock()
		defer f.mu.Unlock()
		pop := func(l *[]string, or string) string {
			if len(*l) == 0 {
				return or
			}
			s := (*l)[0]
			*l = (*l)[1:]
			return s
		}
		switch r.URL.Path {
		case "/tv":
			if f.inPage {
				io.WriteString(w, "<script>"+names+"</script>")
			} else {
				io.WriteString(w, `<html><script nonce="x" src="/s/_/js/k=a&amp;m=base"></script>`)
			}
		case "/s/_/js/k=a&m=base":
			io.WriteString(w, names)
		case "/o/oauth2/device/code":
			if q["client_id"] != "111-tv.apps.googleusercontent.com" || q["scope"] != tvScope || q["device_id"] == "" {
				w.WriteHeader(401)
				io.WriteString(w, `{"error":"invalid_client"}`)
				return
			}
			f.codes++
			fmt.Fprintf(w, `{"device_code":"device-%d","user_code":"ABC-DEF-%04d","expires_in":1800,"interval":5,"verification_url":"https://www.google.com/device"}`, f.codes, f.codes)
		case "/o/oauth2/token":
			if q["client_secret"] != "THE-SECRET" {
				t.Errorf("the wrong app: %v", q["client_id"])
			}
			if q["grant_type"] == "refresh_token" {
				if f.refresh != "" {
					w.WriteHeader(400)
					io.WriteString(w, f.refresh)
					return
				}
				f.keys++
				fmt.Fprintf(w, `{"access_token":"access-%d","expires_in":3600}`, f.keys)
				return
			}
			if q["code"] != fmt.Sprintf("device-%d", f.codes) {
				t.Errorf("an old code is still asked for: %v", q["code"])
			}
			a := pop(&f.polls, `{"error":"authorization_pending"}`)
			if a == "502" {
				w.WriteHeader(502)
				io.WriteString(w, "<html>")
				return
			}
			io.WriteString(w, a)
		case "/browse":
			f.homes++
			if slow := f.slow; slow != nil {
				f.mu.Unlock()
				<-slow
				f.mu.Lock()
			}
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer access-") {
				t.Errorf("Home without a key")
			}
			a := pop(&f.home, homePage("", shelf(vidTile("homehome001", "One", "C", timeTag("3:05", "DEFAULT")))))
			if a == "502" {
				w.WriteHeader(502)
			}
			if a == "401" {
				w.WriteHeader(401)
				a = `{"error":{"code":401,"status":"UNAUTHENTICATED"}}`
			}
			if tok, _ := q["continuation"].(string); tok == "ONLY-THIS-SHELF" {
				t.Error("one shelf goes on instead of the page")
			}
			io.WriteString(w, a)
		case "/revoke":
			f.revoked = string(b)
		}
	}))
	t.Cleanup(f.Close)
	cfg := defaults()
	cfg.State, cfg.Web, cfg.Lists, cfg.Revoke = t.TempDir(), f.URL+"/", f.URL+"/", f.URL+"/revoke"
	a := NewAccount(&http.Client{}, cfg)
	a.second = 10 * time.Millisecond
	return f, a
}

func (f *fakeTV) set(g func()) { f.mu.Lock(); defer f.mu.Unlock(); g() }

const granted = `{"access_token":"access-0","refresh_token":"refresh-1","expires_in":3600}`

func (a *Account) is(state string) func() bool {
	return func() bool { return a.said()["state"] == state }
}

func signIn(t *testing.T, f *fakeTV, a *Account) {
	t.Helper()
	f.set(func() { f.polls = []string{granted} })
	a.SignIn()
	until(t, "signed in", 5*time.Second, a.is(signedIn))
}

func TestSignIn(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	f, a := newTV(t)
	var mu sync.Mutex
	var told bytes.Buffer
	a.changed = func() { b, _ := json.Marshal(a.said()); mu.Lock(); told.Write(b); mu.Unlock() }
	a.SignIn()
	until(t, "a code", 5*time.Second, a.is(showing))
	m := a.said()
	if m["code"] != "ABC-DEF-0001" || m["at"] != "https://www.google.com/device" || m["qr"] != "https://www.google.com/device?user_code=ABC-DEF-0001" || m["left"].(int) > 18 {
		t.Errorf("%v", m)
	}
	f.set(func() {
		f.polls = []string{`{"error":"authorization_pending"}`, "502", `{"error":"slow_down"}`, granted}
	})
	until(t, "signed in", 5*time.Second, a.is(signedIn))
	fi, err := os.Stat(a.file)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatal(fi, err)
	}
	if l, _ := filepath.Glob(filepath.Dir(a.file) + "/*"); len(l) != 1 {
		t.Error("left behind:", l)
	}
	if b, _ := os.ReadFile(a.file); strings.Contains(string(b), "access-") || !strings.Contains(string(b), "refresh-1") {
		t.Error("only what is needed is kept")
	}
	// the car was off: still signed in, with a new key
	cfg := defaults()
	cfg.State, cfg.Web, cfg.Lists = filepath.Dir(a.file), a.web, a.lists
	b := NewAccount(&http.Client{}, cfg)
	if l, err := b.Home(context.Background(), false); err != nil || len(l) != 1 || l[0].Title != "One" || f.keys != 1 {
		t.Error(l, err, f.keys)
	}
	if b.SignIn(); b.said()["state"] != signedIn {
		t.Error("signed in twice")
	}
	a.SignOut()
	mu.Lock()
	defer mu.Unlock()
	for _, s := range strings.Fields(secrets) {
		if strings.Contains(told.String(), s) || strings.Contains(logged.String(), s) {
			t.Errorf("%q got out: %s %s", s, told.String(), logged.String())
		}
	}
	if strings.Contains(logged.String(), "ABC-DEF") {
		t.Error("the code is in the log")
	}
}

func TestSignInEnds(t *testing.T) {
	f, a := newTV(t)
	f.inPage = true
	for answer, why := range map[string]string{`{"error":"access_denied"}`: "refused", `{"error":"expired_token"}`: "ran out", `{"error":"something"}`: "not accept"} {
		f.set(func() { f.polls = []string{answer} })
		a.SignIn()
		until(t, why, 5*time.Second, func() bool { m := a.said(); return m["state"] == signedOut && strings.Contains(m["why"].(string), why) })
	}
	// a new code in place of the one that shows; what comes of the old one does not count (the fake checks it)
	f.set(func() { f.polls = nil })
	a.SignIn()
	until(t, "a code", 5*time.Second, a.is(showing))
	one := a.said()["code"]
	a.SignIn()
	until(t, "another code", 5*time.Second, func() bool { m := a.said(); return m["state"] == showing && m["code"] != one })
	time.Sleep(200 * time.Millisecond)
	a.Cancel()
	f.set(func() { f.polls = []string{granted} })
	time.Sleep(200 * time.Millisecond)
	if m := a.said(); m["state"] != signedOut || m["why"] != "" || m["code"] != nil {
		t.Error("cancelled, but", m)
	}
	// nobody comes
	f.set(func() { f.polls = nil })
	a.second = time.Millisecond
	a.SignIn()
	until(t, "the end of the code", 8*time.Second, func() bool { return a.said()["why"] == "The code ran out." })
	f.Close()
	a.SignIn()
	until(t, "no internet", 5*time.Second, func() bool {
		m := a.said()
		return m["state"] == signedOut && strings.Contains(m["why"].(string), "reached")
	})
}

func TestHomeOnlyVideos(t *testing.T) {
	f, a := newTV(t)
	signIn(t, f, a)
	ok := timeTag("18:00", "DEFAULT")
	kind := func(s, k string) string { return strings.Replace(s, "TILE_CONTENT_TYPE_VIDEO", k, 1) }
	hero := `{"tileRenderer":{"style":"TILE_STYLE_YTLR_HERO","header":{"tileHeaderRenderer":{"thumbnailOverlays":[{"tileMetadataRenderer":{"title":{"simpleText":"Large"},"lines":[{"lineRenderer":{"items":[{"lineItemRenderer":{"text":{"simpleText":" \u00a0 "}}},{"lineItemRenderer":{"text":{"simpleText":"Singer"}}}]}}]}},` + timeTag("4:03", "DEFAULT") + `]}},"onSelectCommand":{"watchEndpoint":{"videoId":"goodgood002"}},"contentId":"goodgood002","contentType":"TILE_CONTENT_TYPE_VIDEO"}}`
	members := strings.Replace(vidTile("badbadbad05", "x", "x", ok), `"lines":[`, `"lines":[{"lineRenderer":{"items":[{"lineItemRenderer":{"badge":{"metadataBadgeRenderer":{"style":"BADGE_STYLE_TYPE_MEMBERS_ONLY"}}}}]}},`, 1)
	f.set(func() {
		f.home = []string{
			homePage(`,"continuations":[{"nextContinuationData":{"continuation":"PAGE2"}}]`, `{"searchBarRenderer":{"hack":true}}`,
				shelf(vidTile("goodgood001", "First", "Chan", ok), vidTile("badbadbad01", "x", "x", timeTag("LIVE", "LIVE")), vidTile("badbadbad02", "x", "x", timeTag("Upcoming", "UPCOMING")),
					vidTile("badbadbad03", "x", "x", `{"thumbnailOverlayTimeStatusRenderer":{"text":{},"style":"SHORTS"}}`), kind(vidTile("badbadbad04", "x", "x", ok), "TILE_CONTENT_TYPE_SHORTS"), members),
				shelf(kind(vidTile("PLplaylist0", "x", "x", ""), "TILE_CONTENT_TYPE_PLAYLIST"), kind(vidTile("UCchannel00", "x", "x", ""), "TILE_CONTENT_TYPE_CHANNEL"), hero, vidTile("goodgood001", "Again", "x", ok),
					vidTile("badbadbad06", "no length", "x", ""), `{"adSlotRenderer":{"x":`+vidTile("badbadbad07", "Buy", "x", ok)+`}}`)),
			`{"continuationContents":{"sectionListContinuation":{"contents":[` + shelf(vidTile("goodgood003", "Third", "C", ok)) + `]}}}`,
		}
	})
	l, err := a.Home(context.Background(), true)
	if err != nil || len(l) != 3 || l[0] != (Item{ID: "goodgood001", Title: "First", Channel: "Chan", Duration: 1080}) || l[1] != (Item{ID: "goodgood002", Title: "Large", Channel: "Singer", Duration: 243}) || l[2].Title != "Third" {
		t.Fatalf("%+v %v", l, err)
	}
	n := f.homes
	if l, _ := a.Home(context.Background(), false); len(l) != 3 || f.homes != n {
		t.Error("asked again at once")
	}
	if a.Old(); true {
		if l, _ := a.Home(context.Background(), false); len(l) != 1 || f.homes == n {
			t.Error("yesterday's recommendations", l)
		}
	}
	f.set(func() {
		f.home = []string{homePage("", `{"feedNudgeRenderer":{"title":{"runs":[{"text":"Turn on history"}]}}}`)}
	})
	if _, err := a.Home(context.Background(), true); err == nil || !strings.Contains(err.Error(), "watch history") || !a.SignedIn() {
		t.Error(err)
	}
}

// Scrolling on: the page's next part, then a new page without what is there already, and an end.
func TestHomeGoesOn(t *testing.T) {
	f, a := newTV(t)
	signIn(t, f, a)
	bg := context.Background()
	tiles := func(from, n int) string {
		l := []string{}
		for i := range n {
			l = append(l, vidTile(fmt.Sprintf("video%06d", from+i), "V", "C", timeTag("3:05", "DEFAULT")))
		}
		return shelf(l...)
	}
	const more = `,"continuations":[{"nextContinuationData":{"continuation":"PAGE2"}}]`
	part := func(more, s string) string {
		return `{"continuationContents":{"sectionListContinuation":{"contents":[` + s + `]` + more + `}}}`
	}
	f.set(func() { f.home = []string{homePage(more, tiles(0, 40))} })
	l, err := a.Home(bg, true)
	if err != nil || len(l) != 40 || f.homes != 1 {
		t.Fatal("more than one question for a page nobody has scrolled", len(l), err, f.homes)
	}
	f.set(func() { f.home = []string{part("", tiles(35, 25)), homePage("", tiles(50, 30))} })
	l, end, err := a.More(bg, 40, "video000039")
	if err != nil || end || len(l) != 20 || l[0].ID != "video000040" || f.homes != 2 {
		t.Fatal(len(l), end, err, f.homes)
	}
	if l, _, _ = a.More(bg, 40, "video000039"); len(l) != 20 || f.homes != 2 {
		t.Error("asked again for what is there", len(l), f.homes)
	}
	if l, _, _ = a.More(bg, 40, "another0000"); len(l) != 60 || f.homes != 2 {
		t.Error("another list: all of it", len(l))
	}
	if l, end, err = a.More(bg, 60, "video000059"); err != nil || end || len(l) != 20 || l[0].ID != "video000060" {
		t.Error("a new page goes on below", len(l), end, err)
	}
	f.set(func() { f.home = []string{"502", "502"} })
	if l, end, err = a.More(bg, 80, "video000079"); err == nil || end || len(l) != 0 {
		t.Error("no answer is not the end", len(l), end, err)
	}
	f.set(func() {
		f.home = []string{homePage("", tiles(0, 9)), homePage("", tiles(0, 9)), homePage("", tiles(0, 9))}
	})
	if l, end, err = a.More(bg, 80, "video000079"); err != nil || !end || len(l) != 0 {
		t.Error("the end", len(l), end, err)
	}
	n := f.homes
	if _, end, _ = a.More(bg, 80, "video000079"); !end || f.homes != n {
		t.Error("asked for ever")
	}
	if l, _ = a.Home(bg, false); len(l) != 80 {
		t.Error("Home again: all that was there", len(l))
	}
}

func TestKeyRefusedAndTakenBack(t *testing.T) {
	f, a := newTV(t)
	signIn(t, f, a)
	bg := context.Background()
	f.set(func() { f.home = []string{"401"} })
	if l, err := a.Home(bg, true); err != nil || len(l) != 1 || f.keys != 1 {
		t.Error("a key that ran out:", l, err, f.keys)
	}
	f.set(func() { f.home = []string{"401", "401"} })
	if _, err := a.Home(bg, true); err == nil || !a.SignedIn() || f.homes != 4 {
		t.Error("asked for ever, or signed out:", err, f.homes)
	}
	a.Old()
	f.set(func() { f.refresh = `{"error":"internal_failure"}` })
	if _, err := a.Home(bg, true); err == nil || !a.SignedIn() {
		t.Error("Google's trouble is not the end of the sign-in", err)
	}
	f.set(func() { f.refresh = `{"error":"invalid_grant"}` })
	if _, err := a.Home(bg, true); err == nil || a.SignedIn() || !strings.Contains(a.said()["why"].(string), "Sign in again") {
		t.Error("taken back:", err, a.said())
	}
	if _, err := os.Stat(a.file); err == nil {
		t.Error("the file is still there")
	}
}

func TestSignOut(t *testing.T) {
	f, a := newTV(t)
	signIn(t, f, a)
	slow := make(chan struct{})
	f.set(func() { f.slow = slow })
	late := make(chan error, 1)
	go func() { _, err := a.Home(context.Background(), true); late <- err }()
	until(t, "Home is asked for", 5*time.Second, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.homes == 1 })
	a.SignOut()
	if _, err := os.Stat(a.file); err == nil || a.SignedIn() {
		t.Error("still there")
	}
	close(slow)
	if err := <-late; err == nil || len(a.items) != 0 {
		t.Error("an answer after signing out was kept", err)
	}
	until(t, "Google is told", 5*time.Second, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.revoked == "token=refresh-1" })
	if _, err := a.Home(context.Background(), true); err != errSignedOut {
		t.Error(err)
	}
	// without internet it is gone from the car just the same
	f.set(func() { f.slow = nil })
	signIn(t, f, a)
	f.Close()
	if a.SignOut(); a.SignedIn() || a.in.Refresh != "" {
		t.Error("needs the internet to sign out")
	}
}

// With KK_LIVE set: YouTube's own page and code, up to where a person would approve it.
func TestSignInForReal(t *testing.T) {
	if os.Getenv("KK_LIVE") == "" {
		t.Skip("KK_LIVE not set")
	}
	cfg := defaults()
	cfg.State = t.TempDir()
	a := NewAccount(NewNet("/nonexistent").Client, cfg)
	a.SignIn()
	until(t, "a code of YouTube's", 60*time.Second, func() bool { s := a.said(); return s["state"] == showing || s["why"] != "" })
	time.Sleep(12 * time.Second) // it has asked twice
	m := a.said()
	if m["state"] != showing || m["left"].(int) < 1500 || !strings.HasPrefix(m["qr"].(string), "https://www.google.com/device?user_code=") {
		t.Fatal(m["state"], m["why"], m["left"], m["at"])
	}
	a.Cancel()
}
