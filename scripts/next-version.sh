#!/bin/sh
set -eu

major=${1:-}
case $major in
  '' | *[!0-9]* | 0?*)
    echo "MAJOR_VERSION must be a whole number, got '$major'" >&2
    exit 1
    ;;
esac

released=$(git tag --list --contains HEAD | grep -E '^v[0-9]+\.[0-9]+$' || true)
if [ -n "$released" ]; then
  echo "This commit is already released in:" $released >&2
  exit 0
fi

latest=$(git tag --list | sed -nE 's/^v([0-9]+)\.([0-9]+)$/\1 \2/p' | sort -k1,1n -k2,2n | tail -n 1)
latest_major=${latest% *}
latest_minor=${latest#* }

if [ -z "$latest" ] || [ "$major" -gt "$latest_major" ]; then
  echo "$major.0"
elif [ "$major" -eq "$latest_major" ]; then
  echo "$major.$((latest_minor + 1))"
else
  echo "MAJOR_VERSION is $major but v$latest_major.$latest_minor is already released" >&2
  exit 1
fi
