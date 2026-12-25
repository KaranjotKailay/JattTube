package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Lounge makes the car a "TV" in the YouTube app of a phone: Settings > Watch on TV > Enter TV code. All
// connections go out from here, so nothing has to reach the car. Protocol as in yt-cast-receiver (MIT).
type Lounge struct {
	cfg *Config
	net *Net
	p   *Player

	getting sync.Mutex // held while a token is fetched
	mu      sync.Mutex
	st      loungeState
	token   string
	sid     string
	gsid    string
	aid     int
	rid     int
	ofs     int
	phones  []string
	linked  bool // the channel is up
	code    string
	codeAt  time.Time
	restart context.CancelFunc
	needed  func() bool
	changed func()
	out     chan []loungeMsg
	lastVid string
}

type loungeState struct {
	Screen string `json:"screen"`
	Secret string `json:"secret"`
	Device string `json:"device"`
}
type loungeMsg struct {
	name string
	args map[string]string
}

func NewLounge(cfg *Config, n *Net, p *Player) *Lounge {
	l := &Lounge{cfg: cfg, net: n, p: p, out: make(chan []loungeMsg, 64), needed: func() bool { return true }, changed: func() {}}
	readJSON(l.file(), &l.st)
	if len(l.st.Device) != 32 {
		l.st = loungeState{Device: token()}
	}
	p.Watch(l.tell)
	return l
}
func (l *Lounge) file() string { return filepath.Join(l.cfg.State, "lounge.json") }

func (l *Lounge) Status() (linked bool, phones []string, code string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Since(l.codeAt) < 5*time.Minute {
		code = l.code
	}
	return l.linked, append([]string{}, l.phones...), code
}

func (l *Lounge) post(ctx context.Context, path string, q, form url.Values) (*http.Response, error) {
	u := l.cfg.Lounge + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	method, body := "GET", io.Reader(nil)
	if form != nil {
		method, body = "POST", strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Origin", "https://www.youtube.com")
	res, err := l.net.Client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		res.Body.Close()
		return nil, statusErr{path, res.StatusCode, strings.Contains(string(b), "screen id secret")}
	}
	return res, nil
}

type statusErr struct {
	what   string
	code   int
	secret bool // it does not take our screen's secret
}

func (e statusErr) Error() string { return fmt.Sprintf("YouTube answered %d to %s", e.code, e.what) }

func (l *Lounge) text(ctx context.Context, path string, q, form url.Values) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res, err := l.post(ctx, path, q, form)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return strings.TrimSpace(string(b)), err
}

// getToken gets a lounge token, once at a time, for our screen (made first when there is none). A screen has a secret,
// which YouTube wants with a TV code and with every bind.
func (l *Lounge) getToken(ctx context.Context) error {
	l.getting.Lock()
	defer l.getting.Unlock()
	l.mu.Lock()
	screen, have := l.st.Screen, l.token != ""
	if l.st.Secret == "" {
		screen = ""
	}
	l.mu.Unlock()
	if have {
		return nil
	}
	if screen == "" {
		s, err := l.text(ctx, "/pairing/generate_screen_id", url.Values{"enable_screen_id_secret_generation": {"true"}}, nil)
		if err != nil {
			return err
		}
		var n struct {
			ID     string `json:"screenId"`
			Secret string `json:"screenIdSecret"`
		}
		if json.Unmarshal([]byte(s), &n) != nil || n.ID == "" || n.Secret == "" || len(s) > 2000 {
			return errors.New("no screen id")
		}
		l.mu.Lock()
		l.st.Screen, l.st.Secret, screen = n.ID, n.Secret, n.ID
		writeJSON(l.file(), l.st)
		l.mu.Unlock()
	}
	s, err := l.text(ctx, "/pairing/get_lounge_token_batch", nil, url.Values{"screen_ids": {screen}})
	if err != nil {
		return err
	}
	var r struct {
		Screens []struct {
			LoungeToken string `json:"loungeToken"`
		} `json:"screens"`
	}
	if json.Unmarshal([]byte(s), &r) != nil || len(r.Screens) == 0 || r.Screens[0].LoungeToken == "" {
		return errors.New("no lounge token")
	}
	l.mu.Lock()
	l.token = r.Screens[0].LoungeToken
	l.mu.Unlock()
	return nil
}

