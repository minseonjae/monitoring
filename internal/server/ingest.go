package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"monitoring/internal/proto"
)

const (
	enrollTTL     = time.Hour
	maxPushBytes  = 4 << 20  // as sent (compressed or not)
	maxPushPlain  = 16 << 20 // after gunzip
	maxSmallBytes = 64 << 10
)

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// CreateEnrollToken issues a one-time token shown once in the dashboard.
func CreateEnrollToken(ctx context.Context, db *Store) (string, time.Time, error) {
	tok := randomToken(24)
	now := time.Now()
	exp := now.Add(enrollTTL)
	_, err := db.ExecContext(ctx, "INSERT INTO enroll_tokens (token_hash, created_at, expires_at) VALUES (?,?,?)",
		tokenHash(tok), now.Unix(), exp.Unix())
	return tok, exp, err
}

var errBadToken = errors.New("등록 토큰이 유효하지 않거나 만료됐습니다")

// handleEnroll: POST /api/agent/enroll {token, hostname} -> {host_id, secret}
func (s *Server) handleEnroll(w http.ResponseWriter, r *http.Request) {
	var req proto.EnrollRequest
	if err := decodeJSON(w, r, maxSmallBytes, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	name := text(strings.TrimSpace(req.Hostname), 128)
	if name == "" {
		name = "host"
	}

	hostID, secret := newUUID(), randomToken(32)
	now := time.Now()
	// Read first: wrong or spent tokens never open a write transaction.
	var valid int
	if err := s.db.QueryRowContext(r.Context(), "SELECT COUNT(*) FROM enroll_tokens WHERE token_hash=? AND used_at IS NULL AND expires_at > ?",
		tokenHash(req.Token), now.Unix()).Scan(&valid); err != nil {
		s.internalError(w, "enroll", err)
		return
	}
	if valid == 0 {
		writeErr(w, http.StatusForbidden, errBadToken.Error())
		return
	}
	err := withTx(r.Context(), s.db, func(tx *sql.Tx) error {
		// Claim the token atomically: only one request can flip used_at.
		res, err := tx.ExecContext(r.Context(), `UPDATE enroll_tokens SET used_at=?, host_id=?
			WHERE token_hash=? AND used_at IS NULL AND expires_at > ?`, now.Unix(), hostID, tokenHash(req.Token), now.Unix())
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errBadToken
		}
		_, err = tx.ExecContext(r.Context(), `INSERT INTO hosts (id, name, secret_hash, created_at) VALUES (?,?,?,?)`,
			hostID, name, tokenHash(secret), now.Unix())
		return err
	})
	if errors.Is(err, errBadToken) {
		writeErr(w, http.StatusForbidden, err.Error())
		return
	}
	if err != nil {
		s.internalError(w, "enroll", err)
		return
	}

	h := &hostState{id: hostID, name: name, createdAt: now.Unix()}
	copy(h.secretHash[:], tokenHash(secret))
	s.state.add(h)
	s.logf("호스트 등록: %q (%s)", name, hostID)
	writeJSON(w, http.StatusOK, proto.EnrollResponse{HostID: hostID, Secret: secret})
}

