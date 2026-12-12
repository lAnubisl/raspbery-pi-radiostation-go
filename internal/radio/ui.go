package radio

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"radio/internal/mp3"
	"radio/web"
)

var uiTemplates = template.Must(template.New("ui").Funcs(template.FuncMap{
	"position": func(seconds float64) string {
		n := int64(math.Round(seconds))
		return fmt.Sprintf("%02d:%02d", n/60, n%60)
	},
	"size": func(n int64) string { return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024)) },
	"state": func(s string) string {
		switch s {
		case "streaming":
			return "On air"
		case "paused":
			return "Paused"
		case "starting":
			return "Starting"
		default:
			return "Unavailable"
		}
	},
}).ParseFS(web.Files, "templates/*.html"))

const maxUploadBytes = 512 << 20 // total multipart request; audio is streamed to disk

type mediaFile struct {
	DurationSeconds float64 `json:"durationSeconds,omitempty"`
	Name            string  `json:"name"`
	Size            int64   `json:"size"`
	Current         bool    `json:"current"`
}

type libraryView struct {
	Files []mediaFile
	Error string
}

type notice struct {
	Message string `json:"message"`
	Error   bool   `json:"error"`
}

func renderUI(w http.ResponseWriter, name string, data any, code int) {
	var buf bytes.Buffer
	if err := uiTemplates.ExecuteTemplate(&buf, name, data); err != nil {
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	w.Write(buf.Bytes())
}

func allowedMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return false
}

func (s *Station) serveUI(w http.ResponseWriter, r *http.Request) bool {
	switch r.URL.Path {
	case "/", "/ui/status", "/ui/library":
		if !allowedMethod(w, r, "GET") {
			return true
		}
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; media-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
			renderUI(w, "page", s.Status(), http.StatusOK)
		case "/ui/status":
			renderUI(w, "status", s.Status(), http.StatusOK)
		case "/ui/library":
			files, err := s.mediaFiles()
			view := libraryView{Files: files}
			if err != nil {
				view.Error = "Could not read the music folder."
			}
			renderUI(w, "library", view, http.StatusOK)
		}
		return true
	case "/assets/htmx.min.js", "/assets/app.js", "/assets/style.css":
		if !allowedMethod(w, r, "GET") {
			return true
		}
		name := strings.TrimPrefix(r.URL.Path, "/assets/")
		directory := "js"
		if strings.HasSuffix(name, ".css") {
			directory = "css"
		}
		data, err := web.Files.ReadFile("static/" + directory + "/" + name)
		if err != nil {
			http.NotFound(w, r)
			return true
		}
		contentType := "text/javascript; charset=utf-8"
		if strings.HasSuffix(name, ".css") {
			contentType = "text/css; charset=utf-8"
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(data)
		return true
	case "/api/media":
		if r.Method == "GET" {
			files, err := s.mediaFiles()
			if err != nil {
				s.actionResponse(w, r, 500, "Could not read the music folder.")
				return true
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			json.NewEncoder(w).Encode(files)
			return true
		}
		if r.Method != "POST" && r.Method != "DELETE" {
			w.Header().Set("Allow", "GET, POST, DELETE")
			http.Error(w, "method not allowed", 405)
			return true
		}
	case "/ui/upload", "/ui/delete", "/ui/next", "/api/next", "/ui/play", "/api/play", "/ui/seek", "/api/seek":
		if !allowedMethod(w, r, "POST") {
			return true
		}
	default:
		return false
	}
	// Reject browser cross-origin mutations, including simple multipart forms.
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" || !sameOrigin(r) {
		s.actionResponse(w, r, 403, "Files can only be managed from the radio station page.")
		return true
	}
	if s.config.MusicDir == "" && r.URL.Path != "/ui/next" && r.URL.Path != "/api/next" && r.URL.Path != "/ui/seek" && r.URL.Path != "/api/seek" {
		s.actionResponse(w, r, 503, "The music folder is not configured.")
		return true
	}
	var code int
	var message string
	if r.URL.Path == "/ui/next" || r.URL.Path == "/api/next" {
		code, message = s.nextTrack()
	} else if r.URL.Path == "/ui/seek" || r.URL.Path == "/api/seek" {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := r.ParseForm(); err != nil {
			s.actionResponse(w, r, 400, "Could not read the track position.")
			return true
		}
		seconds, err := strconv.ParseFloat(r.Form.Get("seconds"), 64)
		if err != nil {
			code, message = 400, "Enter a position in seconds."
		} else {
			code, message = s.seekTrack(r.Form.Get("track"), seconds)
		}
	} else if r.URL.Path == "/ui/play" || r.URL.Path == "/api/play" {
		code, message = s.selectTrack(r.Context(), r.URL.Query().Get("name"))
	} else if r.URL.Path == "/ui/upload" || r.Method == "POST" && r.URL.Path == "/api/media" {
		code, message = s.uploadMedia(w, r)
	} else {
		code, message = s.deleteMedia(r.URL.Query().Get("name"))
	}
	s.actionResponse(w, r, code, message)
	return true
}

