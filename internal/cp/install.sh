#!/bin/sh
# Meshly: share this Linux computer's spare CPU and memory (decision 0034).
#
#   curl -fsSL __SERVER__/install.sh | sudo sh
#   curl -fsSL __SERVER__/install.sh | sh          (a Mac with an Apple chip: no sudo)
#   curl -fsSL __SERVER__/install.sh | sudo sh -s -- --cpu 2000 --mem 2048 --name lab-1
#   curl -fsSL __SERVER__/install.sh | sudo sh -s -- --key ek_…      (no browser: a key from the dashboard)
#
# It checks the computer, installs Podman if it is missing, installs the meshly
# command, and runs `meshly join`: that opens your browser (or prints an
# address and a code, for a computer with no screen) to allow the computer as
# yours. Anything after -- goes to meshly join. On a Mac it installs Lima if it
# is missing (with Homebrew) and the Meshly app, which shares the Mac from a
# Linux VM. Read it before you run it:
#   curl -fsSL __SERVER__/install.sh | less
set -eu

SERVER="__SERVER__"
say() { printf '\033[1mmeshly:\033[0m %s\n' "$*"; }
die() { printf '\033[1;31mmeshly:\033[0m %s\n' "$*" >&2; exit 1; }

# A Mac: the Meshly app, for the person signed in to the Mac. It runs the agent
# in a Linux VM that it makes with Lima, and shows itself in the browser.
if [ "$(uname -s)" = Darwin ]; then
  [ "$(id -u)" != 0 ] || die "on a Mac, run it without sudo: curl -fsSL $SERVER/install.sh | sh"
  [ "$(uname -m)" = arm64 ] || die "Meshly shares Macs with Apple chips (M1 or later); this Mac has an Intel chip"
  [ "$(sw_vers -productVersion | cut -d. -f1)" -ge 13 ] || die "Meshly needs macOS 13 (Ventura) or later"
  if ! command -v limactl >/dev/null 2>&1 && [ ! -x /opt/homebrew/bin/limactl ]; then
    brew=$(command -v brew || echo /opt/homebrew/bin/brew)
    [ -x "$brew" ] || die "Meshly needs Lima (lima-vm.io) for its Linux VM: install Homebrew (brew.sh), then run this again"
    say "installing Lima, which runs Meshly's Linux VM…"
    "$brew" install lima
  fi
  app="$HOME/Applications/Meshly.app"
  say "installing the Meshly app in ${app}…"
  tmp=$(mktemp)
  curl -fsSL "$SERVER/download/meshly-desktop-macos" -o "$tmp" || die "could not download Meshly from $SERVER"
  mkdir -p "$app/Contents/MacOS"
  install -m 755 "$tmp" "$app/Contents/MacOS/Meshly"
  rm -f "$tmp"
  cat > "$app/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleExecutable</key><string>Meshly</string>
  <key>CFBundleIdentifier</key><string>com.meshlycloud.desktop</string>
  <key>CFBundleName</key><string>Meshly</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>LSMinimumSystemVersion</key><string>13.0</string>
  <key>LSUIElement</key><true/>
</dict>
</plist>
PLIST
  codesign --force --sign - "$app" >/dev/null 2>&1 || true
  # A Meshly already running in the background keeps the old version: stop it.
  pkill -f "$app/Contents/MacOS/Meshly" 2>/dev/null || true
  say "opening Meshly (it shows in your browser; open it again from Applications)"
  open "$app"
  exit 0
fi

[ "$(id -u)" = 0 ] || die "run it as root: curl -fsSL $SERVER/install.sh | sudo sh"
[ "$(uname -s)" = Linux ] || die "this installs the agent on Linux and on Macs. On Windows, download Meshly from $SERVER."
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
