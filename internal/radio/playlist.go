package radio

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand"
	"path/filepath"
	"sort"
	"strings"
)

func trackLess(a, b string) bool {
	key := func(path string) string { return strings.ReplaceAll(strings.ToLower(filepath.Base(path)), "ё", "е") }
	if ka, kb := key(a), key(b); ka != kb {
		return ka < kb
	}
	return a < b
}

func sortTracks(paths []string) {
	sort.Slice(paths, func(i, j int) bool { return trackLess(paths[i], paths[j]) })
}

func Scan(ctx context.Context, dir string, log *slog.Logger) ([]string, error) {
	paths, err := newLibrary(nil).refresh(ctx, dir, log)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no supported MP3 files in %s", dir)
	}
	return paths, nil
}

// Update reconciles a snapshot without restarting the current cycle. New files
// join its unplayed part; existing files already played are not repeated.
func (p *Playlist) Update(paths []string) {
	if p.orderedSelection {
		p.paths = append([]string(nil), paths...)
		sortTracks(p.paths)
		p.cycle = append([]string(nil), p.paths...)
		p.index = sort.Search(len(p.cycle), func(i int) bool { return trackLess(p.last, p.cycle[i]) })
		return
	}
	old := make(map[string]bool, len(p.paths))
	for _, v := range p.paths {
		old[v] = true
	}
	wanted := make(map[string]bool, len(paths))
	for _, v := range paths {
		wanted[v] = true
	}
	remaining := make([]string, 0, len(paths))
	for _, v := range p.cycle[p.index:] {
		if wanted[v] {
			remaining = append(remaining, v)
		}
	}
	for _, v := range paths {
		if old[v] {
			continue
		}
		if p.mode == "shuffle" {
			i := p.rng.Intn(len(remaining) + 1)
			remaining = append(remaining, "")
			copy(remaining[i+1:], remaining[i:])
			remaining[i] = v
		} else {
			remaining = append(remaining, v)
		}
	}
	if p.mode == "sequential" {
		sortTracks(remaining)
	}
	// Discard deleted played entries too, so a continuously changing library
	// cannot grow the cycle indefinitely while new tracks keep it nonempty.
	cycle := make([]string, 0, len(paths))
	for _, v := range p.cycle[:p.index] {
		if wanted[v] {
			cycle = append(cycle, v)
		}
	}
	p.index = len(cycle)
	p.cycle = append(cycle, remaining...)
	p.paths = append([]string(nil), paths...)
	sortTracks(p.paths)
}

type Playlist struct {
	paths, cycle     []string
	index            int
	last, mode       string
	rng              *rand.Rand
	orderedSelection bool
}

func NewPlaylist(paths []string, mode string, rng *rand.Rand) *Playlist {
	p := &Playlist{paths: append([]string(nil), paths...), mode: mode, rng: rng}
	sortTracks(p.paths)
	return p
}

// Select starts a sequential cycle at the requested file. Future updates keep
// the successor relative to the current filename, even if earlier files arrive.
func (p *Playlist) Select(path string) error {
	for i, candidate := range p.paths {
		if candidate == path {
			p.mode = "sequential"
			p.orderedSelection = true
			p.cycle = append([]string(nil), p.paths...)
			p.index = i
			return nil
		}
	}
	return fmt.Errorf("requested track is not in the playlist")
}
func (p *Playlist) Next() (string, error) {
	if len(p.paths) == 0 {
		return "", fmt.Errorf("playlist exhausted after file errors")
	}
	if p.index >= len(p.cycle) {
		p.cycle = append([]string(nil), p.paths...)
		p.index = 0
		if p.mode == "shuffle" {
			p.rng.Shuffle(len(p.cycle), func(i, j int) { p.cycle[i], p.cycle[j] = p.cycle[j], p.cycle[i] })
			if len(p.cycle) > 1 && p.cycle[0] == p.last {
				j := 1 + p.rng.Intn(len(p.cycle)-1)
				p.cycle[0], p.cycle[j] = p.cycle[j], p.cycle[0]
			}
		}
	}
	path := p.cycle[p.index]
	p.index++
	p.last = path
	return path, nil
}
func (p *Playlist) Remove(path string) {
	for i, v := range p.paths {
		if v == path {
			p.paths = append(p.paths[:i], p.paths[i+1:]...)
			break
		}
	}
	// Preserve already-played entries and the order of remaining entries.
	for i := p.index; i < len(p.cycle); {
		if p.cycle[i] == path {
			p.cycle = append(p.cycle[:i], p.cycle[i+1:]...)
		} else {
			i++
		}
	}
}
