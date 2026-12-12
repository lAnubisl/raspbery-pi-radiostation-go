package radio

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"mime/multipart"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"radio/internal/mp3"
)

func managedStation(t *testing.T) *Station {
	t.Helper()
	c := config()
	c.MusicDir = t.TempDir()
	p := writeTrack(t, c.MusicDir, "first.mp3")
	return NewStation(c, []string{p}, quiet())
}

func requestUI(s *Station, method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w
}

func uploadRequest(t *testing.T, s *Station, path, name string, audio []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	f, err := m.CreateFormFile("files", name)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(audio)
	m.Close()
	r := httptest.NewRequest("POST", path, &body)
	r.Header.Set("Content-Type", m.FormDataContentType())
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestUIAndMediaLifecycle(t *testing.T) {
	s := managedStation(t)
	for _, path := range []string{"/", "/ui/status", "/ui/library", "/assets/htmx.min.js", "/assets/app.js", "/assets/style.css"} {
		w := requestUI(s, "GET", path)
		if w.Code != 200 || w.Body.Len() == 0 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		if w := requestUI(s, "POST", path); w.Code != 405 {
			t.Fatalf("method accepted: %s", path)
		}
	}
	if w := requestUI(s, "GET", "/assets/../station.go"); w.Code != 404 {
		t.Fatal("source exposed")
	}
	w := requestUI(s, "GET", "/")
	if !strings.Contains(w.Body.String(), "hx-get=\"/ui/status\"") || !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatal("page configuration missing")
	}
	name := "Музыка & ритм.MP3"
	w = uploadRequest(t, s, "/ui/upload", name, frame())
	if w.Code != 201 || w.Header().Get("HX-Trigger") != "libraryChanged" {
		t.Fatalf("upload: %d %s", w.Code, w.Body.String())
	}
	if s.Status().Tracks != 2 {
		t.Fatal("upload did not update paused playlist")
	}
	w = requestUI(s, "GET", "/api/media")
	var files []mediaFile
	if err := json.Unmarshal(w.Body.Bytes(), &files); err != nil || len(files) != 2 {
		t.Fatalf("listing: %v %s", err, w.Body.String())
	}
	w = requestUI(s, "GET", "/ui/library")
	if !strings.Contains(w.Body.String(), "Музыка &amp; ритм.MP3") {
		t.Fatal("filename not escaped")
	}
	w = uploadRequest(t, s, "/api/media", name, frame())
	if w.Code != 409 {
		t.Fatal("duplicate overwritten", w.Code)
	}
	w = requestUI(s, "POST", "/ui/delete?name="+url.QueryEscape(name))
	if w.Code != 200 || s.Status().Tracks != 1 {
		t.Fatal("delete failed", w.Code)
	}
	if _, err := os.Stat(filepath.Join(s.config.MusicDir, name)); !os.IsNotExist(err) {
		t.Fatal("file retained", err)
	}
	if w := requestUI(s, "DELETE", "/api/media?name=first.mp3"); w.Code != 409 {
		t.Fatal("last track deleted", w.Code)
	}
	if w := requestUI(s, "DELETE", "/api/media?name=missing.mp3"); w.Code != 404 {
		t.Fatal(w.Code)
	}
	entries, _ := os.ReadDir(s.config.MusicDir)
	if len(entries) != 1 {
		t.Fatal("upload temporary files leaked", entries)
	}
}

