#!/bin/sh
#
# Cross-compile sqliteditor for Linux, FreeBSD and Windows.
# The version comes from the VERSION file (also embedded into the binary).
#
# Usage:
#   ./buildall.sh
#   TARGETS="linux/amd64 windows/amd64" ./buildall.sh
#
# Output: dist/sqliteditor-<version>-<os>-<arch>.tar.gz (.zip for Windows)
#         dist/sqliteditor-<version>-<os>-<arch>.cdx.json (SBOM, from sbom/)
#         dist/SHA256SUMS

set -eu

APP="sqliteditor"
OUT="dist"
TARGETS="${TARGETS:-linux/amd64 freebsd/amd64 windows/amd64}"

die() { echo "error: $*" >&2; exit 1; }

command -v go >/dev/null 2>&1 || die "go not found in PATH"
[ -f go.mod ] || die "run this script from the project root (go.mod not found)"
[ -f VERSION ] || die "VERSION file not found"

VERSION="$(tr -d ' \t\r\n' < VERSION)"
[ -n "$VERSION" ] || die "VERSION file is empty"

sha256_file() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$@"
	elif command -v sha256 >/dev/null 2>&1; then
		sha256 -r "$@"
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$@"
	else
		return 1
	fi
}

echo "==> $APP version $VERSION ($(go version))"

go mod tidy
go vet ./...

mkdir -p "$OUT"
rm -rf "$OUT"/* # keeps the tracked dist/.gitignore

MODULE="$(go list -m)"
SUPPORTED="$(go tool dist list)"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
trap 'exit 1' HUP INT TERM

# check_sbom binary sbom: the committed SBOM must list this version and exactly
# the modules in the binary. SQLite has no slash in its name; it is not a module.
check_sbom() {
	[ -f "$2" ] || die "$2 is missing, run ./sbom.sh for this target"
	{
		echo "$MODULE v$VERSION"
		go version -m "$1" | awk '$1 == "dep" { print $2, $3 }'
	} | sort > "$TMP/binary"
	awk -F '"' '
		/^      "name": / { name = $4 }
		/^      "version": / && name ~ /\// { print name, $4 }
	' "$2" | sort > "$TMP/sbom"
	if ! diff "$TMP/sbom" "$TMP/binary" >&2; then
		die "$2 is outdated (< SBOM, > program), run ./sbom.sh and commit"
	fi
}

for target in $TARGETS; do
	os="${target%/*}"
	arch="${target#*/}"

	if ! echo "$SUPPORTED" | grep -qx "$target"; then
		die "unsupported target: $target (see: go tool dist list)"
	fi

	name="${APP}-${VERSION}-${os}-${arch}"
	bin="$APP"
	[ "$os" = "windows" ] && bin="$APP.exe"
	stage="$OUT/$name"

	echo "==> building $target"
	mkdir -p "$stage"

	CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
		go build -trimpath -ldflags "-s -w" -o "$stage/$bin" .

	check_sbom "$stage/$bin" "sbom/$os-$arch.cdx.json"
	cp "sbom/$os-$arch.cdx.json" "$OUT/$name.cdx.json"

	for f in README.md LICENSE LICENSE.md VERSION; do
		[ -f "$f" ] && cp "$f" "$stage/"
	done

	if [ "$os" = "windows" ] && command -v zip >/dev/null 2>&1; then
		(cd "$OUT" && zip -qr "$name.zip" "$name")
	else
		[ "$os" = "windows" ] && echo "    note: zip not found, using tar.gz for windows"
		tar -C "$OUT" -czf "$OUT/$name.tar.gz" "$name"
	fi

	rm -rf "$stage"
done

echo "==> checksums"
(
	cd "$OUT"
	sha256_file ./*.* > SHA256SUMS ||
		echo "    note: no sha256 tool found, skipping checksums"
)

echo "==> done"
ls -lh "$OUT"
