# Monitoring

물리 서버·Docker 컨테이너 실시간 모니터링. 에이전트와 서버 모두 Go, DB는 MariaDB(공용 서버나 같은 머신의 컨테이너) 또는 SQLite 파일.
설계는 [docs/DESIGN.md](docs/DESIGN.md).

```
cmd/agent        에이전트 (각 수집 대상 머신)
cmd/server       대시보드 서버 (Docker)
internal/proto   에이전트↔서버 메시지
internal/agent   수집기 (CPU·메모리·디스크·네트워크·온도·Docker)
internal/server  수집 API, 집계·저장, 로그인, 화면(web/)
deploy/          docker-compose, install.sh, MariaDB 초기화 SQL, 번들 안내(README.txt)
```

## 1. 배포 번들 만들기 (인터넷 되는 PC)

```bash
./release.sh                       # 검사 → 이미지 빌드 → 번들
VERSION=1.0.0 ./release.sh         # 버전 지정 (기본: 오늘 날짜 YYYY.MM.DD)
ARCHES=amd64 ./release.sh          # x86_64 서버용만 (번들 크기 절반)
NO_MARIADB=1 ./release.sh          # MariaDB 이미지 빼기 (공용 DB·SQLite만 쓸 때)
MARIADB_TEST=1 ./release.sh        # MariaDB SQL 테스트도 실행 (임시 컨테이너, 데이터는 메모리)
FORCE=1 ./release.sh               # 같은 버전의 번들이 이미 있으면 덮어쓰기 (없으면 거부)
```

결과물은 `dist/release/monitoring-<버전>.tar.gz` 하나입니다. 대상 서버에 인터넷이 없어도 설치됩니다.

검사 단계: `gofmt`, 화면 스크립트 전부 `node --check`(i18n.js 포함), `index.html`이 부르는 `/assets/` 파일 존재,
`go vet`(linux·darwin·windows, 32비트 ARM 에이전트), `go test`, (선택) MariaDB 테스트,
(설치돼 있으면, 없으면 경고) 빌드된 서버·에이전트 실행 파일에 `govulncheck -mode=binary` — 이 PC의 Go가 아니라 실제로 빌드한 Go 버전 기준.
`MON_TEST_DSN`도 `MARIADB_TEST`도 없으면 MariaDB SQL은 검사하지 않았다고 경고합니다.

재현성: 베이스 이미지(golang, distroless, mariadb)는 태그가 아니라 digest로 고정돼 있어, 같은 소스로 다시 빌드해도 같은 Go 버전과 같은 기반 파일을 씁니다.
보안 업데이트를 받으려면 `Dockerfile`의 `GO_IMAGE`·`RUN_IMAGE`와 `release.sh`의 `MARIADB_DIGEST`를 새 digest로 바꿉니다.
에이전트는 이미지 안에서 한 번만 빌드되고, 번들의 `agents/`는 이미지에서 그대로 꺼내므로 `/downloads/`와 바이트 단위로 같습니다
(아키텍처별 이미지끼리도 `release.sh`가 비교합니다).

```
monitoring-<버전>/
  install.sh, README.txt, VERSION, SHA256SUMS
  .env.example, mariadb-init.sql
  docker-compose.yml           공용(외부) MariaDB
  docker-compose.mariadb.yml   MariaDB 컨테이너 같이 실행
  docker-compose.sqlite.yml    SQLite 파일 하나
  images/  monitoring-server, mariadb:11.4 (linux/amd64, linux/arm64)
  agents/  에이전트 실행 파일 6종 (대시보드 /downloads/ 와 같은 파일)
```

## 2. 서버 설치·업그레이드 (대상 서버)

```bash
tar xzf monitoring-<버전>.tar.gz && cd monitoring-<버전>
./install.sh mariadb      # 또는 sqlite | external
#  → 처음에는 .env만 만들고 멈춤: MON_PUBLIC_URL(external이면 DB 주소·비밀번호도) 확인
./install.sh              # 이미지 불러오기 → 시작 → healthy 확인
```