func (s *Station) nextTrack() (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.track == "" || (s.state != "streaming" && s.state != "paused") {
		return 409, "No track is selected to skip. Connect to the stream first."
	}
	if s.skipRequested || s.pendingTrack != "" {
		return 409, "A track change is already in progress."
	}
	s.skipRequested = true
	s.pendingSeek = nil
	s.notifyAudienceLocked()
	s.log.Info("next track requested", "track", s.track)
	return 202, "Switching the shared stream to the next track."
}

func (s *Station) selectTrack(ctx context.Context, name string) (int, string) {
	if !validMediaName(name) {
		return 400, "Invalid MP3 filename."
	}
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	path := filepath.Join(s.config.MusicDir, name)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return 404, "The file has already been deleted."
	}
	if err != nil || !info.Mode().IsRegular() {
		return 400, "Only regular MP3 files can be played."
	}
	record, exists := s.library.files[path]
	if !exists || !record.valid || !sameVersion(record.info, info) {
		audio, err := mp3.InspectContext(ctx, path)
		if err != nil {
			return 422, "This MP3 is damaged or uses an unsupported format."
		}
		after, err := os.Lstat(path)
		if err != nil || !sameVersion(info, after) {
			return 409, "The file changed during validation. Select it again once copying is complete."
		}
		s.library.files[path] = fileRecord{info: info, valid: true, audio: audio}
		s.updateManagedPlaylist()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || (s.state != "streaming" && s.state != "paused") {
		return 409, "The radio station is currently unavailable."
	}
	s.pendingTrack = path
	s.skipRequested = true
	s.pendingSeek = nil
	s.notifyAudienceLocked()
	s.log.Info("track selection requested", "track", name)
	return 202, "Selected track “" + name + "”. Playback will continue in alphabetical order."
}

func (s *Station) seekTrack(track string, seconds float64) (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
		return 400, "The position must be a finite, non-negative number."
	}
	if s.closed || s.track == "" || s.durationFrames == 0 || (s.state != "streaming" && s.state != "paused") {
		return 409, "No track is currently available for seeking."
	}
	if track != s.track {
		return 409, "The track has changed. Choose a position in the current track."
	}
	if s.skipRequested || s.pendingTrack != "" {
		return 409, "Wait for the track change to complete."
	}
	duration := float64(s.durationFrames) * mp3.Samples / mp3.SampleRate
	if seconds > duration {
		return 400, "The position cannot exceed the track duration."
	}
	frame := int64(math.Round(seconds * mp3.SampleRate / mp3.Samples))
	if frame > s.durationFrames {
		frame = s.durationFrames
	}
	s.pendingSeek = &seekRequest{frame: frame}
	s.notifyAudienceLocked()
	return 202, "Seeking to the selected position for all listeners."
}

func sameOrigin(r *http.Request) bool {
	if r.Header.Get("Origin") == "" {
		return true
	} // CLI clients do not send Origin
	u, err := url.Parse(r.Header.Get("Origin"))
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return err == nil && u.Scheme == scheme && strings.EqualFold(u.Host, r.Host) && u.User == nil
}

func (s *Station) actionResponse(w http.ResponseWriter, r *http.Request, code int, message string) {
	n := notice{Message: message, Error: code >= 400}
	w.Header().Set("Cache-Control", "no-store")
	if strings.HasPrefix(r.URL.Path, "/ui/") {
		w.Header().Set("HX-Trigger", "libraryChanged")
		renderUI(w, "notice", n, code)
	} else {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(n)
	}
}

func (s *Station) mediaFiles() ([]mediaFile, error) {
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	entries, err := os.ReadDir(s.config.MusicDir)
	if err != nil {
		return nil, err
	}
	current := s.Status().Track
	files := make([]mediaFile, 0)
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 || !strings.EqualFold(filepath.Ext(e.Name()), ".mp3") {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		file := mediaFile{Name: e.Name(), Size: info.Size(), Current: e.Name() == current}
		if record, ok := s.library.files[filepath.Join(s.config.MusicDir, e.Name())]; ok && record.valid && record.audio != nil && sameVersion(record.info, info) {
			file.DurationSeconds = record.audio.DurationSeconds()
		}
		files = append(files, file)
	}
	sort.Slice(files, func(i, j int) bool { return trackLess(files[i].Name, files[j].Name) })
	return files, nil
}

func validMediaName(name string) bool {
	if name == "" || len(name) > 200 || strings.HasPrefix(name, ".") || strings.TrimSpace(name) != name || !strings.EqualFold(filepath.Ext(name), ".mp3") {
		return false
	}
	for _, c := range name {
		if unicode.IsControl(c) || strings.ContainsRune(`<>:"/\|?*`, c) {
			return false
		}
	}
	// Windows device names remain special even with an extension.
	stem := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	switch stem {
	case "CON", "PRN", "AUX", "NUL":
		return false
	}
	if len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '1' && stem[3] <= '9' {
		return false
	}
	return true
}

