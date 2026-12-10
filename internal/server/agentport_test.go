package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"monitoring/internal/agent"
	"monitoring/internal/proto"
)

type agentEnv struct {
	t     *testing.T
	ctx   context.Context
	srv   *Server
	db    *Store
	ts    *httptest.Server
	pins  *agent.PinSet
	cli   *http.Client
	id    string
	key   []byte
	clock int64
}

func newAgentEnv(t *testing.T, cfg Config) *agentEnv {
	t.Helper()
	ctx := context.Background()
	cfg.SQLitePath = filepath.Join(t.TempDir(), "a.db")
	db, err := OpenStore(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st, err := LoadState(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	al, err := NewAlerter(ctx, db, st)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, db, st, al)
	if err := srv.InitAgentTLS(ctx); err != nil {
		t.Fatal(err)
	}
	// As in main: TLS from GetCertificate only (StartTLS would add its own).
	ts := httptest.NewUnstartedServer(srv.AgentHandler())
	ts.Listener = tls.NewListener(ts.Listener, srv.AgentTLSConfig())
	ts.Start()
	ts.URL = strings.Replace(ts.URL, "http://", "https://", 1)
	t.Cleanup(ts.Close)
	pins := agent.NewPinSet([]string{srv.AgentPin()})
	cli, err := agent.HTTPClient("", pins)
	if err != nil {
		t.Fatal(err)
	}
	return &agentEnv{t: t, ctx: ctx, srv: srv, db: db, ts: ts, pins: pins, cli: cli}
}

func (e *agentEnv) enroll() {
	e.t.Helper()
	tok, _, err := CreateEnrollToken(e.ctx, e.db)
	if err != nil {
		e.t.Fatal(err)
	}
	res, err := agent.Enroll(e.ctx, e.cli, e.ts.URL, tok)
	if err != nil {
		e.t.Fatal(err)
	}
	e.id, e.key = res.HostID, proto.SigningKey(res.Secret)
}

// push sends a signed push with timestamp ts (0 = the next one).
func (e *agentEnv) push(ts int64) (int, proto.PushResponse, string) {
	e.t.Helper()
	if ts == 0 {
		e.clock = max(time.Now().UnixMilli(), e.clock+1)
		ts = e.clock
	}
	body, _ := json.Marshal(proto.Push{Samples: []proto.Sample{{TS: time.Now().UnixMilli()}}})
	req, _ := http.NewRequest("POST", e.ts.URL+proto.PathPush, bytes.NewReader(body))
	req.Header.Set(proto.HdrHost, e.id)
	req.Header.Set(proto.HdrTime, strconv.FormatInt(ts, 10))
	req.Header.Set(proto.HdrSig, hex.EncodeToString(proto.Sign(e.key, proto.SignMessage("POST", proto.PathPush, ts, body))))
	req.Header.Set(proto.HdrPins, strings.Join(e.pins.Get(), ","))
	resp, err := e.cli.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out proto.PushResponse
	var raw bytes.Buffer
	_, _ = raw.ReadFrom(resp.Body)
	_ = json.Unmarshal(raw.Bytes(), &out)
	return resp.StatusCode, out, raw.String()
}

func TestAgentPortSigning(t *testing.T) {
	e := newAgentEnv(t, Config{})
	e.enroll()

	code, resp, _ := e.push(0)
	if code != 200 || len(resp.Pins) != 1 || resp.Pins[0] != e.srv.AgentPin() {
		t.Fatalf("signed push: %d %+v", code, resp)
	}
	// Replay of an earlier timestamp.
	if code, _, _ := e.push(e.clock); code != 401 {
		t.Fatalf("replay accepted: %d", code)
	}
	// Clock too far off.
	if code, _, body := e.push(time.Now().Add(3 * time.Minute).UnixMilli()); code != 401 || !strings.Contains(body, "시계") {
		t.Fatalf("skewed clock: %d %s", code, body)
	}
	// Wrong key.
	good := e.key
	e.key = proto.SigningKey("guess")
	if code, _, _ := e.push(0); code != 401 {
		t.Fatalf("wrong key accepted: %d", code)
	}
	e.key = good
	// Old bearer format is refused.
	req, _ := http.NewRequest("POST", e.ts.URL+proto.PathPush, strings.NewReader(`{"samples":[]}`))
	req.Header.Set("Authorization", "Bearer "+e.id+":x")
	if r, err := e.cli.Do(req); err != nil || r.StatusCode != 401 {
		t.Fatalf("bearer: %v %v", r, err)
	}
	// Rate limit: the burst runs out.
	got429 := false
	for range 12 {
		if code, _, _ := e.push(0); code == 429 {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatal("no rate limit")
	}
	// The dashboard port refuses agent calls with a clear status.
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", proto.PathPush, strings.NewReader("{}")))
	if rec.Code != http.StatusMisdirectedRequest {
		t.Fatalf("dashboard port: %d", rec.Code)
	}
}

func TestAgentPortWrongPin(t *testing.T) {
	e := newAgentEnv(t, Config{})
	bad, _ := agent.HTTPClient("", agent.NewPinSet([]string{"sha256//AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}))
	tok, _, _ := CreateEnrollToken(e.ctx, e.db)
	if _, err := agent.Enroll(e.ctx, bad, e.ts.URL, tok); err == nil || !strings.Contains(err.Error(), "지문") {
		t.Fatalf("enrolled with a wrong pin: %v", err)
	}
	// The token was not spent: the request never left the client.
	if _, err := agent.Enroll(e.ctx, e.cli, e.ts.URL, tok); err != nil {
		t.Fatalf("token lost after refused handshake: %v", err)
	}
}

func TestAgentKeyRotation(t *testing.T) {
	e := newAgentEnv(t, Config{})
	e.enroll()
	if err := e.srv.state.setPendingSecret(e.id, "new-secret"); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.state.setPendingSecret(e.id, "other"); err != errKeyPending {
		t.Fatalf("second rotation: %v", err)
	}
	_, _ = e.db.ExecContext(e.ctx, "UPDATE hosts SET pending_secret=? WHERE id=?", "new-secret", e.id)
	old := e.key
	code, resp, _ := e.push(0)
	if code != 200 || resp.NewSecret != "new-secret" {
		t.Fatalf("new secret not offered: %d %+v", code, resp)
	}
	e.key = proto.SigningKey(resp.NewSecret)
	if code, resp, _ := e.push(0); code != 200 || resp.NewSecret != "" {
		t.Fatalf("push with new key: %d %+v", code, resp)
	}
	e.key = old
	if code, _, _ := e.push(0); code != 401 {
		t.Fatal("old key still works after rotation")
	}
	// Persisted: a restart loads the new key, nothing pending.
	st, _ := LoadState(e.ctx, e.db)
	h := st.hosts[e.id]
	if h.pendingSecret != "" || !bytes.Equal(h.secretHash[:], proto.SigningKey("new-secret")) {
		t.Fatalf("rotation not persisted: pending=%q", h.pendingSecret)
	}
}

func TestAgentCertRotation(t *testing.T) {
	e := newAgentEnv(t, Config{})
	e.enroll()
	oldPin := e.srv.AgentPin()
	call := func(h func(http.ResponseWriter, *http.Request), method string) int {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(method, "/api/agent-tls", nil))
		return rec.Code
	}
	if c := call(e.srv.handlePrepareAgentTLS, "POST"); c != 200 {
		t.Fatal(c)
	}
	_, resp, _ := e.push(0)
	if len(resp.Pins) != 2 || resp.Pins[0] != oldPin {
		t.Fatalf("pins during change: %v", resp.Pins)
	}
	nextPin := resp.Pins[1]
	// Not ready until the agent reports the new pin.
	if hs := e.srv.state.agentHosts(time.Now(), e.srv.tls.next.Load()); hs[0].Ready {
		t.Fatal("ready before the agent had the pin")
	}
	e.pins.Set(resp.Pins)
	e.push(0)
	if hs := e.srv.state.agentHosts(time.Now(), e.srv.tls.next.Load()); !hs[0].Ready {
		t.Fatal("not ready after the agent reported the pin")
	}
	if c := call(e.srv.handleCommitAgentTLS, "POST"); c != 200 {
		t.Fatal(c)
	}
	if e.srv.AgentPin() != nextPin {
		t.Fatal("not switched")
	}
	e.cli.CloseIdleConnections() // new handshake with the new certificate
	if code, resp, _ := e.push(0); code != 200 || len(resp.Pins) != 1 || resp.Pins[0] != nextPin {
		t.Fatalf("after switch: %d %v", code, resp.Pins)
	}
	// Survives a restart.
	srv2 := New(e.srv.cfg, e.db, e.srv.state, e.srv.alerts)
	if err := srv2.InitAgentTLS(e.ctx); err != nil || srv2.AgentPin() != nextPin || srv2.tls.next.Load() != nil {
		t.Fatalf("reload: %v", err)
	}
	// An agent that only knows the old pin is locked out.
	oldCli, _ := agent.HTTPClient("", agent.NewPinSet([]string{oldPin}))
	if _, err := oldCli.Get(e.ts.URL + "/downloads/x"); err == nil {
		t.Fatal("old pin still accepted")
	}
}

func TestAgentAllow(t *testing.T) {
	e := newAgentEnv(t, Config{AgentAllow: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}})
	tok, _, _ := CreateEnrollToken(e.ctx, e.db)
	if _, err := agent.Enroll(e.ctx, e.cli, e.ts.URL, tok); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("enroll from outside the allowed range: %v", err)
	}
	e.srv.cfg.AgentAllow = append(e.srv.cfg.AgentAllow, netip.MustParsePrefix("127.0.0.1/32"))
	if !e.srv.agentAllowed("[::ffff:127.0.0.1]:5000") || e.srv.agentAllowed("192.168.0.1:1") {
		t.Fatal("address matching")
	}
	if p, err := parseAllow("192.168.0.0/24, 10.0.0.5"); err != nil || len(p) != 2 || p[1].Bits() != 32 {
		t.Fatalf("parseAllow: %v %v", p, err)
	}
	if _, err := parseAllow("nope"); err == nil {
		t.Fatal("bad CIDR accepted")
	}
}

// The switch is refused while an online agent lacks the next pin, unless
// forced.
func TestAgentCertCommitGuard(t *testing.T) {
	e := newAgentEnv(t, Config{})
	e.enroll()
	e.push(0) // online, knows only the current pin
	commit := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		e.srv.handleCommitAgentTLS(rec, httptest.NewRequest("POST", "/api/agent-tls/commit", strings.NewReader(body)))
		return rec
	}
	e.srv.handlePrepareAgentTLS(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/agent-tls/next", nil))
	old := e.srv.AgentPin()
	rec := commit("")
	var out struct {
		NotReady []tlsHost `json:"not_ready"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusConflict || len(out.NotReady) != 1 || out.NotReady[0].ID != e.id || e.srv.AgentPin() != old {
		t.Fatalf("commit with an agent not ready: %d %s", rec.Code, rec.Body)
	}
	if rec := commit(`{"force":tru`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad body: %d", rec.Code)
	}
	if rec := commit(`{"force":true}`); rec.Code != 200 || e.srv.AgentPin() == old {
		t.Fatalf("forced commit: %d %s", rec.Code, rec.Body)
	}
}
