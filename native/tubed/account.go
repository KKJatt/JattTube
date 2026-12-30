package main

// Signing in to YouTube, for one thing: the videos YouTube recommends to this person, on the Home page. It is the way of
// a television (RFC 8628): YouTube gives a code, a person approves it on a phone, and this player, asking every few
// seconds meanwhile, gets a key. The key stays in one file on the car. It goes to YouTube and Google only: never to the
// app, the log or yt-dlp, and searches and videos stay anonymous.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	tvVersion = "7.20260707.07.00" // of YouTube's own TV app; yt-dlp keeps the same one up to date
	tvAgent   = "Mozilla/5.0 (ChromiumStylePlatform) Cobalt/25.lts.30.1034943-gold (unlike Gecko), Unknown_TV_Unknown_0/Unknown (Unknown, Unknown)"
	tvScope   = "http://gdata.youtube.com https://www.googleapis.com/auth/youtube-paid-content"
	tvGrant   = "http://oauth.net/grant_type/device/1.0"

	homeKeeps = 30 * time.Minute // recommendations this old are asked for anew
	homeMost  = 1000
	homeMore  = 14 // so many at least, each time
	homeGood  = 35 // with fewer YouTube is asked for more, twice at most; the rest once somebody scrolls there (More)
)

// tvApp is what YouTube's TV page calls itself towards Google. It is read from that page when it is needed.
type tvApp struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
}

// login is all that is kept on the car. A key belongs to the app it was given to.
type login struct {
	Refresh string `json:"refresh"`
	App     tvApp  `json:"app"`
}

// The states as the app knows them.
const (
	signedOut = "out"
	asking    = "asking" // for a code
	showing   = "code"   // it waits for the phone
	signedIn  = "in"
)

type Account struct {
	hc, page     *http.Client // page follows redirects; nothing secret goes that way
	file         string
	web          string // https://www.youtube.com/
	lists        string // …/youtubei/v1/
	revoke       string
	changed      func()
	second       time.Duration // the tests' is shorter
	mu           sync.Mutex
	state        string
	why          string // the last sign-in ended for this
	code, at, qr string
	until        time.Time
	gen          int // of the sign-in; what an older one still finds out is nobody's business
	stop         context.CancelFunc
	in           login
	key          string // good for an hour
	keyEnd       time.Time
	items        []Item
	itemsAt      time.Time
	next         string // how to ask for the ones after them
	over         bool   // there are none

	keyMu, homeMu sync.Mutex // one question at a time
}

func NewAccount(hc *http.Client, cfg *Config) *Account {
	direct := *hc
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	a := &Account{hc: &direct, page: hc, file: filepath.Join(cfg.State, "account.json"), web: cfg.Web, lists: cfg.Lists, revoke: cfg.Revoke,
		changed: func() {}, second: time.Second, state: signedOut}
	if readJSON(a.file, &a.in); a.in.Refresh != "" && a.in.App.ID != "" {
		a.state = signedIn
	}
	return a
}

// said is what the app is told. The code is meant to be seen; nothing else here is a secret.
func (a *Account) said() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := map[string]any{"ev": "account", "state": a.state, "why": a.why}
	if a.state == showing {
		m["code"], m["at"], m["qr"], m["left"] = a.code, a.at, a.qr, int(max(0, time.Until(a.until)).Seconds())
	}
	return m
}

func (a *Account) SignedIn() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.state == signedIn }

/* ---------------- asking ---------------- */

// ask sends a question with nothing in the address that could end up in a log. An answer that is no JSON is an error.
func (a *Account) ask(ctx context.Context, u, key string, q any) (int, map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	b, _ := json.Marshal(q)
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(b))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", tvAgent)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := a.hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	b, err = io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return res.StatusCode, nil, err
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return res.StatusCode, nil, fmt.Errorf("YouTube answered %d", res.StatusCode)
	}
	return res.StatusCode, m, nil
}

var (
	appIn    = regexp.MustCompile(`clientId"?\s*:\s*"([\w.-]+\.apps\.googleusercontent\.com)"\s*,\s*"?[\w$]+"?\s*:\s*"([\w-]+)"`)
	scriptIn = regexp.MustCompile(`<script[^>]+src="(/s/[^"]+)"`)
)