// refused forgets a token that has run out, and a screen whose secret YouTube does not take: phones link the new one.
func (l *Lounge) refused(e statusErr) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.token = ""
	if e.secret {
		l.st.Screen, l.st.Secret, l.code = "", "", ""
	}
}

var digits = regexp.MustCompile(`^[0-9]{12}$`)

// Code asks for a TV code; it is good for five minutes.
func (l *Lounge) Code(ctx context.Context) (string, error) {
	if _, _, c := l.Status(); c != "" {
		return c, nil
	}
	l.mu.Lock()
	have := l.token != ""
	l.mu.Unlock()
	if !have {
		if err := l.getToken(ctx); err != nil {
			return "", err
		}
	}
	l.mu.Lock()
	f := url.Values{"access_type": {"permanent"}, "app": {l.cfg.Name}, "lounge_token": {l.token}, "screen_id": {l.st.Screen},
		"screen_name": {l.cfg.Name}, "device_id": {l.st.Device}, "screenIdSecret": {l.st.Secret}}
	l.mu.Unlock()
	c, err := l.text(ctx, "/pairing/get_pairing_code", url.Values{"ctx": {"pair"}}, f)
	if err != nil {
		var se statusErr
		if errors.As(err, &se) && se.code < 500 {
			l.refused(se) // the next try is with a new token
		}
		return "", err
	}
	c = strings.NewReplacer("-", "", " ", "").Replace(c)
	if !digits.MatchString(c) {
		return "", errors.New("no TV code")
	}
	l.mu.Lock()
	l.code, l.codeAt = c, time.Now()
	l.mu.Unlock()
	return c, nil
}

// Forget drops every linked phone: a new screen that no phone knows.
func (l *Lounge) Forget() {
	l.mu.Lock()
	l.st, l.token, l.code, l.phones = loungeState{Device: token()}, "", "", nil
	writeJSON(l.file(), l.st)
	if l.restart != nil {
		l.restart()
	}
	l.mu.Unlock()
}

func (l *Lounge) common() url.Values {
	const abc = "abcdefghijklmnopqrstuvwxyz0123456789"
	zx := make([]byte, 12)
	for i := range zx {
		zx[i] = abc[rand.Intn(len(abc))]
	}
	info, _ := json.Marshal(map[string]any{"brand": "Generic", "model": "TV", "year": 0, "os": "Linux", "osVersion": "", "chipset": "",
		"clientName": "TVHTML5", "dialAdditionalDataSupportLevel": "unsupported", "mdxDialServerType": "MDX_DIAL_SERVER_TYPE_UNKNOWN"})
	return url.Values{"device": {"LOUNGE_SCREEN"}, "id": {l.st.Device}, "obfuscatedGaiaId": {""}, "name": {l.cfg.Name}, "app": {"lb-v4"},
		"theme": {"cl"}, "capabilities": {"dsp,mic,dpa,ntb"}, "cst": {"m"}, "mdxVersion": {"2"}, "loungeIdToken": {l.token}, "screenIdSecret": {l.st.Secret},
		"VER": {"8"}, "v": {"2"}, "zx": {string(zx)}, "t": {"1"}, "deviceInfo": {string(info)}}
}

