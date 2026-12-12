package radio

import (
	"context"
	"math/rand"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestPlaylistSelectionAlphabeticalSuccessors(t *testing.T) {
	p := NewPlaylist([]string{"z.mp3", "B.mp3", "a.mp3", "c.mp3"}, "shuffle", rand.New(rand.NewSource(7)))
	if err := p.Select("B.mp3"); err != nil {
		t.Fatal(err)
	}
	if path, _ := p.Next(); path != "B.mp3" {
		t.Fatal(path)
	}
	// Newly added earlier files wait for wraparound, later files join in order.
	p.Update([]string{"0.mp3", "a.mp3", "B.mp3", "c.mp3", "d.mp3", "z.mp3"})
	for _, want := range []string{"c.mp3", "d.mp3", "z.mp3", "0.mp3", "a.mp3", "B.mp3"} {
		path, err := p.Next()
		if err != nil || path != want {
			t.Fatalf("got %s %v want %s", path, err, want)
		}
		p.Update(p.paths)
	}
	if err := p.Select("missing.mp3"); err == nil {
		t.Fatal("missing selection accepted")
	}
	paths := []string{"Я.mp3", "ё.mp3", "Е.mp3", "b.mp3", "A.mp3"}
	sortTracks(paths)
	if !reflect.DeepEqual(paths, []string{"A.mp3", "b.mp3", "Е.mp3", "ё.mp3", "Я.mp3"}) {
		t.Fatal(paths)
	}
}

func TestSelectWhileIdleThenFinishAndWrapAlphabetically(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for _, name := range []string{"a.mp3", "B.mp3", "c.mp3"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, append(frame(), frame()...), 0600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	cfg := config()
	cfg.Mode, cfg.MusicDir = "shuffle", dir
	s := NewStation(cfg, paths, quiet())
	c := &controlledClock{now: time.Now(), waits: make(chan *clockRequest, 8)}
	s.clock = c
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	waitState(t, s, "paused")
	w := requestUI(s, "POST", "/ui/play?name=B.mp3")
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	waitTrack(t, s, "B.mp3")
	if st := s.Status(); st.State != "paused" || st.PositionSeconds != 0 || st.Mode != "sequential" {
		t.Fatalf("idle selection: %+v", st)
	}
	select {
	case <-c.waits:
		t.Fatal("selected track broadcast without listeners")
	default:
	}
	l, err := s.subscribe()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"B.mp3", "B.mp3", "c.mp3", "c.mp3"} {
		r := nextClockRequest(t, c)
		if st := s.Status(); st.Track != want || st.Listeners != 1 {
			t.Fatalf("selection order: %+v, want %s", st, want)
		}
		c.set(r.deadline)
		close(r.proceed)
		nextFrame(t, l)
	}
	firstA := nextClockRequest(t, c)
	if s.Status().Track != "a.mp3" {
		t.Fatal("last track failed to wrap", s.Status())
	}
	c.set(firstA.deadline)
	close(firstA.proceed)
	nextFrame(t, l)
	_ = nextClockRequest(t, c)
	if s.Status().PositionSeconds == 0 {
		t.Fatal("track position did not advance before restart")
	}
	// Selecting the same playing track restarts its position without reconnecting.
	if w := requestUI(s, "POST", "/api/play?name=a.mp3"); w.Code != 202 {
		t.Fatal(w.Code)
	}
	_ = nextClockRequest(t, c)
	if st := s.Status(); st.Track != "a.mp3" || st.PositionSeconds != 0 || st.Listeners != 1 {
		t.Fatalf("restart: %+v", st)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("generator did not stop")
	}
}

func TestSelectionValidationAndMethods(t *testing.T) {
	s := managedStation(t)
	s.mu.Lock()
	s.state = "paused"
	s.pausedSince = s.clock.Now()
	s.publishStatusLocked()
	s.mu.Unlock()
	for _, path := range []string{"/ui/play", "/api/play"} {
		if w := requestUI(s, "GET", path); w.Code != 405 {
			t.Fatal(w.Code)
		}
		if w := requestUI(s, "POST", path+"?name=../first.mp3"); w.Code != 400 {
			t.Fatal("path traversal accepted")
		}
		if w := requestUI(s, "POST", path+"?name=missing.mp3"); w.Code != 404 {
			t.Fatal(w.Code)
		}
	}
	writeTrack(t, s.config.MusicDir, "manual.mp3")
	if w := requestUI(s, "POST", "/api/play?name=manual.mp3"); w.Code != 202 || s.Status().Tracks != 2 {
		t.Fatal("manual copy not validated/admitted", w.Code)
	}
	if w := requestUI(s, "DELETE", "/api/media?name=manual.mp3"); w.Code != 409 {
		t.Fatal("pending selection deleted")
	}
	if err := os.WriteFile(filepath.Join(s.config.MusicDir, "bad.mp3"), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if w := requestUI(s, "POST", "/api/play?name=bad.mp3"); w.Code != 422 {
		t.Fatal("corrupt file selected")
	}
	r := httptest.NewRequest("POST", "/api/play?name=first.mp3", nil)
	r.Header.Set("Origin", "http://evil.example")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross origin selection accepted")
	}
}