- 비밀번호와 `MON_SECRET_KEY`는 `install.sh`가 만들어 `.env`(권한 600)에 넣습니다. **`.env`는 따로 백업하세요.**
- 업그레이드: 새 번들을 풀고 기존 `.env`를 복사한 뒤 `./install.sh`(방식 없이). compose 프로젝트 이름이 `monitoring`으로 고정이라 폴더가 달라도 같은 데이터(볼륨)를 씁니다. 새 테이블·컬럼·인덱스는 서버가 시작할 때 추가합니다.
  가장 촘촘한 저장 단위가 5초에서 10초로 바뀌어, 서버가 시작할 때 `host_5s`·`container_5s` 테이블 이름을 `host_10s`·`container_10s`로 바꿉니다(기존 행은 그대로 두고, 3시간 보관이 지나면 정리됨).
  공용 MariaDB(external)에서 예전 `mariadb-init.sql`로 만든 계정은 `DROP` 권한이 없어 이름을 바꾸지 못합니다. 이때 서버는 로그에 알리고 새 빈 테이블로 시작합니다(1시간 그래프의 지난 구간만 비어 보임). 남은 `host_5s`·`container_5s`는 관리자 계정으로 `DROP TABLE` 하고, 이후 업그레이드를 위해 새 `mariadb-init.sql`을 다시 실행해 권한을 맞추세요.
  그보다 오래된 버전에서 올리면 5초 해상도 보관이 24시간에서 3시간으로 줄어, 업그레이드 후 첫 정리에서 지난 행이 지워집니다. 그 빈 공간은 DB가 다시 쓰고, 디스크로 돌려받으려면 `VACUUM`(SQLite)이나 `OPTIMIZE TABLE`(MariaDB)을 따로 실행해야 합니다.
- `install.sh`는 데이터를 지우지 않습니다. 기존 설치(컨테이너·볼륨)가 있는데 `.env`가 없으면 멈추고 이전 폴더의 `.env`를 복사하라고 안내합니다(새 비밀번호·키로는 기존 DB와 NAS 비밀번호를 쓸 수 없음, 강행은 `FORCE_NEW=1`). `.env`에 저장된 방식과 다른 방식을 주면 빈 DB로 바뀌므로 멈춥니다(강행은 `FORCE_SWITCH=1`).
- 되돌리기: 이전 번들 폴더에서 `./install.sh`.
- 이후 운영은 그 폴더에서 `docker compose ps | logs -f | down` (`.env`의 `COMPOSE_FILE`이 방식을 기억).
- 백업·복원(방식별 명령)과 백업에 들어 있는 비밀 정보는 번들의 `README.txt` 4번을 보세요. MariaDB는 `mariadb-dump --single-transaction`(잠금 없음), SQLite는 잠깐 멈추고 `docker cp`. 백업 파일은 `umask 077`로 만들고 `.env`와 따로 보관합니다.
- 컨테이너는 읽기 전용 루트, 모든 권한 제거, nonroot 사용자, 프로세스 수 제한(256)으로 돌고, `HEALTHCHECK`가 DB 연결까지 확인합니다.

**공용 MariaDB(external)** 를 쓸 때는 그 DB에서 한 번 실행합니다 (비밀번호를 바꾼 뒤):

```bash
mariadb -u root -p < mariadb-init.sql
```

`monitoring` DB와 같은 이름의 계정만 만듭니다. 다른 서비스의 데이터에는 접근할 수 없습니다.
그 MariaDB가 바이너리 로그(`log_bin`)를 쓰고 있다면 설정 파일의 `[mariadb]` 아래에 `binlog_ignore_db = monitoring`을 넣고 다시 시작하는 것을 권합니다.
모니터링 데이터는 1분마다 계속 쓰이는 데다 시점 복구가 필요한 데이터가 아니라서, 빼면 모니터링 때문에 생기는 디스크 쓰기가 절반 가까이 줄어듭니다(다른 DB는 계속 기록, `binlog_format = ROW`일 때 표 기준으로 정확히 걸러짐).
DB로 가는 길이 믿을 수 없는 네트워크를 지나면 DB 서버에서 TLS를 켜고 `.env`에 `MON_DB_TLS=true`를 넣으세요.
DB 인증서가 자체 서명이거나 사설 CA에서 발급됐다면 그 CA 파일을 `MON_DB_CA`로 주면 인증서까지 확인하고, `skip-verify`는 암호화만 합니다.
이 DB에는 수집 포트 인증서의 개인키와 호스트 서명 키가 들어 있습니다.