func (l *Lounge) Run(ctx context.Context) {
	wait := time.Second
	for ctx.Err() == nil {
		if !l.needed() || !l.net.Online() {
			sleep(ctx, 2*time.Second)
			continue
		}
		sctx, cancel := context.WithCancel(ctx)
		l.mu.Lock()
		l.restart = cancel
		l.mu.Unlock()
		began := time.Now()
		err := l.session(sctx)
		cancel()
		l.mu.Lock()
		was := l.linked
		l.linked, l.phones, l.sid = false, nil, ""
		var se statusErr
		if errors.As(err, &se) && se.code >= 400 && se.code < 500 {
			l.mu.Unlock()
			l.refused(se)
			l.mu.Lock()
		}
		l.mu.Unlock()
		if was {
			l.changed()
		}
		if ctx.Err() != nil {
			return
		}
		if time.Since(began) > time.Minute {
			wait = time.Second
		}
		if err != nil && sctx.Err() == nil {
			log.Printf("phone link: %v", err)
		}
		sleep(ctx, wait)
		wait = min(wait*2, time.Minute)
	}
}
func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}

func (l *Lounge) session(ctx context.Context) error {
	l.mu.Lock()
	have := l.token != ""
	l.mu.Unlock()
	if !have {
		if err := l.getToken(ctx); err != nil {
			return err
		}
	}
	l.mu.Lock()
	l.rid, l.ofs, l.aid, l.sid, l.gsid = 41000+rand.Intn(9000), 0, -1, "", ""
	q := l.common()
	q.Set("RID", strconv.Itoa(l.rid))
	q.Set("CVER", "1")
	l.mu.Unlock()
	ictx, icancel := context.WithTimeout(ctx, 30*time.Second)
	res, err := l.post(ictx, "/bc/bind", q, url.Values{"count": {"0"}})
	if err == nil {
		err = l.read(res.Body)
		res.Body.Close()
	}
	icancel()
	if err != nil {
		return err
	}
	l.mu.Lock()
	ok := l.sid != "" && l.gsid != ""
	l.linked = ok
	l.mu.Unlock()
	if !ok {
		return errors.New("no session")
	}
	log.Printf("phone link: up")
	l.changed()
	for len(l.out) > 0 {
		<-l.out
	}
	sendErr := make(chan error, 1)
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { sendErr <- l.sender(sctx) }()
	fails := 0
	for {
		l.mu.Lock()
		q := l.common()
		q.Set("RID", "rpc")
		q.Set("SID", l.sid)
		q.Set("CI", "0")
		q.Set("AID", strconv.Itoa(l.aid))
		q.Set("gsessionid", l.gsid)
		q.Set("TYPE", "xmlhttp")
		l.mu.Unlock()
		t0 := time.Now()
		rctx, rcancel := context.WithTimeout(sctx, 6*time.Minute)
		res, err := l.poll(rctx, q)
		if err == nil {
			err = l.read(res.Body)
			res.Body.Close()
		}
		rcancel()
		select {
		case e := <-sendErr:
			if e != nil {
				return e
			}
		default:
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !l.needed() {
			return nil
		}
		var se statusErr
		if errors.As(err, &se) {
			return err
		}
		if time.Since(t0) < 5*time.Second {
			if fails++; fails > 5 {
				return fmt.Errorf("the phone link keeps ending: %v", err)
			}
			sleep(ctx, time.Duration(fails)*time.Second)
		} else {
			fails = 0
		}
	}
}

// poll: the long request events come on. Its first byte may take minutes, so not the usual client's limit.
func (l *Lounge) poll(ctx context.Context, q url.Values) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", l.cfg.Lounge+"/bc/bind?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	t := l.net.Client.Transport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = 0
	t.DisableKeepAlives = true
	res, err := (&http.Client{Transport: t}).Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != 200 {
		res.Body.Close()
		return nil, statusErr{"the phone link", res.StatusCode, false}
	}
	return res, nil
}

