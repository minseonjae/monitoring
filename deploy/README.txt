모니터링 대시보드 설치 번들
==========================

필요한 것: Linux 서버 (x86_64 또는 ARM64), Docker + docker compose v2.
인터넷이 없어도 설치할 수 있습니다. 서버 이미지와 MariaDB 이미지가 images/에 들어 있습니다.

1. 설치
-------
  tar xzf monitoring-<버전>.tar.gz && cd monitoring-<버전>
  shasum -a 256 -c SHA256SUMS            (번들 전체 확인, 선택. install.sh는 불러올 이미지를 직접 확인합니다)

  방식을 하나 고릅니다.
    ./install.sh mariadb     이 서버에 MariaDB 컨테이너도 같이 띄움 (권장)
    ./install.sh sqlite      DB 서버 없이 파일 하나 (호스트 10대 이하 권장)
    ./install.sh external    이미 있는 공용 MariaDB 사용
                             (그 DB에서 먼저: mariadb -u root -p < mariadb-init.sql)

  처음 실행하면 .env만 만들고 멈춥니다. .env에서 다음 값을 확인하세요.
    MON_PUBLIC_URL   브라우저가 접속할 주소. localhost 대신 IP나 도메인을 쓰세요
                     에이전트는 같은 호스트의 수집 포트(8090, HTTPS)로 접속합니다
    MON_AGENT_ALLOW  (선택) 수집 포트에 접속할 수 있는 대역. 예: 192.168.1.0/24
    MON_DB_HOST / MON_DB_PASSWORD   external 방식일 때만 입력
    MON_DB_TLS       (선택, external) DB 연결 암호화: true | skip-verify | preferred | false
    MON_DB_CA        (선택, external) DB 인증서를 발급한 사설 CA의 PEM 파일 경로 (인증서까지 확인)

  external: 공용 MariaDB가 이 서버의 컨테이너라면 그 Docker 네트워크에 붙는 것이 좋습니다.
  번들 폴더 바깥에 network.yml을 만들고(네트워크 이름이 mariadb일 때)
    services:
      monitoring:
        networks: [default, mariadb]
    networks:
      mariadb:
        external: true
  .env에 COMPOSE_FILE=docker-compose.yml:/경로/network.yml, MON_DB_HOST=<DB 컨테이너 이름> 을 넣으세요.
  "network ... not found"로 시작하지 않으면 docker compose up -d --force-recreate (데이터는 DB에 있어 안전).
  비밀번호와 MON_SECRET_KEY는 자동으로 생성됩니다.

  ./install.sh 를 한 번 더 실행하면 이미지를 불러와 서버를 시작합니다.
  브라우저로 MON_PUBLIC_URL에 접속해 관리자 계정을 만드세요.

  .env는 꼭 따로 백업하세요. MON_SECRET_KEY를 잃으면 NAS 비밀번호를 모두 다시 넣어야 합니다.

2. 업그레이드
-------------
  새 번들을 풀고, 기존 폴더의 .env를 새 폴더로 복사한 뒤 ./install.sh 를 (방식 없이) 실행합니다.
    cp /이전/번들/폴더/.env . && ./install.sh
  데이터(DB 볼륨)와 설정은 그대로 유지되고, 새 테이블·컬럼은 서버가 시작할 때 추가합니다.
  되돌리려면 이전 번들 폴더에서 ./install.sh 를 실행합니다.

  install.sh는 데이터를 지우지 않으며, 다음 경우에는 멈추고 이유를 알려 줍니다.
    - 기존 설치(컨테이너나 볼륨)가 있는데 .env가 없을 때: 새 비밀번호·키로는 기존 DB와
      NAS 비밀번호를 쓸 수 없기 때문입니다. 그래도 새로 설치하려면 FORCE_NEW=1
    - .env에 저장된 방식과 다른 방식을 줄 때 (예: sqlite → mariadb): 데이터는 옮겨지지 않고
      빈 DB로 시작해 모든 에이전트를 다시 설치해야 합니다. 그래도 바꾸려면 FORCE_SWITCH=1

