package radio

import (
	"encoding/json"
	"net/http"
	"time"
)

const contentTypeHeader = "Content-Type"

func (s *Station) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if s.serveUI(w, r) {
			return
		}
		switch r.URL.Path {
		case "/radio.mp3", "/health", "/status":
		default:
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/radio.mp3":
			s.stream(w, r)
		case "/health":
			w.Header().Set(contentTypeHeader, "application/json")
			w.Header().Set("Cache-Control", "no-store")
			state := s.Status().State
			if state != "streaming" && state != "paused" {
				w.WriteHeader(http.StatusServiceUnavailable)
				json.NewEncoder(w).Encode(map[string]string{"status": "unavailable"})
			} else {
				json.NewEncoder(w).Encode(map[string]string{"status": "ready"})
			}
		case "/status":
			w.Header().Set(contentTypeHeader, "application/json")
			w.Header().Set("Cache-Control", "no-store")
			json.NewEncoder(w).Encode(s.Status())
		}
	})
}
func (s *Station) stream(w http.ResponseWriter, r *http.Request) {
	controller := http.NewResponseController(w)
	// Fail before committing a 200 if the writer cannot enforce per-write limits.
	if err := controller.SetWriteDeadline(time.Now().Add(s.config.WriteTimeout)); err != nil {
		http.Error(w, "write deadlines unavailable", http.StatusServiceUnavailable)
		return
	}
	l, err := s.subscribe()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	reason := "client disconnected"
	defer func() { s.unsubscribe(l, reason) }()
	// Wake a blocked Write/Flush on cancellation or queue overflow immediately.
	watchDone := make(chan struct{})
	watcherExited := make(chan struct{})
	go func() {
		defer close(watcherExited)
		select {
		case <-r.Context().Done():
		case <-l.done:
		case <-watchDone:
			return
		}
		controller.SetWriteDeadline(time.Now())
	}()
	defer func() { close(watchDone); <-watcherExited }()
	w.Header().Set(contentTypeHeader, "audio/mpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if err := controller.Flush(); err != nil {
		reason = "initial flush: " + err.Error()
		return
	}
	for {
		select {
		case <-l.done:
			return
		case <-r.Context().Done():
			return
		default:
		}
		select {
		case <-l.done:
			return
		case <-r.Context().Done():
			return
		case frame := <-l.frames:
			if err := controller.SetWriteDeadline(time.Now().Add(s.config.WriteTimeout)); err != nil {
				reason = "write deadline: " + err.Error()
				return
			}
			// Cancellation may have arrived just before refreshing the deadline.
			select {
			case <-l.done:
				controller.SetWriteDeadline(time.Now())
				return
			case <-r.Context().Done():
				controller.SetWriteDeadline(time.Now())
				return
			default:
			}
			if _, err := w.Write(frame); err != nil {
				reason = "audio write failed or timed out: " + err.Error()
				return
			}
			if err := controller.Flush(); err != nil {
				reason = "audio flush failed or timed out: " + err.Error()
				return
			}
		}
	}
}