| 환경변수 (.env) | 설명 |
|---|---|
| `MON_PUBLIC_URL` | 브라우저가 접속할 주소. CSRF 검사와 설치 명령의 수집 주소(같은 호스트 + 수집 포트)에 사용 (localhost 금지) |
| `MON_SECRET_KEY` | Synology 비밀번호 암호화 키 (자동 생성, 16자 이상). 바꾸거나 잃어버리면 NAS 비밀번호를 다시 입력해야 합니다 |
| `MON_DB_HOST`, `MON_DB_PORT`, `MON_DB_PASSWORD` | external 방식의 DB 주소·포트(기본 3306)·비밀번호 |
| `MON_DB_TLS` | external 방식의 DB 연결 암호화: `true`(인증서 확인), `skip-verify`(암호화만), `preferred`(서버가 지원하면 TLS), `false`. 비우면 TLS 없음 |
| `MON_DB_CA` | external 방식, 선택: DB 인증서를 발급한 CA의 PEM 파일 경로(이 머신, 읽기 전용으로 마운트). 주면 `MON_DB_TLS`를 비우거나 `true`로 둡니다 |
| `MON_DB_PASSWORD`, `MARIADB_ROOT_PASSWORD` | mariadb 방식: `install.sh`가 생성. 볼륨을 만들 때의 값이 계속 쓰이므로 바꾸지 마세요 |
| `MON_PORT` | 대시보드 포트 (기본 8080) |
| `MON_AGENT_PORT` | 수집 포트 (기본 8090, 항상 HTTPS). 에이전트 등록·전송·설치 파일 다운로드 전용 |
| `MON_AGENT_ALLOW` | 수집 포트에 접속할 수 있는 대역, 예: `192.168.1.0/24,10.0.5.0/24`. 비우면 모두 허용 |
| `MON_AGENT_URL` | NAT 등으로 에이전트가 다른 주소로 접속할 때만, 예: `https://monitor.lan:18090` (반드시 `https://`) |
| `MON_TRUST_PROXY` | 리버스 프록시 뒤에서만 접근 가능할 때 `true` (실제 IP·HTTPS 판별). `true` 또는 `false`로 쓰세요. 그 밖의 값이면 서버가 시작하지 않고 알려 줍니다 |
| `TZ` | 서버 시간대. `Asia/Seoul`(기본)처럼 `지역/도시`로 적습니다. 1년 그래프의 하루도 이 시간대의 자정에 바뀝니다 |
| `MON_VERSION`, `COMPOSE_FILE` | `install.sh`가 채움: 실행할 이미지 버전과 방식(compose 파일) |

컨테이너 안에서 서버가 직접 읽는 변수는 compose 파일이 정합니다. 실행 파일을 직접 돌릴 때만 씁니다:
`MON_DB_DSN`(MariaDB, 예: `monitoring:pw@tcp(db:3306)/monitoring`) 또는 `MON_SQLITE_PATH`(SQLite 파일) 중 하나,
`MON_LISTEN`(대시보드, 기본 `:8080`), `MON_AGENT_LISTEN`(수집, 기본 `:8090`), `MON_DOWNLOADS`(에이전트 파일 폴더, 기본 `/app/downloads`).

SQLite는 호스트 10대 이하에 권장합니다. 1년 보관 시 파일이 수 GB까지 커질 수 있습니다.
SSD 쓰기를 줄이려고 10초·1분 집계는 1분에 한 번(매분 10초) 한 트랜잭션으로 모아서 기록합니다(SQLite·MariaDB 모두).
1시간 그래프의 아직 기록되지 않은 최근 구간은 서버 메모리에서 채웁니다. 정상 종료 때는 남은 값을 모두 기록하지만, 서버가 강제 종료되면 마지막 약 70초가 빠질 수 있습니다.
DB에 기록하지 못하는 동안에는 최대 6만 행·30분까지 메모리에 두고 다시 시도합니다. 30초 넘게 실패하면 에이전트에 `503`으로 답해,
에이전트가 샘플을 보관했다가 기록이 되살아난 뒤 다시 보냅니다. 그동안 실시간 화면은 보통 약 10초 간격으로 갱신되지만,
밀린 샘플이 한 요청에 다 들어가지 않으면(컨테이너가 많은 호스트의 긴 장애 등, 한 요청 2 MiB) 오래된 것부터 보내므로 실시간 화면이 멈추거나 늦게 따라옵니다.

### 소스에서 바로 실행 (개발용)

