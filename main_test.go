package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type upstream struct {
	mu      sync.Mutex
	seq     int
	count   int
	broken  string
	fetched map[string]int
}

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	defer u.mu.Unlock()
	name := strings.TrimPrefix(r.URL.Path, "/live/")
	if name == "a.m3u8" {
		fmt.Fprintf(w, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXT-X-TARGETDURATION:6\n", u.seq)
		for i := u.seq; i < u.seq+u.count; i++ {
			fmt.Fprintf(w, "#EXTINF:6.4,\nseg-%d.ts\n", i)
		}
		return
	}
	if name == u.broken {
		http.Error(w, "no", http.StatusBadGateway)
		return
	}
	u.fetched[name]++
	fmt.Fprint(w, "data:"+name)
}

func setup(t *testing.T) (*upstream, *Relay) {
	t.Helper()
	u := &upstream{seq: 1000, count: 3375, fetched: map[string]int{}}
	s := httptest.NewServer(u)
	t.Cleanup(s.Close)
	r, err := NewRelay(s.URL + "/live/a.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	return u, r
}

func get(r *Relay, p string) (int, string) {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
	return w.Code, w.Body.String()
}

func update(t *testing.T, r *Relay) {
	t.Helper()
	if err := r.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestNotReady(t *testing.T) {
	_, r := setup(t)
	if code, _ := get(r, prefix+"index.m3u8"); code != http.StatusServiceUnavailable {
		t.Fatalf("got %d", code)
	}
}

func TestLiveWindowOnly(t *testing.T) {
	u, r := setup(t)
	update(t, r)
	if len(u.fetched) != window {
		t.Fatalf("fetched %d segments, want %d", len(u.fetched), window)
	}
	_, pl := get(r, prefix+"index.m3u8")
	for _, want := range []string{"#EXT-X-MEDIA-SEQUENCE:4365\n", "seg-4365.ts", "seg-4374.ts"} {
		if !strings.Contains(pl, want) {
			t.Errorf("playlist lacks %q:\n%s", want, pl)
		}
	}
	if code, body := get(r, prefix+"seg-4374.ts"); code != 200 || body != "data:seg-4374.ts" {
		t.Errorf("segment: %d %q", code, body)
	}
	for _, p := range []string{prefix + "seg-1000.ts", prefix + "x/seg-4374.ts", "/seg-4374.ts", prefix} {
		if code, _ := get(r, p); code != http.StatusNotFound {
			t.Errorf("%s: got %d, want 404", p, code)
		}
	}
}

func TestAdvanceFetchesOnceAndEvicts(t *testing.T) {
	u, r := setup(t)
	for range 40 {
		update(t, r)
		update(t, r)
		u.mu.Lock()
		u.seq++
		u.mu.Unlock()
	}
	for name, n := range u.fetched {
		if n != 1 {
			t.Errorf("%s fetched %d times", name, n)
		}
	}
	if len(r.segments) != window+grace {
		t.Errorf("holding %d segments, want %d", len(r.segments), window+grace)
	}
}

func TestFailedSegmentLeavesNoGap(t *testing.T) {
	u, r := setup(t)
	u.broken = "seg-4370.ts"
	if err := r.Update(context.Background()); err == nil {
		t.Fatal("want error")
	}
	_, pl := get(r, prefix+"index.m3u8")
	if !strings.Contains(pl, "seg-4369.ts") || strings.Contains(pl, "seg-4371.ts") {
		t.Errorf("playlist should stop before the failure:\n%s", pl)
	}
}

func TestConcurrentReadWhileUpdating(t *testing.T) {
	u, r := setup(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 50 {
			get(r, prefix+"index.m3u8")
			get(r, prefix+"seg-4374.ts")
		}
	}()
	for range 20 {
		update(t, r)
		u.mu.Lock()
		u.seq++
		u.mu.Unlock()
	}
	<-done
}
