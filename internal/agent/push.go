package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"monitoring/internal/proto"
)

const (
	defaultInterval = 10 * time.Second // the server's idle interval
	pushTimeout     = 5 * time.Second

	// Retry waits after failed pushes: a random time up to 5, 10, 20 s ...
	// capped at retryMax, or at retryMaxAuth when the server refused this
	// host (401/403), which needs a person to fix.
	retryBase    = 5 * time.Second
	retryMax     = time.Minute
	retryMaxAuth = 5 * time.Minute

	// maxRounds bounds the requests per wake-up while a backlog drains, so a
	// backlog stays within the server's per-host burst.
	maxRounds = 4

	// maxResponse bounds what is read from a successful response.
	maxResponse = 1 << 20

	// gzipMin: smaller bodies are not worth compressing.
	gzipMin = 8 << 10
)

// PinSet is the list of accepted server pins; the push loop may replace it
// while connections are being made.
type PinSet struct{ p atomic.Pointer[[]string] }

func NewPinSet(pins []string) *PinSet {
	s := &PinSet{}
	s.Set(pins)
	return s
}

func (s *PinSet) Get() []string  { return *s.p.Load() }
func (s *PinSet) Set(p []string) { c := slices.Clone(p); s.p.Store(&c) }

// ValidPin checks the "sha256//<base64 of 32 bytes>" form.
func ValidPin(p string) bool {
	b64, ok := strings.CutPrefix(p, "sha256//")
	if !ok {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	return err == nil && len(raw) == sha256.Size
}

// validSecret accepts what the server issues (43 base64url characters) with
// room to spare, so junk from a broken responder is never saved.
func validSecret(s string) bool {
	if len(s) < 32 || len(s) > 128 {
		return false
	}
	for _, c := range []byte(s) {
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9':
		case c == '-' || c == '_' || c == '+' || c == '/' || c == '=':
		default:
			return false
		}
	}
	return true
}

// HTTPClient builds the client for the server. With pins, the server's
// certificate is trusted only if its public key matches one of them (the
// dashboard's self-signed agent port); otherwise system roots plus an
// optional internal CA are used.
func HTTPClient(caFile string, pins *PinSet) (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = 1
	tr.IdleConnTimeout = 90 * time.Second
	// Ping an HTTP/2 connection that has been silent for 15 s and drop it if
	// the ping goes unanswered, so a dead path (IP change, VPN reconnect) is
	// replaced in seconds instead of after the kernel's TCP timeout.
	tr.HTTP2 = &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 5 * time.Second}
	switch {
	case pins != nil && len(pins.Get()) > 0:
		tr.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
			// Chain and name checks are replaced by the pin check below.
			InsecureSkipVerify: true,
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("서버 인증서가 없습니다")
				}
				got := proto.PinOf(cs.PeerCertificates[0])
				if slices.Contains(pins.Get(), got) {
					return nil
				}
				return fmt.Errorf("서버 인증서 지문이 다릅니다 (받은 값 %s). 대시보드 주소가 맞는지, 인증서를 바꾸지 않았는지 확인하세요", got)
			},
		}
	case caFile != "":
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("CA 파일을 읽지 못했습니다: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("CA 파일에서 인증서를 찾지 못했습니다")
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &http.Client{Transport: tr, Timeout: pushTimeout}, nil
}