```bash
docker compose -f deploy/docker-compose.test.yml up -d --build   # MariaDB + 서버만, http://localhost:8080 (수집 8090)
docker compose -f deploy/docker-compose.test.yml --profile load up -d   # (선택) 부하 컨테이너, 10분 뒤 스스로 멈춤
docker compose -f deploy/docker-compose.test.yml --profile load down -v # 정리 (부하 컨테이너 포함)
```

부하 컨테이너(`web`, `cache`, `cpu-burner`, `traffic`, `disk-writer`, `stopped`)는 `load` 프로필로만 뜹니다.
CPU 반 코어, 초당 요청 5회, 디스크는 10초마다 4 MB(1회 실행에 최대 240 MB)로 묶여 있고 로그를 남기지 않습니다.
일찍 멈추려면 `docker compose -f deploy/docker-compose.test.yml --profile load rm -sf web cache cpu-burner traffic disk-writer stopped`.

## 3. 호스트 추가

대시보드 → **호스트 추가** → OS와 CPU를 고르고 나온 명령을 대상 머신에서 실행합니다.

```bash
f=$(mktemp) && curl -fsSk --pinnedpubkey 'sha256//인증서지문' -o "$f" https://서버:8090/downloads/monitoring-agent-linux-amd64 \
  && echo "파일SHA256  $f" | sha256sum -c && chmod +x "$f" \
  && sudo "$f" install --server https://서버:8090 --pin 'sha256//인증서지문' --token 1회용토큰; rm -f "$f"
```

`install`은 등록 → `/usr/local/bin`에 복사 → systemd(Linux) 또는 launchd(macOS) 서비스 등록 → 시작까지 합니다.
에이전트는 **포트를 열지 않고** 서버로 데이터를 보내기만 합니다.

| 파일 (`/downloads/`, 번들 `agents/`) | 대상 |
|---|---|
| `monitoring-agent-linux-amd64` | Linux x86_64 |
| `monitoring-agent-linux-arm64` | Linux ARM64 (`uname -m`이 `aarch64`: 라즈베리파이 64비트 OS, ARM 서버) |
| `monitoring-agent-linux-armv7` | Linux 32비트 ARM (`uname -m`이 `armv7l`: 라즈베리파이 2/3/4 32비트 OS). Pi 1·Zero(ARMv6)는 미지원 |
| `monitoring-agent-darwin-arm64` | macOS Apple Silicon |
| `monitoring-agent-darwin-amd64` | macOS Intel |
| `monitoring-agent-windows-amd64.exe` | Windows x64 |

### 에이전트 업그레이드

새 에이전트 파일로 `install`을 **`--token` 없이** 다시 실행합니다. 기존 설정 파일의 호스트 ID·비밀키·인증서 지문을 그대로 쓰고,
실행 파일만 바꾼 뒤 서비스를 다시 시작하므로 호스트가 새로 생기지 않고 기록도 이어집니다. 대시보드 없이도 할 수 있습니다:

```bash
# 번들의 agents/ 파일을 대상 머신에 복사한 뒤 (SHA-256은 번들 SHA256SUMS의 같은 이름 줄과 비교)
sha256sum monitoring-agent-linux-amd64 && chmod +x monitoring-agent-linux-amd64 && sudo ./monitoring-agent-linux-amd64 install

# 또는 서버에서 받기: 지문은 서버 로그의 "수집 포트 … 인증서 sha256//…" (docker compose logs monitoring | grep 인증서)
f=$(mktemp) && curl -fsSk --pinnedpubkey 'sha256//인증서지문' -o "$f" https://서버:8090/downloads/monitoring-agent-linux-amd64 \
  && echo "파일SHA256  $f" | sha256sum -c && chmod +x "$f" && sudo "$f" install; rm -f "$f"
```

macOS는 `sha256sum` 대신 `shasum -a 256`을 씁니다. Windows는 관리자 PowerShell에서 `Get-FileHash`로 확인한 뒤 `.\monitoring-agent-windows-amd64.exe install`.
`install`은 먼저 기존 설정으로 서명한 요청을 서버에 보내 봅니다. 서버가 거부하면(대시보드에서 호스트를 삭제했거나 비밀키가 다름) 설치하지 않고 알려 주고,
서버에 닿지 못하면 경고만 하고 설치합니다. `--token`을 주면 새 호스트로 등록되어 기록이 나뉩니다. 버전 확인은 `monitoring-agent version`.

### 에이전트 통신 보안

