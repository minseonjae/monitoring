package server

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// firstEvents reads the first n events of a live stream as "name data".
func firstEvents(t *testing.T, srv *Server, query string, n int) []string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(srv.handleEvents))
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/api/events" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out []string
	var name string
	sc := bufio.NewScanner(resp.Body)
	for len(out) < n && sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			out = append(out, name+" "+strings.TrimPrefix(line, "data: "))
		}
	}
	return out
}

func TestEventsBadge(t *testing.T) {
	srv, st, _ := newTestServer(t)
	defer srv.CloseStreams()
	st.hosts["h"] = &hostState{id: "h", name: "h", alerts: []string{"a", "b"}}
	st.hosts["g"] = &hostState{id: "g", name: "g", alerts: []string{"c"}}
	if got := firstEvents(t, srv, "?ov=0&host=h", 2); len(got) != 2 || got[0] != `badge {"alerts":3}` || !strings.HasPrefix(got[1], `host {"id":"h"`) {
		t.Fatalf("ov=0: %q", got)
	}
	if got := firstEvents(t, srv, "", 1); len(got) != 1 || !strings.HasPrefix(got[0], `overview [{"id":"g"`) {
		t.Fatalf("default stream: %q", got)
	}
}

// All streams share one build of each payload within liveFrameTTL.
func TestLiveFrameShared(t *testing.T) {
	srv, _, _ := newTestServer(t)
	builds := 0
	build := func() (any, bool) { builds++; return map[string]int{"n": builds}, true }
	t0 := time.Now()
	for _, at := range []time.Duration{0, 100 * time.Millisecond, 400 * time.Millisecond} {
		if b, _ := srv.liveFrame("overview", t0.Add(at), build); string(b) != `{"n":1}` {
			t.Fatalf("at %v: %s", at, b)
		}
	}
	if b, _ := srv.liveFrame("overview", t0.Add(liveFrameTTL), build); string(b) != `{"n":2}` {
		t.Fatalf("not rebuilt after the TTL: %s", b)
	}
	if b, _ := srv.liveFrame("host:x", t0.Add(liveFrameTTL), func() (any, bool) { return nil, false }); b != nil {
		t.Fatalf("missing host: %s", b)
	}
}
