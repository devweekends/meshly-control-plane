#!/bin/bash
# go-live.sh USER@SERVER [BRANCH] [SSH OPTIONS...]: turn on automatic deploys on
# a server, from your own computer. Anyone who can SSH in and use sudo there can
# run it, and it is needed once per server: after it, a merge is a deploy.
#
#   bash scripts/ops/go-live.sh ec2-user@SERVER                 production (main)
#   bash scripts/ops/go-live.sh ec2-user@SERVER dev -i KEY.pem  staging (dev)
#
# It uploads cd-setup.sh and meshly-deploy.sh, runs the setup (which asks for a
# read-only GitHub token the first time), checks that the newest bundle can be
# fetched, and turns deploys on only after that check and your "yes".
# Safe to run again.
set -euo pipefail
usage() { echo "usage: go-live.sh USER@SERVER [main|dev] [ssh options]" >&2; exit 2; }

on_server() { # on_server BRANCH: the half that runs there, from ~/meshly-cd
  local branch=$1 deploy=/opt/meshly/bin/meshly-deploy said ok
  sudo bash cd-setup.sh "$branch"
  echo
  if ! sudo grep -qx "DEPLOY_BRANCH=$branch" /etc/meshly/deploy.env; then
    echo "this server already follows another branch, not $branch: nothing was turned on"
    return 1
  fi
  said=$(sudo $deploy check --dry-run) || true
  if [[ $said != *"downloads and checks out"* ]]; then
    echo "no bundle can be deployed yet, so nothing was turned on:"
    sudo $deploy status
    echo "Wait for CI on $branch, or check the token, then run go-live.sh again."
    return 1
  fi
  echo "$said"
  read -rp "From now on every push to $branch that passes CI goes live on this server. Type yes to turn it on: " ok
  [ "$ok" = yes ] || { echo "not turned on"; return 1; }
  sudo $deploy resume
}

[ $# -ge 1 ] || usage
cd "$(dirname "$0")"
if [ "$1" = --on-server ]; then
  on_server "$2"
  exit
fi

host=$1
shift
case $host in -* | "") usage ;; esac
branch=main
case ${1:-} in main | dev) branch=$1; shift ;; esac

# Not ~/cc-upload: one left behind there means an update by hand wasn't applied.
echo "uploading to $host"
tar -cf - go-live.sh cd-setup.sh meshly-deploy.sh |
  ssh "$@" "$host" 'mkdir -p ~/meshly-cd && tar -xf - -C ~/meshly-cd'
# -t: the setup asks for the token on the server's own terminal.
ssh -t "$@" "$host" "bash ~/meshly-cd/go-live.sh --on-server $branch"