- **포트 분리**: 대시보드(8080)와 수집(8090) 포트가 다릅니다. 대시보드 포트로 온 에이전트 요청은 거부(421)하고, 수집 포트에는 화면·API가 없습니다.
  방화벽은 8080을 관리자 PC에, 8090을 모니터링할 서버들에 엽니다. `MON_AGENT_ALLOW`로 서버 쪽에서도 대역을 제한할 수 있습니다.
- **암호화와 인증서 고정**: 수집 포트는 서버가 처음 시작할 때 만든 자체 인증서(20년)로 HTTPS를 씁니다. 설치 명령에 그 공개키 지문이 들어가고,
  에이전트는 그 인증서만 믿습니다. 도메인이나 인증서 구입이 필요 없고, 중간에서 가로채거나 바꿀 수 없습니다.
- **비밀키를 보내지 않음**: 등록 뒤에는 요청마다 본문·시각을 호스트 비밀키로 서명(HMAC-SHA256)만 합니다. 시각이 서버와 2분 넘게 다르거나
  이미 받은 요청을 다시 보내면 거부합니다. 그래서 에이전트 머신의 시간 동기화(NTP)가 필요합니다.
  10초 이상 어긋나면 호스트 화면과 개요 카드에 시계 차이 경고가 나옵니다.
- **설치 파일 검증**: 명령이 내려받은 파일의 SHA-256을 확인한 뒤에만 실행합니다(Windows는 `Get-FileHash`).
- **전송 빈도 제한**: 호스트마다 초당 2회(순간 6회)를 넘으면 거부합니다.
- **비밀키 재발급**: 호스트 화면의 **비밀키 재발급** → 에이전트가 다음 전송 때 새 키를 받아 저장하고, 그 순간부터 이전 키는 무효입니다. 재설치가 필요 없습니다.
  새 키는 서버가 DB에 저장한 뒤에만 에이전트에 보냅니다. 유출된 키의 사본은 이것으로 막히지만, 그 키로 이미 전송하고 있는 쪽이 새 키를 먼저 받아 갈 수 있으므로 침해가 의심되면 호스트를 삭제하고 다시 등록하세요.
- **인증서 교체**: 설정 → 에이전트 통신 → **새 인증서 준비** → 모든 호스트가 새 지문을 받으면 **전환**. 그때 꺼져 있던 호스트는 다시 설치해야 합니다.
  켜져 있는데 새 지문을 아직 받지 않은 호스트가 있으면 서버가 전환을 거부하고 목록을 보여 주며, 확인하면 그래도 전환합니다.

대시보드(8080)는 HTTP 그대로입니다. HTTPS가 필요하면 앞에 리버스 프록시를 두고 `MON_TRUST_PROXY=true`로 설정하세요.

```bash
sudo monitoring-agent uninstall --purge     # 제거
monitoring-agent sample                     # 수집값 한 번 출력 (문제 확인용)
```

에이전트 로그: Linux는 `journalctl -u monitoring-agent`. macOS는 `/var/log/monitoring-agent.log`(5 MB마다 `.old` 1개 보관, `uninstall --purge`로 삭제).

## 비밀번호를 잊었을 때

```bash
docker exec -it monitoring-server /app/monitoring-server reset-password 아이디   # 번들 폴더에서
```

## 직접 빌드

```bash
./build.sh                     # dist/build/ 에 서버 3종 + 에이전트 6종 (Docker 없이, 개발용)
./release.sh                   # 배포 번들 (위 1번)
go test ./...                  # MON_TEST_DSN을 주면 MariaDB 테스트까지 실행
```

`build.sh`는 이 PC의 Go로 빌드하므로 이미지 안의 에이전트와 바이트가 다릅니다. 배포에는 `release.sh` 결과물만 쓰세요.

## 실측

| | 메모리 | CPU (코어 1개 기준) |
|---|---|---|
| 에이전트 · Linux (colima VM), 1초 수집, 컨테이너 8개 | 12 MB | 약 0.13% |
| 에이전트 · Linux, 5초 수집(이전 버전) | 12 MB | 약 0.05% |
| 에이전트 · macOS (M4), 1초 수집, SMC + 컨테이너 8개(Docker API) | 18 MB | 약 0.25% |
| 에이전트 · macOS, 5초 수집(이전 버전) | 18 MB | 약 0.05% |
| 서버 (호스트 2대, 브라우저 1개) | 약 25~40 MB | 약 0.1% |
| 기존 Python 에이전트 (참고) | 65 MB | 약 0.7% (3초 수집) |

