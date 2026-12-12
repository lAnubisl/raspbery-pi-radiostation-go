package radio

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"radio/internal/mp3"
)

const preRollFrames = 20

// 74 queued + one in-flight = 1.9592 seconds, including the pre-roll.
const listenerFrames = 74

var errAudienceChanged = errors.New("listener presence changed")
var errTrackSkipped = errors.New("track skipped")
var errTrackSeek = errors.New("seek requested")

type seekRequest struct{ frame int64 }

type Clock interface {
	Now() time.Time
	Wait(context.Context, time.Time, <-chan struct{}) error
}
type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) Wait(ctx context.Context, deadline time.Time, changed <-chan struct{}) error {
	t := time.NewTimer(time.Until(deadline))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-changed:
		return errAudienceChanged
	case <-t.C:
		return nil
	}
}

// Timeline carries fractional nanoseconds forward, using one monotonic epoch
// across track boundaries. Write duration never gets added to the timeline.
type Timeline struct {
	deadline  time.Time
	remainder int64
}

func (t *Timeline) Advance() {
	n := int64(mp3.Samples)*int64(time.Second) + t.remainder
	t.deadline = t.deadline.Add(time.Duration(n / mp3.SampleRate))
	t.remainder = n % mp3.SampleRate
}

type listener struct {
	frames chan []byte
	done   chan struct{}
	reason string
}
type Status struct {
	DurationSeconds float64 `json:"durationSeconds"`
	SeekRevision    int64   `json:"seekRevision"`
	PositionSeconds float64 `json:"positionSeconds"`
	State           string  `json:"state"`
	Track           string  `json:"track"`
	Listeners       int     `json:"listeners"`
	Tracks          int     `json:"tracks"`
	Mode            string  `json:"mode"`
	UptimeSeconds   int64   `json:"uptimeSeconds"`
}
type Station struct {
	mediaMu         sync.Mutex // serializes file mutations, track opens and library refreshes
	uploadMu        sync.Mutex // only one streaming upload/validation at a time
	positionFrames  int64
	durationFrames  int64
	seekRevision    int64
	pendingSeek     *seekRequest
	skipRequested   bool // guarded by mu; wakes the generator through audienceChanged
	pendingTrack    string
	mode            string
	snapshot        atomic.Pointer[Status]
	mu              sync.Mutex
	config          Config
	log             *slog.Logger
	playlist        *Playlist // accessed only by the generator
	library         *Library
	clock           Clock
	started         time.Time
	state, track    string
	tracks          int
	listeners       map[*listener]struct{}
	history         [][]byte
	closed          bool
	audienceChanged chan struct{}
	pausedSince     time.Time
	pauseTotal      time.Duration
}

func NewStation(c Config, paths []string, log *slog.Logger) *Station {
	s := &Station{config: c, log: log, playlist: NewPlaylist(paths, c.Mode, rand.New(rand.NewSource(time.Now().UnixNano()))), clock: realClock{}, started: time.Now(), state: "starting", tracks: len(paths), listeners: make(map[*listener]struct{}), audienceChanged: make(chan struct{})}
	s.library = newLibrary(paths)
	s.mode = c.Mode
	s.publishStatusLocked()
	return s
}

