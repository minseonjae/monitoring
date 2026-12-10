// Command monitoring-agent runs on each monitored host and pushes metrics to
// the dashboard server. It opens no listening port.
//
//	sudo monitoring-agent install --server URL --pin PIN --token TOKEN   # enroll + service
//	sudo monitoring-agent install                                        # upgrade, same host
//	monitoring-agent enroll --server URL --pin PIN --token TOKEN         # enroll only
//	monitoring-agent run                                       # foreground
//	sudo monitoring-agent uninstall [--purge]
//	monitoring-agent sample                                    # print one sample
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"monitoring/internal/agent"
)

var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cmd, args := os.Args[1], os.Args[2:]
	switch cmd {
	case "install":
		install(args)
	case "uninstall":
		uninstall(args)
	case "enroll":
		enroll(args)
	case "run":
		run(args)
	case "sample":
		sample()
	case "version", "-version", "--version":
		fmt.Println(version)
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `사용법:
  sudo monitoring-agent install --server URL --pin PIN --token TOKEN
       등록 + /usr/local/bin 설치 + 서비스 등록(systemd/launchd) + 시작
       URL·PIN·TOKEN은 대시보드의 "호스트 추가" 명령에 들어 있습니다
  sudo monitoring-agent install [--config PATH]
       업그레이드: 이미 등록된 호스트는 --token 없이 실행하면 기존 설정(호스트 ID,
       비밀키)을 그대로 쓰고 실행 파일과 서비스만 바꿉니다 (기록이 이어집니다)
  monitoring-agent enroll --server URL --pin PIN --token TOKEN [--config PATH]
  sudo monitoring-agent uninstall [--purge]
  monitoring-agent run [--config PATH] [--log FILE]
  monitoring-agent sample
  monitoring-agent version

기본 설정 파일: %s
`, agent.DefaultConfigPath())
	os.Exit(2)
}

func install(args []string) {
	// Check before enrolling: the token is single-use.
	if !agent.IsAdmin() {
		if runtime.GOOS == "windows" {
			log.Fatal("install은 관리자 권한이 필요합니다: PowerShell을 '관리자 권한으로 실행'해서 다시 실행하세요")
		}
		log.Fatal("install은 root 권한이 필요합니다: sudo를 붙여 실행하세요")
	}
	if err := agent.ServicePrecheck(); err != nil {
		log.Fatal(err)
	}
	o := parseEnrollFlags("install", args)
	var cfgPath string
	if o.token == "" {
		cfgPath = reuseConfig(o)
	} else {
		if _, err := agent.LoadConfig(o.cfgPath); err == nil {
			log.Printf("경고: %s에 이미 등록 정보가 있습니다. --token으로 새 호스트로 등록합니다 (기존 호스트는 대시보드에 남습니다). 업그레이드라면 --token 없이 실행하세요", o.cfgPath)
		}
		cfgPath = doEnroll(o)
	}
	if err := agent.InstallService(cfgPath); err != nil {
		log.Fatal(err)
	}
	if o.token == "" {
		fmt.Println("업그레이드했습니다. 서비스를 다시 시작했습니다.")
		return
	}
	fmt.Println("서비스로 설치하고 시작했습니다. 대시보드에 곧 나타납니다.")
}

// reuseConfig is the upgrade path of install: keep this host's identity
// (no new host on the dashboard, history continues) and only replace the
// binary and the service. The config must still be accepted by the server.
func reuseConfig(o enrollOpts) string {
	if _, err := os.Stat(o.cfgPath); errors.Is(err, os.ErrNotExist) {
		log.Fatalf("%s가 없습니다. 처음 설치하는 호스트는 대시보드의 \"호스트 추가\" 명령(--token 포함)을 그대로 실행하세요", o.cfgPath)
	}
	cfg, err := agent.LoadConfig(o.cfgPath)
	if err != nil {
		log.Fatalf("%v\n대시보드의 \"호스트 추가\" 명령(--token 포함)으로 다시 등록하세요", err)
	}
	if o.server != "" || o.pin != "" || o.caFile != "" {
		log.Print("--token이 없어 --server/--pin/--ca-file은 무시하고 기존 설정을 씁니다")
	}
	pins := agent.NewPinSet(cfg.Pins)
	client, err := agent.HTTPClient(cfg.CAFile, pins)
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	refused, err := agent.CheckCredentials(ctx, cfg, client, pins)
	switch {
	case refused:
		log.Fatalf("서버가 기존 설정을 거부했습니다: %v\n대시보드의 \"호스트 추가\" 명령(--token 포함)으로 다시 등록하세요", err)
	case agent.ClockRefused(err):
		// The key is fine; re-enrolling would not help (and would add a
		// second host). Pushes work once the clock is right.
		log.Printf("경고: 이 호스트의 시계가 서버와 맞지 않아 기존 설정을 확인하지 못했습니다 (그대로 설치합니다). 시간 동기화(NTP)를 맞추면 전송이 시작됩니다: %v", err)
	case err != nil:
		log.Printf("경고: 서버에서 기존 설정을 확인하지 못했습니다 (그대로 설치합니다): %v", err)
	}
	fmt.Printf("기존 등록을 그대로 씁니다: 호스트 ID %s\n설정 파일: %s\n", cfg.HostID, o.cfgPath)
	return o.cfgPath
}

func uninstall(args []string) {
	fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
	purge := fs.Bool("purge", false, "설정 파일(호스트 비밀키)까지 삭제")
	cfgPath := fs.String("config", agent.DefaultConfigPath(), "설정 파일 경로")
	_ = fs.Parse(args)
	if err := agent.UninstallService(*cfgPath, *purge); err != nil {
		log.Fatal(err)
	}
	fmt.Println("제거했습니다. 대시보드에서도 호스트를 삭제하세요.")
}

