#!/bin/sh
# Build Reppu. Needs Go 1.26 and nothing else.
#
#   ./build.sh            build ./reppu
#   ./build.sh install    build and install to ~/.local/bin (PREFIX=/usr/local for /usr/local/bin)
#   ./build.sh test       run the tests (REPPU_MODES_DIR=folder adds the extra mode tests)
#   ./build.sh clean      remove the built binary
#   ./build.sh release    build archives for Linux and macOS (x86-64, arm64) in dist/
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
	# On a version tag (v1.2.3), the version is the tag.
	if tag=$(git describe --tags --exact-match 2>/dev/null); then
		case "$tag" in v[0-9]*) ldflags="$ldflags -X main.version=${tag#v}" ;; esac
	fi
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
	rm -rf dist
	;;
release)
	go vet ./...
	go test ./...
	version=$(sed -n 's/^[[:space:]]*version = "\(.*\)"$/\1/p' main.go | head -n 1)
	if tag=$(git describe --tags --exact-match 2>/dev/null); then
		version=${tag#v}
	fi
	rm -rf dist
	mkdir -p dist
	for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
		os=${target%/*}
		arch=${target#*/}
		name="reppu-$version-$os-$arch"
		mkdir -p "dist/$name"
		GOOS=$os GOARCH=$arch CGO_ENABLED=0 go build -trimpath -ldflags="$ldflags" -o "dist/$name/reppu" .
		cp README.md "dist/$name/"
		tar -C dist -czf "dist/$name.tar.gz" "$name"
		rm -rf "dist/$name"
		echo "built dist/$name.tar.gz"
	done
	if command -v sha256sum >/dev/null 2>&1; then sum="sha256sum"; else sum="shasum -a 256"; fi
	(cd dist && $sum ./*.tar.gz | sed 's| \./| |' > SHA256SUMS)
	echo "checksums in dist/SHA256SUMS; upload dist/* to a release (e.g. gh release create v$version dist/*)"
	;;
*)
	sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'
	exit 2
	;;
esac
