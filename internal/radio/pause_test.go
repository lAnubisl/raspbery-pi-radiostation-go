package radio

import (
	"context"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"
)

type clockRequest struct {
	deadline      time.Time
	proceed, done chan struct{}
}
type controlledClock struct {
	mu    sync.Mutex
	now   time.Time
	waits chan *clockRequest
}

func (c *controlledClock) Now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *controlledClock) set(t time.Time) { c.mu.Lock(); c.now = t; c.mu.Unlock() }
func (c *controlledClock) Wait(ctx context.Context, d time.Time, changed <-chan struct{}) error {
	r := &clockRequest{deadline: d, proceed: make(chan struct{}), done: make(chan struct{})}
	defer close(r.done)
	select {
	case c.waits <- r:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-changed:
		return errAudienceChanged
	case <-r.proceed:
		return nil
	}
}
func nextClockRequest(t *testing.T, c *controlledClock) *clockRequest {
	t.Helper()
	select {
	case r := <-c.waits:
		return r
	case <-time.After(time.Second):
		t.Fatal("generator did not resume")
		return nil
	}
}
func nextFrame(t *testing.T, l *listener) []byte {
	t.Helper()
	select {
	case f := <-l.frames:
		return f
	case <-time.After(time.Second):
		t.Fatal("missing live frame")
		return nil
	}
}
func waitState(t *testing.T, s *Station, state string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for s.Status().State != state {
		if time.Now().After(deadline) {
			t.Fatalf("state: %+v, want %s", s.Status(), state)
		}
		time.Sleep(time.Millisecond)
	}
}
func TestPausePreservesPendingFrameAndTimeline(t *testing.T) {
	dir := t.TempDir()
	path := writeTrack(t, dir, "a.mp3")
	var audio []byte
	for i := 1; i <= 5; i++ {
		f := frame()
		f[416] = byte(i)
		audio = append(audio, f...)
	}
	if err := os.WriteFile(path, audio, 0600); err != nil {
		t.Fatal(err)
	}
	s := NewStation(config(), []string{path}, quiet())
	c := &controlledClock{now: time.Now(), waits: make(chan *clockRequest, 8)}
	s.clock = c
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	waitState(t, s, "paused")
	if s.Status().Track != "" {
		t.Fatal("track started without listeners")
	}
	select {
	case <-c.waits:
		t.Fatal("clock ticking without listeners")
	default:
	}
	l, err := s.subscribe()
	if err != nil {
		t.Fatal(err)
	}
	first := nextClockRequest(t, c)
	c.set(first.deadline)
	close(first.proceed)
	if f := nextFrame(t, l); f[416] != 1 {
		t.Fatal("did not start at first frame")
	}
	pending := nextClockRequest(t, c)
	s.unsubscribe(l, "test disconnect")
	waitState(t, s, "paused")
	select {
	case <-pending.done:
	case <-time.After(time.Second):
		t.Fatal("frame timer not interrupted")
	}
	// A long pause must not consume frame 2 or cause catch-up on reconnect.
	c.set(c.Now().Add(time.Hour))
	l, err = s.subscribe()
	if err != nil {
		t.Fatal(err)
	}
	if f := nextFrame(t, l); f[416] != 1 {
		t.Fatal("resume history changed during pause")
	}
	resume := nextClockRequest(t, c)
	if !resume.deadline.Equal(pending.deadline.Add(time.Hour)) {
		t.Fatalf("pause drift: %v vs %v", resume.deadline, pending.deadline)
	}
	c.set(resume.deadline)
	close(resume.proceed)
	if f := nextFrame(t, l); f[416] != 2 {
		t.Fatal("pending frame lost or replay restarted")
	}
	next := nextClockRequest(t, c)
	other, err := s.subscribe()
	if err != nil {
		t.Fatal(err)
	}
	nextFrame(t, other)
	nextFrame(t, other) // two pre-roll frames
	s.unsubscribe(l, "one of two left")
	if s.Status().State != "streaming" {
		t.Fatal("paused with another listener connected")
	}
	c.set(next.deadline)
	close(next.proceed)
	if f := nextFrame(t, other); f[416] != 3 {
		t.Fatal("remaining listener stopped receiving")
	}
	_ = nextClockRequest(t, c)
	s.unsubscribe(other, "last listener left")
	s.Stop()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected stop interruption")
		}
	case <-time.After(time.Second):
		t.Fatal("stop blocked while paused")
	}
}

func TestIdleReadyAndCancellation(t *testing.T) {
	s := NewStation(config(), []string{"nonexistent.mp3"}, quiet())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	waitState(t, s, "paused")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/health", nil))
	if w.Code != 200 {
		t.Fatal("paused service not ready", w.Code)
	}
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel blocked while paused")
	}
	if s.Status().State != "unavailable" {
		t.Fatal("cancel did not stop service")
	}
}