// Caller holds mediaMu. Keep playlist and admitted metadata in sync immediately,
// including when the generator is paused. Never revalidate unchanged audio here.
func (s *Station) updateManagedPlaylist() {
	paths := make([]string, 0, len(s.library.files))
	for path, record := range s.library.files {
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && record.valid && sameVersion(record.info, info) {
			paths = append(paths, path)
		}
	}
	sortTracks(paths)
	s.playlist.Update(paths)
	s.mu.Lock()
	s.tracks = len(paths)
	s.publishStatusLocked()
	s.mu.Unlock()
}

func (s *Station) uploadMedia(w http.ResponseWriter, r *http.Request) (int, string) {
	if !s.uploadMu.TryLock() {
		return 409, "An upload is already in progress. Wait for it to finish."
	}
	defer s.uploadMu.Unlock()
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	reader, err := r.MultipartReader()
	if err != nil {
		return 400, "Expected a multipart form containing MP3 files."
	}
	type staged struct {
		name, path string
		audio      *mp3.Info
	}
	var uploads []staged
	defer func() {
		for _, f := range uploads {
			os.Remove(f.path)
		}
	}()
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 413, "Could not read the upload. The request limit is 512 MB."
		}
		_, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		name := params["filename"] // do not silently strip traversal from client filenames
		if err != nil || part.FormName() != "files" || !validMediaName(name) {
			part.Close()
			return 400, "Choose an MP3 with a valid filename (no paths or special characters)."
		}
		if len(uploads) >= 20 {
			part.Close()
			return 400, "You can add up to 20 files per upload."
		}
		for _, f := range uploads {
			if strings.EqualFold(f.name, name) {
				part.Close()
				return 409, "Duplicate filename in the upload: " + name
			}
		}
		f, err := os.CreateTemp(s.config.MusicDir, ".radio-upload-*.tmp")
		if err != nil {
			part.Close()
			return 500, "Could not create the file. Check music folder permissions and available disk space."
		}
		uploads = append(uploads, staged{name: name, path: f.Name()})
		_, copyErr := io.Copy(f, part)
		closeErr := f.Close()
		part.Close()
		if copyErr != nil {
			if _, ok := copyErr.(*http.MaxBytesError); ok {
				return 413, "The upload limit is 512 MB per request."
			}
			return 400, "The upload was interrupted or there is not enough disk space."
		}
		if closeErr != nil {
			return 500, "Could not save the file."
		}
		audio, err := mp3.InspectContext(r.Context(), f.Name())
		if err != nil {
			return 422, "File “" + name + "” is unsupported: a valid MP3 with CBR 128/192 kbps, 44.1 kHz and two channels is required."
		}
		uploads[len(uploads)-1].audio = audio
	}
	if len(uploads) == 0 {
		return 400, "Select at least one MP3 file."
	}
	if r.Context().Err() != nil {
		return 400, "Upload cancelled."
	}
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	for _, f := range uploads {
		if _, err := os.Lstat(filepath.Join(s.config.MusicDir, f.name)); !os.IsNotExist(err) {
			return 409, "The file already exists or is inaccessible: " + f.name
		}
	}
	var published []string
	rollback := func() {
		for _, path := range published {
			os.Remove(path)
			delete(s.library.files, path)
		}
	}
	for _, f := range uploads {
		if err := os.Chmod(f.path, 0640); err != nil {
			rollback()
			return 500, "Could not set file permissions."
		}
		path := filepath.Join(s.config.MusicDir, f.name)
		// Hard-link publication is atomic and never overwrites an existing file.
		if err := os.Link(f.path, path); err != nil {
			rollback()
			return 500, "Could not add the file. Check permissions and hard link support."
		}
		published = append(published, path)
		info, err := os.Lstat(path)
		if err != nil {
			rollback()
			return 500, "Could not validate the saved file."
		}
		s.library.files[path] = fileRecord{info: info, valid: true, audio: f.audio}
		s.log.Info("MP3 uploaded", "track", f.name)
	}
	s.updateManagedPlaylist()
	return 201, fmt.Sprintf("Files added: %d. They have been added to the playback queue.", len(uploads))
}

func (s *Station) deleteMedia(name string) (int, string) {
	if !validMediaName(name) {
		return 400, "Invalid MP3 filename."
	}
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	path := filepath.Join(s.config.MusicDir, name)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return 404, "The file has already been deleted."
	}
	if err != nil || !info.Mode().IsRegular() {
		return 400, "Only regular MP3 files can be deleted."
	}
	if s.Status().Track == name {
		return 409, "This track is currently playing or paused. Delete it after the track changes."
	}
	s.mu.Lock()
	pending := s.pendingTrack == path
	s.mu.Unlock()
	if pending {
		return 409, "This track is queued to play. Wait for the track change."
	}
	// Only allow removal if another admitted, unchanged track is still on disk.
	other := false
	for p, record := range s.library.files {
		if p == path || !record.valid {
			continue
		}
		if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() && sameVersion(record.info, st) {
			other = true
			break
		}
	}
	if !other {
		return 409, "Cannot delete the last available track. Upload another MP3 first."
	}
	if err := os.Remove(path); err != nil {
		return 500, "Could not delete the file. Check music folder permissions."
	}
	delete(s.library.files, path)
	s.updateManagedPlaylist()
	s.log.Info("MP3 deleted", "track", name)
	return 200, "File “" + name + "” deleted."
}
