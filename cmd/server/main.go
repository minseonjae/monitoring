// Command monitoring-server is the dashboard.
//
//	monitoring-server                      run (configured by MON_* env vars)
//	monitoring-server reset-password USER  set a new password (read from stdin)
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"monitoring/internal/server"
)

var version = "dev"

func main() {
	log.SetFlags(log.LstdFlags)
	// Docker HEALTHCHECK: the image has no shell or curl, so the binary
	// probes itself. Runs before config/DB so it stays cheap.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}
	cfg, err := server.ConfigFromEnv()
	if err != nil {
		log.Fatal(err)
	}
	setMemoryLimit()
	// Go falls back to UTC without a word, and with it the days of the 1-year
	// charts.
	if tz := os.Getenv("TZ"); tz != "" && tz != "UTC" && time.Local.String() == "UTC" {
		log.Printf("TZ=%q: 모르는 시간대라 UTC를 씁니다 (Asia/Seoul처럼 지역/도시로 적으세요)", tz)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := server.OpenStore(ctx, cfg)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "reset-password":
			resetPassword(ctx, db)
			return
		case "version":
			fmt.Println(version)
			return
		default:
			log.Fatalf("알 수 없는 명령: %s", os.Args[1])
		}
	}

	st, err := server.LoadState(ctx, db)
	if err != nil {
		log.Fatalf("호스트 목록 로드 실패: %v", err)
	}
	alerts, err := server.NewAlerter(ctx, db, st)
	if err != nil {
		log.Fatalf("알림 설정 로드 실패: %v", err)
	}
	srv := server.New(cfg, db, st, alerts)
	if err := srv.InitAgentTLS(ctx); err != nil {
		log.Fatalf("수집 포트 인증서 준비 실패: %v", err)
	}

	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		// No WriteTimeout: the SSE stream is long-lived; it sets its own
		// per-write deadlines instead.
		MaxHeaderBytes: 32 << 10,
	}

	// Agents: their own port, HTTPS with a pinned self-signed certificate.
	agentSrv := &http.Server{
		Addr:              cfg.AgentListen,
		Handler:           srv.AgentHandler(),
		TLSConfig:         srv.AgentTLSConfig(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      5 * time.Minute, // agent binary downloads
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          log.New(tlsNoise{}, "", 0),
	}

	bgCtx, bgCancel := context.WithCancel(context.Background())
	bgDone := make(chan struct{})
	go func() {
		srv.RunBackground(bgCtx)
		close(bgDone)
	}()

	go func() {
		log.Printf("monitoring-server %s: 대시보드 %s", version, cfg.Listen)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	go func() {
		log.Printf("수집 포트 %s (HTTPS, 인증서 %s)", cfg.AgentListen, srv.AgentPin())
		if len(cfg.AgentAllow) > 0 {
			log.Printf("수집 포트 허용 대역: %v", cfg.AgentAllow)
		}
		ln, err := net.Listen("tcp", cfg.AgentListen)
		if err != nil {
			log.Fatal(err)
		}
		// MON_AGENT_ALLOW is applied before the TLS handshake.
		if err := agentSrv.ServeTLS(srv.AgentListener(ln), "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	<-ctx.Done()
	log.Print("종료 중…")
	// Stop taking pushes first, then flush: a push answered 200 is dropped
	// from the agent's buffer, so it must reach the final flush.
	srv.CloseStreams()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { _ = agentSrv.Shutdown(shutdownCtx); close(done) }()
	_ = httpSrv.Shutdown(shutdownCtx)
	<-done
	bgCancel() // flushes partial buckets and pending writes
	<-bgDone
	log.Print("종료")
}

// setMemoryLimit tells the GC about a container memory limit (cgroup), so
// it collects harder near the limit instead of the kernel killing the
// process, which would also lose the buckets held in memory. An explicit
// GOMEMLIMIT wins.
func setMemoryLimit() {
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	for _, f := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		if err != nil || v <= 0 || v >= 1<<50 { // "max" or cgroup v1's "unlimited"
			return
		}
		// Leave room for what the Go heap limit does not cover (stacks,
		// the SQLite page cache, runtime overhead).
		debug.SetMemoryLimit(v / 4 * 3)
		return
	}
}

func healthcheck() int {
	addr := os.Getenv("MON_LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + addr + "/healthz")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, resp.Status)
		return 1
	}
	return 0
}

func resetPassword(ctx context.Context, db *server.Store) {
	if len(os.Args) < 3 {
		log.Fatal("사용법: monitoring-server reset-password 아이디   (새 비밀번호는 표준입력으로)")
	}
	fmt.Fprint(os.Stderr, "새 비밀번호: ")
	pw, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && pw == "" {
		log.Fatal(err)
	}
	pw = strings.TrimRight(pw, "\r\n")
	if err := server.ResetPassword(ctx, db, os.Args[2], pw); err != nil {
		log.Fatal(err)
	}
	fmt.Fprintln(os.Stderr, "\n변경했습니다. 기존 로그인 세션은 모두 종료됐습니다.")
}

// tlsNoise drops the errors that every port scanner, plain-HTTP client or
// peer that rejects the certificate causes on the agent port; other server
// errors are kept.
type tlsNoise struct{}

func (tlsNoise) Write(p []byte) (int, error) {
	if s := string(p); strings.Contains(s, "TLS handshake error") || strings.Contains(s, "http2: server: error reading preface") {
		return len(p), nil
	}
	return os.Stderr.Write(append([]byte(time.Now().Format("2006/01/02 15:04:05 ")), p...))
}