// Enroll exchanges a one-time token for this host's permanent credentials.
func Enroll(ctx context.Context, client *http.Client, server, token string) (*proto.EnrollResponse, error) {
	host, _ := os.Hostname()
	body, _ := json.Marshal(proto.EnrollRequest{Token: token, Hostname: host})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(server, "/")+proto.PathEnroll, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("등록 실패 (%s): %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	var out proto.EnrollResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CheckCredentials sends one signed push without samples, so `install` can
// refuse to reuse a config the server no longer accepts (host deleted,
// secret changed, address not allowed). refused is false when the server
// could not be reached, refused only the request's time (replay, clock) or
// had another problem; err then says why.
func CheckCredentials(ctx context.Context, cfg *Config, client *http.Client, pins *PinSet) (refused bool, err error) {
	r := NewRunner(cfg, "", client, pins, nil)
	body := []byte(`{"samples":[]}`)
	for try := 0; ; try++ {
		_, _, err = r.send(ctx, body, false, r.key)
		var he *httpError
		if !errors.As(err, &he) {
			return false, err // accepted, or no answer
		}
		if he.replayed() && try == 0 {
			// The service being upgraded still pushes with this key and
			// signed a later time first: ask once more with a fresh one.
			select {
			case <-ctx.Done():
				return false, err
			case <-time.After(time.Second):
			}
			continue
		}
		if he.keyRefused() && r.prevKey != nil {
			// The service falls back the same way (see applyServerChanges).
			_, _, err2 := r.send(ctx, body, false, r.prevKey)
			var he2 *httpError
			if !errors.As(err2, &he2) || !he2.keyRefused() && he2.code != http.StatusForbidden {
				return false, err2 // the old key works (or no verdict)
			}
		}
		return he.keyRefused() || he.code == http.StatusForbidden, err
	}
}

// Runner samples on the interval the server asks for and pushes batches.
//
// Sampling and sending run on separate goroutines: a slow or unreachable
// server must not delay or skip samples. The sampler owns the Collector and
// appends encoded samples to a bounded buffer; the sender drains it oldest
// first and owns everything about the connection (backoff, batch size,
// keys, config changes).
type Runner struct {
	cfg     *Config
	cfgPath string
	client  *http.Client
	pins    *PinSet
	col     *Collector // sampler goroutine only (SetDocker is atomic)
	url     string

	// Shared between sampler and sender.
	mu        sync.Mutex
	buf       []json.RawMessage // encoded samples, oldest first, at most MaxBatch
	head      uint64            // sequence number of buf[0]
	static    *proto.Static     // newest host description
	wake      chan struct{}     // a sample was buffered
	ivNs      atomic.Int64      // sampling interval
	ivChange  chan struct{}     // re-align the sampler to a new interval
	forceDisk atomic.Bool       // next sample must include disk usage

	encFailing bool // sampler only

	// Sender only.
	key, prevKey []byte // HMAC keys from cfg.Secret and cfg.PrevSecret
	usePrev      bool   // sign the next request with prevKey
	prevTried    bool   // the server gave its verdict on prevKey (this rotation)
	lastTS       int64  // signed timestamps must increase
	sentHash     string
	needStatic   bool
	gzipOK       bool // the server said it accepts gzip bodies
	gzipBroken   bool // ... but refused one: stay uncompressed
	zw           *gzip.Writer
	limit        int // samples per request: halved on timeouts and 413
	fails        int // failed attempts in a row
	// storeBusy: the last answer was the server's 503 + Retry-After (it
	// authenticated the push and shows it live, but cannot store it now).
	storeBusy   bool
	lastErrKind int // HTTP status of the last logged failure, 0 = network
	failing     bool
	saveFailing bool
	badSecret   bool
	batch       []json.RawMessage // reused copy of the samples being sent
}

func NewRunner(cfg *Config, cfgPath string, client *http.Client, pins *PinSet, col *Collector) *Runner {
	r := &Runner{
		cfgPath:    cfgPath,
		client:     client,
		pins:       pins,
		col:        col,
		url:        strings.TrimRight(cfg.Server, "/") + proto.PathPush,
		buf:        make([]json.RawMessage, 0, proto.MaxBatch),
		wake:       make(chan struct{}, 1),
		ivChange:   make(chan struct{}, 1),
		needStatic: true,
		limit:      proto.MaxBatch,
	}
	r.ivNs.Store(int64(defaultInterval))
	r.setConfig(cfg)
	return r
}

// setConfig switches to cfg and the signing keys derived from it.
func (r *Runner) setConfig(cfg *Config) {
	if r.cfg == nil || cfg.PrevSecret != r.cfg.PrevSecret {
		r.usePrev, r.prevTried = false, false // each rotation gets its own fallback
	}
	r.cfg = cfg
	r.key = proto.SigningKey(cfg.Secret)
	r.prevKey = nil
	if cfg.PrevSecret != "" {
		r.prevKey = proto.SigningKey(cfg.PrevSecret)
	}
}

// Run blocks until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) error {
	log.Printf("수집 시작: 서버 %s, 호스트 %s", r.cfg.Server, r.cfg.HostID)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.sampleLoop(ctx)
	}()
	r.sendLoop(ctx)
	<-done
	return nil
}

