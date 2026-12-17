#!/bin/sh
set -eu

dist=$1
tag="$RELEASE_TAG"
name=$(jq -er .name "$dist/release.json")
version=$(jq -er .version "$dist/release.json")
if [ "$tag" != "v$version" ]; then
	printf '%s\n' 'Release tag does not match the manifest version.' >&2
	exit 1
fi

set -- "$dist/release.json" "$dist/plugin.json"
for platform in any darwin-amd64 darwin-arm64 linux-amd64 linux-arm64 windows-amd64 windows-arm64; do
	set -- "$@" "$dist/$name-$version-$platform.zip"
done
for file in "$@"; do
	if [ ! -f "$file" ]; then
		printf 'Missing release attachment %s\n' "$file" >&2
		exit 1
	fi
done

if gh release view "$tag" >/dev/null 2>&1; then
	printf 'Release %s already exists.\n' "$tag" >&2
	exit 1
fi
gh release create "$tag" "$@" --verify-tag --title "$tag" --notes "Kite plugin $name $version."
