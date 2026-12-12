package radio

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"radio/internal/mp3"
)

type fileRecord struct {
	info  os.FileInfo
	valid bool
	audio *mp3.Info
}

// Library is owned by the generator. Retain only metadata, including rejected
// versions, so unchanged large tracks aren't reread at every track boundary.
type Library struct{ files map[string]fileRecord }

func newLibrary(validated []string) *Library {
	l := &Library{files: make(map[string]fileRecord)}
	for _, path := range validated {
		if info, err := os.Stat(path); err == nil {
			l.files[path] = fileRecord{info: info, valid: true}
		}
	}
	return l
}

func sameVersion(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func (l *Library) refresh(ctx context.Context, dir string, log *slog.Logger) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("music directory: %w", err)
	}
	next := make(map[string]fileRecord, len(l.files))
	var paths []string
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if entry.Type()&os.ModeSymlink != 0 || entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".mp3") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			log.Warn("excluding file", "track", entry.Name(), "reason", err)
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		record, exists := l.files[path]
		if !exists || !sameVersion(record.info, info) {
			record = fileRecord{info: info}
			record.audio, err = mp3.InspectContext(ctx, path)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err == nil {
				// Don't admit an incomplete copy that changed during validation.
				after, statErr := os.Lstat(path)
				if statErr != nil {
					err = statErr
				} else if !sameVersion(info, after) {
					err = fmt.Errorf("file changed during validation; retry after copy finishes")
				}
			}
			if err != nil {
				log.Warn("excluding file", "track", entry.Name(), "reason", err)
			} else {
				record.valid = true
				log.Info("MP3 added or updated", "track", entry.Name())
			}
		}
		next[path] = record
		if record.valid {
			paths = append(paths, path)
		}
	}
	l.files = next
	sortTracks(paths)
	return paths, nil
}

func (l *Library) invalidate(path string) {
	if record, exists := l.files[path]; exists {
		record.valid = false
		l.files[path] = record
	}
}
