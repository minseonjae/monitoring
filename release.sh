#!/bin/sh
# Build a versioned, offline-installable release bundle:
#
#   dist/release/monitoring-<VERSION>.tar.gz
#     VERSION, install.sh, README.txt, .env.example, mariadb-init.sql,
#     docker-compose{,.mariadb,.sqlite}.yml,
#     images/monitoring-server-<VERSION>-linux-{amd64,arm64}.tar.gz,
#     images/mariadb-11.4-linux-{amd64,arm64}.tar.gz   (unless NO_MARIADB=1),
#     agents/monitoring-agent-*  (copied out of the server image: byte for byte
#                                 the files the dashboard serves at /downloads/),
#     SHA256SUMS
#
#   ./release.sh                       # VERSION defaults to today (YYYY.MM.DD)
#   VERSION=1.0.0 ./release.sh
#   ARCHES=amd64 NO_MARIADB=1 ./release.sh   # smaller bundle
#   MARIADB_TEST=1 ./release.sh        # also run the MariaDB SQL tests in a
#                                      # throwaway in-memory MariaDB container
#   FORCE=1 ./release.sh               # overwrite an existing bundle of this VERSION
set -eu
cd "$(dirname "$0")"

VERSION="${VERSION:-$(date +%Y.%m.%d)}"
ARCHES="${ARCHES:-amd64 arm64}"
NAME="monitoring-$VERSION"
OUT="dist/release/$NAME"
# Pinned by multi-arch index digest; saved under the plain tag, which is what
# docker-compose.mariadb.yml runs. Bump both together.
MARIADB_TAG=mariadb:11.4
MARIADB_DIGEST=sha256:221c31c85c2243416cd7067326bc803694243bcf1d1edd3e655bee3e3124a476

die() { echo "오류: $*" >&2; exit 1; }

TMPD=""
TESTDB=""
cleanup() {
	if [ -n "$TESTDB" ]; then docker rm -f "$TESTDB" >/dev/null 2>&1 || true; fi
	if [ -n "$TMPD" ]; then rm -rf "$TMPD"; fi
}
trap cleanup EXIT
trap 'exit 1' INT TERM

# Two different builds must never carry the same version number.
if [ -e "dist/release/$NAME.tar.gz" ] && [ -z "${FORCE:-}" ]; then
	die "dist/release/$NAME.tar.gz 가 이미 있습니다. 새 버전 번호를 쓰거나 (예: VERSION=$VERSION.1) 덮어쓰려면 FORCE=1"
fi

# mariadb_test: run the server package tests against a throwaway MariaDB whose
# data lives in RAM (tmpfs), so nothing is written to disk; removed on exit.
mariadb_test() {
	TESTDB="monitoring-release-test-$$"
	echo "== MariaDB 테스트 (임시 컨테이너 $TESTDB, 데이터는 메모리)"
	docker run -d --rm --name "$TESTDB" -p 127.0.0.1::3306 \
		--tmpfs /var/lib/mysql:rw,size=512m --memory 512m \
		-e MARIADB_ROOT_PASSWORD=release-test -e MARIADB_DATABASE=monitoring_test \
		-e MARIADB_USER=monitoring -e MARIADB_PASSWORD=release-test \
		"mariadb@$MARIADB_DIGEST" --innodb-buffer-pool-size=64M --innodb-use-native-aio=0 >/dev/null
	i=0
	until docker exec "$TESTDB" healthcheck.sh --connect --innodb_initialized >/dev/null 2>&1; do
		i=$((i + 1))
		[ "$i" -lt 90 ] || die "임시 MariaDB가 시작되지 않았습니다 (docker logs $TESTDB)"
		sleep 1
	done
	port=$(docker port "$TESTDB" 3306/tcp | sed -n '1s/.*://p')
	[ -n "$port" ] || die "임시 MariaDB 포트를 찾지 못했습니다"
	MON_TEST_DSN="monitoring:release-test@tcp(127.0.0.1:$port)/monitoring_test" \
		go test -count=1 ./internal/server/
	docker rm -f "$TESTDB" >/dev/null
	TESTDB=""
}

