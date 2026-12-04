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
npm pkg set "version=$VERSION" --prefix api
npm pkg set "version=$VERSION" "peerDependencies.@swipt/api=$VERSION" --prefix builder
npm pkg set "version=$VERSION" "dependencies.@swipt/developer-disk-image=$DISK_IMAGE_VERSION" "${optional[@]}" --prefix cli

wait_for_package() {
  local name=$1
  local version=$2
  local tarball=""
  for ((i = 0; i < 90; i++)); do
    tarball=$(curl -fsSL -H 'Accept: application/vnd.npm.install-v1+json' "https://registry.npmjs.org/$name" 2> /dev/null | jq -r --arg version "$version" '.versions[$version].dist.tarball // empty' || true)
    if [ -n "$tarball" ] && curl -fsSI "$tarball" > /dev/null 2>&1; then
      return 0
    fi
    sleep 10
  done
  echo "timed out waiting for $name@$version on npm" >&2
  return 1
}

publish_package() {
  local package=$1
  cp LICENSE "$package/"
  local name
  name=$(node -p "require('./$package/package.json').name")
  if npm view "$name@$VERSION" version > /dev/null 2>&1; then
    echo "$name@$VERSION is already published"
    npm dist-tag add "$name@$VERSION" "$TAG"
  else
    npm publish "./$package" --tag "$TAG"
    wait_for_package "$name" "$VERSION"
  fi
  if [ "$TAG" != latest ]; then
    case "$(npm view "$name@latest" version 2> /dev/null || true)" in
      *-*) npm dist-tag add "$name@$VERSION" latest ;;
    esac
  fi
}

pids=()
(
  if npm view "@swipt/developer-disk-image@$DISK_IMAGE_VERSION" version > /dev/null 2>&1; then
    echo "@swipt/developer-disk-image@$DISK_IMAGE_VERSION is already published"
  else
    npm publish "./$DISK_IMAGE"
    wait_for_package "@swipt/developer-disk-image" "$DISK_IMAGE_VERSION"
  fi
) &
pids+=($!)

for package in api builder "${TARGETS[@]/#/build/driver/}"; do
  publish_package "$package" &
  pids+=($!)
done

for pid in "${pids[@]}"; do
  wait "$pid"
done

publish_package cli
