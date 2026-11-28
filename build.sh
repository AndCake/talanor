#!/usr/bin/env bash
# Cross-compile talanor for several platforms.
#
# Usage:
#   ./build.sh                 # build all default targets
#   ./build.sh arm64 armhf     # build only the given targets
#   ./build.sh --list          # show available targets
#
# Options (environment variables):
#   OUT=dist                   output directory
#   VERSION=1.2.3              version string embedded in the binary (default: git describe or date)
#   ARCHIVE=1                  also create .tar.gz / .zip archives
#   VULNCHECK=0                skip the govulncheck scan (needs network access)
#
# The SQLite driver is pure Go, so no C cross compiler is needed (CGO_ENABLED=0).

set -euo pipefail

cd "$(dirname "$0")"

# name -> "GOOS GOARCH [GOARM]"
declare -A TARGETS=(
  [x86_64]="linux amd64"
  [i386]="linux 386"
  [arm64]="linux arm64"
  [armhf]="linux arm 7"
  [armv6]="linux arm 6"
  [riscv64]="linux riscv64"
  [ppc64le]="linux ppc64le"
  [s390x]="linux s390x"
  [darwin-x86_64]="darwin amd64"
  [darwin-arm64]="darwin arm64"
  [windows-x86_64]="windows amd64"
  [windows-arm64]="windows arm64"
  [freebsd-x86_64]="freebsd amd64"
  [freebsd-arm64]="freebsd arm64"
)
DEFAULT_TARGETS=(x86_64 arm64 armhf armv6 i386 riscv64 darwin-x86_64 darwin-arm64 windows-x86_64 freebsd-x86_64)

OUT="${OUT:-dist}"
ARCHIVE="${ARCHIVE:-0}"
if [[ -z "${VERSION:-}" ]]; then
  VERSION="$(git describe --tags --always --dirty 2>/dev/null || date -u +%Y%m%d)"
fi

if [[ "${1:-}" == "--list" || "${1:-}" == "-l" ]]; then
  for t in $(printf '%s\n' "${!TARGETS[@]}" | sort); do
    printf '  %-16s %s\n' "$t" "${TARGETS[$t]}"
  done
  exit 0
fi
if [[ "${1:-}" == "--help" || "${1:-}" == "-h" ]]; then
  sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//'
  exit 0
fi

if [[ $# -gt 0 ]]; then
  selected=("$@")
else
  selected=("${DEFAULT_TARGETS[@]}")
fi

command -v go >/dev/null || { echo "error: go is not installed" >&2; exit 1; }
mkdir -p "$OUT"

# Known vulnerabilities in the code paths we use (Go standard library and
# dependencies). govulncheck is pinned in go.mod as a tool. It exits with
# 3 when vulnerable code is called; other failures (e.g. offline) only warn.
if [[ "${VULNCHECK:-1}" != "0" ]]; then
  echo "==> govulncheck"
  set +e
  go tool govulncheck ./...
  rc=$?
  set -e
  if [[ $rc -eq 3 ]]; then
    echo "error: govulncheck found vulnerabilities (set VULNCHECK=0 to build anyway)" >&2
    exit 1
  elif [[ $rc -ne 0 ]]; then
    echo "warning: govulncheck could not run (exit $rc), continuing" >&2
  fi
  echo
fi

failed=()
for t in "${selected[@]}"; do
  spec="${TARGETS[$t]:-}"
  if [[ -z "$spec" ]]; then
    echo "error: unknown target '$t' (use --list)" >&2
    exit 2
  fi
  read -r goos goarch goarm <<<"$spec"
  ext=""
  [[ "$goos" == "windows" ]] && ext=".exe"
  bin="$OUT/talanor-$VERSION-$t$ext"

  printf '==> %-16s (%s/%s%s) ' "$t" "$goos" "$goarch" "${goarm:+ v$goarm}"
  if CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" GOARM="${goarm:-}" \
     go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$bin" . ; then
    printf 'ok  %s\n' "$(du -h "$bin" | cut -f1)"
    if [[ "$ARCHIVE" == "1" ]]; then
      stage="$(mktemp -d)"
      cp "$bin" "$stage/talanor$ext"
      [[ -f README.md ]] && cp README.md "$stage/"
      if [[ "$goos" == "windows" ]]; then
        zipfile="$(realpath -m "$OUT/talanor-$VERSION-$t.zip")"
        rm -f "$zipfile"
        if command -v zip >/dev/null; then
          (cd "$stage" && zip -q -r "$zipfile" .)
        elif command -v bsdtar >/dev/null; then
          bsdtar -C "$stage" --format zip -cf "$zipfile" .
        elif command -v python3 >/dev/null; then
          (cd "$stage" && python3 -m zipfile -c "$zipfile" ./*)
        else
          echo "  (no zip tool found, creating .tar.gz instead)"
          tar -C "$stage" -czf "$OUT/talanor-$VERSION-$t.tar.gz" .
        fi
      else
        tar -C "$stage" -czf "$OUT/talanor-$VERSION-$t.tar.gz" .
      fi
      rm -rf "$stage"
    fi
  else
    echo "FAILED"
    failed+=("$t")
  fi
done

# Checksums for everything in the output folder.
(cd "$OUT" && sha256sum talanor-"$VERSION"-* >"SHA256SUMS-$VERSION" 2>/dev/null) || true

echo
echo "Output in $OUT/"
if [[ ${#failed[@]} -gt 0 ]]; then
  echo "Failed targets: ${failed[*]}" >&2
  exit 1
fi