// LoadStation retains duration/index metadata collected during startup validation.
func LoadStation(ctx context.Context, c Config, log *slog.Logger) (*Station, error) {
	library := newLibrary(nil)
	paths, err := library.refresh(ctx, c.MusicDir, log)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, errors.New("no supported MP3 files in " + c.MusicDir)
	}
	s := NewStation(c, paths, log)
	s.library = library
	return s, nil
}
func (s *Station) Status() Status {
	status := *s.snapshot.Load()
	status.UptimeSeconds = int64(time.Since(s.started) / time.Second)
	return status
}
func (s *Station) publishStatusLocked() {
	s.snapshot.Store(&Status{State: s.state, Track: s.track, Listeners: len(s.listeners), Tracks: s.tracks, Mode: s.mode, PositionSeconds: float64(s.positionFrames) * mp3.Samples / mp3.SampleRate, DurationSeconds: float64(s.durationFrames) * mp3.Samples / mp3.SampleRate, SeekRevision: s.seekRevision})
}
func (s *Station) subscribe() (*listener, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || (s.state != "streaming" && s.state != "paused") {
		return nil, errors.New("stream unavailable")
	}
	if len(s.listeners) >= s.config.MaxListeners {
		return nil, errors.New("listener limit reached")
	}
	l := &listener{frames: make(chan []byte, listenerFrames), done: make(chan struct{})}
	for _, frame := range s.history {
		l.frames <- frame
	}
	s.listeners[l] = struct{}{}
	if s.state == "paused" {
		s.pauseTotal += s.clock.Now().Sub(s.pausedSince)
		s.pausedSince = time.Time{}
		s.state = "streaming"
		s.notifyAudienceLocked()
		s.log.Info("playback resumed")
	}
	s.publishStatusLocked()
	s.log.Info("listener connected", "listeners", len(s.listeners))
	return l, nil
}
func (s *Station) disconnectLocked(l *listener, reason string) {
	if _, exists := s.listeners[l]; !exists {
		return
	}
	delete(s.listeners, l)
	if len(s.listeners) == 0 && !s.closed && s.state == "streaming" {
		s.state = "paused"
		s.pausedSince = s.clock.Now()
		s.notifyAudienceLocked()
		s.log.Info("playback paused", "reason", "no listeners")
	}
	s.publishStatusLocked()
	l.reason = reason
	close(l.done)
	// Release queued references immediately; frames itself is never closed.
	for {
		select {
		case <-l.frames:
		default:
			s.log.Info("listener disconnected", "reason", reason, "listeners", len(s.listeners))
			return
		}
	}
}
func (s *Station) unsubscribe(l *listener, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.disconnectLocked(l, reason)
}
func (s *Station) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.notifyAudienceLocked()
	s.state = "unavailable"
	s.history = nil
	s.publishStatusLocked()
	for l := range s.listeners {
		s.disconnectLocked(l, "station stopped")
	}
}
func (s *Station) broadcast(frame []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.broadcastLocked(frame)
}
func (s *Station) sendFrame(frame []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || len(s.listeners) == 0 {
		return false
	}
	s.positionFrames++
	s.broadcastLocked(frame)
	s.publishStatusLocked()
	return true
}
func (s *Station) broadcastLocked(frame []byte) {
	if s.closed {
		return
	}
	if len(s.history) == preRollFrames {
		copy(s.history, s.history[1:])
		s.history[len(s.history)-1] = frame
	} else {
		s.history = append(s.history, frame)
	}
	if s.state != "streaming" {
		s.state = "streaming"
		s.publishStatusLocked()
	}
	for l := range s.listeners {
		select {
		case l.frames <- frame:
		default:
			s.disconnectLocked(l, "audio queue overflow (slow client)")
		}
	}
}

func (s *Station) notifyAudienceLocked() {
	close(s.audienceChanged)
	s.audienceChanged = make(chan struct{})
}

