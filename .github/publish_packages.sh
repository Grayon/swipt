#!/usr/bin/env bash

set -euo pipefail

VERSION=$1
TAG=$2
mapfile -t TARGETS < <(jq -r '.optionalDependencies | keys[] | ltrimstr("@swipt/driver-")' cli/package.json)
npm install -g npm@latest
optional=()
for target in "${TARGETS[@]}"; do
  os=${target%-*}
  cpu=${target#*-}
  package=build/driver/$target
  if [ "$os" = win32 ]; then
    cli_executable=swipt.exe
    driver_executable=swipt-driver.exe
  else
    cli_executable=swipt
    driver_executable=swipt-driver
  fi
  chmod 755 "$package/$cli_executable" "$package/$driver_executable"
  jq -n --arg target "$target" --arg os "$os" --arg cpu "$cpu" --arg cli "$cli_executable" --arg driver "$driver_executable" --arg version "$VERSION" '{name: "@swipt/driver-\($target)", version: $version, license: "GPL-3.0-or-later",
    repository: {type: "git", url: "https://github.com/swipt-automation/swipt.git", directory: "cmd/swipt-driver"},
    os: [$os], cpu: [$cpu], bin: {swipt: $cli, "swipt-driver": $driver}, files: [$cli, $driver], publishConfig: {access: "public"}}' \
    > "$package/package.json"
  optional+=("optionalDependencies.@swipt/driver-$target=$VERSION")
done
DISK_IMAGE=Swipt/Resources/DeveloperDiskImage
DISK_IMAGE_VERSION=$(node -p "require('./$DISK_IMAGE/package.json').version")
if npm view "@swipt/developer-disk-image@$DISK_IMAGE_VERSION" version > /dev/null 2>&1; then
  echo "@swipt/developer-disk-image@$DISK_IMAGE_VERSION is already published"
else
  npm publish "./$DISK_IMAGE"
fi
npm pkg set "version=$VERSION" --prefix api
npm pkg set "version=$VERSION" "peerDependencies.@swipt/api=$VERSION" "dependencies.@swipt/developer-disk-image=$DISK_IMAGE_VERSION" "${optional[@]}" --prefix cli
for package in api "${TARGETS[@]/#/build/driver/}" cli; do
  cp LICENSE "$package/"
  PACKAGE=$(node -p "require('./$package/package.json').name")
  if npm view "$PACKAGE@$VERSION" version > /dev/null 2>&1; then
    echo "$PACKAGE@$VERSION is already published"
    PUBLISHED=true
  else
    npm publish "./$package" --tag "$TAG"
    PUBLISHED=false
  fi
  if [ "$PUBLISHED" = true ]; then
    npm dist-tag add "$PACKAGE@$VERSION" "$TAG"
  fi
  if [ "$TAG" != latest ]; then
    case "$(npm view "$PACKAGE@latest" version 2> /dev/null || true)" in
      *-*) npm dist-tag add "$PACKAGE@$VERSION" latest ;;
    esac
  fi
done