echo "== 검사"
gofmt -l cmd internal | grep . && die "gofmt 필요"
# Every script the page loads: a syntax error in i18n.js (loaded first, in
# <head>) would break every page.
if command -v node >/dev/null; then
	for f in $(find internal/server/web -name '*.js' | sort); do
		node --check "$f" || die "자바스크립트 문법 오류: $f"
	done
elif [ -z "${SKIP_JS_CHECK:-}" ]; then
	die "node가 없어 화면 스크립트를 검사할 수 없습니다 (node를 설치하거나 SKIP_JS_CHECK=1)"
fi
# Every /assets/ file index.html references must exist (it is embedded as is).
for a in $(grep -oE '(src|href)="/assets/[^"]*"' internal/server/web/index.html | sed -E 's/^[a-z]+="\/(.*)"$/\1/'); do
	[ -f "internal/server/web/$a" ] || die "index.html이 없는 파일을 불러옵니다: /$a"
done
for os in linux darwin windows; do GOOS=$os go vet ./...; done
GOOS=linux GOARCH=arm go vet ./cmd/agent/ ./internal/agent/ ./internal/proto/ # 32-bit Raspberry Pi agent
go test -count=1 ./...
if [ -n "${MON_TEST_DSN:-}" ]; then
	echo "MariaDB 테스트 포함 (MON_TEST_DSN)"
elif [ -n "${MARIADB_TEST:-}" ]; then
	mariadb_test
else
	echo "경고: MariaDB SQL은 검사하지 않았습니다 (SQLite만). MARIADB_TEST=1 ./release.sh 로 임시 MariaDB에서 검사할 수 있습니다" >&2
fi
# govulncheck runs on the built binaries (see vulncheck), not on this source
# tree: the shipped files are built by the Go toolchain pinned in the
# Dockerfile, which this machine's Go may not match.
VULNCHECK=""
if [ -n "${SKIP_VULNCHECK:-}" ]; then
	:
elif command -v govulncheck >/dev/null; then
	VULNCHECK=1
else
	echo "경고: govulncheck가 없어 취약점은 검사하지 않습니다 (go install golang.org/x/vuln/cmd/govulncheck@latest, 생략하려면 SKIP_VULNCHECK=1)" >&2
fi

# vulncheck FILE...: govulncheck reads the Go and module versions from each
# binary's build info (-s -w keeps it; the check is then per package).
vulncheck() {
	[ -n "$VULNCHECK" ] || return 0
	for f in "$@"; do
		govulncheck -mode=binary "$f" || die "govulncheck가 ${f##*/} 에서 취약점을 찾았습니다 (무시하려면 SKIP_VULNCHECK=1)"
	done
}

# check_agent_names DIR: the dashboard serves only the names in server.go's
# agentFiles, so both lists must match or an install tab points at nothing.
check_agent_names() {
	for f in "$1/"*; do
		grep -qF "\"${f##*/}\"" internal/server/server.go || die "${f##*/} 가 internal/server/server.go agentFiles에 없습니다"
	done
	for n in $(grep -oE '"monitoring-agent-[a-z0-9]+-[a-z0-9]+(\.exe)?"' internal/server/server.go | tr -d '"'); do
		[ -f "$1/$n" ] || die "agentFiles의 $n 이 이미지에 없습니다 (Dockerfile agents 단계)"
	done
}

# save IMAGE ARCH FILE: one platform only, so older Docker engines can load it.
# Streams into gzip: no uncompressed copy is written to disk. sh has no
# pipefail, so docker save's own failure is recorded in a file, and the
# archive is read back once.
save() {
	rm -f "$TMPD/save.fail"
	{ docker save --platform "linux/$2" "$1" || : >"$TMPD/save.fail"; } | gzip -6 >"$3"
	[ ! -e "$TMPD/save.fail" ] || die "이미지 저장 실패: $1 linux/$2"
	gzip -dc "$3" | tar -tf - >/dev/null || die "이미지 파일이 손상됐습니다: $3"
	[ "$(wc -c <"$3")" -gt 1000000 ] || die "이미지 저장 실패: $1 linux/$2"
}

