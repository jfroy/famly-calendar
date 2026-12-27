#!/usr/bin/env bash
set -euo pipefail
tag=$(git tag --merged HEAD --list 'v[0-9]*' --sort=-version:refname | grep -Ex 'v[0-9]+\.[0-9]+\.[0-9]+' | sed -n '1p' || true)
if [[ -z "$tag" ]]; then
  echo 0.1.0
  exit 0
fi
IFS=. read -r major minor patch <<< "${tag#v}"
subjects=$(git log --format=%s "$tag..HEAD")
if grep -Eq '^[a-z]+(\([^)]+\))?!:' <<< "$subjects" ||
   git log --format=%b "$tag..HEAD" | grep -E '^BREAKING[ -]CHANGE:' >/dev/null; then
  if (( major == 0 )); then echo "0.$((minor+1)).0"; else echo "$((major+1)).0.0"; fi
elif grep -Eq '^feat(\([^)]+\))?:' <<< "$subjects"; then
  echo "$major.$((minor+1)).0"
elif grep -Eq '^(fix|perf|revert)(\([^)]+\))?:' <<< "$subjects"; then
  echo "$major.$minor.$((patch+1))"
fi