// apps are the names on YouTube's TV page, in its order: in the page itself, else in its scripts.
func (a *Account) apps(ctx context.Context) ([]tvApp, error) {
	get := func(u string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", tvAgent)
		res, err := a.page.Do(req)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return "", fmt.Errorf("YouTube answered %d", res.StatusCode)
		}
		b, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
		return string(b), err
	}
	read := func(s string) (l []tvApp) {
		for _, m := range appIn.FindAllStringSubmatch(s, 4) {
			if x := (tvApp{m[1], m[2]}); !slices.Contains(l, x) {
				l = append(l, x)
			}
		}
		return
	}
	s, err := get(a.web + "tv")
	if err != nil {
		return nil, err
	}
	l := read(s)
	for _, m := range scriptIn.FindAllStringSubmatch(s, 4) {
		if len(l) > 0 {
			break
		}
		if s, err = get(a.web + strings.ReplaceAll(m[1], "&amp;", "&")[1:]); err != nil {
			return nil, err
		}
		l = read(s)
	}
	if len(l) == 0 {
		return nil, errors.New("YouTube changed its sign-in. JattTube needs an update for it")
	}
	return l, nil
}

/* ---------------- signing in and out ---------------- */

// SignIn asks for a code, or for a new one in place of the one that shows.
func (a *Account) SignIn() {
	a.mu.Lock()
	if a.state == signedIn || a.state == asking {
		a.mu.Unlock()
		return
	}
	ctx, gen := a.begin()
	a.state, a.why = asking, ""
	a.mu.Unlock()
	a.changed()
	go func() {
		why := a.signIn(ctx, gen)
		a.mu.Lock()
		over := a.gen == gen && a.state != signedIn
		if over {
			a.begin()
			a.state, a.why = signedOut, why
		}
		a.mu.Unlock()
		if over {
			a.changed()
		}
	}()
}

// begin ends the sign-in that runs. a.mu is held.
func (a *Account) begin() (context.Context, int) {
	if a.stop != nil {
		a.stop()
	}
	ctx, stop := context.WithCancel(context.Background())
	a.stop = stop
	a.gen++
	a.code, a.at, a.qr = "", "", ""
	return ctx, a.gen
}

// Cancel: the person does not want to sign in after all.
func (a *Account) Cancel() {
	a.mu.Lock()
	was := a.state
	if was == asking || was == showing {
		a.begin()
		a.state, a.why = signedOut, ""
	}
	a.mu.Unlock()
	if was == asking || was == showing {
		a.changed()
	}
}

// qrAddress opens Google's page with the code filled in. Where it is not, the code is on the car's screen as well.
func qrAddress(at, code string) string {
	u, err := url.Parse(at)
	if err != nil || u.Scheme != "https" || u.RawQuery != "" || !regexp.MustCompile(`^(www\.)?(google|youtube)\.com$`).MatchString(u.Host) {
		return at
	}
	u.RawQuery = url.Values{"user_code": {code}}.Encode()
	return u.String()
}

// signIn goes the whole way and returns why it ended, "" after a success.
func (a *Account) signIn(ctx context.Context, gen int) string {
	apps, err := a.apps(ctx)
	if err != nil {
		log.Printf("sign-in: %v", err)
		return plain(err)
	}
	var app tvApp
	var m map[string]any
	for _, app = range apps { // the page has more than one; only a television's may do this
		id := make([]byte, 16)
		rand.Read(id)
		if _, m, err = a.ask(ctx, a.web+"o/oauth2/device/code", "", map[string]string{"client_id": app.ID, "scope": tvScope, "device_id": hex.EncodeToString(id), "device_model": "ytlr::"}); err != nil {
			log.Printf("sign-in: %v", err)
			return plain(err)
		}
		if text(m, "device_code") != "" {
			break
		}
	}
	device, code, at := text(m, "device_code"), text(m, "user_code"), text(m, "verification_url")
	if device == "" || code == "" {
		log.Printf("sign-in: no code: %s", text(m, "error"))
		return "YouTube gave no code. Try again later."
	}
	if at == "" {
		at = "https://www.google.com/device"
	}
	number := func(k string, or float64) time.Duration {
		n, _ := m[k].(float64)
		if n <= 0 {
			n = or
		}
		return time.Duration(n * float64(a.second))
	}
	wait, end := number("interval", 5), time.Now().Add(number("expires_in", 1800)) // (not by the car's clock, which may jump)
	a.mu.Lock()
	if a.gen != gen {
		a.mu.Unlock()
		return ""
	}
	a.state, a.code, a.at, a.qr, a.until = showing, code, at, qrAddress(at, code), end
	a.mu.Unlock()
	a.changed()
	for {
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(wait):
		}
		if time.Now().After(end) {
			return "The code ran out."
		}
		_, m, err := a.ask(ctx, a.web+"o/oauth2/token", "", map[string]string{"client_id": app.ID, "client_secret": app.Secret, "code": device, "grant_type": tvGrant})
		if err != nil {
			continue // the internet was away: the code is good for half an hour
		}
		switch e := text(m, "error"); e {
		case "":
			in := login{text(m, "refresh_token"), app}
			if in.Refresh == "" {
				continue
			}
			a.mu.Lock()
			if a.gen != gen {
				a.mu.Unlock()
				return ""
			}
			a.begin()
			a.state, a.in = signedIn, in
			a.setKey(m)
			if err := keepLogin(a.file, in); err != nil {
				log.Printf("sign-in: not kept: %v", err)
			}
			a.mu.Unlock()
			log.Print("signed in to YouTube")
			a.changed()
			return ""
		case "authorization_pending", "internal_failure", "temporarily_unavailable", "server_error":
		case "slow_down":
			wait += 5 * a.second
		case "access_denied":
			return "It was refused on the phone."
		case "expired_token":
			return "The code ran out."
		default:
			log.Printf("sign-in: %s", e)
			return "YouTube did not accept it. Try again."
		}
	}
}

