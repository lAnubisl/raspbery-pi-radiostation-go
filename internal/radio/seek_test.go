package radio

import (
	"context"
	"math"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"radio/internal/mp3"
)

func frameSeconds(frame int64) float64 { return float64(frame) * mp3.Samples / mp3.SampleRate }

func waitSeek(t *testing.T, s *Station, revision int64) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for s.Status().SeekRevision != revision {
		if time.Now().After(deadline) {
			t.Fatalf("seek not applied: %+v", s.Status())
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSeekForwardBackwardAndWhilePaused(t *testing.T) {
	cfg := config()
	cfg.MusicDir = t.TempDir()
	var audio []byte
	for i := 0; i < 600; i++ {
		frame := frame()
		frame[416] = byte(i)
		audio = append(audio, frame...)
	}
	path := filepath.Join(cfg.MusicDir, "a.mp3")
	if err := os.WriteFile(path, audio, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadStation(context.Background(), cfg, quiet())
	if err != nil {
		t.Fatal(err)
	}
	if s.library.files[path].audio.Frames != 600 {
		t.Fatal("startup metadata lost")
	}
	c := &controlledClock{now: time.Now(), waits: make(chan *clockRequest, 8)}
	s.clock = c
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	waitState(t, s, "paused")
	l, err := s.subscribe()
	if err != nil {
		t.Fatal(err)
	}
	first := nextClockRequest(t, c)
	c.set(first.deadline)
	close(first.proceed)
	nextFrame(t, l)
	_ = nextClockRequest(t, c)
	if s.Status().DurationSeconds != frameSeconds(600) {
		t.Fatal("duration", s.Status())
	}
	for revision, target := range []int64{500, 3} {
		if code, _ := s.seekTrack("a.mp3", frameSeconds(target)); code != 202 {
			t.Fatal(code)
		}
		seeked := nextClockRequest(t, c)
		st := s.Status()
		if st.SeekRevision != int64(revision+1) || st.PositionSeconds != frameSeconds(target) || st.Listeners != 1 || st.Track != "a.mp3" {
			t.Fatalf("seek status %+v", st)
		}
		select {
		case <-l.done:
			t.Fatal("seek disconnected listener")
		default:
		}
		start := target - preRollFrames
		if start < 0 {
			start = 0
		}
		for i := start; i < target; i++ {
			if f := nextFrame(t, l); f[416] != byte(i) {
				t.Fatal("old-position audio retained")
			}
		}
		c.set(seeked.deadline)
		close(seeked.proceed)
		if f := nextFrame(t, l); f[416] != byte(target) {
			t.Fatal("incorrect target frame", f[416], target)
		}
		_ = nextClockRequest(t, c)
	}
	s.unsubscribe(l, "pause")
	if code, _ := s.seekTrack("a.mp3", frameSeconds(300)); code != 202 {
		t.Fatal(code)
	}
	waitSeek(t, s, 3)
	if st := s.Status(); st.State != "paused" || st.PositionSeconds != frameSeconds(300) || st.Listeners != 0 {
		t.Fatal("paused seek", st)
	}
	c.set(c.Now().Add(time.Hour))
	l, err = s.subscribe()
	if err != nil {
		t.Fatal(err)
	}
	resume := nextClockRequest(t, c)
	if resume.deadline.Before(c.Now()) {
		t.Fatal("seek resume retained a past deadline")
	}
	for i := int64(280); i < 300; i++ {
		if f := nextFrame(t, l); f[416] != byte(i) {
			t.Fatal("resume pre-roll", f[416])
		}
	}
	c.set(resume.deadline)
	close(resume.proceed)
	if f := nextFrame(t, l); f[416] != byte(300%256) {
		t.Fatal("paused seek lost", f[416])
	}
	_ = nextClockRequest(t, c)
	if code, _ := s.seekTrack("a.mp3", frameSeconds(600)); code != 202 {
		t.Fatal(code)
	}
	_ = nextClockRequest(t, c)
	if st := s.Status(); st.SeekRevision != 4 || st.PositionSeconds != 0 || st.Tracks != 1 || st.Listeners != 1 {
		t.Fatal("seek to EOF did not advance the playlist", st)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("generator did not stop")
	}
}

func TestSeekHTTPValidationAndTrackGuard(t *testing.T) {
	s := managedStation(t)
	s.mu.Lock()
	s.state, s.track = "paused", "first.mp3"
	s.durationFrames = 600
	s.publishStatusLocked()
	s.mu.Unlock()
	for _, seconds := range []float64{-1, math.NaN(), math.Inf(1), frameSeconds(600) + 1} {
		if code, _ := s.seekTrack("first.mp3", seconds); code != 400 {
			t.Fatal("invalid seek accepted", seconds, code)
		}
	}
	if code, _ := s.seekTrack("changed.mp3", 0); code != 409 {
		t.Fatal("stale track accepted")
	}
	for _, path := range []string{"/ui/seek", "/api/seek"} {
		if w := requestUI(s, "GET", path); w.Code != 405 {
			t.Fatal(w.Code)
		}
		form := url.Values{"track": {"first.mp3"}, "seconds": {"5.5"}}
		r := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 202 || s.pendingSeek == nil {
			t.Fatal("form seek", w.Code, w.Body.String())
		}
	}
	r := httptest.NewRequest("POST", "/api/seek?track=first.mp3&seconds=1", nil)
	r.Header.Set("Origin", "http://evil.example")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross origin seek accepted")
	}
	if w := requestUI(s, "POST", "/api/seek?track=first.mp3&seconds=garbage"); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if code, _ := s.seekTrack("first.mp3", frameSeconds(600)); code != 202 || s.pendingSeek.frame != 600 {
		t.Fatal("duration endpoint rejected")
	}
	if code, _ := s.nextTrack(); code != 202 || s.pendingSeek != nil {
		t.Fatal("skip did not supersede seek")
	}
}
