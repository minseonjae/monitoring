package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"monitoring/internal/proto"
)

// The agent port is HTTPS with a self-signed certificate made on first
// start and kept in the DB. Agents trust it by its public-key pin, given in
// the install command, so no domain or CA is needed.

const (
	settingAgentTLS     = "agent_tls"
	settingAgentTLSNext = "agent_tls_next"
	agentCertLife       = 20 * 365 * 24 * time.Hour
)

type agentCert struct {
	cert *tls.Certificate
	pin  string
}

type storedCert struct {
	Cert string `json:"cert"`
	Key  string `json:"key"`
}

// agentTLS holds the certificate in use and, while a change is prepared,
// the next one. Handshakes read cur without locking.
type agentTLS struct {
	mu   sync.Mutex // serialises changes
	cur  atomic.Pointer[agentCert]
	next atomic.Pointer[agentCert]
}

func newCert() (*agentCert, storedCert, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, storedCert{}, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	now := time.Now()
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "monitoring agent endpoint"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(agentCertLife),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return nil, storedCert{}, err
	}
	kder, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, storedCert{}, err
	}
	sc := storedCert{
		Cert: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		Key:  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder})),
	}
	ac, err := parseCert(sc)
	return ac, sc, err
}

func parseCert(sc storedCert) (*agentCert, error) {
	c, err := tls.X509KeyPair([]byte(sc.Cert), []byte(sc.Key))
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return nil, err
	}
	c.Leaf = leaf
	return &agentCert{cert: &c, pin: proto.PinOf(leaf)}, nil
}

func loadCert(ctx context.Context, db *Store, k string) (*agentCert, error) {
	var raw string
	err := db.QueryRowContext(ctx, "SELECT v FROM settings WHERE k=?", k).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sc storedCert
	if err := json.Unmarshal([]byte(raw), &sc); err != nil {
		return nil, fmt.Errorf("%s 형식 오류: %w", k, err)
	}
	return parseCert(sc)
}

func saveCert(ctx context.Context, db *Store, k string, sc storedCert) error {
	b, _ := json.Marshal(sc)
	_, err := db.ExecContext(ctx, "INSERT INTO settings (k, v) VALUES (?, ?)"+db.upsertTail([]string{"v"}), k, string(b))
	return err
}

// InitAgentTLS loads the agent-port certificate, creating it on first start.
func (s *Server) InitAgentTLS(ctx context.Context) error {
	cur, err := loadCert(ctx, s.db, settingAgentTLS)
	if err != nil {
		return err
	}
	if cur == nil {
		var sc storedCert
		if cur, sc, err = newCert(); err != nil {
			return err
		}
		if err := saveCert(ctx, s.db, settingAgentTLS, sc); err != nil {
			return err
		}
		log.Printf("수집 포트 인증서를 만들었습니다: %s", cur.pin)
	}
	s.tls.cur.Store(cur)
	next, err := loadCert(ctx, s.db, settingAgentTLSNext)
	if err != nil {
		log.Printf("준비 중인 수집 인증서를 읽지 못해 버립니다: %v", err)
		next = nil
	}
	s.tls.next.Store(next)
	return nil
}

// AgentTLSConfig is the agent listener's TLS setup.
func (s *Server) AgentTLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return s.tls.cur.Load().cert, nil
		},
	}
}

// AgentPin is the current certificate's pin.
func (s *Server) AgentPin() string { return s.tls.cur.Load().pin }

// agentPins: what agents should accept now (current first).
func (s *Server) agentPins() []string {
	out := []string{s.tls.cur.Load().pin}
	if n := s.tls.next.Load(); n != nil {
		out = append(out, n.pin)
	}
	return out
}

// AgentHandler serves only what agents use. Browsers get nothing here.
func (s *Server) AgentHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+proto.PathEnroll, s.handleEnroll)
	mux.HandleFunc("POST "+proto.PathPush, s.handlePush)
	mux.HandleFunc("GET /downloads/{file}", s.handleDownload)
	return s.allowAgents(mux)
}

