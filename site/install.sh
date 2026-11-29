#!/usr/bin/env bash
# Talanor installer.
#
#   curl -fsSL https://<this site>/install.sh | bash
#   curl -fsSL https://<this site>/install.sh | bash -s -- --domain cloud.example.com --https acme --yes
#
# Downloads the talanor binary for this machine from the latest GitHub
# release (checksum verified), installs it to /usr/local/bin and, on Linux
# with systemd, sets it up as a service: a "talanor" system user, the data
# folder /var/lib/talanor and HTTPS the way you choose. Run it again later to
# update: the binary is replaced and the service restarted, the data stays.
#
# Options:
#   --domain NAME     the name people use to reach the server (cloud.example.com)
#   --https MODE      acme  = Talanor gets a Let's Encrypt certificate (ports 80 + 443)
#                     proxy = behind your own reverse proxy (Caddy, nginx, ...)
#                     none  = plain HTTP (local network, testing)
#   --port N          HTTP port for proxy/none (default 8080)
#   --data DIR        data folder (default /var/lib/talanor)
#   --version TAG     a release tag instead of the latest (e.g. v1.2.0)
#   --no-service      only install the binary
#   --yes, -y         don't ask; use the options and defaults
#   --help, -h        this text
#
# Environment: TALANOR_REPO (owner/name on GitHub), TALANOR_BIN_DIR,
# TALANOR_RELEASES (a folder URL with the files of a release, for mirrors and tests).

set -euo pipefail

# Filled in when the website is published (the GitHub repository it belongs to).
REPO="${TALANOR_REPO:-__TALANOR_REPO__}"
BIN_DIR="${TALANOR_BIN_DIR:-/usr/local/bin}"
UNIT=/etc/systemd/system/talanor.service

DOMAIN="" HTTPS="" PORT="" DATA="" VERSION="" NO_SERVICE=0 YES=0

# ---- output -------------------------------------------------------------

if [ -t 2 ] && [ -z "${NO_COLOR:-}" ]; then
  A=$'\e[38;5;214m' B=$'\e[1m' D=$'\e[2m' G=$'\e[32m' R=$'\e[31m' Y=$'\e[33m' N=$'\e[0m'
else
  A="" B="" D="" G="" R="" Y="" N=""
fi
say()  { printf '%s\n' "$*" >&2; }
step() { printf '\n%s▲%s %s%s%s\n' "$A" "$N" "$B" "$*" "$N" >&2; }
ok()   { printf '  %s✓%s %s\n' "$G" "$N" "$*" >&2; }
warn() { printf '  %s!%s %s\n' "$Y" "$N" "$*" >&2; }
die()  { printf '\n%serror:%s %s\n' "$R" "$N" "$*" >&2; exit 1; }

banner() {
  say ""
  say "  ${A}    ▲${N}"
  say "  ${A}   ▲ ▲${N}     ${B}T A L A N O R${N}"
  say "  ${A}  ▲   ▲${N}    ${D}your own private cloud in one file${N}"
  say ""
}

# ---- questions ----------------------------------------------------------
# With `curl | bash` stdin is the script, so questions read the terminal.

TTY=""
open_tty() {
  [ "$YES" = 1 ] && return
  if [ -t 0 ]; then TTY=/dev/stdin
  elif { exec 3</dev/tty; } 2>/dev/null; then TTY=/dev/fd/3
  fi
}

# ask VAR "Question" default
ask() {
  # Locals start with _ so they never hide the caller's variable.
  local _var=$1 _q=$2 _def=${3:-} _ans=""
  if [ -n "$TTY" ]; then
    printf '  %s?%s %s%s: ' "$A" "$N" "$_q" "${_def:+ ${D}[$_def]${N}}" >&2
    IFS= read -r _ans <"$TTY" || true
  fi
  printf -v "$_var" '%s' "${_ans:-$_def}"
}

# confirm "Question" y|n  → status 0 for yes
confirm() {
  local q=$1 def=${2:-y} ans=""
  if [ -z "$TTY" ]; then [ "$def" = y ]; return; fi
  local hint="Y/n"; [ "$def" = n ] && hint="y/N"
  printf '  %s?%s %s %s[%s]%s ' "$A" "$N" "$q" "$D" "$hint" "$N" >&2
  IFS= read -r ans <"$TTY" || true
  case "${ans:-$def}" in [yY]*) return 0 ;; *) return 1 ;; esac
}

