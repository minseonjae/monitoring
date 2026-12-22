package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"
)

// handleEvents streams live data with Server-Sent Events.
//
//	GET /api/events            overview when it changes (checked every second)
//	GET /api/events?host=ID    overview + that host's full detail
//	GET /api/events?docker=1   overview + the Docker page
//	...&ov=0                   a small "badge" event {"alerts": n} instead
//	                           of the overview, for pages without host cards
//
// SSE needs no extra library and survives reverse proxies; while at least one
// client is connected, agents are told to sample every second (liveInterval).
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	hostID := r.URL.Query().Get("host")
	docker := r.URL.Query().Get("docker") == "1"
	overview := r.URL.Query().Get("ov") != "0"
	if hostID != "" {
		if _, ok := s.state.Detail(hostID, time.Now()); !ok {
			writeErr(w, http.StatusNotFound, "호스트가 없습니다")
			return
		}
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // nginx: do not buffer the stream
	w.WriteHeader(http.StatusOK)
	// Come back after 1 s, not the browser's own 3 to 5: a restart of the
	// server is then over before the page calls the connection lost.
	fmt.Fprint(w, "retry: 1000\n\n")

	s.state.viewers.Add(1)
	defer s.state.viewers.Add(-1)

	send := func(event string, data []byte) error {
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return err
		}
		return rc.Flush()
	}
	// The stream ticks every second, but a frame equal to the one this
	// stream last sent (no new sample since; a NAS answering slowly) is
	// skipped, unless
	// liveResend has passed (keeps proxies from closing an idle stream).
	type sent struct {
		b  []byte
		at time.Time
	}
	last := map[string]sent{}
	sendNew := func(event string, b []byte, now time.Time) error {
		if p, ok := last[event]; ok && bytes.Equal(p.b, b) && now.Sub(p.at) < liveResend {
			return nil
		}
		last[event] = sent{b, now}
		return send(event, b)
	}
	frame := func(event, key string, now time.Time, build func() (any, bool)) error {
		b, err := s.liveFrame(key, now, build)
		if err != nil || b == nil {
			return err
		}
		return sendNew(event, b, now)
	}

	push := func() error {
		now := time.Now()
		var err error
		if overview {
			err = frame("overview", "overview", now, func() (any, bool) { return s.state.Overview(now), true })
		} else {
			err = frame("badge", "badge", now, func() (any, bool) { return map[string]int{"alerts": s.state.openAlerts()}, true })
		}
		if err != nil {
			return err
		}
		if docker {
			if err := frame("docker", "docker", now, func() (any, bool) { return s.state.Docker(now), true }); err != nil {
				return err
			}
		}
		if hostID != "" {
			b, err := s.liveFrame("host:"+hostID, now, func() (any, bool) { return s.state.Detail(hostID, now) })
			if err != nil {
				return err
			}
			if b == nil {
				gone, _ := json.Marshal(map[string]string{"id": hostID})
				return send("gone", gone)
			}
			return sendNew("host", b, now)
		}
		return nil
	}

	if push() != nil {
		return
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	// Re-check the session periodically so a logout or password change ends
	// streams that are already open.
	recheck := time.NewTicker(time.Minute)
	defer recheck.Stop()
	dbFails := 0
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.done:
			return
		case <-recheck.C:
			c, err := r.Cookie(sessionCookie)
			var u *user
			if err == nil {
				ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
				u, err = s.auth.sessionUser(ctx, c.Value)
				cancel()
				if err != nil {
					// The DB is unreachable, not the session gone: the stream
					// is served from memory, so keep it, but not for long
					// without knowing the session is still valid.
					log.Printf("세션 확인 실패: %v", err)
					if dbFails++; dbFails >= 5 {
						return
					}
					continue
				}
			}
			if u == nil {
				_ = send("logout", []byte(`{"ok":true}`))
				return
			}
			dbFails = 0
		case <-tick.C:
			if push() != nil {
				return
			}
		}
	}
}

// liveResend: an unchanged frame is sent again after this long. The page
// takes a longer silence for a lost server (SILENCE_MAX in app.js).
const liveResend = 15 * time.Second

// liveFrameTTL: how long a marshalled live payload is reused. Every open
// stream sends once a second; within this window they all share one
// build (state lock, sort, JSON) instead of each making its own.
const liveFrameTTL = 500 * time.Millisecond

type liveFrame struct {
	at   time.Time
	data []byte // nil: build reported nothing (host gone)
}

// liveFrames is shared by all streams of a State (one per process; tests
// may make several).
var liveFrames struct {
	mu     sync.Mutex
	st     *State
	frames map[string]liveFrame
}

// liveFrame returns the JSON for key, built at most liveFrameTTL ago.
func (s *Server) liveFrame(key string, now time.Time, build func() (any, bool)) ([]byte, error) {
	liveFrames.mu.Lock()
	defer liveFrames.mu.Unlock()
	if liveFrames.st != s.state {
		liveFrames.st, liveFrames.frames = s.state, map[string]liveFrame{}
	}
	if fr, ok := liveFrames.frames[key]; ok && !now.Before(fr.at) && now.Sub(fr.at) < liveFrameTTL {
		return fr.data, nil
	}
	var b []byte
	if v, ok := build(); ok {
		var err error
		if b, err = json.Marshal(v); err != nil {
			return nil, err
		}
	}
	if len(liveFrames.frames) > 256 { // host pages come and go
		for k, fr := range liveFrames.frames {
			if now.Sub(fr.at) >= liveFrameTTL {
				delete(liveFrames.frames, k)
			}
		}
	}
	liveFrames.frames[key] = liveFrame{at: now, data: b}
	return b, nil
}