// keepLogin writes the file for this program's user alone, and to the disk at once: the car may lose power.
func keepLogin(file string, in login) error {
	b, _ := json.Marshal(in)
	tmp := file + ".tmp"
	os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(tmp, file)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// setKey takes the key of an answer. a.mu is held.
func (a *Account) setKey(m map[string]any) {
	n, _ := m["expires_in"].(float64)
	a.key, a.keyEnd = text(m, "access_token"), time.Now().Add(time.Duration(n)*time.Second-5*time.Minute)
}

// SignOut forgets everything here at once, then asks Google to forget it as well.
func (a *Account) SignOut() { a.leave("") }

func (a *Account) leave(why string) {
	a.mu.Lock()
	old := a.in.Refresh
	a.begin()
	a.state, a.why = signedOut, why
	a.in, a.key, a.items = login{}, "", nil
	if err := os.Remove(a.file); err != nil && !os.IsNotExist(err) {
		log.Printf("sign-out: %v", err)
	}
	a.mu.Unlock()
	a.changed()
	if old == "" {
		return
	}
	log.Print("signed out of YouTube")
	go func() {
		for i := range 3 {
			time.Sleep(time.Duration(i*20) * a.second)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			req, err := http.NewRequestWithContext(ctx, "POST", a.revoke, strings.NewReader(url.Values{"token": {old}}.Encode()))
			if err == nil {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				var res *http.Response
				if res, err = a.hc.Do(req); err == nil {
					if res.Body.Close(); res.StatusCode >= 500 {
						err = errors.New("later")
					}
				}
			}
			if cancel(); err == nil {
				return
			}
		}
	}()
}

/* ---------------- Home ---------------- */

var errSignedOut = errors.New("Not signed in")

// access is a key that works, a new one when the last one is old or was refused (bad).
func (a *Account) access(ctx context.Context, bad string) (string, error) {
	a.keyMu.Lock()
	defer a.keyMu.Unlock()
	a.mu.Lock()
	in, key, good := a.in, a.key, time.Now().Before(a.keyEnd)
	a.mu.Unlock()
	if in.Refresh == "" {
		return "", errSignedOut
	}
	if key != "" && good && key != bad {
		return key, nil
	}
	code, m, err := a.ask(ctx, a.web+"o/oauth2/token", "", map[string]string{"client_id": in.App.ID, "client_secret": in.App.Secret, "refresh_token": in.Refresh, "grant_type": "refresh_token"})
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	if a.in != in {
		a.mu.Unlock()
		return "", errSignedOut
	}
	switch e := text(m, "error"); {
	case e == "invalid_grant", e == "invalid_client", e == "unauthorized_client": // taken back by its owner, or by Google
		a.mu.Unlock()
		log.Printf("the sign-in has ended: %s", e)
		a.leave("Google ended the sign-in. Sign in again.")
		return "", errSignedOut
	case text(m, "access_token") == "":
		a.mu.Unlock()
		log.Printf("no key: %d %s", code, e)
		return "", errors.New("YouTube did not answer the sign-in. Try again later")
	}
	a.setKey(m)
	if r := text(m, "refresh_token"); r != "" && r != in.Refresh {
		a.in.Refresh = r
		if err := keepLogin(a.file, a.in); err != nil {
			log.Printf("sign-in: not kept: %v", err)
		}
	}
	key = a.key
	a.mu.Unlock()
	return key, nil
}

// Home is what YouTube recommends: from the last half hour, unless fresh ones are wanted.
func (a *Account) Home(ctx context.Context, fresh bool) ([]Item, error) {
	a.homeMu.Lock()
	defer a.homeMu.Unlock()
	a.mu.Lock()
	in, had, gen := a.in, a.items, a.gen
	recent := time.Since(a.itemsAt) < homeKeeps
	a.mu.Unlock()
	if in.Refresh == "" {
		return nil, errSignedOut
	}
	if len(had) > 0 && recent && !fresh {
		return had, nil
	}
	m, err := a.browse(ctx, map[string]any{"browseId": "FEwhat_to_watch"})
	if err != nil {
		return nil, err
	}
	l := watchable(videos(m, nil))
	if len(l) == 0 {
		log.Printf("Home without videos: %s", kinds(m)) // YouTube's names for the parts of a page, nothing personal
		return nil, errors.New("YouTube recommends nothing for this account. Its watch history may be turned off")
	}
	tok := tvMore(m)
	for range 2 {
		if tok == "" || len(l) >= homeGood {
			break
		}
		if m, err = a.browse(ctx, map[string]any{"continuation": tok}); err != nil {
			break // what is there is enough
		}
		l, tok = watchable(videos(m, l)), tvMore(m)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gen != gen { // somebody else's by now
		return nil, errSignedOut
	}
	a.items, a.itemsAt, a.next, a.over = l, time.Now(), tok, false
	return l, nil
}

// More is what comes after the first n videos, the last of which is last. Where YouTube's page ends a new one is asked
// for, and what it has that was not there yet goes on below; end: nothing is left.
func (a *Account) More(ctx context.Context, n int, last string) (l []Item, end bool, err error) {
	a.homeMu.Lock()
	defer a.homeMu.Unlock()
	a.mu.Lock()
	had, tok, over, gen := a.items, a.next, a.over, a.gen
	a.mu.Unlock()
	if n < 1 || n > len(had) || had[n-1].ID != last { // another list by now: the app leaves out what it has
		n = 0
	}
	if len(had) == 0 {
		return nil, false, errors.New("No recommendations yet")
	}
	if n < len(had) || over {
		return had[n:], over, nil
	}
	all := had
	for i := 0; i < 3 && len(all) < len(had)+homeMore; i++ {
		q := map[string]any{"continuation": tok}
		if tok == "" {
			q = map[string]any{"browseId": "FEwhat_to_watch"}
		}
		m, e := a.browse(ctx, q)
		if e != nil {
			err, tok = e, "" // perhaps too old to be asked for: the next time from the start
			break
		}
		all, tok = watchable(videos(m, all)), tvMore(m)
	}
	over = err == nil && len(all) == len(had) || len(all) >= homeMost
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gen != gen {
		return nil, false, errSignedOut
	}
	a.items, a.next, a.over = all, tok, over
	if len(all) > n {
		err = nil
	}
	return all[n:], over, err
}

// Old: the unit has slept, which the times above do not know.
func (a *Account) Old() {
	a.mu.Lock()
	a.itemsAt, a.keyEnd = time.Time{}, time.Time{}
	a.mu.Unlock()
}

func (a *Account) browse(ctx context.Context, q map[string]any) (map[string]any, error) {
	q["context"] = map[string]any{"client": map[string]any{"clientName": "TVHTML5", "clientVersion": tvVersion, "hl": "en"}}
	bad := ""
	for {
		key, err := a.access(ctx, bad)
		if err != nil {
			return nil, err
		}
		code, m, err := a.ask(ctx, a.lists+"browse?prettyPrint=false", key, q)
		switch {
		case err != nil:
			return nil, err
		case code == 401 && bad == "":
			bad = key
		case code != 200:
			log.Printf("Home: %d %s", code, text(m, "error", "status"))
			return nil, fmt.Errorf("YouTube did not send the recommendations (%d). Try again later", code)
		default:
			return m, nil
		}
	}
}

// watchable leaves out what this player cannot play, and entries without a length when others have one: those are
// something else than a video.
func watchable(l []Item) []Item {
	timed := slices.ContainsFunc(l, func(i Item) bool { return i.Duration > 0 })
	return slices.DeleteFunc(playable(l), func(i Item) bool { return timed && i.Duration == 0 })
}

// tvMore finds how to ask for the shelves after these.
func tvMore(v any) (tok string) {
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			if tok = tvMore(e); tok != "" {
				return
			}
		}
	case map[string]any:
		for _, k := range []string{"sectionListRenderer", "sectionListContinuation"} {
			if s, ok := x[k]; ok {
				return text(s, "continuations", "0", "nextContinuationData", "continuation")
			}
		}
		for _, e := range x {
			if tok = tvMore(e); tok != "" {
				return
			}
		}
	}
	return
}

// kinds lists the parts an answer is made of.
func kinds(v any) string {
	have := map[string]bool{}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for k, e := range x {
				if strings.HasSuffix(k, "Renderer") || strings.HasSuffix(k, "ViewModel") {
					have[k] = true
				}
				walk(e)
			}
		}
	}
	walk(v)
	l := []string{}
	for k := range have {
		l = append(l, k)
	}
	slices.Sort(l)
	return strings.Join(l[:min(len(l), 25)], " ")
}