rm -rf "$OUT" "dist/release/$NAME.tar.gz" "dist/release/$NAME.tar.gz.sha256"
mkdir -p "$OUT/images" "$OUT/agents"
TMPD=$(mktemp -d)

# This machine's architecture goes last, so the local tags end up runnable here
# without a third build.
HOST_ARCH=$(docker version -f '{{.Server.Arch}}' 2>/dev/null || true)
ORDER=""
for a in $ARCHES; do
	if [ "$a" != "$HOST_ARCH" ]; then ORDER="$ORDER $a"; fi
done
for a in $ARCHES; do
	if [ "$a" = "$HOST_ARCH" ]; then ORDER="$ORDER $a"; fi
done

for arch in $ORDER; do
	echo "== 서버 이미지 linux/$arch"
	docker buildx build --platform "linux/$arch" --build-arg "VERSION=$VERSION" \
		--load -t "monitoring-server:$VERSION" .
	save "monitoring-server:$VERSION" "$arch" "$OUT/images/monitoring-server-$VERSION-linux-$arch.tar.gz"

	# agents/ is copied out of the image itself; every architecture's image
	# must hold the same files (the agents stage is built once, see Dockerfile).
	cid=$(docker create --platform "linux/$arch" "monitoring-server:$VERSION")
	rm -rf "$TMPD/agents" "$TMPD/monitoring-server"
	docker cp "$cid:/app/downloads" "$TMPD/agents" || { docker rm "$cid" >/dev/null; die "에이전트 복사 실패 (linux/$arch)"; }
	docker cp "$cid:/app/monitoring-server" "$TMPD/monitoring-server" || { docker rm "$cid" >/dev/null; die "서버 실행 파일 복사 실패 (linux/$arch)"; }
	docker rm "$cid" >/dev/null
	vulncheck "$TMPD/monitoring-server"
	if [ -z "$(ls "$OUT/agents")" ]; then
		check_agent_names "$TMPD/agents"
		cp "$TMPD/agents/"* "$OUT/agents/"
		vulncheck "$OUT/agents/"*
	else
		for f in "$OUT/agents/"* "$TMPD/agents/"*; do
			cmp -s "$OUT/agents/${f##*/}" "$TMPD/agents/${f##*/}" ||
				die "linux/$arch 이미지의 ${f##*/} 가 다른 아키텍처 이미지와 다릅니다"
		done
	fi

	if [ -z "${NO_MARIADB:-}" ]; then
		echo "== $MARIADB_TAG linux/$arch"
		docker pull -q --platform "linux/$arch" "mariadb@$MARIADB_DIGEST" >/dev/null
		docker tag "mariadb@$MARIADB_DIGEST" "$MARIADB_TAG"
		save "$MARIADB_TAG" "$arch" "$OUT/images/mariadb-11.4-linux-$arch.tar.gz"
	fi
done

echo "== 에이전트"
chmod 755 "$OUT/agents/"*
ls -l "$OUT/agents"

cp deploy/install.sh deploy/.env.example deploy/mariadb-init.sql \
	deploy/docker-compose.yml deploy/docker-compose.mariadb.yml deploy/docker-compose.sqlite.yml \
	deploy/README.txt "$OUT/"
chmod +x "$OUT/install.sh"
echo "$VERSION" >"$OUT/VERSION"
(cd "$OUT" && find . -type f ! -name SHA256SUMS | sed 's|^\./||' | sort | xargs shasum -a 256 >SHA256SUMS)

# macOS tar would add a ._ file and xattr headers for every file.
COPYFILE_DISABLE=1 tar --no-xattrs -C dist/release -czf "dist/release/$NAME.tar.gz" "$NAME"
(cd dist/release && shasum -a 256 "$NAME.tar.gz" >"$NAME.tar.gz.sha256")
echo
du -sh "$OUT"/images/* "$OUT/agents" "dist/release/$NAME.tar.gz"
echo "완료: dist/release/$NAME.tar.gz"
