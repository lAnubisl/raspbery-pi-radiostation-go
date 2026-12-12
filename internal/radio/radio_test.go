package radio

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"radio/internal/mp3"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
func config() Config      { return Config{Mode: "sequential", MaxListeners: 5, WriteTimeout: time.Second} }
func frame() []byte       { b := make([]byte, 417); copy(b, []byte{255, 251, 144, 0}); return b }
func writeTrack(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, frame(), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}
func TestConfig(t *testing.T) {
	base := map[string]string{"RADIO_MUSIC_DIR": "music"}
	get := func(k string) string { return base[k] }
	c, err := LoadConfig(get)
	if err != nil || c.MaxListeners != 5 || c.WriteTimeout != 5*time.Second || c.ListenAddr != ":8000" {
		t.Fatalf("%+v %v", c, err)
	}
	for k, v := range map[string]string{"RADIO_MUSIC_DIR": "", "RADIO_PLAYLIST_MODE": "random", "RADIO_LOG_LEVEL": "trace", "RADIO_MAX_LISTENERS": "0", "RADIO_WRITE_TIMEOUT": "-1s", "RADIO_LISTEN_ADDR": ":99999"} {
		old := base[k]
		base[k] = v
		if _, err := LoadConfig(get); err == nil {
			t.Errorf("accepted %s=%s", k, v)
		}
		base[k] = old
	}
}
func TestScan(t *testing.T) {
	dir := t.TempDir()
	writeTrack(t, dir, "b.mp3")
	writeTrack(t, dir, "a.MP3")
	os.WriteFile(filepath.Join(dir, "bad.mp3"), []byte("bad"), 0600)
	os.Mkdir(filepath.Join(dir, "nested"), 0700)
	writeTrack(t, filepath.Join(dir, "nested"), "c.mp3")
	paths, err := Scan(context.Background(), dir, quiet())
	if err != nil || len(paths) != 2 || filepath.Base(paths[0]) != "a.MP3" {
		t.Fatalf("%v %v", paths, err)
	}
	if _, err := Scan(context.Background(), t.TempDir(), quiet()); err == nil {
		t.Fatal("accepted empty library")
	}
}
func TestPlaylist(t *testing.T) {
	for _, mode := range []string{"sequential", "shuffle"} {
		p := NewPlaylist([]string{"c", "a", "b"}, mode, rand.New(rand.NewSource(42)))
		last := ""
		for cycle := 0; cycle < 100; cycle++ {
			seen := map[string]bool{}
			for i := 0; i < 3; i++ {
				v, err := p.Next()
				if err != nil || seen[v] || (mode == "shuffle" && i == 0 && v == last) {
					t.Fatalf("%s cycle %d: %s", mode, cycle, v)
				}
				if mode == "sequential" && v != []string{"a", "b", "c"}[i] {
					t.Fatal("unstable sort")
				}
				seen[v] = true
				last = v
			}
		}
		p.Remove("a")
		for i := 0; i < 20; i++ {
			v, _ := p.Next()
			if v == "a" {
				t.Fatal("removed file replayed")
			}
		}
		p.Remove("b")
		for i := 0; i < 4; i++ {
			if v, _ := p.Next(); v != "c" {
				t.Fatal(v)
			}
		}
		p.Remove("c")
		if _, err := p.Next(); err == nil {
			t.Fatal("empty playlist")
		}
	}
}
func TestTimeline(t *testing.T) {
	start := time.Now()
	timeline := Timeline{deadline: start}
	// A day of audio, without sleeping; this also catches duration multiplication overflow.
	const n = 3307500
	for i := 0; i < n; i++ {
		timeline.Advance()
	}
	want := time.Duration(int64(n)*mp3.Samples/mp3.SampleRate) * time.Second
	if timeline.deadline.Sub(start) != want {
		t.Fatalf("drift: got %v want %v", timeline.deadline.Sub(start), want)
	}
}

type fakeClock struct {
	now       time.Time
	deadlines []time.Time
	cancel    context.CancelFunc
	after     func(int)
}

