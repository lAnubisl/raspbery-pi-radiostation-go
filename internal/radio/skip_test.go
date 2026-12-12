package radio

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func waitTrack(t *testing.T, s *Station, name string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for s.Status().Track != name {
		if time.Now().After(deadline) {
			t.Fatalf("track: %+v, want %s", s.Status(), name)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSkipStreamingAndPausedPreservesConnection(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for _, name := range []string{"a.mp3", "b.mp3"} {
		path := filepath.Join(dir, name)
		var audio []byte
		for i := 0; i < 10; i++ {
			audio = append(audio, frame()...)
		}
		if err := os.WriteFile(path, audio, 0600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	cfg := config()
	cfg.MusicDir = dir
	s := NewStation(cfg, paths, quiet())
	c := &controlledClock{now: time.Now(), waits: make(chan *clockRequest, 8)}
	s.clock = c
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	waitState(t, s, "paused")
	if w := requestUI(s, "POST", "/api/next"); w.Code != 409 {
		t.Fatal("idle skip accepted", w.Code)
	}
	l, err := s.subscribe()
	if err != nil {
		t.Fatal(err)
	}
	first := nextClockRequest(t, c)
	c.set(first.deadline)
	close(first.proceed)
	nextFrame(t, l)
	pending := nextClockRequest(t, c)
	if s.Status().PositionSeconds == 0 {
		t.Fatal("position did not advance")
	}
	w := requestUI(s, "POST", "/ui/next")
	if w.Code != 202 {
		t.Fatal("skip rejected", w.Code, w.Body.String())
	}
	second := nextClockRequest(t, c)
	if s.Status().Track != "b.mp3" || s.Status().PositionSeconds != 0 || s.Status().Listeners != 1 {
		t.Fatalf("skip status: %+v", s.Status())
	}
	select {
	case <-pending.done:
	case <-time.After(time.Second):
		t.Fatal("old frame timer retained")
	}
	select {
	case <-l.done:
		t.Fatal("skip disconnected listener")
	default:
	}
	c.set(second.deadline)
	close(second.proceed)
	nextFrame(t, l)
	_ = nextClockRequest(t, c)
	s.unsubscribe(l, "pause")
	waitState(t, s, "paused")
	w = requestUI(s, "POST", "/api/next")
	if w.Code != 202 {
		t.Fatal("paused skip rejected", w.Code)
	}
	waitTrack(t, s, "a.mp3")
	if st := s.Status(); st.State != "paused" || st.Listeners != 0 || st.PositionSeconds != 0 || st.Tracks != 2 {
		t.Fatalf("paused skip: %+v", st)
	}
	l, err = s.subscribe()
	if err != nil {
		t.Fatal(err)
	}
	resume := nextClockRequest(t, c)
	if s.Status().Track != "a.mp3" {
		t.Fatal("resume skipped selected track")
	}
	c.set(resume.deadline)
	close(resume.proceed)
	_ = nextClockRequest(t, c)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("generator did not stop")
	}
}

func TestSkipSingleTrackRestartsWithoutExclusion(t *testing.T) {
	s := managedStation(t)
	path := filepath.Join(s.config.MusicDir, "first.mp3")
	var audio []byte
	for i := 0; i < 10; i++ {
		audio = append(audio, frame()...)
	}
	if err := os.WriteFile(path, audio, 0600); err != nil {
		t.Fatal(err)
	}
	// Match the validated version after preparing a longer test track.
	s.library = newLibrary([]string{path})
	c := &controlledClock{now: time.Now(), waits: make(chan *clockRequest, 8)}
	s.clock = c
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	waitState(t, s, "paused")
	l, _ := s.subscribe()
	first := nextClockRequest(t, c)
	close(first.proceed)
	nextFrame(t, l)
	_ = nextClockRequest(t, c)
	if code, _ := s.nextTrack(); code != 202 {
		t.Fatal(code)
	}
	_ = nextClockRequest(t, c)
	if st := s.Status(); st.Track != "first.mp3" || st.PositionSeconds != 0 || st.Tracks != 1 || st.Listeners != 1 {
		t.Fatalf("single track skip: %+v", st)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("generator did not stop")
	}
}

func TestNextTrackHTTPMethodsAndOrigin(t *testing.T) {
	s := managedStation(t)
	for _, path := range []string{"/ui/next", "/api/next"} {
		if w := requestUI(s, "GET", path); w.Code != 405 || w.Header().Get("Allow") != "POST" {
			t.Fatal("next method", w.Code)
		}
	}
	// Hold an outstanding request without running the generator to verify coalescing.
	s.mu.Lock()
	s.state, s.track = "paused", "first.mp3"
	s.publishStatusLocked()
	s.mu.Unlock()
	if code, _ := s.nextTrack(); code != 202 {
		t.Fatal(code)
	}
	if code, _ := s.nextTrack(); code != 409 {
		t.Fatal("skip requests not coalesced")
	}
	s.Stop()
	if code, _ := s.nextTrack(); code != 409 {
		t.Fatal("stopped station accepted skip")
	}
}