// handlePush: POST /api/agent/push, signed (see proto.SignMessage).
func (s *Server) handlePush(w http.ResponseWriter, r *http.Request) {
	hostID := r.Header.Get(proto.HdrHost)
	ts, err1 := strconv.ParseInt(r.Header.Get(proto.HdrTime), 10, 64)
	sig, err2 := hex.DecodeString(r.Header.Get(proto.HdrSig))
	if hostID == "" || err1 != nil || err2 != nil || len(sig) != sha256.Size {
		writeErr(w, http.StatusUnauthorized, "인증 실패: 서명이 없습니다 (에이전트를 새 버전으로 다시 설치하세요)")
		return
	}
	done, known := s.state.beginPush(hostID)
	if !known {
		writeErr(w, http.StatusUnauthorized, "인증 실패")
		return
	}
	if done == nil {
		w.Header().Set("Retry-After", "1")
		writeErr(w, http.StatusTooManyRequests, "전송이 너무 잦습니다")
		return
	}
	defer done()
	if r.ContentLength > maxPushBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "요청이 너무 큽니다")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPushBytes))
	if err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, "요청이 너무 큽니다")
		return
	}
	var pins []string
	if v := r.Header.Get(proto.HdrPins); v != "" && len(v) < 1024 {
		pins = strings.Split(v, ",")
	}
	now := time.Now()
	auth := s.state.AuthAgent(hostID, ts, sig, proto.SignMessage(r.Method, r.URL.Path, ts, body), pins, now)
	switch auth.res {
	case authBad:
		writeErr(w, http.StatusUnauthorized, "인증 실패")
		return
	case authClock:
		writeErr(w, http.StatusUnauthorized, proto.AuthClockPrefix+fmt.Sprintf("%s 이상 차이납니다 (서버 시각 %s). 이 호스트의 시간 동기화(NTP)를 확인하세요",
			proto.SignSkew, now.Format(time.RFC3339)))
		return
	case authReplay:
		writeErr(w, http.StatusUnauthorized, proto.AuthReplayMsg)
		return
	case authRate:
		w.Header().Set("Retry-After", "1")
		writeErr(w, http.StatusTooManyRequests, "전송이 너무 잦습니다")
		return
	}
	if auth.committed != nil {
		if _, err := s.db.ExecContext(r.Context(), "UPDATE hosts SET secret_hash=?, pending_secret=NULL WHERE id=?", auth.committed, hostID); err != nil {
			// Memory already uses the new key; on restart the DB still
			// holds it as pending and the next request commits it again.
			s.logf("새 비밀키 저장 실패 (%s): %v", hostID, err)
		} else {
			s.logf("호스트 비밀키 교체 완료: %s", hostID)
		}
	}

	// The signature covers the body as sent; only now is it unpacked.
	switch r.Header.Get("Content-Encoding") {
	case "", "identity":
	case "gzip":
		if body, err = gunzip(body, maxPushPlain); errors.Is(err, errTooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "요청이 너무 큽니다")
			return
		} else if err != nil {
			writeErr(w, http.StatusBadRequest, "요청 형식이 올바르지 않습니다")
			return
		}
	default:
		writeErr(w, http.StatusUnsupportedMediaType, "요청 형식이 올바르지 않습니다")
		return
	}
	// JSON can decode to far more memory than its size ("{}," is a whole
	// struct): bound the shape before decoding.
	if err := checkShape(body); err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, "요청이 너무 큽니다")
		return
	}
	var p proto.Push
	if err := json.Unmarshal(body, &p); err != nil {
		writeErr(w, http.StatusBadRequest, "요청 형식이 올바르지 않습니다")
		return
	}
	if len(p.Samples) > proto.MaxBatch {
		p.Samples = p.Samples[len(p.Samples)-proto.MaxBatch:]
	}
	if p.Static != nil {
		sanitizeStatic(p.Static)
	}

	// Keep only samples from a sane clock: the agent buffers at most ~25
	// min, and the signature already allows SignSkew either way, so a clock
	// that far ahead is accepted here too (buckets are cut by arrival time,
	// see Aggregator.Sweep).
	lo, hi := now.Add(-time.Hour).UnixMilli(), now.Add(proto.SignSkew).UnixMilli()
	valid := p.Samples[:0]
	ahead, behind := 0, 0
	for _, smp := range p.Samples {
		switch {
		case smp.TS > hi:
			ahead++
		case smp.TS < lo:
			behind++
		default:
			sanitizeSample(&smp)
			valid = append(valid, smp)
		}
	}
	p.Samples = valid
	if ahead+behind > 0 && s.state.clockLog(hostID, now) {
		s.logf("호스트 %s: 시각이 맞지 않는 샘플 %d개를 버렸습니다 (서버보다 앞선 것 %d개, 1시간 넘게 지난 것 %d개). 이 호스트의 시간 동기화(NTP)를 확인하세요",
			hostID, ahead+behind, ahead, behind)
	}

	if ra := s.agg.Busy(); ra > 0 && len(p.Samples) > 0 {
		// The DB is not taking writes. Show the samples live, but answer 503
		// so the agent keeps them and sends them again for storage. A push
		// without samples (the installer's credential check) has nothing to
		// store and still gets its 200.
		s.state.Ingest(hostID, &p, now)
		w.Header().Set("Retry-After", strconv.Itoa(ra))
		writeErr(w, http.StatusServiceUnavailable, "DB에 기록하지 못하는 중입니다. 잠시 후 다시 보내 주세요")
		return
	}

	needStatic := s.ingest(hostID, &p, now)
	writeJSON(w, http.StatusOK, proto.PushResponse{
		IntervalSec: s.state.Interval(), NeedStatic: needStatic, Docker: s.state.DockerOn(hostID),
		NewSecret: auth.sendSecret, Pins: s.agentPins(), Gzip: true,
	})
}

