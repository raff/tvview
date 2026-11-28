#!/bin/sh
# Writes the Windows resources (icon, version information, manifest) of
# tvview.exe and vpnhelper.exe as rsrc_windows_<arch>.syso beside each one's
# main package, where go build picks them up by itself.
#
#   windows/resources.sh amd64|arm64
#
# Needs llvm-windres (brew install llvm); set WINDRES to use another path.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
root=$(dirname "$here")

arch=${1:-}
case $arch in
amd64) target=pe-x86-64 ;;
arm64) target=aarch64-w64-mingw32 ;;
*) echo "usage: $0 amd64|arm64" >&2; exit 2 ;;
esac

windres=${WINDRES:-}
if [ -z "$windres" ]; then
	for c in llvm-windres /opt/homebrew/opt/llvm/bin/llvm-windres /usr/local/opt/llvm/bin/llvm-windres; do
		if command -v "$c" >/dev/null 2>&1; then
			windres=$c
			break
		fi
	done
fi
if [ -z "$windres" ]; then
	echo "$0: llvm-windres not found: brew install llvm, or set WINDRES" >&2
	exit 1
fi

# The text version is whatever git calls this build. The numeric one Windows
# also wants comes from the latest tag, and is 0.0.0.0 without one.
version=$(git -C "$root" describe --tags --always --dirty 2>/dev/null || echo 0.0.0)
tag=$(git -C "$root" describe --tags --abbrev=0 2>/dev/null || true)
numbers=$(printf '%s\n' "$tag" | sed -n 's/^v\{0,1\}\([0-9][0-9.]*\).*/\1/p')
numeric=$(printf '%s\n' "$numbers" | awk -F. '{ printf "%d,%d,%d,%d", $1, $2, $3, $4 }')
numeric=${numeric:-0,0,0,0}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# resource OUTDIR NAME DESCRIPTION EXECUTION-LEVEL
resource() {
	outdir=$1 name=$2 description=$3 level=$4
	sed -e "s/@NAME@/$name/g" -e "s/@LEVEL@/$level/g" "$here/app.manifest.in" >"$tmp/app.manifest"
	sed -e "s/@NAME@/$name/g" -e "s/@DESCRIPTION@/$description/g" \
		-e "s/@VERSION@/$version/g" -e "s/@NUMERIC@/$numeric/g" \
		"$here/resources.rc.in" >"$tmp/resources.rc"
	cp "$here/tvview.ico" "$tmp/"
	(cd "$tmp" && "$windres" --no-preprocess --target="$target" -O coff \
		-i resources.rc -o "$outdir/rsrc_windows_$arch.syso")
}

resource "$root" tvview "TV View" asInvoker
resource "$root/cmd/vpnhelper" vpnhelper "TV View VPN helper" requireAdministrator
