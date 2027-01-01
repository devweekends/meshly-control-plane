#!/bin/bash
# follow.sh: bring what meshly-frontend and meshly-agent released into this
# repository, so it goes live like any other commit (decision 0074). The
# workflow follow.yml runs it; it needs gh, with GH_TOKEN set.
#
#   follow.sh look        print what is new, as lines for GITHUB_OUTPUT:
#                           frontend=COMMIT  the tip of meshly-frontend's main, once its CI passed
#                           agent=vX.Y.Z     a published release newer than the pinned one
#                           sums=SHA256      of that release's SHA256SUMS.txt
#                           start=true       the tip of main here has no CI run yet
#   follow.sh apply [UI]  write the pins from FRONTEND, AGENT and SUMS, and
#                         replace internal/cp/ui with the build in the folder UI
set -euo pipefail
cd "$(dirname "$0")/../.."
OWNER=devweekends
HERE=${GITHUB_REPOSITORY:-$OWNER/meshly-control-plane}

pin() { sed -n "s/^$1=//p" "scripts/ops/$2"; }
say() { echo "$*" >&2; }

look_frontend() {
  local repo=$OWNER/meshly-frontend tip ended
  tip=$(gh api "repos/$repo/commits/main" --jq .sha)
  [[ $tip =~ ^[0-9a-f]{40}$ ]] || { say "no commit for $repo's main"; return 1; }
  if [ "$tip" = "$(pin FRONTEND_COMMIT frontend-release)" ]; then
    say "dashboard: ${tip:0:7} is already here"
    return 0
  fi
  ended=$(gh api "repos/$repo/actions/workflows/ci.yml/runs?branch=main&event=push&head_sha=$tip&per_page=1" \
    --jq '.workflow_runs[0].conclusion // "nothing yet"')
  if [ "$ended" != success ]; then
    say "dashboard: ${tip:0:7} waits for its CI, which says: $ended"
    return 0
  fi
  say "dashboard: ${tip:0:7} is new"
  echo "frontend=$tip"
}

look_agent() {
  local repo=$OWNER/meshly-agent new now list assets name
  # Never a draft or a pre-release.
  new=$(gh api "repos/$repo/releases/latest" --jq .tag_name)
  now=$(pin AGENT_RELEASE agent-release)
  [[ $new =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { say "agent: $new isn't a release such as v0.2.0"; return 0; }
  # Only forward: an older "latest" must not take machines back.
  if [ "$new" = "$now" ] || [ "$(printf '%s\n' "$new" "$now" | sort -V | tail -1)" = "$now" ]; then
    say "agent: $now is the newest release"
    return 0
  fi
  assets=$(gh api "repos/$repo/releases/latest" --jq '.assets[] | select(.state == "uploaded") | .name')
  if ! grep -qx SHA256SUMS.txt <<<"$assets"; then
    say "agent: $new has no SHA256SUMS.txt yet"
    return 0
  fi
  list=$(mktemp)
  curl --fail --silent --show-error --location --proto =https --proto-redir =https --retry 3 --max-time 60 \
    -o "$list" "https://github.com/$repo/releases/download/$new/SHA256SUMS.txt"
  while read -r _ name; do
    grep -qxF -- "$name" <<<"$assets" || { say "agent: $new has no $name yet"; return 0; }
  done <"$list"
  say "agent: $new is new (now $now)"
  echo "agent=$new"
  echo "sums=$(sha256sum "$list" | cut -d' ' -f1)"
}

# A commit pushed with a workflow's own token starts no CI, so follow.yml
# starts it. If that failed once, the live site would wait for ever.
look_ci() {
  local tip runs
  tip=$(gh api "repos/$HERE/commits/main" --jq .sha)
  [[ $(git log -1 --format=%ae "$tip" 2>/dev/null) = *'github-actions[bot]'* ]] || return 0
  runs=$(gh api "repos/$HERE/actions/workflows/ci.yml/runs?head_sha=$tip&per_page=1" --jq .total_count)
  [ "$runs" = 0 ] || return 0
  say "CI never started on ${tip:0:7}"
  echo "start=true"
}

apply() {
  local ui=${1:-}
  if [ -n "${FRONTEND:-}" ]; then
    [[ $FRONTEND =~ ^[0-9a-f]{40}$ ]] || { say "FRONTEND isn't a full commit ID"; return 1; }
    [ -s "$ui/index.html" ] && [ -d "$ui/assets" ] || { say "no dashboard build in '$ui'"; return 1; }
    rm -rf internal/cp/ui
    cp -R "$ui" internal/cp/ui
    sed -i.bak "s/^FRONTEND_COMMIT=.*/FRONTEND_COMMIT=$FRONTEND/" scripts/ops/frontend-release
  fi
  if [ -n "${AGENT:-}" ]; then
    [[ $AGENT =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && ${SUMS:-} =~ ^[0-9a-f]{64}$ ]] || { say "AGENT or SUMS is wrong"; return 1; }
    sed -i.bak -e "s/^AGENT_RELEASE=.*/AGENT_RELEASE=$AGENT/" -e "s/^AGENT_SUMS_SHA256=.*/AGENT_SUMS_SHA256=$SUMS/" scripts/ops/agent-release
  fi
  rm -f scripts/ops/*.bak
}

case ${1:-} in
look) look_frontend; look_agent; look_ci ;;
apply) shift; apply "$@" ;;
*) sed -n '2,14p' "$0" >&2; exit 2 ;;
esac
