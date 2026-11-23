#!/bin/sh
# Meshly: share this Linux computer's spare CPU and memory (decision 0034).
#
#   curl -fsSL __SERVER__/install.sh | sudo sh
#   curl -fsSL __SERVER__/install.sh | sudo sh -s -- --cpu 2000 --mem 2048 --name lab-1
#   curl -fsSL __SERVER__/install.sh | sudo sh -s -- --key ek_…      (no browser: a key from the dashboard)
#
# It checks the computer, installs Podman if it is missing, installs the meshly
# command, and runs `meshly join`: that opens your browser (or prints an
# address and a code, for a computer with no screen) to allow the computer as
# yours. Anything after -- goes to meshly join. Read it before you run it:
#   curl -fsSL __SERVER__/install.sh | less
set -eu

SERVER="__SERVER__"
say() { printf '\033[1mmeshly:\033[0m %s\n' "$*"; }
die() { printf '\033[1;31mmeshly:\033[0m %s\n' "$*" >&2; exit 1; }

[ "$(id -u)" = 0 ] || die "run it as root: curl -fsSL $SERVER/install.sh | sudo sh"
[ "$(uname -s)" = Linux ] || die "this installs the agent on Linux. On a Mac or Windows, download meshly from $SERVER (VPS page) for login and ssh."
case "$(uname -m)" in
  x86_64 | amd64) ;;
  *) die "this computer is $(uname -m): the agent runs on x86-64 (amd64) only for now" ;;
esac
command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ] ||
  die "this computer has no systemd running: the agent runs as a systemd service"

# Podman runs the apps. Installed with the system's own package manager.
if ! command -v podman >/dev/null 2>&1; then
  say "installing Podman…"
  if command -v apt-get >/dev/null 2>&1; then
    DEBIAN_FRONTEND=noninteractive apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq podman curl
  elif command -v dnf >/dev/null 2>&1; then
    dnf install -y -q podman curl
  elif command -v zypper >/dev/null 2>&1; then
    zypper --non-interactive install podman curl
  elif command -v pacman >/dev/null 2>&1; then
    pacman -Sy --noconfirm podman curl
  else
    die "install Podman with your package manager, then run this again"
  fi
fi

say "installing the meshly command…"
tmp=$(mktemp)
curl -fsSL "$SERVER/download/meshly-linux-amd64" -o "$tmp" || die "could not download meshly from $SERVER"
install -m 755 "$tmp" /usr/local/bin/meshly
rm -f "$tmp"

# Piped into sh, this script's input is the download, not the keyboard: the
# questions meshly join asks (how much to share) need the terminal.
if [ -r /dev/tty ] && { : < /dev/tty; } 2>/dev/null; then
  exec /usr/local/bin/meshly join --server "$SERVER" "$@" < /dev/tty
fi
exec /usr/local/bin/meshly join --server "$SERVER" "$@"