func (r *Runner) interval() time.Duration { return time.Duration(r.ivNs.Load()) }

func (r *Runner) setInterval(iv time.Duration) {
	if r.ivNs.Swap(int64(iv)) != int64(iv) {
		select {
		case r.ivChange <- struct{}{}:
		default:
		}
	}
}

func (r *Runner) sampleLoop(ctx context.Context) {
	t := time.NewTimer(time.Hour)
	defer t.Stop()
	for {
		// Align to whole multiples of the interval so samples from all hosts
		// fall into the same 10 s buckets on the server.
		iv := r.interval()
		t.Reset(time.Until(time.Now().Truncate(iv).Add(iv)))
		select {
		case <-ctx.Done():
			return
		case <-r.ivChange:
			continue // e.g. live view opened: switch to 1 s now
		case <-t.C:
		}
		r.collect(time.Now())
	}
}

// collect takes one sample and buffers it, encoded once: retries and split
// batches then only copy bytes.
func (r *Runner) collect(now time.Time) {
	if r.forceDisk.Swap(false) {
		r.col.ForceDiskUsage()
	}
	s := r.col.Sample(now)
	st := r.col.Static()
	b, err := json.Marshal(&s)
	if err != nil {
		if !r.encFailing {
			log.Printf("전송 데이터 생성 실패 (이 샘플은 버림): %v", err)
			r.encFailing = true
		}
		return
	}
	r.encFailing = false
	r.add(b, st)
}

func (r *Runner) add(b json.RawMessage, st *proto.Static) {
	r.mu.Lock()
	if len(r.buf) >= proto.MaxBatch { // server unreachable too long: keep newest
		n := copy(r.buf, r.buf[1:])
		r.buf[n] = nil
		r.buf = r.buf[:n]
		r.head++
	}
	r.buf = append(r.buf, b)
	r.static = st
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// snapshot copies up to n of the oldest buffered samples into r.batch.
func (r *Runner) snapshot(n int) (seq uint64, st *proto.Static) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.batch = append(r.batch[:0], r.buf[:min(n, len(r.buf))]...)
	return r.head, r.static
}

// remove drops samples seq..seq+n-1 (sent or rejected) unless the sampler
// already dropped them to make room.
func (r *Runner) remove(seq uint64, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if end := seq + uint64(n); end > r.head {
		k := int(min(end-r.head, uint64(len(r.buf))))
		m := copy(r.buf, r.buf[k:])
		clear(r.buf[m:])
		r.buf = r.buf[:m]
		r.head += uint64(k)
	}
}

func (r *Runner) buffered() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.buf)
}

func (r *Runner) sendLoop(ctx context.Context) {
	t := time.NewTimer(time.Hour)
	defer t.Stop()
	var wait time.Duration
	for {
		if wait > 0 {
			t.Reset(wait)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		} else {
			select {
			case <-ctx.Done():
				return
			case <-r.wake:
			}
		}
		wait = r.drain(ctx)
	}
}

// maxPushBody keeps each request well under the server's 4 MiB limit.
const maxPushBody = 2 << 20