func enroll(args []string) {
	doEnroll(parseEnrollFlags("enroll", args))
	fmt.Println("이제 `monitoring-agent run`을 실행하세요 (또는 install로 서비스 등록).")
}

type enrollOpts struct {
	server, token, pin, caFile, cfgPath string
}

func parseEnrollFlags(name string, args []string) enrollOpts {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	server := fs.String("server", "", "대시보드 주소 (예: https://monitor.home.lan)")
	token := fs.String("token", "", "대시보드에서 발급한 등록 토큰")
	pin := fs.String("pin", "", "수집 포트 인증서 지문 (sha256//..., 대시보드 명령에 포함)")
	caFile := fs.String("ca-file", "", "내부 CA 인증서 (--pin 대신 CA로 검증할 때)")
	cfgPath := fs.String("config", agent.DefaultConfigPath(), "설정 파일 경로")
	_ = fs.Parse(args)
	// Absolute: the service starts in / (System32 on Windows), and systemd
	// ignores a relative ReadWritePaths entry.
	abs, err := filepath.Abs(*cfgPath)
	if err != nil {
		log.Fatalf("--config 경로를 확인하지 못했습니다: %v", err)
	}
	if *caFile != "" {
		if *caFile, err = filepath.Abs(*caFile); err != nil {
			log.Fatalf("--ca-file 경로를 확인하지 못했습니다: %v", err)
		}
	}
	return enrollOpts{server: *server, token: *token, pin: *pin, caFile: *caFile, cfgPath: abs}
}

func doEnroll(o enrollOpts) string {
	if o.server == "" || o.token == "" {
		log.Fatal("--server와 --token이 필요합니다")
	}
	var pins []string
	if o.pin != "" {
		if !agent.ValidPin(o.pin) {
			log.Fatal("--pin 형식이 올바르지 않습니다 (sha256//로 시작하는 값을 대시보드 명령 그대로 붙여넣으세요)")
		}
		pins = []string{o.pin}
	}
	if !strings.HasPrefix(o.server, "https://") {
		log.Fatal("--server는 https://로 시작해야 합니다 (대시보드의 \"호스트 추가\" 명령에 나온 수집 주소를 쓰세요)")
	}
	if len(pins) == 0 && o.caFile == "" {
		log.Print("경고: --pin 없이 시스템 인증서로 서버를 확인합니다. 대시보드의 자체 인증서라면 접속이 거부됩니다")
	}

	client, err := agent.HTTPClient(o.caFile, agent.NewPinSet(pins))
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, err := agent.Enroll(ctx, client, o.server, o.token)
	if err != nil {
		log.Fatal(err)
	}
	if res.HostID == "" || res.Secret == "" {
		log.Fatal("서버 응답에 호스트 ID나 비밀키가 없습니다 (대시보드 주소를 확인하세요)")
	}
	cfg := &agent.Config{Server: o.server, HostID: res.HostID, Secret: res.Secret, CAFile: o.caFile, Pins: pins}
	if err := agent.SaveConfig(o.cfgPath, cfg); err != nil {
		log.Fatalf("설정 저장 실패: %v", err)
	}
	fmt.Printf("등록 완료: 호스트 ID %s\n설정 파일: %s\n", res.HostID, o.cfgPath)
	return o.cfgPath
}

func run(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	cfgPath := fs.String("config", agent.DefaultConfigPath(), "설정 파일 경로")
	logPath := fs.String("log", "", "로그 파일 (5 MB가 넘으면 .old로 바꾸고 새로 씀)")
	_ = fs.Parse(args)

	winService := agent.IsWindowsService()
	if winService && *logPath == "" {
		// No console under the service manager: log next to the config.
		*logPath = filepath.Join(filepath.Dir(*cfgPath), "agent.log")
	}
	// Before anything can fail, so a broken install is explained in the log.
	if *logPath != "" {
		if lf, err := agent.OpenLogFile(*logPath, agent.LogMaxBytes); err == nil {
			log.SetOutput(lf)
			lf.FollowCrashes()
			defer lf.Close()
		} else {
			log.Printf("로그 파일을 열지 못했습니다: %v", err)
		}
	}

	cfg, err := agent.LoadConfig(*cfgPath)
	if err != nil {
		startupFailed(err)
	}
	pins := agent.NewPinSet(cfg.Pins)
	client, err := agent.HTTPClient(cfg.CAFile, pins)
	if err != nil {
		startupFailed(err)
	}
	work := func(ctx context.Context) error {
		log.Printf("monitoring-agent %s", version)
		return agent.NewRunner(cfg, *cfgPath, client, pins, agent.NewCollector(version)).Run(ctx)
	}

	if winService {
		if err := agent.RunService(work); err != nil {
			log.Fatal(err)
		}
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := work(ctx); err != nil {
		log.Fatal(err)
	}
	log.Print("종료")
}

// startupFailed exits after an error that will repeat on every start (no
// or broken config, unreadable CA file). Under systemd or launchd (parent
// PID 1) it waits a minute first, so the service manager retries once a
// minute instead of every few seconds, each time starting a process and
// writing to the log. SIGTERM still stops it at once.
func startupFailed(err error) {
	log.Print(err)
	if runtime.GOOS != "windows" && os.Getppid() == 1 {
		time.Sleep(time.Minute)
	}
	os.Exit(1)
}

func sample() {
	c := agent.NewCollector(version)
	c.SetDocker(true) // show everything when debugging
	// Rates (and container readings, which are partial without a previous
	// one) need two samples: print the second.
	c.Sample(time.Now())
	time.Sleep(time.Second)
	out := map[string]any{"static": c.Static(), "sample": c.Sample(time.Now())}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
}