# choose VAR "Question" default "key|text" ...
choose() {
  local var=$1 q=$2 def=$3; shift 3
  local i=1 keys=() defn=1 opt
  say "  ${A}?${N} $q"
  for opt in "$@"; do
    keys+=("${opt%%|*}")
    [ "${opt%%|*}" = "$def" ] && defn=$i
    printf '      %s%d%s  %s\n' "$B" "$i" "$N" "${opt#*|}" >&2
    i=$((i + 1))
  done
  local ans=""
  while :; do
    ask ans "Choose 1-$#" "$defn"
    if [[ "$ans" =~ ^[0-9]+$ ]] && [ "$ans" -ge 1 ] && [ "$ans" -le $# ]; then break; fi
    [ -z "$TTY" ] && { ans=$defn; break; }
  done
  printf -v "$var" '%s' "${keys[$((ans - 1))]}"
}

# ---- helpers ------------------------------------------------------------

SUDO=""
need_root() {
  if [ "$(id -u)" -ne 0 ]; then
    command -v sudo >/dev/null || die "please run as root (sudo is not installed)"
    SUDO=sudo
    if ! sudo -n true 2>/dev/null; then
      say "  ${D}Administrator rights are needed to install into $BIN_DIR and set up the service.${N}"
      sudo -v </dev/tty || die "sudo failed"
    fi
  fi
}

fetch() { # url → file
  if command -v curl >/dev/null; then curl -fsSL --retry 3 -o "$2" "$1"
  elif command -v wget >/dev/null; then wget -q -O "$2" "$1"
  else die "curl or wget is needed"
  fi
}

sha256() {
  if command -v sha256sum >/dev/null; then sha256sum "$1" | cut -d' ' -f1
  elif command -v shasum >/dev/null; then shasum -a 256 "$1" | cut -d' ' -f1
  else sha256 -q "$1"   # FreeBSD
  fi
}

target() { # this machine → release asset name
  local os arch
  os=$(uname -s) arch=$(uname -m)
  case "$arch" in
    x86_64|amd64) arch=x86_64 ;;
    aarch64|arm64) arch=arm64 ;;
    armv7*|armv8l) arch=armhf ;;
    armv6*) arch=armv6 ;;
    i386|i686) arch=i386 ;;
    riscv64|ppc64le|s390x) ;;
    *) die "no release for the processor type $arch (build from source: see the website)" ;;
  esac
  case "$os" in
    Linux) echo "talanor-$arch" ;;
    Darwin) [ "$arch" = arm64 ] || [ "$arch" = x86_64 ] || die "unsupported Mac"; echo "talanor-darwin-$arch" ;;
    FreeBSD) [ "$arch" = x86_64 ] || [ "$arch" = arm64 ] || die "unsupported FreeBSD machine"; echo "talanor-freebsd-$arch" ;;
    MINGW*|MSYS*|CYGWIN*) die "on Windows, download talanor-windows-x86_64.exe from https://github.com/$REPO/releases" ;;
    *) die "unsupported system $os" ;;
  esac
}

has_systemd() { [ "$(uname -s)" = Linux ] && [ -d /run/systemd/system ] && command -v systemctl >/dev/null; }

valid_domain() { [[ "$1" =~ ^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)+$ ]]; }

resolve() { # domain → addresses (best effort, never fails)
  local out=""
  if command -v getent >/dev/null; then out=$(getent ahosts "$1" 2>/dev/null) || true; out=$(printf '%s\n' "$out" | awk 'NF {print $1}' | sort -u)
  elif command -v host >/dev/null; then out=$(host "$1" 2>/dev/null) || true; out=$(printf '%s\n' "$out" | awk '/has (IPv6 )?address/ {print $NF}')
  fi
  printf '%s' "$out" | tr '\n' ' '
}

# ---- steps --------------------------------------------------------------