3. 에이전트
-----------
  설치: 대시보드 → Host → 호스트 추가 → OS와 CPU를 고르고 나온 명령을 대상 머신에서 실행합니다.
  에이전트는 수집 포트의 /downloads/ 에서 받아지므로 대상 머신에 인터넷이 없어도 됩니다.
  명령에 서버 인증서 지문과 파일 SHA-256이 들어 있어, 다른 서버나 바뀐 파일이면 설치하지 않습니다.
  에이전트 머신의 시계가 서버와 2분 넘게 다르면 전송이 거부됩니다(NTP 시간 동기화 필요).
  10초 이상 차이 나면 대시보드의 호스트 화면과 개요 카드에 경고가 표시됩니다.
  Docker 컨테이너는 전체 보기나 Host → Docker의 "Docker 추가"에서 호스트를 골라야 수집합니다.

  agents/ 폴더의 파일은 대시보드가 /downloads/ 로 내려주는 파일과 바이트 단위로 같습니다
  (SHA256SUMS에 SHA-256이 있습니다). 직접 옮겨 설치하거나 업그레이드할 때 씁니다.
    monitoring-agent-linux-amd64        Linux x86_64
    monitoring-agent-linux-arm64        Linux ARM64 (uname -m 이 aarch64: 라즈베리파이 64비트 OS 등)
    monitoring-agent-linux-armv7        Linux 32비트 ARM (uname -m 이 armv7l: 라즈베리파이 2/3/4 32비트 OS.
                                        Pi 1·Zero(ARMv6)는 지원하지 않음)
    monitoring-agent-darwin-arm64       macOS Apple Silicon
    monitoring-agent-darwin-amd64       macOS Intel
    monitoring-agent-windows-amd64.exe  Windows x64

  에이전트 업그레이드 (등록 정보 유지, 1회용 토큰 불필요)
    서버를 올린 뒤 각 머신에서 새 에이전트 파일로 install 을 --token 없이 다시 실행합니다.
    호스트 ID·비밀키·인증서 지문은 기존 설정 파일에서 그대로 쓰고, 실행 파일만 바꾼 뒤 서비스를 재시작합니다.
    서버가 기존 설정을 거부하면(호스트 삭제 등) 설치하지 않고 알려 줍니다.
    (--token 을 주면 새 호스트로 등록되어 기록이 나뉩니다.)

    번들의 파일로 (Linux 예):
      scp agents/monitoring-agent-linux-amd64 대상머신:/tmp/
      대상 머신에서:
        sha256sum /tmp/monitoring-agent-linux-amd64     (SHA256SUMS의 같은 이름 줄과 같은지 확인. macOS는 shasum -a 256)
        chmod +x /tmp/monitoring-agent-linux-amd64 && sudo /tmp/monitoring-agent-linux-amd64 install
        rm /tmp/monitoring-agent-linux-amd64
    서버에서 받아서 (Linux 예). 지문은 서버 로그의 "수집 포트 … 인증서 sha256//…" 값
    (docker compose logs monitoring | grep 인증서), SHA-256은 SHA256SUMS의 agents/ 줄입니다.
      f=$(mktemp) && curl -fsSk --pinnedpubkey 'sha256//지문' -o "$f" https://서버:8090/downloads/monitoring-agent-linux-amd64 \
        && echo "SHA256값  $f" | sha256sum -c && chmod +x "$f" && sudo "$f" install; rm -f "$f"
    Windows (관리자 PowerShell):
      Get-FileHash .\monitoring-agent-windows-amd64.exe      (SHA256SUMS와 비교)
      .\monitoring-agent-windows-amd64.exe install
    확인: monitoring-agent version