// Block without polling while no one is listening. Shift the same timeline by
// time spent paused, including short disconnect/reconnect gaps between frames.
func (s *Station) waitForAudience(ctx context.Context, timeline *Timeline, appliedPause *time.Duration) (<-chan struct{}, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, errors.New("station stopped")
		}
		if s.skipRequested {
			s.skipRequested = false
			s.mu.Unlock()
			return nil, errTrackSkipped
		}
		if s.pendingSeek != nil {
			s.mu.Unlock()
			return nil, errTrackSeek
		}
		changed := s.audienceChanged
		if len(s.listeners) > 0 {
			timeline.deadline = timeline.deadline.Add(s.pauseTotal - *appliedPause)
			*appliedPause = s.pauseTotal
			s.mu.Unlock()
			return changed, nil
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
		}
	}
}
func (s *Station) Run(ctx context.Context) error {
	defer s.Stop()
	timeline := Timeline{deadline: s.clock.Now()}
	var appliedPause time.Duration
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("station stopped")
	}
	if len(s.listeners) == 0 {
		s.state = "paused"
		s.pausedSince = timeline.deadline
	} else {
		s.state = "streaming"
	}
	s.publishStatusLocked()
	s.mu.Unlock()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Initial idle startup selects no track. After a skip, select the next
		// track even without listeners; its first frame still waits for audience.
		if s.Status().Track == "" {
			if _, err := s.waitForAudience(ctx, &timeline, &appliedPause); err != nil && err != errTrackSkipped {
				return err
			}
		}
		s.mediaMu.Lock()
		s.mu.Lock()
		requested := s.pendingTrack
		s.pendingTrack = ""
		s.mu.Unlock()
		if requested != "" {
			if err := s.playlist.Select(requested); err != nil {
				s.log.Warn("requested track unavailable", "track", filepath.Base(requested), "reason", err)
			}
		}
		path, err := s.playlist.Next()
		if err != nil {
			s.mediaMu.Unlock()
			return err
		}
		f, r, err := mp3.Open(path)
		var audio *mp3.Info
		if err == nil {
			audio, err = s.audioInfo(ctx, path, f)
			if err != nil {
				f.Close()
			}
		}
		if err == nil {
			s.mu.Lock()
			s.track = filepath.Base(path)
			s.positionFrames = 0
			s.durationFrames = audio.Frames
			s.pendingSeek = nil
			s.mode = s.playlist.mode
			s.skipRequested = false // discard a request arriving at the previous EOF
			s.publishStatusLocked()
			s.mu.Unlock()
			s.mediaMu.Unlock()
			s.log.Info("track changed", "track", filepath.Base(path))
			for {
				_, err = s.waitForAudience(ctx, &timeline, &appliedPause)
				if err == errTrackSeek {
					err = s.applySeek(ctx, r, audio, &timeline, &appliedPause)
					if err != nil {
						break
					}
					continue
				}
				if err != nil {
					break
				}
				var frame []byte
				frame, err = r.Next()
				if err != nil {
					break
				}
				for {
					var changed <-chan struct{}
					changed, err = s.waitForAudience(ctx, &timeline, &appliedPause)
					if err != nil {
						break
					}
					err = s.clock.Wait(ctx, timeline.deadline, changed)
					if err == errAudienceChanged {
						continue
					}
					if err != nil {
						break
					}
					// A stalled disk/scheduler must not trigger an unbounded catch-up burst.
					// Rebase after a long stall; ordinary jitter retains accumulated timing.
					if now := s.clock.Now(); now.Sub(timeline.deadline) > 250*time.Millisecond {
						s.log.Warn("broadcast clock rebased after stall", "delay", now.Sub(timeline.deadline))
						timeline.deadline = now
					}
					if s.sendFrame(frame) {
						timeline.Advance()
						break
					}
				}
				if err == errTrackSeek {
					err = s.applySeek(ctx, r, audio, &timeline, &appliedPause)
					if err == nil {
						continue
					}
				}
				if err != nil {
					break
				}
			}
			f.Close()
		} else {
			s.mediaMu.Unlock()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.mediaMu.Lock()
		if err != io.EOF && err != errTrackSkipped {
			s.log.Warn("excluding file during broadcast", "track", filepath.Base(path), "reason", err)
			s.playlist.Remove(path)
			s.library.invalidate(path)
			s.mu.Lock()
			s.tracks = len(s.playlist.paths)
			s.publishStatusLocked()
			s.mu.Unlock()
		}
		// Refresh at EOF or an explicit switch, retaining active HTTP responses.
		if s.config.MusicDir != "" {
			paths, refreshErr := s.library.refresh(ctx, s.config.MusicDir, s.log)
			if ctx.Err() != nil {
				s.mediaMu.Unlock()
				return ctx.Err()
			}
			if refreshErr != nil {
				s.log.Warn("music directory refresh failed; retaining queue", "reason", refreshErr)
			} else {
				s.playlist.Update(paths)
				s.mu.Lock()
				s.tracks = len(paths)
				s.publishStatusLocked()
				s.mu.Unlock()
			}
		}
		s.mediaMu.Unlock()
	}
}

// Caller holds mediaMu. Normal startup and uploads already have this metadata.
func (s *Station) audioInfo(ctx context.Context, path string, f *os.File) (*mp3.Info, error) {
	before, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if record, ok := s.library.files[path]; ok && record.audio != nil && record.valid && sameVersion(record.info, before) {
		return record.audio, nil
	}
	audio, err := mp3.InspectContext(ctx, path)
	if err != nil {
		return nil, err
	}
	after, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !sameVersion(before, after) {
		return nil, errors.New("track changed during indexing")
	}
	s.library.files[path] = fileRecord{info: before, valid: true, audio: audio}
	return audio, nil
}

func (s *Station) applySeek(ctx context.Context, r *mp3.Reader, audio *mp3.Info, timeline *Timeline, appliedPause *time.Duration) error {
	s.mu.Lock()
	request := s.pendingSeek
	s.pendingSeek = nil
	s.mu.Unlock()
	if request == nil {
		return nil
	}
	history, err := r.SeekFrame(ctx, audio, request.frame, preRollFrames)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Discard unsent old-position audio; retain connections and decoder pre-roll.
	for l := range s.listeners {
		drainFrames(l.frames)
		for _, frame := range history {
			l.frames <- frame
		}
	}
	s.history = history
	s.positionFrames = request.frame
	s.seekRevision++
	timeline.deadline = s.clock.Now()
	timeline.remainder = 0
	*appliedPause = s.pauseTotal
	if s.state == "paused" {
		s.pausedSince = timeline.deadline
	}
	s.publishStatusLocked()
	s.log.Info("track seeked", "track", s.track, "frame", request.frame)
	return nil
}

func drainFrames(frames chan []byte) {
	for {
		select {
		case <-frames:
		default:
			return
		}
	}
}