// drain sends buffered samples oldest first until the buffer is empty or a
// few requests were made. It returns how long to wait before the next try;
// 0 means "when the next sample arrives".
func (r *Runner) drain(ctx context.Context) time.Duration {
	for range maxRounds {
		n := r.limit
		if r.fails > 0 && !r.storeBusy {
			n = 1 // probe with the oldest sample until the server answers again
		}
		// While the server cannot store (503), the full batch still goes out
		// at its pace and all stay buffered for storage once it recovers.
		// Its live view moves on while the batch reaches the newest sample;
		// a backlog cut to maxPushBody does not, and the newest cannot be
		// sent ahead of it (the server aggregates each host in time order).
		seq, st := r.snapshot(n)
		batch := r.batch
		if len(batch) == 0 {
			return 0
		}
		var static []byte
		if st != nil && (r.needStatic || st.Hash != r.sentHash) {
			static, _ = json.Marshal(st)
		}
		for len(batch) > 1 && bodySize(static, batch) > maxPushBody {
			batch = batch[:(len(batch)+1)/2]
		}
		n = len(batch)
		body := pushBody(static, batch)
		gz := false
		if r.gzipOK && !r.gzipBroken && len(body) >= gzipMin {
			if z, err := r.compress(body); err == nil {
				body, gz = z, true
			}
		}
		withPrev := r.usePrev && r.prevKey != nil
		key := r.key
		if withPrev {
			key = r.prevKey
		}

		resp, connPin, err := r.send(ctx, body, gz, key)
		if ctx.Err() != nil {
			return 0
		}
		var he *httpError
		errors.As(err, &he)
		if withPrev && (err == nil || he != nil && he.keyRefused()) {
			// Accepted or refused: the old key had its one chance. Any other
			// answer (429, 503, a time refusal, no answer) says nothing
			// about it, so the next request tries it again.
			r.usePrev, r.prevTried = false, true
		}
		if err != nil {
			wait, again := r.failed(err, he, seq, n, gz)
			if !again {
				return wait
			}
			continue
		}

		r.remove(seq, n)
		r.fails, r.storeBusy = 0, false
		if r.failing {
			log.Printf("전송 복구 (남은 보관 샘플 %d개는 이어서 보냅니다)", r.buffered())
			r.failing = false
		}
		if n >= r.limit {
			r.limit = min(2*r.limit, proto.MaxBatch)
		}
		if static != nil {
			r.sentHash = st.Hash
		}
		if resp.NeedStatic && !r.needStatic {
			r.forceDisk.Store(true)
		}
		r.needStatic = resp.NeedStatic
		r.gzipOK = resp.Gzip
		if r.col != nil {
			r.col.SetDocker(resp.Docker)
		}
		r.applyServerChanges(resp, connPin, withPrev)
		if iv := time.Duration(resp.IntervalSec) * time.Second; iv >= time.Second && iv <= time.Minute {
			r.setInterval(iv)
		}
	}
	return 0
}

// failed handles an unsuccessful push of the n samples starting at seq.
// again: try the next request now; otherwise wait before trying again.
func (r *Runner) failed(err error, he *httpError, seq uint64, n int, gz bool) (wait time.Duration, again bool) {
	r.storeBusy = he != nil && he.code == http.StatusServiceUnavailable && he.retryAfter > 0
	if he == nil { // network error, timeout or unreadable answer
		if n > 1 {
			r.limit = max(1, n/2) // a smaller body may get through a slow link
		}
		return r.backoff(err, 0, retryMax), false
	}
	switch he.code {
	case http.StatusTooManyRequests: // rate limit: not a failure
		return max(he.retryAfter, time.Second), false
	case http.StatusRequestEntityTooLarge: // e.g. a proxy's body limit
		if n > 1 {
			r.limit = max(1, n/2)
			return 0, true
		}
		log.Printf("서버가 샘플 1개를 거부해 버립니다: %v", err)
		r.remove(seq, 1)
		return 0, true
	case http.StatusBadRequest:
		if gz {
			// Said it accepts gzip, then could not read it: stop compressing.
			r.gzipBroken = true
			return 0, true
		}
		// Malformed for the server: sending the same body again cannot
		// succeed and would block everything behind it.
		log.Printf("서버가 샘플 %d개를 거부해 버립니다: %v", n, err)
		r.remove(seq, n)
		return 0, true
	case http.StatusUnauthorized:
		// The next request is signed with the current clock (see send), and
		// after a key rotation the previous secret gets one chance when the
		// server refused the key itself (not the request's time).
		if r.prevKey != nil && !r.prevTried && he.keyRefused() {
			r.usePrev = true
		}
		return r.backoff(err, he.code, retryMaxAuth), false
	case http.StatusForbidden:
		return r.backoff(err, he.code, retryMaxAuth), false
	}
	wait = r.backoff(err, he.code, retryMax)
	if he.code == http.StatusServiceUnavailable && he.retryAfter > 0 {
		wait = he.retryAfter
	}
	return wait, false
}

// backoff counts a failure, logs it once per kind, and returns a random
// wait up to 5, 10, 20 s ... capped at limit (full jitter, at least 1 s), so
// agents that lost the server do not all come back at the same instant.
func (r *Runner) backoff(err error, kind int, limit time.Duration) time.Duration {
	r.fails++
	if !r.failing || kind != r.lastErrKind {
		log.Printf("전송 실패 (최근 %d개까지 보관하며 재시도): %v", proto.MaxBatch, err)
		r.failing, r.lastErrKind = true, kind
	}
	r.setInterval(defaultInterval) // nobody can be watching live
	return retryWait(r.fails, limit)
}

