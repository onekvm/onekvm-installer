#!/bin/sh
set -eu

version=${1:?version is required}
case "${2:-release}" in
    release)
        binaries=dist
        destination="dist/v${version}"
        architectures="riscv64 arm64"
        ;;
    nanokvm-preview)
        binaries=dist/nanokvm-preview
        destination="$binaries/installer"
        architectures=riscv64
        ;;
    *) echo "Unknown package profile: $2" >&2; exit 1 ;;
esac
mkdir -p "$destination"
rm -f "$destination"/onekvm-installer-*-linux-* \
    "$destination"/onekvm.sh "$destination"/THIRD_PARTY_NOTICES.txt \
    "$destination"/SHA256SUMS
staging=$(mktemp -d "$destination/.package.XXXXXX")
trap 'rm -rf "$staging"' EXIT HUP INT TERM

notices="$staging/THIRD_PARTY_NOTICES.txt"
printf 'OneKVM Installer %s — third-party licenses\n' "$version" >"$notices"
find vendor -type f \( -name 'LICENSE*' -o -name 'COPYING*' \) | LC_ALL=C sort >"$staging/licenses.list"
# This module declares its MIT license in README rather than a LICENSE file.
printf '%s\n' vendor/github.com/mattn/go-localereader/README.md >>"$staging/licenses.list"
while IFS= read -r license; do
    printf '\n===== %s =====\n\n' "$license" >>"$notices"
    cat "$license" >>"$notices"
done <"$staging/licenses.list"

for architecture in $architectures; do
    name="onekvm-installer-${version}-linux-${architecture}"
    install -m0755 "$binaries/onekvm-installer-linux-${architecture}" "$destination/$name"
done

if [ "${2:-release}" = nanokvm-preview ]; then
    image=https://tmp-file.onekvm.org/nanokvm/preview-r1/onekvm-nanokvm-0.2.0-preview-r1.img
    sed "s|^preview_image=$|preview_image=$image|" onekvm.sh >"$staging/onekvm.sh"
    install -m0755 "$staging/onekvm.sh" "$destination/onekvm.sh"
else
    install -m0755 onekvm.sh "$destination/onekvm.sh"
fi
install -m0644 "$notices" "$destination/THIRD_PARTY_NOTICES.txt"
(cd "$destination" && sha256sum ./onekvm.sh ./onekvm-installer-*-linux-* ./THIRD_PARTY_NOTICES.txt >SHA256SUMS)
printf 'Packages: %s\n' "$destination"