서버 Docker 이미지: 에이전트 4종일 때 약 64 MB, gzip 번들 안에서 약 18 MB.
6종(32비트 ARM, Intel Mac 추가)이 되며 약 15 MB(gzip 약 6 MB) 늘어납니다 (다음 번들에서 재측정).

## 선택 기능

- **S.M.A.R.T.**: 대상 머신에 `smartmontools`가 있으면 10분마다 디스크 건강을 보냅니다.
  Ubuntu/라즈베리파이 `sudo apt install smartmontools`, macOS `brew install smartmontools`.
  잠든 HDD는 깨우지 않습니다 (`-n standby`).
- **GPU**: NVIDIA 드라이버(`nvidia-smi`)가 있으면 5초마다 사용률·메모리·온도·전력을 보냅니다.
- **Docker**: 에이전트는 Docker 소켓이 있는지만 알리고, 컨테이너는 대시보드 전체 보기나 **Host ▾ → Docker**의 **"Docker 추가"**에서 그 호스트를 켠 뒤부터 수집합니다. 켜고 끄는 것은 에이전트의 다음 전송 응답으로 전달되므로(최대 10초) 재설치나 포트 개방(2375 등)이 필요 없습니다. 에이전트는 같은 머신의 `docker.sock`만 씁니다 (`/var/run/docker.sock`, 에이전트 환경의 `DOCKER_HOST=unix://…`, macOS는 Docker Desktop·OrbStack·colima의 사용자 소켓). 컨테이너는 호스트마다 최대 500개까지 보냅니다(넘으면 실행 중인 것부터).
- **macOS Docker**: Docker Desktop, OrbStack, colima 모두 인식합니다 (cgroup을 볼 수 없어 Docker API로 수집).

## Synology NAS

NAS에는 아무것도 설치하지 않습니다. 대시보드의 **Synology NAS 추가**에서 DSM 주소와 계정을 넣으면, 서버가 DSM API로 상태를 읽어 일반 호스트처럼 보여줍니다.
그래프, 1년 보관, 알림도 일반 호스트와 똑같이 적용됩니다.

- 수집 주기: CPU·메모리·네트워크·디스크 I/O는 10초(대시보드를 보는 중에는 1초)마다, 볼륨·디스크 상태·온도는 1분마다 읽습니다.
- 드라이브·볼륨 상태: 드라이브는 풀에서의 상태와 건강 상태(S.M.A.R.T.)를 따로, 볼륨은 그 스토리지 풀과 함께 보고 더 나쁜 쪽을 보여줍니다. 데이터 스크러빙·확장 같은 작업, DSM의 "경고" 단계(예: 드라이브 사용 기간), 처음 보는 상태는 화면에만 표시합니다. 단, 처음 보는 상태라도 이름에 crash·fail·error처럼 고장을 뜻하는 말이 있으면 알립니다. 용량 부족은 상태 이상으로 보지 않고 디스크 사용률 규칙으로만 알립니다.
- 계정: DSM에서 **모니터링 전용 계정**을 만들어 administrators 그룹에 넣고, 2단계 인증은 끄세요. 시스템 정보 API가 관리자 권한을 요구합니다.
- 인증서: 자체 서명 인증서면 처음 한 번 지문(SHA-256)을 보여줍니다. DSM의 *제어판 → 보안 → 인증서*에서 같은지 확인한 뒤 신뢰하면, 그 뒤로는 그 인증서만 허용합니다. 인증서가 바뀌면 수집을 멈추고 화면에 알립니다. 의도한 변경이면 **NAS 연결 수정**에서 저장하면서 새 지문을 확인하세요.
- 비밀번호: `MON_SECRET_KEY`로 AES-256-GCM 암호화해 DB에 저장합니다. URL에는 실리지 않습니다(POST 본문으로만 보냄). 비밀번호가 틀리면 DSM이 IP를 자동 차단하지 않도록 재시도 간격을 늘립니다.

## Windows