var (
	errTooLarge = errors.New("too large")
	gzReaders   sync.Pool
)

// gunzip unpacks b, refusing more than limit bytes of output.
func gunzip(b []byte, limit int64) ([]byte, error) {
	zr, _ := gzReaders.Get().(*gzip.Reader)
	var err error
	if zr == nil {
		zr, err = gzip.NewReader(bytes.NewReader(b))
	} else {
		err = zr.Reset(bytes.NewReader(b))
	}
	if err != nil {
		return nil, err
	}
	defer gzReaders.Put(zr)
	out, err := io.ReadAll(io.LimitReader(zr, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(out)) > limit {
		return nil, errTooLarge
	}
	return out, nil
}

// Push shape limits, far above any real host (a backlog piece of 300
// samples of a host with hundreds of containers stays well inside).
const (
	shapeDepth   = 8
	shapeArray   = 4096    // elements in one array
	shapeObjects = 1 << 18 // objects in the whole body
	shapeValues  = 1 << 20 // array elements in the whole body
)

// checkShape scans JSON for nesting, array lengths and object counts
// without decoding it, so a small body cannot decode to gigabytes. Syntax
// errors are left to the decoder.
func checkShape(b []byte) error {
	var arrays [shapeDepth + 1]int // elements so far per open array (-1: object)
	arrays[0] = -1
	depth, objects, values := 0, 0, 0
	inStr, esc := false, false
	for _, c := range b {
		if inStr {
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{', '[':
			if depth == shapeDepth {
				return errTooLarge
			}
			depth++
			arrays[depth] = -1
			if c == '[' {
				arrays[depth] = 0
			} else if objects++; objects > shapeObjects {
				return errTooLarge
			}
		case '}', ']':
			if depth > 0 {
				depth--
			}
		case ',':
			if arrays[depth] >= 0 {
				arrays[depth]++
				values++
				if arrays[depth] >= shapeArray || values > shapeValues {
					return errTooLarge
				}
			}
		}
	}
	return nil
}

// Per-sample caps, generous for real hosts (many-core servers, Docker
// hosts with hundreds of containers, Kubernetes nodes with many mounts).
const (
	maxCores      = 1024
	maxContainers = proto.MaxContainers
	maxItems      = 256 // disks, NICs, sensors, fans, SMART devices
	maxGPUs       = 64
)

// sanitizeSample bounds what one agent can send, so a buggy or hostile
// agent cannot make the shared multi-row INSERT fail for every host
// (MariaDB strict mode rejects out-of-range FLOATs and over-long strings),
// fill the server's memory with list entries, or put control characters
// into names that end up in logs and alerts.
func sanitizeSample(s *proto.Sample) {
	num := func(v *float64) {
		if math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 {
			*v = 0
		} else if *v > 1e15 {
			*v = 1e15
		}
	}
	opt := func(v *float64) {
		if v != nil {
			num(v)
		}
	}
	badTemp := func(v float64) bool { return math.IsNaN(v) || math.Abs(v) > 1000 }
	for _, v := range []*float64{&s.CPU, &s.DiskRead, &s.DiskWrite, &s.NetRx, &s.NetTx} {
		num(v)
	}
	s.Cores = capLen(s.Cores, maxCores)
	for i := range s.Cores {
		num(&s.Cores[i])
	}
	s.Load = capLen(s.Load, 3)
	for i := range s.Load {
		num(&s.Load[i])
	}
	opt(s.MHz)
	opt(s.PowerW)
	if s.TempCPU != nil && badTemp(*s.TempCPU) {
		s.TempCPU = nil
	}
	s.Temps = capLen(s.Temps, maxItems)
	for i := range s.Temps {
		s.Temps[i].Label = text(s.Temps[i].Label, 128)
		if badTemp(s.Temps[i].C) {
			s.Temps[i].C = 0
		}
	}
	s.Fans = capLen(s.Fans, maxItems)
	for i := range s.Fans {
		s.Fans[i].Label = text(s.Fans[i].Label, 128)
		s.Fans[i].RPM = min(max(s.Fans[i].RPM, 0), 1_000_000)
	}
	s.NICs = capLen(s.NICs, maxItems)
	for i := range s.NICs {
		n := &s.NICs[i]
		n.Name = text(n.Name, 128)
		num(&n.Rx)
		num(&n.Tx)
	}
	s.Disks = capLen(s.Disks, maxItems)
	for i := range s.Disks {
		d := &s.Disks[i]
		d.Mount, d.Device, d.FS = text(d.Mount, 255), text(d.Device, 255), text(d.FS, 64)
		d.Problem, d.Note = text(d.Problem, 64), text(d.Note, 64)
	}
	s.Smart = capLen(s.Smart, maxItems)
	for i := range s.Smart {
		d := &s.Smart[i]
		d.Device, d.Model, d.Protocol = text(d.Device, 128), text(d.Model, 128), text(d.Protocol, 16)
		d.Problem, d.Note = text(d.Problem, 64), text(d.Note, 64)
		if d.TempC != nil && badTemp(*d.TempC) {
			d.TempC = nil
		}
	}
	s.GPUs = capLen(s.GPUs, maxGPUs)
	for i := range s.GPUs {
		g := &s.GPUs[i]
		g.Name = text(g.Name, 128)
		opt(g.Util)
		opt(g.PowerW)
		if g.TempC != nil && badTemp(*g.TempC) {
			g.TempC = nil
		}
	}
	s.Containers = capLen(s.Containers, maxContainers)
	for i := range s.Containers {
		c := &s.Containers[i]
		c.ID, c.Name, c.Image, c.State = text(c.ID, 64), text(c.Name, 128), text(c.Image, 255), text(c.State, 32)
		for _, v := range []*float64{&c.CPU, &c.NetRx, &c.NetTx, &c.BlkRead, &c.BlkWrite} {
			num(v)
		}
		c.PIDs = max(c.PIDs, 0)
	}
	s.DockerErr = text(s.DockerErr, 512)
}

// sanitizeStatic does the same for the rarely sent host information.
func sanitizeStatic(st *proto.Static) {
	st.Hash, st.AgentVersion = text(st.Hash, 128), text(st.AgentVersion, 64)
	st.Hostname, st.OS, st.OSVersion = text(st.Hostname, 255), text(st.OS, 32), text(st.OSVersion, 255)
	st.Arch, st.CPUModel = text(st.Arch, 32), text(st.CPUModel, 255)
	st.CoreKinds, st.LPCores = text(st.CoreKinds, maxCores), capLen(st.LPCores, maxCores)
	st.CPUCores = min(max(st.CPUCores, 0), 1<<16)
	st.CPUThreads = min(max(st.CPUThreads, 0), 1<<16)
	if math.IsNaN(st.CPUMaxMHz) || st.CPUMaxMHz < 0 || st.CPUMaxMHz > 1e6 {
		st.CPUMaxMHz = 0
	}
	st.NICs = capLen(st.NICs, maxItems)
	for i := range st.NICs {
		n := &st.NICs[i]
		n.Name, n.MAC = text(n.Name, 128), text(n.MAC, 64)
		n.SpeedMbps, n.MTU = max(n.SpeedMbps, 0), max(n.MTU, 0)
		n.Addrs = capLen(n.Addrs, 64)
		for j := range n.Addrs {
			n.Addrs[j] = text(n.Addrs[j], 64)
		}
	}
}

// capLen keeps the first n entries. Copied, so an oversized array sent by
// the agent is not kept alive behind the short slice.
func capLen[T any](s []T, n int) []T {
	if len(s) <= n {
		return s
	}
	return slices.Clone(s[:n])
}

// text removes control characters (newlines, terminal escapes: these end up
// in logs, alerts and webhooks) and shortens s to at most n runes.
func text(s string, n int) string {
	if strings.IndexFunc(s, unicode.IsControl) >= 0 {
		s = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, s)
	}
	return clip(s, n)
}

// clip shortens s to at most n runes.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// ingest records a batch from any source (agent push or NAS poller).
func (s *Server) ingest(hostID string, p *proto.Push, now time.Time) (needStatic bool) {
	needStatic, memTotal, swapTotal, ok := s.state.Ingest(hostID, p, now)
	if !ok { // deleted while the push was in flight
		return false
	}
	for i := range p.Samples {
		s.agg.Add(hostID, &p.Samples[i], memTotal, swapTotal)
	}
	return needStatic
}

func withTx(ctx context.Context, db *Store, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func decodeJSON(w http.ResponseWriter, r *http.Request, limit int64, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		return errors.New("요청 형식이 올바르지 않습니다")
	}
	return nil
}