func (c *fakeClock) Now() time.Time { return c.now }
func (c *fakeClock) Wait(ctx context.Context, d time.Time, changed <-chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.deadlines = append(c.deadlines, d)
	c.now = d.Add(3 * time.Millisecond)
	if c.after != nil {
		c.after(len(c.deadlines))
	}
	if len(c.deadlines) == 100 {
		c.cancel()
	}
	return ctx.Err()
}
func TestGeneratorSharedClockAndTracks(t *testing.T) {
	dir := t.TempDir()
	paths := []string{writeTrack(t, dir, "a.mp3"), writeTrack(t, dir, "b.mp3")}
	s := NewStation(config(), paths, quiet())
	s.broadcast(frame())
	anchor, _ := s.subscribe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &fakeClock{now: time.Now(), cancel: cancel}
	s.clock = c
	var first, second *listener
	c.after = func(n int) {
		for len(anchor.frames) > 0 {
			<-anchor.frames
		}
		if n == 2 {
			first, _ = s.subscribe()
		}
		if n == 20 {
			second, _ = s.subscribe()
		}
		if n > 20 {
			select {
			case a := <-first.frames:
				_ = a
			default:
			}
			select {
			case b := <-second.frames:
				_ = b
			default:
			}
		}
	}
	if err := s.Run(ctx); err != context.Canceled {
		t.Fatal(err)
	}
	for i, d := range c.deadlines {
		want := c.deadlines[0].Add(time.Duration(int64(i) * mp3.Samples * int64(time.Second) / mp3.SampleRate))
		if !d.Equal(want) {
			t.Fatalf("write jitter drift at %d", i)
		}
	}
	if first == nil || second == nil {
		t.Fatal("listeners not connected mid-broadcast")
	}
	if s.Status().State != "unavailable" {
		t.Fatal("not stopped")
	}
}
func TestRuntimeExclusion(t *testing.T) {
	dir := t.TempDir()
	bad := writeTrack(t, dir, "a.mp3")
	good := writeTrack(t, dir, "b.mp3")
	os.WriteFile(bad, []byte("broken"), 0600)
	s := NewStation(config(), []string{bad, good}, quiet())
	s.broadcast(frame())
	anchor, _ := s.subscribe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &fakeClock{now: time.Now(), cancel: cancel}
	s.clock = c
	c.after = func(n int) {
		for len(anchor.frames) > 0 {
			<-anchor.frames
		}
		if n == 3 {
			if err := os.WriteFile(good, []byte("broken"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.Run(ctx); err == nil || err == context.Canceled {
		t.Fatalf("expected exhaustion: %v", err)
	}
	if s.Status().Tracks != 0 {
		t.Fatal("failed to remove files")
	}
}
func TestQueueIsolationAndPreRoll(t *testing.T) {
	s := NewStation(config(), []string{"a"}, quiet())
	for i := 0; i < 30; i++ {
		b := frame()
		b[416] = byte(i)
		s.broadcast(b)
	}
	slow, _ := s.subscribe()
	fast, _ := s.subscribe()
	if len(slow.frames) != preRollFrames {
		t.Fatal("missing preroll")
	}
	if b := <-slow.frames; b[416] != 10 {
		t.Fatal("wrong history")
	}
	for i := 0; i < 100; i++ {
		s.broadcast(frame())
		for len(fast.frames) > 0 {
			<-fast.frames
		}
	}
	select {
	case <-slow.done:
	default:
		t.Fatal("slow listener not evicted")
	}
	select {
	case <-fast.done:
		t.Fatal("fast listener evicted")
	default:
	}
	if len(slow.frames) != 0 {
		t.Fatal("queue not released")
	}
	if time.Duration(listenerFrames+1)*time.Second*mp3.Samples/mp3.SampleRate > 2*time.Second {
		t.Fatal("queue budget exceeded")
	}
	s.Stop()
}

func TestLateJoinGetsSharedFrames(t *testing.T) {
	s := NewStation(config(), []string{"a"}, quiet())
	defer s.Stop()
	s.broadcast(frame())
	first, _ := s.subscribe()
	for i := 0; i < 30; i++ {
		b := frame()
		b[416] = byte(i)
		s.broadcast(b)
		for len(first.frames) > 0 {
			<-first.frames
		}
	}
	second, _ := s.subscribe()
	// Late subscriber's only backlog is bounded pre-roll, followed by common live frames.
	if len(second.frames) != preRollFrames {
		t.Fatal("late join did not use bounded history")
	}
	for len(second.frames) > 0 {
		<-second.frames
	}
	for i := 0; i < 10; i++ {
		b := frame()
		b[416] = byte(100 + i)
		s.broadcast(b)
		a := <-first.frames
		c := <-second.frames
		if !bytes.Equal(a, c) || a[416] != byte(100+i) {
			t.Fatal("listeners received different live positions")
		}
	}
}
func TestHTTP(t *testing.T) {
	c := config()
	c.MaxListeners = 1
	s := NewStation(c, []string{"a"}, quiet())
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	defer s.Stop()
	resp, err := http.Get(server.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 503 {
		t.Fatal(resp.StatusCode)
	}
	resp.Body.Close()
	s.broadcast(frame())
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", server.URL+"/radio.mp3", nil)
	req.Header.Set("Range", "bytes=0-10")
	req.Header.Set("Icy-MetaData", "1")
	stream, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	if stream.StatusCode != 200 || stream.Header.Get("Content-Type") != "audio/mpeg" || stream.Header.Get("Cache-Control") != "no-store" || stream.ContentLength != -1 || stream.Header.Get("Content-Encoding") != "" || stream.Header.Get("icy-metaint") != "" {
		t.Fatalf("headers: %v", stream.Header)
	}
	b := make([]byte, 417)
	if _, err := io.ReadFull(stream.Body, b); err != nil || !bytes.Equal(b, frame()) {
		t.Fatal("audio corrupt", err)
	}
	for path, code := range map[string]int{"/radio.mp3": 503, "/health": 200, "/status": 200, "/unknown": 404} {
		r, e := http.Get(server.URL + path)
		if e != nil {
			t.Fatal(e)
		}
		if r.StatusCode != code {
			t.Errorf("%s: %d", path, r.StatusCode)
		}
		if path == "/status" {
			var st Status
			json.NewDecoder(r.Body).Decode(&st)
			if st.Listeners != 1 || st.Tracks != 1 || st.State != "streaming" {
				t.Fatal(st)
			}
		}
		r.Body.Close()
	}
	r, e := http.Post(server.URL+"/health", "text/plain", nil)
	if e != nil {
		t.Fatal(e)
	}
	if r.StatusCode != 405 || r.Header.Get("Allow") != "GET" {
		t.Fatal(r.StatusCode)
	}
	r.Body.Close()
	cancel()
	deadline := time.Now().Add(time.Second)
	for s.Status().Listeners != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if s.Status().Listeners != 0 {
		t.Fatal("request cancellation leaked listener")
	}
}

// A blocked writer models a socket which stops accepting bytes. Deadlines and
// station stop must wake it; normal subscribers keep receiving broadcast frames.
type blockedWriter struct {
	mu       sync.Mutex
	header   http.Header
	wake     chan struct{}
	entered  chan struct{}
	once     sync.Once
	deadline time.Time
}

func (w *blockedWriter) Header() http.Header { return w.header }
func (w *blockedWriter) WriteHeader(int)     {}
func (w *blockedWriter) FlushError() error   { return nil }
func (w *blockedWriter) SetWriteDeadline(d time.Time) error {
	w.mu.Lock()
	w.deadline = d
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
	return nil
}
func (w *blockedWriter) Write(b []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	for {
		w.mu.Lock()
		d := w.deadline
		w.mu.Unlock()
		timer := time.NewTimer(time.Until(d))
		select {
		case <-timer.C:
			return 0, os.ErrDeadlineExceeded
		case <-w.wake:
			timer.Stop()
		}
	}
}
func TestBlockedWriteTimeoutAndStop(t *testing.T) {
	for _, mode := range []string{"timeout", "shutdown", "overflow"} {
		t.Run(mode, func(t *testing.T) {
			c := config()
			c.WriteTimeout = 40 * time.Millisecond
			if mode != "timeout" {
				c.WriteTimeout = time.Hour
			}
			s := NewStation(c, []string{"a"}, quiet())
			s.broadcast(frame())
			defer s.Stop()
			w := &blockedWriter{header: make(http.Header), wake: make(chan struct{}, 1), entered: make(chan struct{})}
			done := make(chan struct{})
			go func() { s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/radio.mp3", nil)); close(done) }()
			<-w.entered
			fast, _ := s.subscribe()
			s.broadcast(frame())
			if len(fast.frames) == 0 {
				t.Fatal("normal listener stalled")
			}
			if mode == "shutdown" {
				s.Stop()
			}
			if mode == "overflow" {
				for i := 0; i < listenerFrames+2; i++ {
					s.broadcast(frame())
					for len(fast.frames) > 0 {
						<-fast.frames
					}
				}
			}
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("blocked writer leaked")
			}
			if mode != "shutdown" && s.Status().Listeners != 1 {
				t.Fatal("normal listener disconnected")
			}
		})
	}
}