func TestUploadValidationAndMutationSecurity(t *testing.T) {
	s := managedStation(t)
	for _, name := range []string{"../escape.mp3", `..\escape.mp3`, "bad.flac", "CON.mp3", "a:stream.mp3"} {
		if w := uploadRequest(t, s, "/api/media", name, frame()); w.Code != 400 {
			t.Fatalf("accepted %s: %d", name, w.Code)
		}
	}
	if w := uploadRequest(t, s, "/api/media", "bad.mp3", []byte("broken")); w.Code != 422 {
		t.Fatal(w.Code)
	}
	for _, origin := range []string{"https://evil.example", "null", "http://example.com.evil"} {
		r := httptest.NewRequest("DELETE", "/api/media?name=first.mp3", nil)
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal("cross origin mutation accepted", origin, w.Code)
		}
	}
	if w := requestUI(s, "POST", "/api/media"); w.Code != 400 {
		t.Fatal("missing multipart accepted")
	}
	entries, _ := os.ReadDir(s.config.MusicDir)
	if len(entries) != 1 || s.Status().Tracks != 1 {
		t.Fatal("rejected uploads changed library")
	}
	// A later invalid file must prevent all files in this batch from publication.
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	for i, audio := range [][]byte{frame(), []byte("broken")} {
		f, _ := m.CreateFormFile("files", fmt.Sprintf("batch%d.mp3", i))
		f.Write(audio)
	}
	m.Close()
	r := httptest.NewRequest("POST", "/ui/upload", &body)
	r.Header.Set("Content-Type", m.FormDataContentType())
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	entries, _ = os.ReadDir(s.config.MusicDir)
	if w.Code != 422 || len(entries) != 1 {
		t.Fatal("partial batch published", w.Code, entries)
	}
	s.uploadMu.Lock()
	w = uploadRequest(t, s, "/api/media", "busy.mp3", frame())
	s.uploadMu.Unlock()
	if w.Code != 409 {
		t.Fatal("concurrent validation accepted")
	}
}

func TestDeleteCurrentAndRejectedLastAlternative(t *testing.T) {
	s := managedStation(t)
	writeTrack(t, s.config.MusicDir, "unvalidated.mp3")
	if w := requestUI(s, "DELETE", "/api/media?name=first.mp3"); w.Code != 409 {
		t.Fatal("unadmitted file counted as valid alternative")
	}
	uploadRequest(t, s, "/api/media", "second.mp3", frame())
	s.mu.Lock()
	s.track = "first.mp3"
	s.publishStatusLocked()
	s.mu.Unlock()
	if w := requestUI(s, "DELETE", "/api/media?name=first.mp3"); w.Code != 409 {
		t.Fatal("current track deleted")
	}
	if w := requestUI(s, "DELETE", "/api/media?name=second.mp3"); w.Code != 200 {
		t.Fatal("pending track not deleted", w.Code)
	}
}

func TestPositionPreservedDuringPause(t *testing.T) {
	s := managedStation(t)
	s.mu.Lock()
	s.state = "paused"
	s.pausedSince = s.clock.Now()
	s.publishStatusLocked()
	s.mu.Unlock()
	if s.sendFrame(frame()) || s.Status().PositionSeconds != 0 {
		t.Fatal("position moved without audience")
	}
	l, err := s.subscribe()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		s.sendFrame(frame())
	}
	want := float64(10*mp3.Samples) / mp3.SampleRate
	if math.Abs(s.Status().PositionSeconds-want) > 1e-9 {
		t.Fatal("wrong position", s.Status())
	}
	s.unsubscribe(l, "test")
	s.sendFrame(frame())
	if s.Status().PositionSeconds != want {
		t.Fatal("position changed while paused")
	}
}

func TestManagedMutationsDuringPlayback(t *testing.T) {
	s := managedStation(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	waitState(t, s, "paused")
	l, err := s.subscribe()
	if err != nil {
		t.Fatal(err)
	}
	nextFrame(t, l)
	for i := 0; i < 10; i++ {
		name := fmt.Sprintf("live%d.mp3", i)
		w := uploadRequest(t, s, "/api/media", name, frame())
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body.String())
		}
		w = requestUI(s, "DELETE", "/api/media?name="+name)
		if w.Code != 200 && w.Code != 409 {
			t.Fatal(w.Code, w.Body.String())
		}
		requestUI(s, "GET", "/ui/status")
		requestUI(s, "GET", "/ui/library")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("generator failed to stop")
	}
}
