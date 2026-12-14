package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"pibod/internal/stats"
)

// sseStart sets SSE headers and returns a function that sends one JSON event.
func sseStart(w http.ResponseWriter) (send func(v any) error, ok bool) {
	f, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return nil, false
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	return func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return err
		}
		f.Flush()
		return nil
	}, true
}

// handleStatsStream sends a stats snapshot every 2 s. Each client has its own sampler,
// so nothing is sampled while nobody is watching.
func handleStatsStream(w http.ResponseWriter, r *http.Request) {
	send, ok := sseStart(w)
	if !ok {
		return
	}
	var s stats.Sampler
	s.Sample(r.Context()) // prime counters so the first event has real rates
	t := time.NewTimer(time.Second)
	defer t.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
			if err := send(s.Sample(r.Context())); err != nil {
				return
			}
			t.Reset(2 * time.Second)
		}
	}
}