download() {
  local asset base tmp
  asset=$(target)
  if [ -n "${TALANOR_RELEASES:-}" ]; then base=${TALANOR_RELEASES%/}
  elif [ -n "$VERSION" ]; then base="https://github.com/$REPO/releases/download/$VERSION"
  else base="https://github.com/$REPO/releases/latest/download"
  fi
  step "Downloading $asset${VERSION:+ ($VERSION)}"
  TMP=$(mktemp -d)
  trap 'rm -rf "$TMP"' EXIT
  fetch "$base/$asset" "$TMP/talanor" || die "download failed: $base/$asset"
  fetch "$base/SHA256SUMS" "$TMP/SHA256SUMS" || die "could not get the checksums: $base/SHA256SUMS"
  local want got
  want=$(awk -v f="$asset" '$2 == f || $2 == "*"f {print $1}' "$TMP/SHA256SUMS")
  got=$(sha256 "$TMP/talanor")
  [ -n "$want" ] || die "$asset is not listed in SHA256SUMS"
  [ "$want" = "$got" ] || die "checksum mismatch for $asset (expected $want, got $got)"
  chmod +x "$TMP/talanor"
  ok "verified $("$TMP/talanor" version 2>/dev/null || echo "$asset")"
}

install_bin() {
  $SUDO mkdir -p "$BIN_DIR"
  # Copy next to the target, then rename: a running server keeps its file.
  $SUDO cp "$TMP/talanor" "$BIN_DIR/.talanor.new"
  $SUDO chmod 755 "$BIN_DIR/.talanor.new"
  $SUDO mv -f "$BIN_DIR/.talanor.new" "$BIN_DIR/talanor"
  ok "installed $BIN_DIR/talanor"
}

questions() {
  step "A few questions"
  [ -z "$TTY" ] && say "  ${D}(not interactive: using the options and defaults)${N}"

  if [ -z "$DOMAIN" ] && [ -z "$HTTPS" ]; then
    say "  ${D}The address people and phones will use, e.g. cloud.example.com.${N}"
    say "  ${D}Leave it empty to try Talanor on this machine or your local network first.${N}"
    while :; do
      ask DOMAIN "Domain name" ""
      DOMAIN=${DOMAIN#http://} DOMAIN=${DOMAIN#https://} DOMAIN=${DOMAIN%%/*}
      [ -z "$DOMAIN" ] || valid_domain "$DOMAIN" && break
      warn "that doesn't look like a domain name"
      [ -z "$TTY" ] && die "invalid --domain $DOMAIN"
    done
  fi

  if [ -n "$DOMAIN" ] && [ -z "$HTTPS" ]; then
    local addrs
    addrs=$(resolve "$DOMAIN")
    if [ -n "$addrs" ]; then ok "$DOMAIN points to $addrs"
    else warn "$DOMAIN does not resolve yet. Point its DNS record at this server before you open it."
    fi
    say ""
    choose HTTPS "HTTPS (the phone apps need it)" acme \
      "acme|Talanor gets a free Let's Encrypt certificate ${D}(ports 80 and 443 must reach this machine)${N}" \
      "proxy|I already run a reverse proxy here ${D}(Caddy, nginx, Traefik, ...)${N}" \
      "none|No HTTPS for now ${D}(plain HTTP)${N}"
  fi
  [ -z "$HTTPS" ] && HTTPS=none
  case "$HTTPS" in acme|proxy|none) ;; *) die "--https must be acme, proxy or none" ;; esac
  [ "$HTTPS" = acme ] && [ -z "$DOMAIN" ] && die "Let's Encrypt needs a domain name (--domain)"

  if [ "$HTTPS" != acme ] && [ -z "$PORT" ]; then ask PORT "Port" 8080; fi
  [[ "${PORT:-8080}" =~ ^[0-9]+$ ]] || die "invalid port $PORT"
  [ -z "$DATA" ] && ask DATA "Data folder" /var/lib/talanor
}

listen_args() {
  case "$HTTPS" in
    acme)  echo "-listen :443 -http :80 -acme" ;;
    proxy) echo "-listen 127.0.0.1:${PORT:-8080}" ;;
    none)  echo "-listen :${PORT:-8080}" ;;
  esac
}

public_url() {
  case "$HTTPS" in
    acme|proxy) echo "https://$DOMAIN" ;;
    none)
      local host=${DOMAIN:-}
      if [ -z "$host" ]; then
        host=$( (hostname -I 2>/dev/null || true) | awk '{print $1}')
        [ -z "$host" ] && host=localhost
      fi
      echo "http://$host:${PORT:-8080}"
      ;;
  esac
}

