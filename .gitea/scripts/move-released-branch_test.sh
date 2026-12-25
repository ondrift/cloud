#!/usr/bin/env bash
# move-released-branch_test.sh: where the released branch ends up, against a
# scratch repository that stands in for GitHub.
#
#   bash .gitea/scripts/move-released-branch_test.sh
set -uo pipefail

SCRIPT="$(cd "$(dirname "$0")" && pwd)/move-released-branch.sh"
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
cd "$scratch" || exit 1
export GIT_CONFIG_GLOBAL=/dev/null GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t

git init -q --bare github.git
git init -q work && cd work || exit 1
git remote add github ../github.git
for v in 1 2 3; do
  git commit -q --allow-empty -m "release $v"
  git tag "sdk/v0.$v.0"
done
git switch -q -c elsewhere sdk/v0.1.0
git commit -q --allow-empty -m "not a release of this line"
git tag sdk/v0.9.0

passed=0
failed=0
expect() { # <case> <exit> <tag the branch stands at> <tag to move to>
  bash "$SCRIPT" github "$4" >/dev/null 2>&1
  local code=$? at want
  at=$(git ls-remote github refs/heads/released | cut -f1)
  want=$(git rev-parse "$3")
  if [ "$code" = "$2" ] && [ "$at" = "$want" ]; then
    echo "  PASS  $1"; passed=$((passed + 1))
  else
    echo "  FAIL  $1: exit $code, the branch is at $at, want $want"; failed=$((failed + 1))
  fi
}

expect "the first release creates the branch"       0 sdk/v0.1.0 sdk/v0.1.0
expect "a later release moves it"                   0 sdk/v0.3.0 sdk/v0.3.0
expect "an older release that ends late leaves it"  0 sdk/v0.3.0 sdk/v0.2.0
expect "the same release twice leaves it"           0 sdk/v0.3.0 sdk/v0.3.0
expect "a commit beside the line is refused"        1 sdk/v0.3.0 sdk/v0.9.0
expect "a tag that does not exist is refused"       128 sdk/v0.3.0 sdk/v7.0.0

echo "$passed passed, $failed failed"
[ "$failed" -eq 0 ]
