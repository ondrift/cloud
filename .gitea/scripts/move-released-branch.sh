#!/usr/bin/env bash
# move-released-branch.sh <remote> <tag>
#
# Moves the remote's `released` branch to the commit of <tag>, and only ever
# forward: when a newer release got there first, the branch stays where it is.
# The first run creates the branch.
set -euo pipefail

remote="$1"
tag="$2"
commit=$(git rev-parse --verify "refs/tags/$tag^{commit}")

for attempt in 1 2 3; do
  at=$(git ls-remote --heads "$remote" refs/heads/released | cut -f1)
  if [ -n "$at" ]; then
    git fetch -q "$remote" refs/heads/released
    if git merge-base --is-ancestor "$commit" "$at"; then
      echo "✓ released already holds $tag"
      exit 0
    fi
  fi
  # Not forced: a release that lands between the read and this push makes the
  # push fail, and the next round looks again.
  if git push "$remote" "$commit:refs/heads/released"; then
    echo "✓ released stands at $tag"
    exit 0
  fi
  echo "attempt $attempt: the push was refused"
done
echo "::error::could not move released to $tag on $remote"
exit 1
