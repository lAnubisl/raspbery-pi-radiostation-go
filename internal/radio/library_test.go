package radio

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLibraryRefreshAndRejectionCache(t *testing.T) {
	dir := t.TempDir()
	a := writeTrack(t, dir, "a.mp3")
	bad := filepath.Join(dir, "bad.mp3")
	if err := os.WriteFile(bad, []byte("partial copy"), 0600); err != nil {
		t.Fatal(err)
	}
	l := newLibrary([]string{a})
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	paths, err := l.refresh(context.Background(), dir, log)
	if err != nil || !reflect.DeepEqual(paths, []string{a}) {
		t.Fatalf("%v %v", paths, err)
	}
	firstLogs := logs.String()
	paths, err = l.refresh(context.Background(), dir, log)
	if err != nil || logs.String() != firstLogs {
		t.Fatal("unchanged rejected file was revalidated/logged again")
	}
	writeTrack(t, dir, "bad.mp3") // completed replacement is retried and accepted
	paths, err = l.refresh(context.Background(), dir, log)
	if err != nil || len(paths) != 2 {
		t.Fatalf("completed copy not admitted: %v %v", paths, err)
	}
	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	paths, err = l.refresh(context.Background(), dir, log)
	if err != nil || !reflect.DeepEqual(paths, []string{bad}) {
		t.Fatalf("removed file retained: %v %v", paths, err)
	}
	l.invalidate(bad)
	paths, err = l.refresh(context.Background(), dir, log)
	if err != nil || len(paths) != 0 {
		t.Fatal("runtime-rejected unchanged file returned")
	}
	if err := os.WriteFile(bad, append(frame(), frame()...), 0600); err != nil {
		t.Fatal(err)
	}
	paths, err = l.refresh(context.Background(), dir, log)
	if err != nil || len(paths) != 1 {
		t.Fatal("updated version not retried")
	}
	if strings.Count(logs.String(), "excluding file") != 1 {
		t.Fatal(logs.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := l.refresh(ctx, dir, log); err != context.Canceled {
		t.Fatal(err)
	}
	if _, err := l.refresh(context.Background(), filepath.Join(dir, "missing"), log); err == nil {
		t.Fatal("missing directory accepted")
	}
}

func TestPlaylistDynamicUpdate(t *testing.T) {
	p := NewPlaylist([]string{"a", "c"}, "sequential", rand.New(rand.NewSource(42)))
	if v, _ := p.Next(); v != "a" {
		t.Fatal(v)
	}
	p.Update([]string{"a", "b", "c"})
	if v, _ := p.Next(); v != "b" {
		t.Fatal("new track missed current cycle", v)
	}
	p.Update([]string{"a", "b"}) // delete pending c
	if v, _ := p.Next(); v != "a" {
		t.Fatal("deleted track replayed", v)
	}

	p = NewPlaylist([]string{"a", "b", "c"}, "shuffle", rand.New(rand.NewSource(7)))
	first, _ := p.Next()
	seen := map[string]bool{first: true}
	for i := 0; i < 3; i++ {
		p.Update([]string{"a", "b", "c", "d"})
		v, _ := p.Next()
		if seen[v] {
			t.Fatalf("refresh repeated %s within cycle", v)
		}
		seen[v] = true
	}
	if len(seen) != 4 {
		t.Fatal(seen)
	}
	last := p.last
	p.Update([]string{"a", "b", "c", "d"})
	if v, _ := p.Next(); v == last {
		t.Fatal("shuffle repeated across refreshed cycle")
	}
	p.Update(nil)
	if _, err := p.Next(); err == nil {
		t.Fatal("empty snapshot accepted")
	}
}

func TestGeneratorRefreshAtTrackEnd(t *testing.T) {
	dir := t.TempDir()
	a := writeTrack(t, dir, "a.mp3")
	if err := os.WriteFile(a, append(frame(), frame()...), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config()
	cfg.MusicDir = dir
	s := NewStation(cfg, []string{a}, quiet())
	s.broadcast(frame())
	anchor, _ := s.subscribe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &fakeClock{now: time.Now(), cancel: cancel}
	s.clock = c
	var l *listener
	var played []string
	c.after = func(n int) {
		for len(anchor.frames) > 0 {
			<-anchor.frames
		}
		played = append(played, s.Status().Track)
		if n == 1 {
			b := writeTrack(t, dir, "b.mp3")
			if err := os.WriteFile(b, append(frame(), frame()...), 0600); err != nil {
				t.Fatal(err)
			}
			os.WriteFile(filepath.Join(dir, "bad.mp3"), []byte("incomplete"), 0600)
		}
		if n == 2 {
			if s.Status().Tracks != 1 {
				t.Fatal("refreshed before current file ended")
			}
			l, _ = s.subscribe()
		}
		if n == 3 {
			if s.Status().Tracks != 2 {
				t.Fatal("new file not discovered at boundary")
			}
			if err := os.Remove(a); err != nil {
				t.Fatal(err)
			}
		}
		if l != nil {
			select {
			case <-l.done:
				t.Fatal("refresh closed existing listener")
			default:
			}
			for len(l.frames) > 0 {
				<-l.frames
			}
		}
		if n == 5 {
			if s.Status().Tracks != 1 {
				t.Fatal("deleted file retained after boundary")
			}
			cancel()
		}
	}
	if err := s.Run(ctx); err != context.Canceled {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(played, []string{"a.mp3", "a.mp3", "b.mp3", "b.mp3", "b.mp3"}) {
		t.Fatal(played)
	}
}

func TestChangingLibraryDoesNotRetainRemovedTracks(t *testing.T) {
	p := NewPlaylist([]string{"0"}, "sequential", rand.New(rand.NewSource(1)))
	for i := 0; i < 1000; i++ {
		if v, err := p.Next(); err != nil || v != fmt.Sprint(i) {
			t.Fatalf("%s %v", v, err)
		}
		p.Update([]string{fmt.Sprint(i + 1)})
		if len(p.cycle) > 1 {
			t.Fatal("removed files retained during continuous additions")
		}
	}
}