func retryWait(fails int, limit time.Duration) time.Duration {
	d := limit
	if fails <= 10 {
		d = min(limit, retryBase<<max(fails-1, 0))
	}
	return time.Second + rand.N(d-time.Second)
}

// bodySize is len(pushBody(static, samples)).
func bodySize(static []byte, samples []json.RawMessage) int {
	n := len(`{"samples":[]}`) + max(len(samples)-1, 0) // commas
	if static != nil {
		n += len(`"static":,`) + len(static)
	}
	for _, s := range samples {
		n += len(s)
	}
	return n
}

// pushBody is the JSON of proto.Push built from pre-encoded parts.
func pushBody(static []byte, samples []json.RawMessage) []byte {
	b := make([]byte, 0, bodySize(static, samples))
	b = append(b, '{')
	if static != nil {
		b = append(b, `"static":`...)
		b = append(b, static...)
		b = append(b, ',')
	}
	b = append(b, `"samples":[`...)
	for i, s := range samples {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, s...)
	}
	return append(b, "]}"...)
}

// compress gzips body into a new slice (the transport may still read the
// previous request's body after Do returns).
func (r *Runner) compress(body []byte) ([]byte, error) {
	var out bytes.Buffer
	out.Grow(len(body) / 4)
	if r.zw == nil {
		r.zw, _ = gzip.NewWriterLevel(&out, gzip.BestSpeed)
	} else {
		r.zw.Reset(&out)
	}
	if _, err := r.zw.Write(body); err != nil {
		return nil, err
	}
	if err := r.zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// httpError: the server (or a proxy) answered with something other than 200.
type httpError struct {
	code       int
	msg        string
	retryAfter time.Duration
}

func (e *httpError) Error() string {
	if e.keyRefused() {
		return fmt.Sprintf("서버가 이 호스트의 인증을 거부했습니다 (%s). 대시보드에서 삭제됐다면 다시 등록하세요", e.msg)
	}
	return fmt.Sprintf("%d %s: %s", e.code, http.StatusText(e.code), e.msg)
}

// replayed and clockOff are 401s for a valid signature whose time the
// server refused: another process with this key (the running service
// during an upgrade) signed a later time first, or the clock is off.
func (e *httpError) replayed() bool {
	return e.code == http.StatusUnauthorized && e.msg == proto.AuthReplayMsg
}

func (e *httpError) clockOff() bool {
	return e.code == http.StatusUnauthorized && strings.HasPrefix(e.msg, proto.AuthClockPrefix)
}

// keyRefused: a 401 that is not about the time, i.e. the server does not
// accept this host ID and key.
func (e *httpError) keyRefused() bool {
	return e.code == http.StatusUnauthorized && !e.replayed() && !e.clockOff()
}

// ClockRefused reports whether err is the server refusing a push because
// this host's clock is too far from its own.
func ClockRefused(err error) bool {
	var he *httpError
	return errors.As(err, &he) && he.clockOff()
}

// parseRetryAfter reads a Retry-After header (seconds or an HTTP date),
// capped so a broken value cannot stop the agent for long.
func parseRetryAfter(v string, now time.Time) time.Duration {
	var d time.Duration
	if s, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
		d = time.Duration(max(s, 0)) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = max(t.Sub(now), 0)
	}
	return min(d, retryMaxAuth)
}

