package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeLists answers as YouTube's lists do.
type fakeLists struct {
	*httptest.Server
	mu   sync.Mutex
	asks []map[string]any
	bad  bool
	slow time.Duration // of the second page
}

func newLists(t *testing.T) *fakeLists {
	f := &fakeLists{}
	v := func(i int, more string) string {
		return fmt.Sprintf(`{"videoRenderer":{"videoId":"vid%08d","title":{"runs":[{"text":"Song "},{"text":"%d"}]},"longBylineText":{"runs":[{"text":"Chan"}]}%s}}`, i, i, more)
	}
	page := func(from, n int) string {
		l := []string{}
		for i := from; i < from+n; i++ {
			l = append(l, v(i, `,"lengthText":{"simpleText":"1:02:03"}`))
		}
		return strings.Join(l, ",")
	}
	next := `{"continuationItemRenderer":{"continuationEndpoint":{"continuationCommand":{"token":"TOK"}}}}`
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q map[string]any
		json.NewDecoder(r.Body).Decode(&q)
		f.mu.Lock()
		f.asks = append(f.asks, q)
		bad, slow := f.bad, f.slow
		f.mu.Unlock()
		if bad {
			w.WriteHeader(500)
			return
		}
		rc := `"responseContext":{"visitorData":"VISITOR1"}`
		switch {
		case r.URL.Path == "/next":
			fmt.Fprintf(w, `{%s,"contents":{"twoColumnWatchNextResults":{"playlist":{"playlist":{"contents":[{"playlistPanelVideoRenderer":{"videoId":"mixmixmix01","title":{"simpleText":"Mix"},"lengthText":{"simpleText":"3:05"}}},{"playlistPanelVideoRenderer":{"videoId":"mixmixmix02","title":{"simpleText":"Mix 2"}}}]}}}}}`, rc)
		case q["continuation"] == "TOK":
			time.Sleep(slow)
			fmt.Fprintf(w, `{%s,"onResponseReceivedCommands":[{"appendContinuationItemsAction":{"continuationItems":[{"itemSectionRenderer":{"contents":[%s]}},%s]}}]}`, rc, page(18, 20), next)
		default: // a live one, the same one twice, and a newer kind of entry
			live := v(900, `,"badges":[{"metadataBadgeRenderer":{"style":"BADGE_STYLE_TYPE_LIVE_NOW"}}]`)
			lock := `{"lockupViewModel":{"contentId":"lockuplocku","contentType":"LOCKUP_CONTENT_TYPE_VIDEO","contentImage":{"thumbnailViewModel":{"overlays":[{"x":{"thumbnailBadgeViewModel":{"text":"4:05"}}}]}},"metadata":{"lockupMetadataViewModel":{"title":{"content":"New kind"},"metadata":{"contentMetadataViewModel":{"metadataRows":[{"metadataParts":[{"text":{"content":"LC"}}]}]}}}}}}`
			fmt.Fprintf(w, `{%s,"contents":{"twoColumnSearchResultsRenderer":{"primaryContents":{"sectionListRenderer":{"contents":[{"itemSectionRenderer":{"contents":[%s,%s,%s,%s]}},%s]}}}}}`, rc, page(0, 18), v(3, ""), live, lock, next)
		}
	}))
	t.Cleanup(f.Close)
	return f
}
func (f *fakeLists) n() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.asks) }

func TestQuickSearch(t *testing.T) {
	f := newLists(t)
	y := NewInnertube(http.DefaultClient, f.URL+"/")
	var first []Item
	l, err := y.Search(context.Background(), " song ", func(l []Item) { first = l })
	if err != nil || len(first) != 20 || len(l) != 40 {
		t.Fatal(err, len(first), len(l))
	}
	if a := l[0]; a != (Item{ID: "vid00000000", Title: "Song 0", Channel: "Chan", Duration: 3723}) {
		t.Fatal(a)
	}
	if !l[18].Live || l[0].Live || l[19].ID != "lockuplocku" || l[19].Title != "New kind" || l[19].Channel != "LC" || l[19].Duration != 245 {
		t.Fatal(l[18], l[19])
	}
	n := f.n()
	if l, err = y.Search(context.Background(), "song", nil); err != nil || len(l) != 40 || f.n() != n {
		t.Fatal("asked twice for the same")
	}
	if v := y.Visitor(context.Background(), false); v != "VISITOR1" || f.n() != n {
		t.Fatal(v)
	}
	if m, err := y.Mix(context.Background(), "aaaaaaaaaaa"); err != nil || len(m) != 2 || m[0].ID != "mixmixmix01" || m[0].Duration != 185 {
		t.Fatal(m, err)
	}
	f.bad = true
	if _, err = y.Search(context.Background(), "other", nil); err == nil {
		t.Fatal("no error")
	}
}

func FuzzLists(f *testing.F) {
	f.Add([]byte(`{"a":[{"videoRenderer":{"videoId":1,"title":[]}},{"lockupViewModel":[]}]}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		var v any
		if json.Unmarshal(b, &v) == nil {
			videos(v, nil)
			continuation(v)
		}
	})
}

func TestSearchFallsBack(t *testing.T) { // the quick way does not work, nor does the worker for searches: the other one answers
	r := newRig(t, "http://127.0.0.1:1")
	f := newLists(t)
	r.yt = NewInnertube(http.DefaultClient, f.URL+"/") // 40, one of them live: that one cannot be played
	if l, err := r.search(context.Background(), "x", nil); err != nil || len(l) != 39 || len(playable(l)) != 39 {
		t.Fatal(len(l), err)
	}
	f.bad = true
	if l, err := r.search(context.Background(), "y", nil); err != nil || len(l) != 9 {
		t.Fatal(len(l), err)
	}
	b := filepath.Join(r.dir, "broken.py")
	os.WriteFile(b, []byte("import sys; sys.exit(1)\n"), 0o644)
	r.find.Stop()
	r.find.script = b
	if l, err := r.search(context.Background(), "z", nil); err != nil || len(l) != 9 {
		t.Fatal(len(l), err)
	}
}

func TestNextIsReady(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	r.p.readyIn = 100 * time.Millisecond
	r.p.SetQueue([]Item{{ID: "AAAAAAAAAA1"}, {ID: "brokenvideo"}, {ID: "AAAAAAAAAA3"}}, 0, 0, "", "")
	until(t, "playing", 15*time.Second, func() bool { return r.p.Snapshot().State == Playing })
	time.Sleep(time.Second) // the next one is broken: this one plays on, untouched
	if s := r.p.Snapshot(); s.State != Playing || s.Error != "" || s.Index != 0 {
		t.Fatal(s)
	}
	r.p.Remove(1)
	ready := func(id string) func() bool {
		return func() bool { r.p.mu.Lock(); defer r.p.mu.Unlock(); return r.p.next.id == id && r.p.next.r != nil }
	}
	until(t, "the next is ready", 8*time.Second, ready("AAAAAAAAAA3"))
	r.res.Stop()
	r.res.script = "/nonexistent" // no more lookups: what is ready has to do
	r.p.Next()
	until(t, "it plays without a lookup", 5*time.Second, func() bool { s := r.p.Snapshot(); return s.Index == 1 && s.State == Playing })
}
