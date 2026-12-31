#!/bin/sh
#
# Create the SBOMs of sqliteditor in sbom/, one CycloneDX file per system.
# Run it after changing dependencies or VERSION, look at the changes
# (git diff sbom), and commit them. buildall.sh stops if they are outdated.
#
# Usage:
#   ./sbom.sh
#   TARGETS="linux/amd64 linux/arm64" ./sbom.sh
#
# Output: sbom/<os>-<arch>.cdx.json
#
# Needs internet access: Go downloads the generator, which is not installed.

set -eu

APP="sqliteditor"
OUT="sbom"
TARGETS="${TARGETS:-linux/amd64 freebsd/amd64 windows/amd64}"

# Apache-2.0. A fixed version, so that the files change only with the program.
SBOM_TOOL="github.com/CycloneDX/cyclonedx-gomod/cmd/cyclonedx-gomod@v1.12.0"

die() { echo "error: $*" >&2; exit 1; }

command -v go >/dev/null 2>&1 || die "go not found in PATH"
[ -f go.mod ] || die "run this script from the project root (go.mod not found)"
[ -f VERSION ] || die "VERSION file not found"

VERSION="$(tr -d ' \t\r\n' < VERSION)"
[ -n "$VERSION" ] || die "VERSION file is empty"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
trap 'exit 1' HUP INT TERM

go mod tidy

echo "==> SBOM generator"
env GOOS= GOARCH= GOFLAGS= GOBIN="$TMP" go install "$SBOM_TOOL" || die "cannot get the SBOM generator $SBOM_TOOL"

# Removes what differs from build to build: the checksums of the generator
# and of the binary, and the build settings.
strip_build() {
	awk '
		skip != "" { if ($0 == skip) skip = ""; next }
		/^        "hashes": \[$/ && !h { h = 1; skip = "        ],"; next }
		/^    "properties": \[$/ { p = 1; sub(/,$/, "", line); skip = "    ]"; next }
		{ if (NR > 1) print line; line = $0 }
		END { print line; exit !(h && p && skip == "") }
	' "$1" > "$2"
}

# SQLite is part of the Go module modernc.org/sqlite, so the generator does
# not see it. Scanners need its own name and version to find known problems.
SQLITE_DIR="$(go list -m -f '{{.Dir}}' modernc.org/sqlite)"
SQLITE_VERSION="$(grep -rhE '^const SQLITE_VERSION = ' "$SQLITE_DIR/lib" |
	sort -u | sed 's/.*"\(.*\)".*/\1/')"
echo "$SQLITE_VERSION" | grep -qxE '[0-9]+(\.[0-9]+)+' || die "cannot find the version of SQLite"

# The generator reports wrong licences for these two modules, because of the
# other licence files next to theirs. Both are BSD-3-Clause.
for m in modernc.org/sqlite modernc.org/libc; do
	grep -q "Neither the name" "$(go list -m -f '{{.Dir}}' "$m")/LICENSE" ||
		die "the licence of $m has changed, check sbom.sh"
done

fix_sbom() {
	awk -v v="$SQLITE_VERSION" '
		/^      "name": / { module = $2 }
		module == "\"modernc.org/sqlite\"," || module == "\"modernc.org/libc\"," {
			sub(/"id": "[^"]*"/, "\"id\": \"BSD-3-Clause\"")
		}
		{ print }
		/^  "components": \[$/ {
			print "    {"
			print "      \"bom-ref\": \"pkg:generic/sqlite@" v "\","
			print "      \"type\": \"library\","
			print "      \"name\": \"sqlite\","
			print "      \"version\": \"" v "\","
			print "      \"description\": \"SQLite, translated to Go in modernc.org/sqlite\","
			print "      \"licenses\": [ { \"license\": { \"id\": \"blessing\" } } ],"
			print "      \"cpe\": \"cpe:2.3:a:sqlite:sqlite:" v ":*:*:*:*:*:*:*\","
			print "      \"purl\": \"pkg:generic/sqlite@" v "\""
			print "    },"
			n++
		}
		/^      "dependsOn": \[$/ && !m { print "        \"pkg:generic/sqlite@" v "\","; m++ }
		END { exit !(n == 1 && m == 1) }
	' "$1" > "$2"
}

mkdir -p "$TMP/out"
for target in $TARGETS; do
	os="${target%/*}"
	arch="${target#*/}"
	name="$os-$arch.cdx.json"

	echo "==> $OUT/$name"
	CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
		go build -trimpath -buildvcs=false -o "$TMP/$APP" .

	# GOOS and GOARCH: otherwise the SBOM names the system of this computer.
	if ! GOOS="$os" GOARCH="$arch" "$TMP/cyclonedx-gomod" bin -json -licenses \
		-noserial -notimestamp -version "v$VERSION" \
		-output "$TMP/sbom.json" "$TMP/$APP" 2> "$TMP/sbom.log"; then
		cat "$TMP/sbom.log" >&2
		die "cannot create the SBOM for $target"
	fi
	# A version that is not on GitHub yet is not worth a warning.
	grep WRN "$TMP/sbom.log" | grep -v "/$APP@" >&2 || true

	strip_build "$TMP/sbom.json" "$TMP/stripped.json" || die "unexpected output of the SBOM generator"
	fix_sbom "$TMP/stripped.json" "$TMP/out/$name" || die "cannot complete the SBOM"
done

mkdir -p "$OUT"
cp "$TMP"/out/* "$OUT/"
echo "==> done; check the changes with: git diff $OUT"