// applyServerChanges saves what a successful answer changes in the config:
// the end of a key rotation, a rotated secret, or a new pin list.
// withPrev: the request was signed with the previous secret.
func (r *Runner) applyServerChanges(resp *proto.PushResponse, connPin string, withPrev bool) {
	// First what this answer proves about the keys.
	fixed := *r.cfg
	switch {
	case withPrev:
		// The server accepted the old secret, so it never kept the new one
		// (the rotation failed on its side): go back.
		fixed.Secret, fixed.PrevSecret = r.cfg.PrevSecret, ""
		log.Print("서버가 새 비밀키를 모릅니다. 이전 비밀키로 되돌립니다")
	case r.cfg.PrevSecret != "":
		// Signed with the new secret and accepted: the rotation is done.
		fixed.PrevSecret = ""
	}
	next := fixed
	if s := resp.NewSecret; s != "" && s != fixed.Secret {
		if validSecret(s) {
			// Keep the old secret until the server confirms the new one.
			next.Secret, next.PrevSecret = s, fixed.Secret
		} else if !r.badSecret {
			log.Printf("서버가 보낸 비밀키 형식이 올바르지 않아 무시합니다 (길이 %d)", len(s))
			r.badSecret = true
		}
	}
	// Only when pinning, and only a list that includes the certificate we
	// just talked to: the server cannot lock us out by mistake.
	if len(r.cfg.Pins) > 0 && len(resp.Pins) > 0 && !slices.Equal(resp.Pins, r.cfg.Pins) &&
		slices.Contains(resp.Pins, connPin) && !slices.ContainsFunc(resp.Pins, func(p string) bool { return !ValidPin(p) }) {
		next.Pins = slices.Clone(resp.Pins)
	}
	if next.Secret == r.cfg.Secret && next.PrevSecret == r.cfg.PrevSecret && slices.Equal(next.Pins, r.cfg.Pins) {
		return
	}
	if err := SaveConfig(r.cfgPath, &next); err != nil {
		// Keep using what works; the server sends a new secret or pins again
		// next time. Logged once: a pending secret comes with every answer.
		if !r.saveFailing {
			log.Printf("서버가 보낸 설정 변경을 저장하지 못했습니다 (계속 기존 설정 사용): %v", err)
			r.saveFailing = true
		}
		r.setConfig(&fixed)
		return
	}
	r.saveFailing = false
	old := r.cfg
	r.setConfig(&next)
	if next.Secret != fixed.Secret {
		log.Print("서버 요청으로 비밀키를 교체했습니다")
	}
	if !slices.Equal(next.Pins, old.Pins) {
		r.pins.Set(next.Pins)
		log.Printf("서버 인증서 목록을 갱신했습니다: %v", next.Pins)
	}
}

// send makes one signed push request with key.
func (r *Runner) send(ctx context.Context, body []byte, gz bool, key []byte) (*proto.PushResponse, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	ts := max(time.Now().UnixMilli(), r.lastTS+1)
	req.Header.Set("Content-Type", "application/json")
	if gz {
		req.Header.Set("Content-Encoding", "gzip")
	}
	req.Header.Set(proto.HdrHost, r.cfg.HostID)
	req.Header.Set(proto.HdrTime, strconv.FormatInt(ts, 10))
	req.Header.Set(proto.HdrSig, hex.EncodeToString(proto.Sign(key, proto.SignMessage(http.MethodPost, req.URL.Path, ts, body))))
	if p := r.pins.Get(); len(p) > 0 {
		req.Header.Set(proto.HdrPins, strings.Join(p, ","))
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	// The timestamp floor only rises from answers the server gives after
	// accepting the signature (200, 400, and 413/503 for a body it could not
	// unpack or store; a 413 is retried at once and must not reuse ts). A
	// refused or lost request must not raise it: a clock that ran fast and
	// was corrected would otherwise sign in the future, and be refused,
	// until real time caught up. After a 401 the next request is signed with
	// the current clock.
	switch resp.StatusCode {
	case http.StatusOK, http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusServiceUnavailable:
		r.lastTS = ts
	case http.StatusUnauthorized:
		r.lastTS = 0
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		e := &httpError{code: resp.StatusCode, msg: strings.TrimSpace(string(b))}
		var j struct{ Error string }
		if json.Unmarshal(b, &j) == nil && j.Error != "" {
			e.msg = j.Error
		}
		if v := resp.Header.Get("Retry-After"); v != "" {
			e.retryAfter = parseRetryAfter(v, time.Now())
		}
		return nil, "", e
	}
	var out proto.PushResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(&out); err != nil {
		return nil, "", fmt.Errorf("서버 응답을 읽지 못했습니다: %w", err)
	}
	connPin := ""
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		connPin = proto.PinOf(resp.TLS.PeerCertificates[0])
	}
	return &out, connPin, nil
}
