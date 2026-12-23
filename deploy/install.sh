#!/bin/sh
# Install or upgrade the monitoring dashboard from this release bundle.
# Works offline: the server image is in images/, nothing is downloaded
# (the bundled-MariaDB option pulls mariadb:11.4 unless it is already loaded).
#
#   ./install.sh sqlite      SQLite file, no DB server (small setups)
#   ./install.sh mariadb     own MariaDB container on this machine
#   ./install.sh external    existing MariaDB elsewhere (run mariadb-init.sql there first)
#   ./install.sh             upgrade: keep the choice saved in .env
#
# Upgrade from a newer bundle: copy the old folder's .env here, then run
# ./install.sh. Data and .env are kept.
#
# It never deletes data, and it refuses what would lock you out of it:
# installing without .env when an earlier install exists (FORCE_NEW=1 to do
# it anyway) and switching the DB mode saved in .env (FORCE_SWITCH=1).
set -eu
cd "$(dirname "$0")"

VERSION="$(cat VERSION)"
die() { echo "오류: $*" >&2; exit 1; }
say() { printf '\n== %s\n' "$*"; }

command -v docker >/dev/null || die "docker가 없습니다"
docker compose version >/dev/null 2>&1 || die "docker compose (v2 플러그인)가 없습니다"
docker info >/dev/null 2>&1 || die "Docker에 접근할 수 없습니다 (sudo로 실행하거나 docker 그룹에 추가하세요)"

case "$(uname -m)" in
	x86_64 | amd64) ARCH=amd64 ;;
	aarch64 | arm64) ARCH=arm64 ;;
	*) die "지원하지 않는 CPU: $(uname -m)" ;;
esac

rand() { od -An -N24 -tx1 /dev/urandom | tr -d ' \n'; } # 48 hex chars

# set KEY VALUE in .env (replace or append)
setenv() {
	if grep -q "^$1=" .env; then
		tmp=$(mktemp) && sed "s|^$1=.*|$1=$2|" .env >"$tmp" && cat "$tmp" >.env && rm -f "$tmp"
	else
		echo "$1=$2" >>.env
	fi
}
getenv() { sed -n "s/^$1=//p" .env | tail -1; }

# existing: name what an earlier install left on this machine (the compose
# project name is fixed to "monitoring", so these names are too).
existing() {
	for c in monitoring-server monitoring-mariadb; do
		if docker container inspect "$c" >/dev/null 2>&1; then
			echo "컨테이너 $c"
			return 0
		fi
	done
	for v in monitoring_monitoring-data monitoring_monitoring-mariadb; do
		if docker volume inspect "$v" >/dev/null 2>&1; then
			echo "볼륨 $v"
			return 0
		fi
	done
	return 1
}

# old_mariadb: stop before inventing MariaDB passwords. The image applies them
# only to an empty volume; an existing volume keeps the ones it was made with.
old_mariadb() {
	docker volume inspect monitoring_monitoring-mariadb >/dev/null 2>&1 || return 0
	die "MariaDB 비밀번호가 .env에 없는데 기존 MariaDB 볼륨(monitoring_monitoring-mariadb)이 있습니다.
  그 볼륨을 만든 이전 .env의 MON_DB_PASSWORD와 MARIADB_ROOT_PASSWORD를 넣으세요.
  데이터를 버리고 새로 시작하려면 직접 지운 뒤 다시 실행하세요 (복구 불가):
      docker rm -f monitoring-server monitoring-mariadb; docker volume rm monitoring_monitoring-mariadb"
}

mode_of() {
	case "$1" in
		docker-compose.sqlite.yml) echo sqlite ;;
		docker-compose.mariadb.yml) echo mariadb ;;
		docker-compose.yml) echo external ;;
		*) echo "$1" ;;
	esac
}

# check FILE: compare with SHA256SUMS, so a damaged copy is not loaded.
check() {
	[ -f SHA256SUMS ] || return 0
	line=$(awk -v f="$1" '$2 == f' SHA256SUMS)
	[ -n "$line" ] || die "$1 이 SHA256SUMS에 없습니다"
	if command -v sha256sum >/dev/null; then
		echo "$line" | sha256sum -c - >/dev/null 2>&1 || die "$1 이 손상됐습니다 (SHA-256 불일치). 번들을 다시 받으세요"
	else
		echo "$line" | shasum -a 256 -c - >/dev/null 2>&1 || die "$1 이 손상됐습니다 (SHA-256 불일치). 번들을 다시 받으세요"
	fi
}