4. 운영
-------
  상태      docker compose ps          (monitoring-server가 healthy여야 함)
  로그      docker compose logs -f monitoring
  중지      docker compose down        (데이터는 남음. 볼륨까지 지우려면 down -v)
            external 방식의 데이터는 공용 DB에 있어 down -v로 지워지지 않습니다. 완전히 지우려면 DB 관리자로
            DROP DATABASE monitoring; DROP USER 'monitoring'@'%';   (되돌릴 수 없음)
  비밀번호를 잊었을 때
            docker exec -it monitoring-server /app/monitoring-server reset-password 아이디

  백업은 번들 폴더에서 실행합니다. backups/ 는 본인만 읽을 수 있게(umask 077) 만듭니다.

  백업 (mariadb 방식). 서버를 멈추지 않고, 테이블도 잠그지 않습니다 (--single-transaction)
    (umask 077; mkdir -p backups && docker exec monitoring-mariadb sh -c \
      'exec mariadb-dump --single-transaction --quick -uroot -p"$MARIADB_ROOT_PASSWORD" monitoring' \
      | gzip > "backups/monitoring-$(date +%Y%m%d-%H%M).sql.gz")
    gzip -dc backups/monitoring-<날짜>.sql.gz | tail -n 1      ("-- Dump completed" 이면 정상)
  복원 (mariadb 방식)
    docker compose stop monitoring
    gzip -dc backups/monitoring-<날짜>.sql.gz | docker exec -i monitoring-mariadb sh -c \
      'exec mariadb -uroot -p"$MARIADB_ROOT_PASSWORD" monitoring'
    docker compose start monitoring

  백업 (external 방식): DB 관리자가 같은 옵션으로 덤프하고, 같은 권한 규칙으로 보관합니다.
    (umask 077; mariadb-dump --single-transaction --quick -h DB주소 -u root -p monitoring | gzip > monitoring.sql.gz)
    root가 그 서버 안에서만 접속되는 컨테이너라면(이름이 mariadb일 때) 이렇게 합니다.
    (umask 077; docker exec mariadb sh -c \
      'exec mariadb-dump --single-transaction --quick -uroot -p"$MARIADB_ROOT_PASSWORD" monitoring' \
      | gzip > monitoring-<날짜>.sql.gz)
    gzip -dc monitoring-<날짜>.sql.gz | tail -n 1   ("-- Dump completed" 이면 정상. 실패해도 파일은 생기니 꼭 확인)
  복원 (external 방식). 덤프가 정상일 때만 하세요. 지금 DB의 내용을 덮어씁니다
    docker compose stop monitoring
    gzip -dc monitoring-<날짜>.sql.gz | docker exec -i mariadb sh -c \
      'exec mariadb -uroot -p"$MARIADB_ROOT_PASSWORD" monitoring'
    docker compose start monitoring

  백업 (sqlite 방식). 서버가 몇 초 멈춥니다 (그동안 에이전트가 보관했다가 다시 보냄)
    docker compose stop monitoring
    docker compose logs --tail 1 monitoring      ("종료"로 끝나야 정상 종료. 아니면 start 후 다시 stop)
    (umask 077; mkdir -p backups && docker cp monitoring-server:/data "backups/monitoring-$(date +%Y%m%d-%H%M)")
    docker compose start monitoring
    폴더에는 monitoring.db 하나만 있어야 합니다. -wal 파일이 같이 있으면 정상 종료되지 않은 채 복사된 것이니 다시 백업하세요.
  복원 (sqlite 방식). 서버는 nonroot 사용자로 돌기 때문에 복사본에 쓰기 권한을 줍니다.
    복사본은 본인만 들어갈 수 있는 restore/ 폴더에 두고, 성공하든 실패하든 지웁니다 (DB에 비밀 정보가 있음)
    (docker compose down으로 컨테이너를 지웠다면 먼저 docker compose up -d monitoring)
    docker compose stop monitoring
    docker compose logs --tail 1 monitoring      ("종료"로 끝나야 정상 종료. 아니면 start 후 다시 stop)
    (umask 077; mkdir -p restore && cp backups/monitoring-<날짜>/monitoring.db restore/) && chmod 666 restore/monitoring.db
    docker cp restore/monitoring.db monitoring-server:/data/monitoring.db; rm -rf restore
    docker compose start monitoring

  백업 파일은 비밀번호만큼 중요합니다.
    - DB에는 수집 포트 인증서의 개인키, 호스트마다의 서명 키(비밀키의 SHA-256, 그 자체가 서명 키),
      재발급 중인 새 비밀키, 알림 웹훅 주소, 로그인 기기 쿠키 서명 키가 암호화 없이 들어 있습니다. 백업을 가진 사람은
      아무 호스트의 지표를 위조할 수 있고, 네트워크를 가로챌 수 있다면 에이전트에게 서버로 위장할 수 있습니다.
    - 로그인 비밀번호는 argon2id 해시, 세션·등록 토큰은 SHA-256 해시로만 저장됩니다.
    - NAS 비밀번호는 MON_SECRET_KEY로 암호화돼 있어 백업과 .env를 함께 가진 사람만 풀 수 있습니다.
      백업과 .env는 따로 보관하고, 다른 곳으로 옮길 때는 암호화하세요 (예: gpg -c 파일).
    - 유출이 의심되면: 설정 → 에이전트 통신 → "새 인증서 준비" 후 "전환", 호스트마다 "비밀키 재발급",
      웹훅 주소 재발급, NAS 계정 비밀번호 변경.

  포트: 대시보드 8080/tcp (MON_PORT) 는 관리자 PC에,
        수집 8090/tcp (MON_AGENT_PORT, HTTPS) 는 모니터링할 서버들에 엽니다.
        에이전트 자신은 포트를 열지 않습니다.
  대시보드 HTTPS가 필요하면 앞에 리버스 프록시(nginx, Caddy 등)를 두고 MON_TRUST_PROXY=true로 설정하세요.
  보안 작업: 호스트 화면 "비밀키 재발급", 설정 → 에이전트 통신 → "새 인증서 준비"/"전환" (재설치 불필요)