// read takes messages as they come: a length, then [[number, [name, payload...]], ...], and again.
func (l *Lounge) read(r io.Reader) error {
	d := json.NewDecoder(r)
	for {
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if len(v) == 0 || v[0] != '[' {
			continue // the length
		}
		var list [][]json.RawMessage
		if json.Unmarshal(v, &list) != nil {
			continue
		}
		for _, m := range list {
			var id int
			var body []json.RawMessage
			var name string
			if len(m) < 2 || json.Unmarshal(m[0], &id) != nil || json.Unmarshal(m[1], &body) != nil || len(body) == 0 || json.Unmarshal(body[0], &name) != nil {
				continue
			}
			l.mu.Lock()
			seen := id <= l.aid
			if !seen {
				l.aid = id
			}
			l.mu.Unlock()
			if seen {
				continue
			}
			var arg json.RawMessage
			if len(body) > 1 {
				arg = body[1]
			}
			l.handle(name, arg)
		}
	}
}

func str(m map[string]any, k string) string {
	switch v := m[k].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}
func num(m map[string]any, k string) float64 { f, _ := strconv.ParseFloat(str(m, k), 64); return f }

var videoID = regexp.MustCompile(`^[0-9A-Za-z_-]{11}$`)

func idList(s string) []Item {
	var l []Item
	for _, id := range strings.Split(s, ",") {
		if videoID.MatchString(id) && len(l) < 200 {
			l = append(l, Item{ID: id})
		}
	}
	return l
}

func (l *Lounge) handle(name string, arg json.RawMessage) {
	switch name {
	case "c", "S":
		var s string
		if json.Unmarshal(arg, &s) == nil {
			l.mu.Lock()
			if name == "c" {
				l.sid = s
			} else {
				l.gsid = s
			}
			l.mu.Unlock()
		}
		return
	case "noop":
		return
	}
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(arg))
	d.Decode(&m)
	switch name {
	case "loungeStatus":
		var devs []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		}
		json.Unmarshal([]byte(str(m, "devices")), &devs)
		var phones []string
		for _, d := range devs {
			if d.Type == "REMOTE_CONTROL" {
				n := d.Name
				if n == "" {
					n = "Phone"
				}
				phones = append(phones, n)
			}
		}
		l.mu.Lock()
		grew := len(phones) > len(l.phones)
		l.phones = phones
		if grew {
			l.code = "" // used
		}
		l.mu.Unlock()
		l.changed()
		if grew {
			l.sendNow()
		}
	case "remoteConnected", "remoteDisconnected":
		// loungeStatus follows with the whole list
	case "getNowPlaying":
		l.sendNow()
	case "getPlaylist", "getSubtitlesTrack":
	case "setPlaylist":
		items := idList(str(m, "videoIds"))
		vid := str(m, "videoId")
		idx := int(num(m, "currentIndex"))
		if len(items) == 0 && videoID.MatchString(vid) {
			items, idx = []Item{{ID: vid}}, 0
		}
		if vid != "" && (idx < 0 || idx >= len(items) || items[idx].ID != vid) {
			for i, it := range items {
				if it.ID == vid {
					idx = i
				}
			}
		}
		l.p.SetQueue(items, idx, num(m, "currentTime"), str(m, "listId"), str(m, "ctt"))
	case "updatePlaylist":
		l.p.UpdateQueue(idList(str(m, "videoIds")), str(m, "listId"))
	case "play":
		l.p.Play(true)
	case "pause":
		l.p.Play(false)
	case "seekTo":
		l.p.Seek(num(m, "newTime"))
	case "next":
		l.p.Next()
	case "previous":
		l.p.Prev()
	case "stopVideo":
		l.p.Stop()
	case "getVolume":
		l.tell("volume")
	case "setVolume":
		l.p.SetVolume(int(num(m, "volume")), str(m, "muted") == "true")
	case "setAutoplayMode":
		l.send(loungeMsg{"onAutoplayModeChanged", map[string]string{"autoplayMode": "UNSUPPORTED"}})
	}
}