MODE="${1:-}"
case "$MODE" in
	sqlite) FILE=docker-compose.sqlite.yml ;;
	mariadb) FILE=docker-compose.mariadb.yml ;;
	external) FILE=docker-compose.yml ;;
	"") ;;
	*) die "사용법: ./install.sh [sqlite|mariadb|external]" ;;
esac

FIRST=0
if [ ! -f .env ]; then
	# Without the old .env a new one would get new passwords and a new
	# MON_SECRET_KEY: the server could not open the existing DB or NAS secrets.
	if [ -z "${FORCE_NEW:-}" ] && found=$(existing); then
		old=$(docker container inspect -f '{{index .Config.Labels "com.docker.compose.project.working_dir"}}' monitoring-server 2>/dev/null || true)
		die "이 머신에 기존 설치가 있습니다 ($found). 이 폴더에는 .env가 없습니다.
  업그레이드라면 이전 번들 폴더의 .env를 복사한 뒤 다시 실행하세요:
      cp ${old:-<이전 번들 폴더>}/.env . && ./install.sh
  .env 없이 설치하면 새 비밀번호와 MON_SECRET_KEY가 만들어져 기존 DB에 접속할 수 없고
  저장된 NAS 비밀번호도 풀 수 없습니다. 그래도 새로 설치하려면: FORCE_NEW=1 ./install.sh ${MODE:-<방식>}"
	fi
	[ -n "$MODE" ] || die "처음 설치할 때는 방식을 고르세요: ./install.sh sqlite | mariadb | external"
	[ "$FILE" != docker-compose.mariadb.yml ] || old_mariadb
	(umask 077 && cp .env.example .env)
	FIRST=1
fi
chmod 600 .env
# The first compose file is the mode. A site may name files of its own after
# it (docker-compose.yml:/path/network.yml); they are kept.
SAVED="$(getenv COMPOSE_FILE)"
SAVED="${SAVED%%:*}"
if [ -n "$MODE" ]; then
	# A different mode means a different, empty database: new agent-port
	# certificate (every agent must be reinstalled) and a new admin account.
	if [ -n "$SAVED" ] && [ "$SAVED" != "$FILE" ] && [ -z "${FORCE_SWITCH:-}" ]; then
		die "이 설치는 $(mode_of "$SAVED") 방식입니다 (.env의 COMPOSE_FILE=$SAVED).
  업그레이드는 방식 없이 ./install.sh 로 실행하세요.
  $MODE 방식으로 바꾸면 기존 데이터는 옮겨지지 않고(볼륨은 그대로 남음) 빈 DB로 시작합니다.
  수집 포트 인증서가 새로 만들어져 모든 에이전트를 다시 설치해야 하고, 관리자 계정도 다시 만들어야 합니다.
  그래도 바꾸려면: FORCE_SWITCH=1 ./install.sh $MODE"
	fi
	[ "$SAVED" = "$FILE" ] || setenv COMPOSE_FILE "$FILE"
else
	FILE="$SAVED"
	[ -n "$FILE" ] || die ".env에 COMPOSE_FILE이 없습니다. ./install.sh sqlite | mariadb | external 로 실행하세요"
fi

# Secrets: generate once, never overwrite, and never invent one that an
# existing install already depends on.
if [ -z "$(getenv MON_SECRET_KEY)" ]; then
	if [ -z "${FORCE_NEW:-}" ] && [ "$FIRST" = 0 ] && found=$(existing); then
		die "MON_SECRET_KEY가 .env에 없는데 기존 설치가 있습니다 ($found).
  이전 .env의 MON_SECRET_KEY를 넣으세요 (새 키로는 저장된 NAS 비밀번호를 풀 수 없습니다).
  새 키를 만들려면: FORCE_NEW=1 ./install.sh"
	fi
	setenv MON_SECRET_KEY "$(rand)"
fi
if [ "$FILE" = docker-compose.mariadb.yml ]; then
	for k in MON_DB_PASSWORD MARIADB_ROOT_PASSWORD; do
		[ -z "$(getenv "$k")" ] || continue
		old_mariadb
		setenv "$k" "$(rand)"
	done
fi
PREV="$(getenv MON_VERSION)"
[ "$PREV" != "$VERSION" ] || PREV="" # the same bundle again, or the run that made .env
setenv MON_VERSION "$VERSION"

