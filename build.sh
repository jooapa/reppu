#!/bin/sh
# Build Reppu. Needs Go 1.26 and nothing else.
#
#   ./build.sh            build ./reppu
#   ./build.sh install    build and install to ~/.local/bin (PREFIX=/usr/local for /usr/local/bin)
#   ./build.sh test       run the tests (REPPU_MODES_DIR=folder adds the extra mode tests)
#   ./build.sh clean      remove the built binary
#
# GOOS and GOARCH cross-compile as usual, e.g. GOOS=linux GOARCH=arm64 ./build.sh
set -eu
cd "$(dirname "$0")"

if ! command -v go >/dev/null 2>&1; then
	echo "build.sh: Go is not installed (https://go.dev/dl/)" >&2
	exit 1
fi

out=${OUT:-reppu}
case "$out" in
/*) run=$out ;;
*) run=./$out ;;
esac
ldflags="-s -w"
if commit=$(git rev-parse --short HEAD 2>/dev/null); then
	if [ -n "$(git status --porcelain --untracked-files=no 2>/dev/null)" ]; then
		commit="$commit-dirty"
	fi
	ldflags="$ldflags -X main.commit=$commit"
fi

build() {
	CGO_ENABLED=0 go build -trimpath -ldflags="$ldflags" -o "$out" .
	if [ -z "${GOOS:-}${GOARCH:-}" ]; then
		echo "built $run: $("$run" --version)"
	else
		echo "built $run for ${GOOS:-$(go env GOOS)}/${GOARCH:-$(go env GOARCH)}"
	fi
}

case "${1:-build}" in
build)
	build
	;;
install)
	build
	bindir="${PREFIX:-$HOME/.local}/bin"
	mkdir -p "$bindir"
	if [ -f "$bindir/reppu" ]; then
		cp -p "$bindir/reppu" "$bindir/reppu.old"
	fi
	install -m 755 "$run" "$bindir/reppu"
	echo "installed $bindir/reppu (the previous one is reppu.old)"
	case ":$PATH:" in
	*":$bindir:"*) ;;
	*) echo "note: $bindir is not on your PATH" ;;
	esac
	;;
test)
	go vet ./...
	go test ./...
	;;
clean)
	rm -f "$out"
	;;
*)
	sed -n '2,9p' "$0" | sed 's/^# \{0,1\}//'
	exit 2
	;;
esac