func (l *Lounge) send(m ...loungeMsg) {
	l.mu.Lock()
	up := l.linked && len(l.phones) > 0
	l.mu.Unlock()
	if !up {
		return
	}
	select {
	case l.out <- m:
	default: // the line is down; the next session starts with the state of then
	}
}

func f1(v float64) string { return strconv.FormatFloat(v, 'f', 3, 64) }

func loungeStateOf(s Snapshot) string {
	switch s.State {
	case Playing:
		return "1"
	case Paused:
		return "2"
	case Loading:
		return "3"
	}
	return "-1"
}

func (l *Lounge) nowPlaying(s Snapshot) []loungeMsg {
	if s.Item == nil {
		return []loungeMsg{{"nowPlaying", map[string]string{}}}
	}
	a := map[string]string{"videoId": s.Item.ID, "currentTime": f1(s.Pos), "duration": f1(s.Duration), "state": loungeStateOf(s), "loadedTime": "0",
		"cpn": "foo", "seekableStartTime": "0", "seekableEndTime": f1(s.Duration), "currentIndex": strconv.Itoa(s.Index)}
	if s.listID != "" {
		a["listId"] = s.listID
	}
	if s.ctt != "" {
		a["ctt"] = s.ctt
	}
	return []loungeMsg{{"nowPlaying", a}, {"onHasPreviousNextChanged", map[string]string{
		"hasPrevious": strconv.FormatBool(s.Index > 0), "hasNext": strconv.FormatBool(s.Index < s.Count-1)}}}
}
func (l *Lounge) sendNow() { l.send(l.nowPlaying(l.p.Snapshot())...); l.tell("volume") }

// tell passes the player's changes on to the phones.
func (l *Lounge) tell(kind string) {
	s := l.p.Snapshot()
	switch kind {
	case "volume":
		l.send(loungeMsg{"onVolumeChanged", map[string]string{"volume": strconv.Itoa(s.Volume), "muted": strconv.FormatBool(s.Muted)}})
	case "state":
		id := ""
		if s.Item != nil {
			id = s.Item.ID
		}
		l.mu.Lock()
		other := id != l.lastVid
		l.lastVid = id
		l.mu.Unlock()
		if other || s.Item == nil {
			l.send(l.nowPlaying(s)...)
		} else {
			l.send(loungeMsg{"onStateChange", map[string]string{"state": loungeStateOf(s), "currentTime": f1(s.Pos), "duration": f1(s.Duration),
				"cpn": "foo", "loadedTime": "0", "seekableStartTime": "0", "seekableEndTime": f1(s.Duration)}})
		}
	}
}

func (l *Lounge) sender(ctx context.Context) error {
	for {
		var ms []loungeMsg
		select {
		case ms = <-l.out:
		case <-ctx.Done():
			return nil
		}
		for more := true; more && len(ms) < 20; {
			select {
			case x := <-l.out:
				ms = append(ms, x...)
			default:
				more = false
			}
		}
		l.mu.Lock()
		l.rid++
		q := l.common()
		q.Set("SID", l.sid)
		q.Set("RID", strconv.Itoa(l.rid))
		q.Set("AID", strconv.Itoa(l.aid))
		q.Set("gsessionid", l.gsid)
		f := url.Values{"count": {strconv.Itoa(len(ms))}, "ofs": {strconv.Itoa(l.ofs)}}
		l.ofs += len(ms)
		l.mu.Unlock()
		for i, m := range ms {
			p := "req" + strconv.Itoa(i) + "_"
			f.Set(p+"_sc", m.name)
			for k, v := range m.args {
				f.Set(p+k, v)
			}
		}
		if _, err := l.text(ctx, "/bc/bind", q, f); err != nil && ctx.Err() == nil {
			log.Printf("phone link: send: %v", err)
			var se statusErr
			if errors.As(err, &se) {
				l.mu.Lock()
				if l.restart != nil {
					l.restart()
				}
				l.mu.Unlock()
				return err
			}
		}
	}
}