if [ "$FIRST" = 1 ]; then
	ip=$(hostname -I 2>/dev/null | awk '{print $1}') || true
	# BusyBox/Alpine has no hostname -I; the source address of the default route
	# is the same thing (no packet is sent).
	[ -n "${ip:-}" ] || ip=$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for (i = 1; i < NF; i++) if ($i == "src") { print $(i + 1); exit }}') || true
	[ -n "${ip:-}" ] && setenv MON_PUBLIC_URL "http://$ip:8080"
	say ".env를 만들었습니다. 아래 값을 확인한 뒤 ./install.sh 를 다시 실행하세요"
	echo "  MON_PUBLIC_URL  브라우저가 접속할 주소 (지금: $(getenv MON_PUBLIC_URL))"
	echo "                  에이전트는 같은 호스트의 수집 포트 8090(HTTPS, MON_AGENT_PORT)로 접속합니다"
	echo "  MON_AGENT_ALLOW 수집 포트에 접속할 수 있는 대역 (예: 192.168.1.0/24). 비우면 모두 허용"
	if [ "$FILE" = docker-compose.yml ]; then
		echo "  MON_DB_HOST     공용 MariaDB 주소"
		echo "  MON_DB_PASSWORD mariadb-init.sql에서 정한 monitoring 계정 비밀번호"
		echo "  MON_DB_TLS      (선택) DB 연결 암호화: true | skip-verify | preferred | false"
		echo "  MON_DB_CA       (선택) DB 인증서를 발급한 사설 CA의 PEM 파일 경로"
	fi
	echo "  MON_SECRET_KEY  자동 생성됨. NAS 비밀번호 암호화 키이므로 .env를 따로 백업하세요"
	exit 0
fi

if [ "$FILE" = docker-compose.yml ]; then
	[ -n "$(getenv MON_DB_HOST)" ] || die ".env의 MON_DB_HOST를 채우세요"
	[ -n "$(getenv MON_DB_PASSWORD)" ] || die ".env의 MON_DB_PASSWORD를 채우세요"
fi
case "$(getenv MON_PUBLIC_URL)" in
	*localhost* | *127.0.0.1*) echo "경고: MON_PUBLIC_URL이 localhost입니다. 다른 머신의 에이전트는 접속할 수 없습니다" >&2 ;;
	http://192.168.1.10:8080) echo "경고: MON_PUBLIC_URL이 .env.example의 예시 값 그대로입니다. 이 서버의 주소가 맞는지 확인하세요" >&2 ;;
esac

IMG="images/monitoring-server-$VERSION-linux-$ARCH.tar.gz"
[ -f "$IMG" ] || die "$IMG 가 없습니다 (이 번들에 $ARCH 이미지가 없음)"
check "$IMG"
say "이미지 불러오기: $IMG"
gunzip -c "$IMG" | docker load
if [ "$FILE" = docker-compose.mariadb.yml ] && ls images/mariadb-*.tar.gz >/dev/null 2>&1; then
	for m in images/mariadb-*"$ARCH"*.tar.gz; do
		[ -f "$m" ] || continue
		check "$m"
		gunzip -c "$m" | docker load
	done
fi

say "시작: monitoring-server $VERSION${PREV:+ (이전 $PREV)}"
docker compose up -d --remove-orphans

printf '상태 확인 중'
i=0
while [ $i -lt 60 ]; do
	st=$(docker inspect -f '{{.State.Health.Status}}' monitoring-server 2>/dev/null || echo none)
	[ "$st" = healthy ] && break
	printf '.'
	sleep 2
	i=$((i + 1))
done
echo
if [ "$st" != healthy ]; then
	docker compose logs --tail 30 monitoring >&2 || true
	die "서버가 정상 상태가 되지 않았습니다 (위 로그 확인)"
fi
say "완료: $(getenv MON_PUBLIC_URL)"
dp="$(getenv MON_PORT)"
ap="$(getenv MON_AGENT_PORT)"
echo "방화벽: 대시보드 ${dp:-8080} 포트는 관리자 PC에, 수집 ${ap:-8090} 포트(HTTPS)는 모니터링할 서버들에 열어 주세요."
if [ -n "$PREV" ]; then
	echo "이전 이미지 정리: docker image rm monitoring-server:$PREV"
	echo "에이전트도 새 버전으로 올리려면 README.txt의 '에이전트 업그레이드'를 보세요 (등록 정보 유지)."
fi
echo "처음이면 브라우저로 접속해 관리자 계정을 만드세요."