// allowAgents enforces MON_AGENT_ALLOW on the agent port. It uses the TCP
// peer address only: no proxy headers are trusted here.
func (s *Server) allowAgents(next http.Handler) http.Handler {
	if len(s.cfg.AgentAllow) == 0 {
		return next
	}
	var lastLog atomic.Int64
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.agentAllowed(r.RemoteAddr) {
			if now := time.Now().Unix(); lastLog.Swap(now) < now-60 {
				log.Printf("수집 포트: 허용 대역 밖의 접속을 거부했습니다 (%s)", r.RemoteAddr)
			}
			writeErr(w, http.StatusForbidden, "허용되지 않은 주소입니다")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) agentAllowed(remote string) bool {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, p := range s.cfg.AgentAllow {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// agentURL is the address put into install commands.
func (s *Server) agentURL(r *http.Request) string {
	if s.cfg.AgentURL != "" {
		return s.cfg.AgentURL
	}
	host := r.Host
	if s.cfg.PublicURL != "" {
		if u, err := url.Parse(s.cfg.PublicURL); err == nil && u.Host != "" {
			host = u.Host
		}
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return "https://" + net.JoinHostPort(trimBrackets(host), s.cfg.AgentPort)
}

func trimBrackets(h string) string {
	if len(h) > 1 && h[0] == '[' && h[len(h)-1] == ']' {
		return h[1 : len(h)-1]
	}
	return h
}

// misdirected answers agent requests that arrive at the dashboard port.
func misdirected(w http.ResponseWriter, _ *http.Request) {
	writeErr(w, http.StatusMisdirectedRequest, "에이전트는 대시보드 포트가 아니라 수집 포트(기본 8090, HTTPS)로 연결해야 합니다")
}

// ---- downloads -------------------------------------------------------------

type fileHash struct {
	size int64
	mod  time.Time
	hex  string
}

var (
	hashMu    sync.Mutex
	hashCache = map[string]fileHash{}
)

// downloadHashes returns SHA-256 (hex) of each served agent binary, so the
// install command can check what it downloaded before running it as root.
func (s *Server) downloadHashes() map[string]string {
	out := map[string]string{}
	for _, f := range s.availableDownloads() {
		p := filepath.Join(s.cfg.Downloads, f)
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		hashMu.Lock()
		c, ok := hashCache[p]
		hashMu.Unlock()
		if !ok || c.size != st.Size() || !c.mod.Equal(st.ModTime()) {
			fh, err := os.Open(p)
			if err != nil {
				continue
			}
			h := sha256.New()
			_, err = io.Copy(h, fh)
			fh.Close()
			if err != nil {
				continue
			}
			c = fileHash{size: st.Size(), mod: st.ModTime(), hex: hex.EncodeToString(h.Sum(nil))}
			hashMu.Lock()
			hashCache[p] = c
			hashMu.Unlock()
		}
		out[f] = c.hex
	}
	return out
}

// ---- certificate change (dashboard) ----------------------------------------

type tlsHost struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
	Ready  bool   `json:"ready"` // the agent already accepts the next certificate
}

// handleGetAgentTLS: GET /api/agent-tls
func (s *Server) handleGetAgentTLS(w http.ResponseWriter, r *http.Request) {
	cur := s.tls.cur.Load()
	out := map[string]any{
		"url":       s.agentURL(r),
		"pin":       cur.pin,
		"not_after": cur.cert.Leaf.NotAfter.Unix(),
		"allow":     allowStrings(s.cfg.AgentAllow),
	}
	next := s.tls.next.Load()
	if next != nil {
		out["next_pin"] = next.pin
	}
	out["hosts"] = sortedTLSHosts(s.state.agentHosts(time.Now(), next))
	writeJSON(w, http.StatusOK, out)
}

func sortedTLSHosts(hosts []tlsHost) []tlsHost {
	sort.Slice(hosts, func(i, j int) bool {
		if hosts[i].Name != hosts[j].Name {
			return hosts[i].Name < hosts[j].Name
		}
		return hosts[i].ID < hosts[j].ID // same name: keep a fixed order
	})
	return hosts
}

func allowStrings(ps []netip.Prefix) []string {
	out := []string{}
	for _, p := range ps {
		out = append(out, p.String())
	}
	return out
}

// handlePrepareAgentTLS: POST /api/agent-tls/next. Agents learn the new pin
// from push replies; switch once they all have it.
func (s *Server) handlePrepareAgentTLS(w http.ResponseWriter, r *http.Request) {
	s.tls.mu.Lock()
	defer s.tls.mu.Unlock()
	if s.tls.next.Load() != nil {
		writeErr(w, http.StatusConflict, "이미 새 인증서를 준비했습니다")
		return
	}
	ac, sc, err := newCert()
	if err != nil {
		s.internalError(w, "agent tls", err)
		return
	}
	if err := saveCert(r.Context(), s.db, settingAgentTLSNext, sc); err != nil {
		s.internalError(w, "agent tls", err)
		return
	}
	s.tls.next.Store(ac)
	s.logf("새 수집 인증서 준비: %s", ac.pin)
	writeJSON(w, http.StatusOK, map[string]string{"next_pin": ac.pin})
}

// handleCommitAgentTLS: POST /api/agent-tls/commit switches to the next one.
// While an online agent has not yet stored the next pin it answers 409 with
// those hosts in "not_ready": switching would lock them out until they are
// reinstalled. The body {"force": true} switches anyway (hosts that are
// offline or retired may never become ready).
func (s *Server) handleCommitAgentTLS(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Force bool `json:"force"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSmallBytes))
	if err == nil && len(bytes.TrimSpace(body)) > 0 {
		err = json.Unmarshal(body, &req)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, "요청 형식이 올바르지 않습니다")
		return
	}
	s.tls.mu.Lock()
	defer s.tls.mu.Unlock()
	next := s.tls.next.Load()
	if next == nil {
		writeErr(w, http.StatusConflict, "준비한 새 인증서가 없습니다")
		return
	}
	if !req.Force {
		notReady := []tlsHost{}
		for _, h := range s.state.agentHosts(time.Now(), next) {
			if h.Online && !h.Ready {
				notReady = append(notReady, h)
			}
		}
		if len(notReady) > 0 {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":     "새 인증서를 아직 받지 않은 온라인 에이전트가 있습니다. 바꾸면 이 호스트들은 에이전트를 다시 설치해야 합니다",
				"not_ready": sortedTLSHosts(notReady),
			})
			return
		}
	}
	var raw string
	err = withTx(r.Context(), s.db, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(r.Context(), "SELECT v FROM settings WHERE k=?", settingAgentTLSNext).Scan(&raw); err != nil {
			return err
		}
		if _, err := tx.ExecContext(r.Context(), "UPDATE settings SET v=? WHERE k=?", raw, settingAgentTLS); err != nil {
			return err
		}
		_, err := tx.ExecContext(r.Context(), "DELETE FROM settings WHERE k=?", settingAgentTLSNext)
		return err
	})
	if err != nil {
		s.internalError(w, "agent tls", err)
		return
	}
	s.tls.cur.Store(next)
	s.tls.next.Store(nil)
	s.logf("수집 인증서 교체: %s (강제: %v)", next.pin, req.Force)
	writeJSON(w, http.StatusOK, map[string]string{"pin": next.pin})
}

// handleCancelAgentTLS: DELETE /api/agent-tls/next
func (s *Server) handleCancelAgentTLS(w http.ResponseWriter, r *http.Request) {
	s.tls.mu.Lock()
	defer s.tls.mu.Unlock()
	if _, err := s.db.ExecContext(r.Context(), "DELETE FROM settings WHERE k=?", settingAgentTLSNext); err != nil {
		s.internalError(w, "agent tls", err)
		return
	}
	s.tls.next.Store(nil)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// ---- host key rotation -----------------------------------------------------

// handleRotateKey: POST /api/hosts/{id}/rotate-key. The new secret goes to
// the agent in its next push reply; the old one stops working as soon as
// the agent signs with the new one.
func (s *Server) handleRotateKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	secret := randomToken(32)
	// Reserved, but offered to the agent only once the DB has it: a secret
	// the server could forget on restart would lock the agent out.
	switch err := s.state.holdPendingSecret(id, secret); {
	case errors.Is(err, errNotAgent):
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	case errors.Is(err, errKeyPending):
		writeErr(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if _, err := s.db.ExecContext(r.Context(), "UPDATE hosts SET pending_secret=? WHERE id=?", secret, id); err != nil {
		s.state.clearPendingSecret(id, secret)
		s.internalError(w, "rotate key", err)
		return
	}
	s.state.releasePendingSecret(id, secret)
	s.logf("호스트 비밀키 교체 시작: %s", id)
	writeJSON(w, http.StatusOK, map[string]bool{"key_pending": true})
}
