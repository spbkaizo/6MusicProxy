// Command 6MusicProxy relays the live edge of the BBC 6 Music HLS stream from memory,
// so several local players share one upstream connection.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/spbkaizo/m3u8"
)

// If this stops working, check https://gist.github.com/bpsib/67089b959e4fa898af69fea59ad74bc3
const defaultSource = "https://as-hls-ww-live.akamaized.net/pool_81827798/live/ww/bbc_6music/bbc_6music.isml/bbc_6music-audio=320000.m3u8"

const (
	userAgent    = "VLC/3.0.8 LibVLC/3.0.8"
	window       = 10 // segments advertised: the newest of upstream's (hours long) list
	grace        = 5  // segments kept after leaving the playlist, for slow clients
	pollInterval = 3 * time.Second
	maxPlaylist  = 4 << 20
	maxSegment   = 4 << 20
	prefix       = "/6MusicProxy/"
)

type segment struct {
	seq  uint64
	data []byte
}

// Relay holds the current playlist and the segments it names.
type Relay struct {
	source *url.URL
	client *http.Client

	mu       sync.RWMutex
	playlist []byte
	segments map[string]segment
}

// NewRelay returns a Relay for the media playlist at source.
func NewRelay(source string) (*Relay, error) {
	u, err := url.Parse(source)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("source URL must be http or https")
	}
	return &Relay{
		source:   u,
		client:   &http.Client{Timeout: 10 * time.Second},
		segments: make(map[string]segment),
	}, nil
}

func (r *Relay) fetch(ctx context.Context, u *url.URL, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d for %s", resp.StatusCode, u)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", u, limit)
	}
	return data, nil
}

// Update reads the upstream playlist once, fetches any new segments in the live
// window and publishes the result. On error the previous playlist stays up.
func (r *Relay) Update(ctx context.Context) error {
	body, err := r.fetch(ctx, r.source, maxPlaylist)
	if err != nil {
		return err
	}
	pl, kind, err := m3u8.DecodeFrom(strings.NewReader(string(body)), false)
	if err != nil {
		return fmt.Errorf("decoding playlist: %w", err)
	}
	media, ok := pl.(*m3u8.MediaPlaylist)
	if !ok || kind != m3u8.MEDIA {
		return errors.New("source is not a media playlist")
	}

	var all []*m3u8.MediaSegment
	for _, s := range media.Segments {
		if s != nil {
			all = append(all, s)
		}
	}
	if len(all) == 0 {
		return errors.New("playlist has no segments")
	}
	first := max(len(all)-window, 0)
	firstSeq := media.SeqNo + uint64(first)

	out, err := m3u8.NewMediaPlaylist(window, window)
	if err != nil {
		return err
	}
	out.SeqNo = firstSeq

	var fetchErr error
	published := 0
	for i, s := range all[first:] {
		u, err := r.source.Parse(s.URI)
		if err != nil {
			fetchErr = err
			break
		}
		name := path.Base(u.Path)

		r.mu.RLock()
		_, held := r.segments[name]
		r.mu.RUnlock()
		if !held {
			data, err := r.fetch(ctx, u, maxSegment)
			if err != nil {
				// Stop here: a gap would break the sequence numbering.
				fetchErr = err
				break
			}
			r.mu.Lock()
			r.segments[name] = segment{seq: firstSeq + uint64(i), data: data}
			r.mu.Unlock()
			log.Printf("TRACK: %s (%d bytes)", name, len(data))
		}
		if err := out.AppendSegment(&m3u8.MediaSegment{Title: "Kaizo HLS Relay", URI: name, Duration: s.Duration}); err != nil {
			return err
		}
		published++
	}
	if published == 0 {
		return fetchErr
	}
	encoded := append([]byte(nil), out.Encode().Bytes()...)

	r.mu.Lock()
	defer r.mu.Unlock()
	r.playlist = encoded
	for name, s := range r.segments {
		// Also drops everything if upstream's numbering restarts lower.
		if s.seq+grace < firstSeq || s.seq >= firstSeq+2*window {
			delete(r.segments, name)
		}
	}
	return fetchErr
}

// Run polls upstream until ctx is cancelled.
func (r *Relay) Run(ctx context.Context) {
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		if err := r.Update(ctx); err != nil {
			log.Printf("ERROR: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ServeHTTP serves index.m3u8 and the held segments.
func (r *Relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name, ok := strings.CutPrefix(req.URL.Path, prefix)
	if !ok {
		http.NotFound(w, req)
		return
	}

	r.mu.RLock()
	playlist := r.playlist
	seg, held := r.segments[name]
	r.mu.RUnlock()

	var data []byte
	switch {
	case name == "index.m3u8":
		if playlist == nil {
			http.Error(w, "stream not ready", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/x-mpegURL")
		w.Header().Set("Cache-Control", "no-cache")
		data = playlist
	case held:
		w.Header().Set("Content-Type", "video/MP2T")
		data = seg.data
	default:
		http.NotFound(w, req)
		return
	}
	if _, err := w.Write(data); err != nil {
		log.Printf("ERROR: writing %s: %v", name, err)
	}
}

func main() {
	listen := flag.String("listen", ":8888", "address to listen on")
	source := flag.String("source", defaultSource, "upstream HLS media playlist URL")
	flag.Parse()
	log.SetFlags(0) // the supervisor (journald, docker) timestamps lines

	relay, err := NewRelay(*source)
	if err != nil {
		log.Fatal(err)
	}
	go relay.Run(context.Background())

	srv := &http.Server{
		Addr:              *listen,
		Handler:           relay,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	log.Printf("listening on %s", *listen)
	log.Fatal(srv.ListenAndServe())
}
