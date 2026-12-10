package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"monitoring/internal/proto"
)

const (
	secretA = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" // 43 chars, like the server's
	secretB = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
)

// pushReq is what the fake server saw in one request.
type pushReq struct {
	ts      int64
	gzip    bool
	secret  string // the accepted secret that signed it, "" if none
	samples []int64
	static  bool
}

type fakeServer struct {
	t   *testing.T
	srv *httptest.Server

	mu      sync.Mutex
	secrets []string // secrets whose signature is accepted
	reqs    []pushReq
	// handle answers a request; nil: 200 with {"interval":5}.
	handle func(w http.ResponseWriter, req pushReq)
}

func newFakeServer(t *testing.T) *fakeServer {
	f := &fakeServer{t: t, secrets: []string{secretA}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeServer) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	ts, _ := strconv.ParseInt(r.Header.Get(proto.HdrTime), 10, 64)
	sig, _ := hex.DecodeString(r.Header.Get(proto.HdrSig))
	req := pushReq{ts: ts, gzip: r.Header.Get("Content-Encoding") == "gzip"}
	f.mu.Lock()
	for _, s := range f.secrets {
		if hmac.Equal(proto.Sign(proto.SigningKey(s), proto.SignMessage(r.Method, r.URL.Path, ts, raw)), sig) {
			req.secret = s
		}
	}
	handle := f.handle
	f.mu.Unlock()
	body := raw
	if req.gzip {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			f.t.Errorf("bad gzip: %v", err)
			return
		}
		body, _ = io.ReadAll(zr)
	}
	var p struct {
		Static  json.RawMessage `json:"static"`
		Samples []struct {
			TS int64 `json:"ts"`
		} `json:"samples"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		f.t.Errorf("bad body: %v", err)
	}
	req.static = p.Static != nil
	for _, s := range p.Samples {
		req.samples = append(req.samples, s.TS)
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	if req.secret == "" {
		http.Error(w, `{"error":"인증 실패"}`, http.StatusUnauthorized)
		return
	}
	if handle != nil {
		handle(w, req)
		return
	}
	io.WriteString(w, `{"interval":5}`)
}

func (f *fakeServer) set(handle func(w http.ResponseWriter, req pushReq)) {
	f.mu.Lock()
	f.handle = handle
	f.mu.Unlock()
}

func (f *fakeServer) requests() []pushReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pushReq(nil), f.reqs...)
}

func (f *fakeServer) runner(t *testing.T) *Runner {
	cfg := &Config{Server: f.srv.URL, HostID: "h1", Secret: secretA}
	path := filepath.Join(t.TempDir(), "agent.json")
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	return NewRunner(cfg, path, f.srv.Client(), NewPinSet(nil), &Collector{})
}

var testStatic = &proto.Static{Hash: "h", Hostname: "test"}

// fill buffers samples with TS from..to-1, padded to about pad bytes each.
func fill(r *Runner, from, to, pad int) {
	for i := from; i < to; i++ {
		r.add(json.RawMessage(fmt.Sprintf(`{"ts":%d,"cpu":1,"docker_err":%q}`, i, strings.Repeat("x", pad))), testStatic)
	}
}

func sizes(reqs []pushReq) []int {
	var out []int
	for _, q := range reqs {
		out = append(out, len(q.samples))
	}
	return out
}

func TestPushBodyMatchesMarshal(t *testing.T) {
	s1, s2 := proto.Sample{TS: 1, CPU: 2}, proto.Sample{TS: 3, Cores: []float64{1, 2}}
	want, _ := json.Marshal(&proto.Push{Static: testStatic, Samples: []proto.Sample{s1, s2}})
	st, _ := json.Marshal(testStatic)
	b1, _ := json.Marshal(&s1)
	b2, _ := json.Marshal(&s2)
	if got := pushBody(st, []json.RawMessage{b1, b2}); !bytes.Equal(got, want) {
		t.Fatalf("got %s\nwant %s", got, want)
	}
	if got := pushBody(st, []json.RawMessage{b1, b2}); bodySize(st, []json.RawMessage{b1, b2}) != len(got) {
		t.Fatalf("bodySize %d != %d", bodySize(st, []json.RawMessage{b1, b2}), len(got))
	}
	for _, samples := range [][]json.RawMessage{{b1}, {b1, b2}, {}} {
		var ps []proto.Sample
		for _, b := range samples {
			var s proto.Sample
			json.Unmarshal(b, &s)
			ps = append(ps, s)
		}
		want, _ = json.Marshal(&proto.Push{Samples: ps})
		got := pushBody(nil, samples)
		if len(samples) > 0 && !bytes.Equal(got, want) {
			t.Fatalf("got %s\nwant %s", got, want)
		}
		if bodySize(nil, samples) != len(got) {
			t.Fatalf("bodySize %d != %d for %s", bodySize(nil, samples), len(got), got)
		}
	}
}

func TestRetryWaitBounds(t *testing.T) {
	for fails := 1; fails <= 40; fails++ {
		for _, limit := range []time.Duration{retryMax, retryMaxAuth} {
			ceil := min(limit, retryBase<<min(fails-1, 20))
			for range 50 {
				if w := retryWait(fails, limit); w < time.Second || w >= ceil {
					t.Fatalf("retryWait(%d, %v) = %v, want [1s, %v)", fails, limit, w, ceil)
				}
			}
		}
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for v, want := range map[string]time.Duration{
		"7":                    7 * time.Second,
		"-3":                   0,
		"bad":                  0,
		"99999999999999999999": 0,
		"86400":                retryMaxAuth,
		now.Add(30 * time.Second).Format(http.TimeFormat): 30 * time.Second,
	} {
		if got := parseRetryAfter(v, now); got != want {
			t.Errorf("parseRetryAfter(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestRetryAfterHonoured(t *testing.T) {
	f := newFakeServer(t)
	f.set(func(w http.ResponseWriter, _ pushReq) {
		w.Header().Set("Retry-After", "7")
		http.Error(w, "busy", http.StatusServiceUnavailable)
	})
	r := f.runner(t)
	fill(r, 0, 3, 0)
	if wait := r.drain(context.Background()); wait != 7*time.Second {
		t.Fatalf("503: wait %v, want 7s", wait)
	}
	if r.buffered() != 3 || r.fails != 1 {
		t.Fatalf("503: buffered %d fails %d, want 3 and 1", r.buffered(), r.fails)
	}
	// The server shows 503'd samples live: keep sending the whole batch (the
	// newest included), not a 1-sample probe of the oldest.
	r.drain(context.Background())
	if got := sizes(f.requests()); !reflect.DeepEqual(got, []int{3, 3}) {
		t.Fatalf("503: batch sizes %v, want [3 3]", got)
	}

	// 429 is the rate limit, not a failure: same batch size, no probe.
	f.set(func(w http.ResponseWriter, _ pushReq) {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "slow down", http.StatusTooManyRequests)
	})
	r.fails = 0
	if wait := r.drain(context.Background()); wait != 2*time.Second {
		t.Fatalf("429: wait %v, want 2s", wait)
	}
	if r.buffered() != 3 || r.fails != 0 {
		t.Fatalf("429: buffered %d fails %d, want 3 and 0", r.buffered(), r.fails)
	}
}

func TestBackoffProbeThenBackfill(t *testing.T) {
	f := newFakeServer(t)
	f.set(func(w http.ResponseWriter, _ pushReq) { http.Error(w, "down", http.StatusBadGateway) })
	r := f.runner(t)
	fill(r, 0, 10, 0)
	for i := 1; i <= 3; i++ {
		wait := r.drain(context.Background())
		if ceil := min(retryMax, retryBase<<(i-1)); wait < time.Second || wait >= ceil {
			t.Fatalf("failure %d: wait %v, want [1s, %v)", i, wait, ceil)
		}
	}
	if r.interval() != defaultInterval {
		t.Fatalf("interval %v after failures", r.interval())
	}
	f.set(nil)
	if wait := r.drain(context.Background()); wait != 0 || r.buffered() != 0 || r.fails != 0 {
		t.Fatalf("after recovery: wait %v buffered %d fails %d", wait, r.buffered(), r.fails)
	}
	// Full batch first, then 1-sample probes while failing, then the rest
	// oldest first: the server always sees time moving forward.
	reqs := f.requests()
	if got, want := sizes(reqs), []int{10, 1, 1, 1, 9}; !reflect.DeepEqual(got, want) {
		t.Fatalf("batch sizes %v, want %v", got, want)
	}
	if reqs[4].samples[0] != 1 || reqs[4].samples[8] != 9 {
		t.Fatalf("backfill %v, want 1..9", reqs[4].samples)
	}
}

func TestAuthFailureUsesLongBackoff(t *testing.T) {
	f := newFakeServer(t)
	f.secrets = nil // every request: 401
	r := f.runner(t)
	fill(r, 0, 2, 0)
	r.fails = 9 // already failing for a while
	if wait := r.drain(context.Background()); wait < time.Second || wait >= retryMaxAuth {
		t.Fatalf("401 wait %v, want [1s, %v)", wait, retryMaxAuth)
	}
	f.set(func(w http.ResponseWriter, _ pushReq) { http.Error(w, "no", http.StatusForbidden) })
	f.mu.Lock()
	f.secrets = []string{secretA}
	f.mu.Unlock()
	if wait := r.drain(context.Background()); wait < time.Second || wait >= retryMaxAuth {
		t.Fatalf("403 wait %v, want [1s, %v)", wait, retryMaxAuth)
	}
	if r.buffered() != 2 {
		t.Fatalf("buffered %d, want 2 (kept)", r.buffered())
	}
}

func TestHalveOn413(t *testing.T) {
	f := newFakeServer(t)
	f.set(func(w http.ResponseWriter, req pushReq) {
		if len(req.samples) > 40 {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
			return
		}
		io.WriteString(w, `{"interval":5}`)
	})
	r := f.runner(t)
	fill(r, 0, proto.MaxBatch, 0)
	for i := 0; i < 100 && r.buffered() > 0; i++ {
		if wait := r.drain(context.Background()); wait != 0 {
			t.Fatalf("413 must not back off, got %v", wait)
		}
	}
	reqs := f.requests()
	if got := sizes(reqs)[:4]; !reflect.DeepEqual(got, []int{300, 150, 75, 37}) {
		t.Fatalf("first sizes %v, want halving 300 150 75 37", got)
	}
	var got []int64
	for _, q := range reqs {
		if len(q.samples) <= 40 {
			got = append(got, q.samples...)
		}
	}
	if len(got) != proto.MaxBatch {
		t.Fatalf("delivered %d samples, want %d (none dropped)", len(got), proto.MaxBatch)
	}
	for i, ts := range got {
		if ts != int64(i) {
			t.Fatalf("delivered out of order at %d: %d", i, ts)
		}
	}
}

func TestDropOnlySingleRejected(t *testing.T) {
	f := newFakeServer(t)
	f.set(func(w http.ResponseWriter, _ pushReq) { http.Error(w, "too large", http.StatusRequestEntityTooLarge) })
	r := f.runner(t)
	fill(r, 0, 3, 0)
	r.drain(context.Background())
	if got, want := sizes(f.requests()), []int{3, 1, 1, 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sizes %v, want %v", got, want)
	}
	if r.buffered() != 0 {
		t.Fatalf("buffered %d, want 0", r.buffered())
	}
}

func TestHalveOnTimeout(t *testing.T) {
	f := newFakeServer(t)
	f.set(func(w http.ResponseWriter, req pushReq) {
		if len(req.samples) > 1 {
			time.Sleep(time.Second) // slow link: big bodies time out
		}
		io.WriteString(w, `{"interval":5}`)
	})
	r := f.runner(t)
	r.client = &http.Client{Timeout: 300 * time.Millisecond}
	fill(r, 0, 8, 0)
	if wait := r.drain(context.Background()); wait == 0 {
		t.Fatal("timeout must back off")
	}
	if r.limit != 4 || r.fails != 1 || r.buffered() != 8 {
		t.Fatalf("limit %d fails %d buffered %d, want 4 1 8", r.limit, r.fails, r.buffered())
	}
	// The probe gets through; the next batch is the halved size.
	r.drain(context.Background())
	if r.limit != 2 || r.buffered() != 7 {
		t.Fatalf("limit %d buffered %d, want 2 7", r.limit, r.buffered())
	}
}

func TestLastTSOnlyFromAcceptedAndResetAfter401(t *testing.T) {
	f := newFakeServer(t)
	f.secrets = nil
	r := f.runner(t)
	fill(r, 0, 1, 0)
	// A fast clock left the floor 9 h ahead; the server refuses it.
	future := time.Now().Add(9 * time.Hour).UnixMilli()
	r.lastTS = future
	r.drain(context.Background())
	if r.lastTS != 0 {
		t.Fatalf("lastTS %d after 401, want 0", r.lastTS)
	}
	if got := f.requests()[0].ts; got != future+1 {
		t.Fatalf("first ts %d, want floor+1", got)
	}

	f.mu.Lock()
	f.secrets = []string{secretA}
	f.mu.Unlock()
	r.drain(context.Background())
	reqs := f.requests()
	last := reqs[len(reqs)-1]
	if d := time.Since(time.UnixMilli(last.ts)); d < 0 || d > 10*time.Second {
		t.Fatalf("ts after 401 is %v from now, want the current clock", d)
	}
	if r.lastTS != last.ts {
		t.Fatalf("lastTS %d, want %d from the accepted request", r.lastTS, last.ts)
	}

	// A request that never got an answer does not raise the floor.
	f.srv.Close()
	fill(r, 1, 2, 0)
	r.lastTS = 123
	r.drain(context.Background())
	if r.lastTS != 123 {
		t.Fatalf("lastTS %d after transport error, want 123", r.lastTS)
	}
}

func TestGzipOnlyAfterServerAdvertises(t *testing.T) {
	f := newFakeServer(t)
	f.set(func(w http.ResponseWriter, _ pushReq) { io.WriteString(w, `{"interval":5,"gzip":true}`) })
	r := f.runner(t)
	fill(r, 0, 20, 1000) // > gzipMin
	r.drain(context.Background())
	fill(r, 20, 40, 1000)
	r.drain(context.Background())
	fill(r, 40, 41, 10) // small: never compressed
	r.drain(context.Background())
	reqs := f.requests()
	if len(reqs) != 3 || reqs[0].gzip || !reqs[1].gzip || reqs[2].gzip {
		t.Fatalf("gzip flags %+v, want plain, gzip, plain", reqs)
	}
	if reqs[1].secret != secretA || len(reqs[1].samples) != 20 {
		t.Fatalf("gzip request: secret %q samples %d", reqs[1].secret, len(reqs[1].samples))
	}

	// A server that advertised gzip but cannot read it: resend plain, drop nothing.
	f.set(func(w http.ResponseWriter, req pushReq) {
		if req.gzip {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		io.WriteString(w, `{"interval":5,"gzip":true}`)
	})
	fill(r, 41, 61, 1000)
	r.drain(context.Background())
	reqs = f.requests()[3:]
	if len(reqs) != 2 || !reqs[0].gzip || reqs[1].gzip || len(reqs[1].samples) != 20 || r.buffered() != 0 {
		t.Fatalf("fallback requests %+v, buffered %d", reqs, r.buffered())
	}
}

func TestResponseSizeLimit(t *testing.T) {
	f := newFakeServer(t)
	f.set(func(w http.ResponseWriter, _ pushReq) {
		io.WriteString(w, `{"interval":5,"pins":["`+strings.Repeat("a", 2*maxResponse)+`"]}`)
	})
	r := f.runner(t)
	fill(r, 0, 2, 0)
	if wait := r.drain(context.Background()); wait == 0 {
		t.Fatal("an oversized answer must count as a failure")
	}
	if r.buffered() != 2 {
		t.Fatalf("buffered %d, want 2 (kept for retry)", r.buffered())
	}
}

func TestKeyRotationFallsBackWhenServerForgot(t *testing.T) {
	f := newFakeServer(t)
	f.set(func(w http.ResponseWriter, _ pushReq) {
		io.WriteString(w, `{"interval":5,"new_secret":"`+secretB+`"}`)
	})
	r := f.runner(t)
	fill(r, 0, 1, 0)
	r.drain(context.Background())
	cfg, err := LoadConfig(r.cfgPath)
	if err != nil || cfg.Secret != secretB || cfg.PrevSecret != secretA {
		t.Fatalf("saved %+v %v, want secret B, prev A", cfg, err)
	}

	// The server dropped the rotation: it only knows A.
	f.set(nil)
	fill(r, 1, 2, 0)
	if wait := r.drain(context.Background()); wait == 0 {
		t.Fatal("401 must back off")
	}
	r.drain(context.Background())
	reqs := f.requests()
	if len(reqs) != 3 || reqs[1].secret != "" || reqs[2].secret != secretA {
		t.Fatalf("requests %+v, want B refused then A accepted", reqs)
	}
	if cfg, _ = LoadConfig(r.cfgPath); cfg.Secret != secretA || cfg.PrevSecret != "" {
		t.Fatalf("after fallback saved %+v, want secret A only", cfg)
	}
	if r.prevKey != nil || r.usePrev || !hmac.Equal(r.key, proto.SigningKey(secretA)) {
		t.Fatal("runner did not switch back to A")
	}
}

func TestKeyRotationConfirmed(t *testing.T) {
	f := newFakeServer(t)
	f.secrets = []string{secretA, secretB} // B pending on the server
	f.set(func(w http.ResponseWriter, req pushReq) {
		if req.secret == secretA {
			io.WriteString(w, `{"interval":5,"new_secret":"`+secretB+`"}`)
			return
		}
		io.WriteString(w, `{"interval":5}`)
	})
	r := f.runner(t)
	fill(r, 0, 1, 0)
	r.drain(context.Background())
	fill(r, 1, 2, 0)
	r.drain(context.Background())
	reqs := f.requests()
	if len(reqs) != 2 || reqs[1].secret != secretB {
		t.Fatalf("requests %+v, want the second signed with B", reqs)
	}
	cfg, _ := LoadConfig(r.cfgPath)
	if cfg.Secret != secretB || cfg.PrevSecret != "" || r.prevKey != nil {
		t.Fatalf("saved %+v, want B with no previous secret", cfg)
	}
}

func TestInvalidNewSecretIgnored(t *testing.T) {
	f := newFakeServer(t)
	f.set(func(w http.ResponseWriter, _ pushReq) {
		io.WriteString(w, `{"interval":5,"new_secret":"not a secret\n"}`)
	})
	r := f.runner(t)
	fill(r, 0, 1, 0)
	r.drain(context.Background())
	if cfg, _ := LoadConfig(r.cfgPath); cfg.Secret != secretA || cfg.PrevSecret != "" {
		t.Fatalf("saved %+v, want unchanged", cfg)
	}
	for s, ok := range map[string]bool{secretA: true, "short": false, strings.Repeat("a", 129): false, strings.Repeat("a", 40) + "\"": false} {
		if validSecret(s) != ok {
			t.Errorf("validSecret(%q) = %v", s, !ok)
		}
	}
}

func TestBufferBoundAndRemoveAfterTrim(t *testing.T) {
	r := NewRunner(&Config{Server: "https://x", HostID: "h", Secret: secretA}, "", nil, NewPinSet(nil), nil)
	ts := func(i int) string {
		var s struct{ TS int64 }
		json.Unmarshal(r.buf[i], &s)
		return strconv.FormatInt(s.TS, 10)
	}
	fill(r, 0, proto.MaxBatch+5, 0)
	if r.buffered() != proto.MaxBatch || r.head != 5 || ts(0) != "5" {
		t.Fatalf("buffered %d head %d first %s, want %d 5 5", r.buffered(), r.head, ts(0), proto.MaxBatch)
	}
	seq, _ := r.snapshot(10) // samples 5..14 in flight
	fill(r, proto.MaxBatch+5, proto.MaxBatch+8, 0)
	r.remove(seq, 10) // 5..7 were already dropped for room
	if r.buffered() != proto.MaxBatch-7 || ts(0) != "15" {
		t.Fatalf("buffered %d first %s, want %d 15", r.buffered(), ts(0), proto.MaxBatch-7)
	}
}

func TestConcurrentSampleAndSend(t *testing.T) {
	f := newFakeServer(t)
	r := f.runner(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		fill(r, 0, 400, 50)
	}()
	for {
		r.drain(context.Background())
		select {
		case <-done:
		default:
			continue
		}
		if r.buffered() == 0 {
			break
		}
	}
	last := int64(-1)
	for _, q := range f.requests() {
		for _, ts := range q.samples {
			if ts <= last {
				t.Fatalf("sample %d after %d", ts, last)
			}
			last = ts
		}
	}
	if last != 399 {
		t.Fatalf("last delivered %d, want 399", last)
	}
}

func TestCheckCredentials(t *testing.T) {
	f := newFakeServer(t)
	cfg := &Config{Server: f.srv.URL, HostID: "h1", Secret: secretA}
	if refused, err := CheckCredentials(context.Background(), cfg, f.srv.Client(), NewPinSet(nil)); refused || err != nil {
		t.Fatalf("valid: refused %v err %v", refused, err)
	}
	bad := &Config{Server: f.srv.URL, HostID: "h1", Secret: secretB}
	if refused, err := CheckCredentials(context.Background(), bad, f.srv.Client(), NewPinSet(nil)); !refused || err == nil {
		t.Fatalf("wrong secret: refused %v err %v", refused, err)
	}
	bad.PrevSecret = secretA // rotation the server dropped: the old key works
	if refused, err := CheckCredentials(context.Background(), bad, f.srv.Client(), NewPinSet(nil)); refused || err != nil {
		t.Fatalf("prev secret: refused %v err %v", refused, err)
	}

	// The service being upgraded signed a later time first: asked again.
	var calls atomic.Int32
	f.set(func(w http.ResponseWriter, _ pushReq) {
		if calls.Add(1) == 1 {
			writeAuthErr(w, proto.AuthReplayMsg)
			return
		}
		io.WriteString(w, `{"interval":5}`)
	})
	if refused, err := CheckCredentials(context.Background(), cfg, f.srv.Client(), NewPinSet(nil)); refused || err != nil || calls.Load() != 2 {
		t.Fatalf("replay: refused %v err %v after %d requests", refused, err, calls.Load())
	}
	// A wrong clock is not a refused key: warn, do not tell to re-enroll.
	f.set(func(w http.ResponseWriter, _ pushReq) {
		writeAuthErr(w, proto.AuthClockPrefix+"2m0s 이상 차이납니다")
	})
	refused, err := CheckCredentials(context.Background(), cfg, f.srv.Client(), NewPinSet(nil))
	if refused || !ClockRefused(err) || strings.Contains(err.Error(), "다시 등록") {
		t.Fatalf("clock: refused %v err %v", refused, err)
	}
	f.set(nil)

	f.srv.Close()
	if refused, err := CheckCredentials(context.Background(), cfg, f.srv.Client(), NewPinSet(nil)); refused || err == nil {
		t.Fatalf("unreachable: refused %v err %v", refused, err)
	}
}

func writeAuthErr(w http.ResponseWriter, msg string) {
	b, _ := json.Marshal(map[string]string{"error": msg})
	w.WriteHeader(http.StatusUnauthorized)
	w.Write(b)
}

// The old key's one chance is used up only by a verdict on it: a 429 (or
// 503, or no answer) leaves it for the next request. Each rotation gets its
// own chance, and a time refusal of the new key does not switch keys.
func TestKeyFallbackNeedsVerdict(t *testing.T) {
	ctx := context.Background()
	f := newFakeServer(t) // knows only A: the rotation to B was lost
	r := f.runner(t)
	rotated := Config{Server: f.srv.URL, HostID: "h1", Secret: secretB, PrevSecret: secretA}
	if err := SaveConfig(r.cfgPath, &rotated); err != nil {
		t.Fatal(err)
	}
	r.setConfig(&rotated)
	var calls atomic.Int32
	f.set(func(w http.ResponseWriter, _ pushReq) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			http.Error(w, `{"error":"전송이 너무 잦습니다"}`, http.StatusTooManyRequests)
			return
		}
		io.WriteString(w, `{"interval":5}`)
	})
	fill(r, 0, 1, 0)
	r.drain(ctx) // B: refused
	r.drain(ctx) // A: 429
	if !r.usePrev || r.prevTried {
		t.Fatalf("after 429: usePrev %v prevTried %v, want the old key tried again", r.usePrev, r.prevTried)
	}
	r.drain(ctx) // A: accepted
	reqs := f.requests()
	if len(reqs) != 3 || reqs[0].secret != "" || reqs[1].secret != secretA || reqs[2].secret != secretA {
		t.Fatalf("requests %+v, want B refused, A 429, A accepted", reqs)
	}
	if cfg, _ := LoadConfig(r.cfgPath); cfg.Secret != secretA || cfg.PrevSecret != "" {
		t.Fatalf("saved %+v, want back on A", cfg)
	}

	r.prevTried = true // used up during an earlier rotation
	r.setConfig(&rotated)
	if r.prevTried || r.usePrev {
		t.Fatal("a new rotation did not get its own fallback")
	}

	// Both keys known, but the request time is refused: keep the new key.
	f.mu.Lock()
	f.secrets = []string{secretA, secretB}
	f.mu.Unlock()
	f.set(func(w http.ResponseWriter, _ pushReq) { writeAuthErr(w, proto.AuthReplayMsg) })
	fill(r, 1, 2, 0)
	r.drain(ctx)
	if r.usePrev {
		t.Fatal("a replay refusal switched to the old key")
	}
}