호스트 추가 창에서 운영체제를 **Windows**로 고르고, 나온 명령을 **관리자 권한 PowerShell**에서 실행합니다.
그러면 에이전트가 `C:\Program Files\monitoring-agent\`에 설치되고, 자동 시작 서비스로 등록됩니다. 비정상 종료하면 5초 뒤 다시 시작합니다.
설정 파일(`C:\ProgramData\monitoring-agent\agent.json`)에는 호스트 비밀키가 있으므로 SYSTEM과 Administrators만 읽을 수 있게 권한을 겁니다.
로그는 같은 폴더의 `agent.log`에 남습니다 (5 MB가 넘으면 `agent.log.old`로 바꾸고 새로 씁니다). 제거하려면 관리자 PowerShell에서 `& "C:\Program Files\monitoring-agent\monitoring-agent.exe" uninstall`을 실행하세요.
코어별 사용률은 하이브리드 CPU(Intel 12세대 이후 등)면 성능·효율·저전력 효율 코어로 나눠 보여줍니다.
Windows에서는 온도·전력, Docker 수집을 지원하지 않습니다.

## 대시보드

**대시보드** 메뉴에서 원하는 지표만 모아 보는 화면을 만듭니다 (최대 50개, 모든 계정이 함께 씀).

- 위젯은 **숫자**(현재 값 하나. 메모리는 `5.6 GB / 125 GB`처럼 사용량과 전체 용량)나 **그래프**입니다. 그래프는 호스트나 컨테이너 최대 8개를 한 그래프에 겹쳐 그리고, 기간은 실시간·1시간~1년 중에서 고릅니다(1년은 하루 평균을 한 점으로).
- 지표: 호스트는 CPU·메모리·CPU 온도·전력·네트워크 수신/송신·디스크 읽기/쓰기, 컨테이너는 CPU·메모리·네트워크·디스크 읽기/쓰기. 한 위젯에 호스트와 컨테이너를 섞을 수는 없습니다.
- 크기는 1/3·1/2·2/3·전체 너비. 그래프 옆의 숫자 위젯은 윗줄이 차면 아랫줄에 이어서 놓입니다. 한 줄을 채우는 숫자·그래프 쌍(1/3과 2/3처럼)을 번갈아 놓으면 한 줄에 한 쌍씩 놓입니다.
- **편집**을 누르면 끌어서(또는 ←·→ 버튼으로) 순서를 바꾸고, 위젯을 고치거나 지울 수 있습니다.
- 서버는 배치만 저장하고, 값은 호스트 화면과 같은 실시간 스트림과 저장된 기록에서 가져옵니다. 대시보드를 보는 동안에는 호스트 화면처럼 1초마다 수집합니다.

## 알림

대시보드 **알림** 메뉴에서 규칙과 웹훅을 설정합니다.

| 종류 | 조건 |
|---|---|
| CPU · 메모리 · 온도 | 기준을 `지속 시간`(기본 5분) 동안 계속 넘을 때. 잠깐 한 번 기준 아래로 내려간 것은 끊긴 것으로 보지 않음(두 번 연속이거나 자주 내려가면 다시 잼). 기준보다 5 낮아져야 해소 |
| 디스크 | 어느 파일시스템이든 기준(기본 90%) 이상 |
| 오프라인 | 에이전트 응답이 기준(기본 60초) 이상 없음 |
| 컨테이너 | 1분 이상 실행되던 컨테이너가 15초 넘게 멈춰 있음 (짧은 일회성 작업은 제외). 목록에서 사라진 컨테이너는 30초 뒤 삭제된 것으로 보고 해소 |
| 디스크 상태 | S.M.A.R.T. 자가 진단 실패. Synology는 DSM이 드라이브를 고장·위험·고장 임박 등으로 볼 때도. 상태가 바뀌면 다시 알림 |
| 볼륨 상태 | Synology 볼륨이나 스토리지 풀이 성능 저하(드라이브 이상)·손상·읽기 전용이거나 파일 시스템 오류가 있을 때. 복구가 끝나 정상이 되어야 해소. 상태가 바뀌면 다시 알림 |

- 알림은 확인된 값으로만 해소됩니다. 서버를 다시 시작한 뒤에는 호스트가 다시 보고할 때까지 그 호스트의 알림을 그대로 두고(꺼진 호스트는 시작 후 오프라인 기준 시간이 지나야 알림),
  Docker 오류로 컨테이너 목록을 못 받거나 디스크 사용률·S.M.A.R.T.를 아직 다시 받지 못한 동안(다시 보고한 뒤 최대 1분, Synology는 읽을 때까지)에도 열린 알림을 유지합니다. 잠든 HDD처럼 상태를 알 수 없는 디스크의 알림도 그대로 둡니다. Docker 수집을 끄면 컨테이너 알림은 바로 해소됩니다.
- 호스트마다 열린 알림은 최대 50개입니다(오프라인 제외).

웹훅은 Discord·Slack 주소를 알아보고 형식을 맞춥니다. 그 밖의 주소에는 `{"text": …, "content": …}`를 보냅니다.
네트워크 오류·429·5xx는 최대 4번(처음 포함, 재시도 3번, 모두 2분 안에) 보내고(429는 `Retry-After`를 따름), 서버를 멈출 때 남은 알림은 5초 안에 한 번씩 보내 봅니다.
링크 로컬·클라우드 메타데이터 주소(169.254.x.x 등)는 거부하고 리디렉트는 따라가지 않습니다. 설정 화면에는 웹훅 주소의 호스트와 끝 4자만 보입니다(그대로 저장하면 기존 주소 유지).

## 진행 상황

| 항목 | 상태 |
|---|---|
| 에이전트 push, 1초/10초 자동 전환, 서버 장애 시 최근 300개(약 50분) 보관 후 재전송 | ✅ |
| 10초·1분·1시간 집계, 1년 보관, 보관 기간 지난 행 정리 | ✅ MariaDB·SQLite 테스트 |
| 로그인(argon2id), 세션, IP당 5회·계정당 10회 실패 잠금, CSRF·CSP | ✅ |
| 개요·상세 화면, 실시간/1시간~1년 그래프, 24시간제 시간축 | ✅ |
| 원클릭 설치 (다운로드 + 등록 + systemd 서비스) | ✅ Ubuntu 24.04 VM에서 확인 |
| Docker 컨테이너별 CPU·메모리·네트워크·디스크 (Linux cgroup v2) | ✅ VM에서 `docker stats`와 대조 |
| Docker 컨테이너 (macOS, Docker API) | ✅ colima·OrbStack으로 확인 |
| Docker 페이지 (호스트별 "Docker 추가"로 켜기, 행별 미니 그래프), 컨테이너 상세 페이지 (실시간 1초 + 1시간~1년) | ✅ |
| macOS 온도·팬·전력 (SMC) | ✅ M4에서 확인 |
| Linux CPU 전력 (Intel/AMD RAPL) | ✅ 코드 완료, 실기 검증 필요 |
| Linux 온도·팬 (hwmon), systemd cgroup 경로 | ✅ 코드 완료, 실기 검증 필요 (VM에는 센서 없음) |
| S.M.A.R.T. | ✅ macOS에서 확인, Linux 실기 검증 필요 |
| GPU (NVIDIA) | ✅ 코드 완료, 장비 없어 미검증 |
| 알림 (규칙, 기록, 웹훅) | ✅ |
| Synology NAS (DSM API, 인증서 고정, 암호화 저장) | ✅ 실제 DS218+ (DSM 7.2.2)에서 확인. 실시간 약 1.2초 간격 (DSM 응답 자체가 약 1초) |
| Windows 서비스 설치 (SCM, 재시작 정책, 설정 파일 ACL) | ✅ Windows 11에서 설치·수집 확인, 재시작 정책·ACL·업그레이드는 **실기 검증 필요** |
| 코어별 사용률을 성능·효율 코어로 나눠 보기 (Apple Silicon, Intel 하이브리드) | ✅ macOS에서 확인. Windows는 실제 PC에서 뽑은 기록과 Wine으로 확인, Windows·Linux **실기 검증 필요** |
| 32비트 ARM(라즈베리파이)·Intel Mac 에이전트 | ✅ 빌드 확인, 실기 검증 필요 |
| 에이전트 업그레이드 (`--token` 없이 `install`, 호스트 ID 유지) | ✅ 코드 완료, 실기 검증 필요 |
| 배포: 재현 가능한 이미지(digest 고정), 번들 agents/ = /downloads/, install.sh 덮어쓰기·방식 전환 방지 | ✅ |

## 라이선스

[MIT](LICENSE). 함께 들어 있는 외부 파일의 라이선스:

- 글꼴 NanumGothicCoding: SIL Open Font License 1.1 ([fonts/LICENSE.txt](internal/server/web/assets/fonts/LICENSE.txt))
- 차트 라이브러리 uPlot: MIT ([uPlot.LICENSE](internal/server/web/assets/vendor/uPlot.LICENSE))
- Go 의존성은 각 모듈의 라이선스를 따릅니다: BSD·MIT 계열, purego는 Apache-2.0, MySQL 드라이버는 MPL-2.0. 모두 MIT와 함께 쓸 수 있습니다.
