#!/usr/bin/env bash
set -euo pipefail

export LC_ALL=C
umask 022

phase='checking release inputs'
failure=''
reset_packages=0
packages_dir=''

fail() {
    failure=$1
    exit 1
}

cleanup() {
    local status=$?
    if (( status != 0 )); then
        printf 'packages.sh: %s\n' "${failure:-failed while $phase}" >&2
        if (( reset_packages )); then
            rm -rf -- "$packages_dir" || printf 'packages.sh: could not clear %s\n' "$packages_dir" >&2
        fi
    fi
}

trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

launchers=(
    fartex-linux-amd64
    fartex-linux-arm64
    fartex-darwin-amd64
    fartex-darwin-arm64
    fartex-windows-amd64.exe
)

[[ $# -eq 1 ]] || fail 'usage: bash scripts/release/packages.sh <release-dir>'
[[ -d "$1" ]] || fail "release directory does not exist: $1"
release_dir=$(CDPATH='' cd -- "$1" && pwd -P)
for input in "${launchers[@]}" SHA256SUMS release.json; do
    [[ -f "$release_dir/$input" ]] || fail "missing required input: $input"
done

version=$(sed -nE '
    :join
    $! {
        N
        b join
    }
    s/\n/ /g
    s/.*"version"[[:space:]]*:[[:space:]]*"([^"]*)".*/\1/p
' "$release_dir/release.json")
version_pattern='^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$'
[[ "$version" =~ $version_pattern ]] || fail 'missing or invalid version in release.json'
epoch_pattern='^-?[0-9]+$'
[[ "${SOURCE_DATE_EPOCH:-}" =~ $epoch_pattern ]] || fail 'set SOURCE_DATE_EPOCH to an integer Unix timestamp'
export SOURCE_DATE_EPOCH

phase='resetting the packages directory'
packages_dir="$release_dir/packages"
reset_packages=1
rm -rf -- "$packages_dir"
mkdir -- "$packages_dir"

declare -A checksums
checksum_pattern='^([^[:space:]]+) [ *](.+)$'
digest_pattern='^[0-9A-Fa-f]{64}$'
for launcher in "${launchers[@]}"; do
    phase="verifying $launcher"
    count=0
    expected=''
    while IFS= read -r line || [[ -n "$line" ]]; do
        line=${line%$'\r'}
        if [[ "$line" =~ $checksum_pattern && "${BASH_REMATCH[2]}" == "$launcher" ]]; then
            (( count += 1 ))
            expected=${BASH_REMATCH[1],,}
        fi
    done < "$release_dir/SHA256SUMS"
    (( count > 0 )) || fail "no SHA256SUMS entry for $launcher"
    (( count == 1 )) || fail "multiple SHA256SUMS entries for $launcher"
    [[ "$expected" =~ $digest_pattern ]] || fail "invalid SHA256SUMS digest for $launcher"
    actual=$(sha256sum < "$release_dir/$launcher")
    [[ "${actual%% *}" == "$expected" ]] || fail "SHA-256 mismatch for $launcher"
    checksums[$launcher]=$expected
done

phase='preparing the Docker mount'
mount_dir=$release_dir
if command -v cygpath >/dev/null 2>&1; then
    mount_dir=$(cygpath -w -- "$release_dir")
fi

repository='https://github.com/oguzhanf/fartex'
release_url="$repository/releases/download/v$version"
fallback_notice="fartex is licensed under Apache-2.0. Source: $repository"

run_container() {
    MSYS_NO_PATHCONV=1 docker run --rm -i \
        -e SOURCE_DATE_EPOCH -e LC_ALL=C -e TZ=UTC -e "FARTEX_NOTICE=$fallback_notice" \
        -v "$mount_dir:/work" "$@"
}

# A Debian version ending in a hyphen needs a nonempty revision.
deb_version=$version
if [[ "$deb_version" == *- ]]; then
    deb_version+='~'
fi

for arch in amd64 arm64; do
    phase="building the $arch Debian package"
    run_container --name "fxie-pkg-deb-$arch" --network none \
        debian:stable-slim bash -s -- "$version" "$deb_version" "$arch" <<'DEB_SCRIPT'
set -euo pipefail
umask 022
export DPKG_DEB_THREADS_MAX=1

version=$1
deb_version=$2
arch=$3
stage="/stage/fartex_${version}_${arch}"
doc="$stage/usr/share/doc/fartex"

install -d -m 0755 "$stage/DEBIAN" "$stage/usr/bin" "$doc"
install -m 0755 "/work/fartex-linux-$arch" "$stage/usr/bin/fartex"
if [[ -f /work/licenses/NOTICE ]]; then
    install -m 0644 /work/licenses/NOTICE "$doc/NOTICE"
else
    printf '%s\n' "$FARTEX_NOTICE" > "$doc/NOTICE"
fi

cat > "$doc/copyright" <<'COPYRIGHT'
Project: fartex
Source: https://github.com/oguzhanf/fartex
License: Apache-2.0
The Apache License, Version 2.0 is available at
/usr/share/common-licenses/Apache-2.0.
COPYRIGHT

cat > "$stage/DEBIAN/control" <<CONTROL
Package: fartex
Version: $deb_version
Architecture: $arch
Section: utils
Priority: optional
Maintainer: fartex project <https://github.com/oguzhanf/fartex>
Homepage: https://github.com/oguzhanf/fartex
Description: fartex launcher
 This package only installs the fartex launcher and runs nothing at install time.
CONTROL

chown -R root:root "$stage"
find "$stage" -type d -exec chmod 0755 {} +
find "$stage" -type f -exec touch -h -d "@$SOURCE_DATE_EPOCH" {} +
find "$stage" -depth -type d -exec touch -h -d "@$SOURCE_DATE_EPOCH" {} +
dpkg-deb --root-owner-group -Zxz --build "$stage" "/work/packages/fartex_${version}_${arch}.deb"
DEB_SCRIPT
done

# RPM uses a tilde for the prerelease separator and underscores for other hyphens.
rpm_version=${version//-/_}
if [[ "$version" != *+* ]]; then
    rpm_version=${rpm_version/_/\~}
fi

build_rpm() {
    local arch=$1 docker_arch=$2
    phase="building the $arch RPM package"
    run_container --name "fxie-pkg-rpm-$arch" \
        fedora:latest bash -s -- "$version" "$rpm_version" "$arch" "fartex-linux-$docker_arch" <<'RPM_SCRIPT'
set -euo pipefail
umask 022

version=$1
rpm_version=$2
arch=$3
launcher=$4

dnf -y --setopt='*.countme=0' --setopt=timeout=30 --setopt=retries=5 install rpm-build
topdir=$(mktemp -d)
mkdir -p "$topdir"/{BUILD,BUILDROOT,RPMS,SOURCES,SPECS,SRPMS}
spec="$topdir/SPECS/fartex.spec"

cat > "$spec" <<SPEC
%global debug_package %{nil}
%define __os_install_post %{nil}
%global _build_id_links none
Name: fartex
Version: $rpm_version
Release: 1
Summary: fartex launcher
License: Apache-2.0
URL: https://github.com/oguzhanf/fartex
AutoReq: no
AutoProv: no

%description
This package installs the fartex launcher.

%install
install -D -m 0755 "/work/$launcher" "%{buildroot}%{_bindir}/fartex"
if [ -f /work/licenses/NOTICE ]; then
    install -m 0644 /work/licenses/NOTICE NOTICE
else
    printf '%%s\n' "\$FARTEX_NOTICE" > NOTICE
fi
touch -h -d "@\$SOURCE_DATE_EPOCH" "%{buildroot}%{_bindir}/fartex" NOTICE

%files
%attr(0755,root,root) %{_bindir}/fartex
%license NOTICE
SPEC

rpmbuild -bb --target "$arch" \
    --define "_topdir $topdir" \
    --define '_buildhost localhost' \
    --define 'clamp_mtime_to_source_date_epoch 1' \
    --define '_build_mtime_policy clamp_to_source_date_epoch' \
    --define 'use_source_date_epoch_as_buildtime 1' \
    "$spec"
install -m 0644 "$topdir/RPMS/$arch/fartex-$rpm_version-1.$arch.rpm" \
    "/work/packages/fartex-$version-1.$arch.rpm"
RPM_SCRIPT
}

build_rpm x86_64 amd64
build_rpm aarch64 arm64

phase='writing the winget manifests'
mkdir -- "$packages_dir/winget" "$packages_dir/homebrew"
cat > "$packages_dir/winget/oguzhanf.fartex.yaml" <<YAML
# yaml-language-server: \$schema=https://aka.ms/winget-manifest.version.1.9.0.schema.json
PackageIdentifier: oguzhanf.fartex
PackageVersion: $version
DefaultLocale: en-US
ManifestType: version
ManifestVersion: 1.9.0
YAML

cat > "$packages_dir/winget/oguzhanf.fartex.installer.yaml" <<YAML
# yaml-language-server: \$schema=https://aka.ms/winget-manifest.installer.1.9.0.schema.json
PackageIdentifier: oguzhanf.fartex
PackageVersion: $version
Installers:
  - Architecture: x64
    InstallerType: portable
    InstallerUrl: $release_url/fartex-windows-amd64.exe
    InstallerSha256: ${checksums[fartex-windows-amd64.exe]^^}
    Commands: [fartex]
ManifestType: installer
ManifestVersion: 1.9.0
YAML

cat > "$packages_dir/winget/oguzhanf.fartex.locale.en-US.yaml" <<YAML
# yaml-language-server: \$schema=https://aka.ms/winget-manifest.defaultLocale.1.9.0.schema.json
PackageIdentifier: oguzhanf.fartex
PackageVersion: $version
PackageLocale: en-US
Publisher: oguzhanf
PackageName: fartex
PackageUrl: $repository
License: Apache-2.0
ShortDescription: Open-source, defensive AI agents for incident response.
ManifestType: defaultLocale
ManifestVersion: 1.9.0
YAML

phase='writing the Homebrew formula'
cat > "$packages_dir/homebrew/fartex.rb" <<RUBY
class Fartex < Formula
  desc "Open-source, defensive AI agents for incident response"
  homepage "$repository"
  version "$version"
  license "Apache-2.0"

  on_macos do
    on_arm do
      url "$release_url/fartex-darwin-arm64"
      sha256 "${checksums[fartex-darwin-arm64]}"
    end
    on_intel do
      url "$release_url/fartex-darwin-amd64"
      sha256 "${checksums[fartex-darwin-amd64]}"
    end
  end

  on_linux do
    on_arm do
      url "$release_url/fartex-linux-arm64"
      sha256 "${checksums[fartex-linux-arm64]}"
    end
    on_intel do
      url "$release_url/fartex-linux-amd64"
      sha256 "${checksums[fartex-linux-amd64]}"
    end
  end

  def install
    bin.install Dir["fartex-*"].first => "fartex"
  end

  test do
    system bin/"fartex", "version"
  end
end
RUBY

package_files=(
    "packages/fartex_${version}_amd64.deb"
    "packages/fartex_${version}_arm64.deb"
    "packages/fartex-$version-1.x86_64.rpm"
    "packages/fartex-$version-1.aarch64.rpm"
    packages/winget/oguzhanf.fartex.yaml
    packages/winget/oguzhanf.fartex.installer.yaml
    packages/winget/oguzhanf.fartex.locale.en-US.yaml
    packages/homebrew/fartex.rb
)

phase='setting timestamps and reporting package files'
(
    cd -- "$release_dir"
    touch -c -h -d "@$SOURCE_DATE_EPOCH" -- "${package_files[@]}" \
        packages/winget packages/homebrew packages
    sha256sum -- "${package_files[@]}"
    printf '\nFiles written:\n'
    printf '  %s\n' "${package_files[@]}"
)