setup_service() {
  step "Setting up the service"
  if ! id talanor >/dev/null 2>&1; then
    $SUDO useradd --system --home-dir "$DATA" --no-create-home --shell /usr/sbin/nologin talanor 2>/dev/null \
      || $SUDO useradd -r -d "$DATA" -s /sbin/nologin talanor
    ok "created the system user talanor"
  fi
  $SUDO mkdir -p "$DATA"
  $SUDO chown talanor: "$DATA"
  $SUDO chmod 750 "$DATA"
  ok "data folder $DATA"

  local caps=""
  [ "$HTTPS" = acme ] && caps="AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE"
  $SUDO tee "$UNIT" >/dev/null <<EOF
# Written by the Talanor installer. Run it again to update Talanor.
[Unit]
Description=Talanor
Documentation=https://github.com/$REPO
After=network-online.target
Wants=network-online.target

[Service]
User=talanor
Group=talanor
ExecStart=$BIN_DIR/talanor serve $(listen_args) -data $DATA
Restart=on-failure
RestartSec=3
$caps
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=full
ProtectKernelTunables=true
ProtectControlGroups=true
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
EOF
  ok "wrote $UNIT"
  $SUDO systemctl daemon-reload
  $SUDO systemctl enable talanor >/dev/null 2>&1
  # restart, not start: when set up again the old settings may still be running
  $SUDO systemctl restart talanor || die "the service did not start: journalctl -u talanor -n 50"
  wait_up
}

wait_up() {
  local url i
  case "$HTTPS" in
    acme) url="http://127.0.0.1:80/" ;;
    *)    url="http://127.0.0.1:${PORT:-8080}/" ;;
  esac
  for i in $(seq 1 30); do
    if curl -s -o /dev/null --max-time 2 "$url" 2>/dev/null; then ok "Talanor is running"; return; fi
    systemctl is-failed --quiet talanor && break
    sleep 0.5
  done
  warn "Talanor did not answer yet. Check the log: journalctl -u talanor -n 50"
}

open_firewall() {
  local ports
  case "$HTTPS" in acme) ports="80/tcp 443/tcp" ;; proxy) return ;; none) ports="${PORT:-8080}/tcp" ;; esac
  if command -v ufw >/dev/null && $SUDO ufw status 2>/dev/null | grep -q "Status: active"; then
    if confirm "The firewall (ufw) is on. Open ${ports// /, }?" y; then
      for p in $ports; do $SUDO ufw allow "$p" >/dev/null; done
      ok "opened $ports"
    fi
  elif command -v firewall-cmd >/dev/null && $SUDO firewall-cmd --state >/dev/null 2>&1; then
    if confirm "The firewall (firewalld) is on. Open ${ports// /, }?" y; then
      for p in $ports; do $SUDO firewall-cmd --quiet --permanent --add-port="$p"; done
      $SUDO firewall-cmd --quiet --reload
      ok "opened $ports"
    fi
  fi
}

offer_ffmpeg() {
  command -v ffmpeg >/dev/null && return
  local cmd=""
  if command -v apt-get >/dev/null; then cmd="apt-get install -y ffmpeg"
  elif command -v dnf >/dev/null; then cmd="dnf install -y ffmpeg"
  elif command -v pacman >/dev/null; then cmd="pacman -S --noconfirm ffmpeg"
  elif command -v apk >/dev/null; then cmd="apk add ffmpeg"
  else return
  fi
  if confirm "Install ffmpeg for video and iPhone (HEIC) photo thumbnails?" n; then
    # shellcheck disable=SC2086
    $SUDO $cmd >/dev/null 2>&1 && ok "ffmpeg installed" || warn "could not install ffmpeg ($cmd)"
  fi
}

update() {
  step "Updating"
  local was_active=0
  systemctl is-active --quiet talanor && was_active=1
  install_bin
  if [ "$was_active" = 1 ]; then
    $SUDO systemctl restart talanor
    ok "restarted the service (the database is upgraded on start)"
  fi
  say ""
  say "  ${G}Talanor is up to date.${N}"
  say ""
}

summary() {
  local url
  url=$(public_url)
  say ""
  say "  ${A}────────────────────────────────────────────────────────${N}"
  say "  ${B}Talanor is installed.${N}"
  say ""
  say "  Open ${B}${A}$url${N} and create your account."
  say "  ${D}The first account becomes the administrator: do it now, before anyone else can.${N}"
  if [ "$HTTPS" = acme ]; then
    say "  ${D}The first visit can take a few seconds while the certificate is fetched.${N}"
  fi
  if [ "$HTTPS" = proxy ]; then
    say ""
    say "  Point your proxy at ${B}127.0.0.1:${PORT:-8080}${N}. For Caddy:"
    say ""
    say "    $DOMAIN {"
    say "        request_body {"
    say "            max_size 10GB"
    say "        }"
    say "        reverse_proxy 127.0.0.1:${PORT:-8080}"
    say "    }"
  fi
  if [ "$HTTPS" = none ] && [ -z "$DOMAIN" ]; then
    say ""
    say "  ${D}For the phone apps you'll need HTTPS: run this installer again with a domain name.${N}"
  fi
  say ""
  say "  ${D}Log:${N}      journalctl -u talanor -f"
  say "  ${D}Update:${N}   run this installer again"
  say "  ${D}Huddles:${N}  open UDP port 7882 for voice and video in Chat"
  say "  ${A}────────────────────────────────────────────────────────${N}"
  say ""
}

usage() { sed -n '2,25p' "$0" 2>/dev/null | sed 's/^# \{0,1\}//' || say "see the comments at the top of install.sh"; exit 0; }

main() {
  while [ $# -gt 0 ]; do
    case "$1" in
      --domain) DOMAIN=${2:?}; shift ;;
      --domain=*) DOMAIN=${1#*=} ;;
      --https) HTTPS=${2:?}; shift ;;
      --https=*) HTTPS=${1#*=} ;;
      --port) PORT=${2:?}; shift ;;
      --port=*) PORT=${1#*=} ;;
      --data) DATA=${2:?}; shift ;;
      --data=*) DATA=${1#*=} ;;
      --version) VERSION=${2:?}; shift ;;
      --version=*) VERSION=${1#*=} ;;
      --no-service) NO_SERVICE=1 ;;
      -y|--yes) YES=1 ;;
      -h|--help) usage ;;
      *) die "unknown option $1 (see --help)" ;;
    esac
    shift
  done
  case "$REPO" in */*) ;; *) die "set TALANOR_REPO=owner/name (the GitHub repository with the releases)" ;; esac

  banner
  open_tty
  # Root only when needed: the service, or a binary folder we can't write.
  if [ "$NO_SERVICE" = 0 ] && has_systemd || ! { mkdir -p "$BIN_DIR" 2>/dev/null && [ -w "$BIN_DIR" ]; }; then
    need_root
  fi
  download

  # Installed before as a service: update in place.
  if [ -f "$UNIT" ] && [ -x "$BIN_DIR/talanor" ] && [ "$NO_SERVICE" = 0 ] && [ -z "$DOMAIN$HTTPS" ]; then
    say "  Found $("$BIN_DIR/talanor" version 2>/dev/null || echo "an installed Talanor") with a service."
    if confirm "Update it? (your data and settings stay)" y; then update; return; fi
    confirm "Set it up again instead (domain, HTTPS)?" n || exit 0
  fi

  if [ "$NO_SERVICE" = 1 ] || ! has_systemd; then
    step "Installing"
    install_bin
    say ""
    has_systemd || say "  ${D}No systemd here, so no service was set up. Start Talanor with:${N}"
    [ "$NO_SERVICE" = 1 ] && say "  ${D}Start Talanor with:${N}"
    say ""
    say "    talanor serve -listen :8080 -data ~/talanor-data"
    say ""
    say "  ${D}Then open http://localhost:8080 and create your account (it becomes the administrator).${N}"
    say ""
    return
  fi

  questions
  say ""
  say "  ${B}Ready to install:${N}"
  say "    binary     $BIN_DIR/talanor"
  say "    data       $DATA"
  say "    address    $(public_url)"
  say "    starts as  talanor serve $(listen_args)"
  confirm "Go ahead?" y || exit 0

  step "Installing"
  install_bin
  offer_ffmpeg
  setup_service
  open_firewall
  summary
}

main "$@"
