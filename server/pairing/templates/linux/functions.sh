set -e
if which tput >/dev/null 2>&1; then
    true
else
    alias tput=true
fi

throw_fatal() {
    echo 2>&1 "[!] $1"
    echo "[=] Fatal Exit. Don't give up. Good luck with the next try."
    false
}

throw_hint() {
    echo "[>] $1"
}

throw_info() {
    echo "$(tput setab 2 2>/dev/null)$(tput setaf 7 2>/dev/null)[*]$(tput sgr 0 2>/dev/null) $1"
}

throw_warning() {
    echo "[:] $1"
}

throw_debug() {
    echo "$(tput setab 4 2>/dev/null)$(tput setaf 7 2>/dev/null)[-]$(tput sgr 0 2>/dev/null) $1"
}

wait_for_proxiport() {
    i=0
    while [ "$i" -lt 40 ]; do
        pidof proxiport >/dev/null 2>&1 && return 0
        echo "$i waiting for proxiport process to come up ..."
        sleep 0.2
        i=$((i + 1))
    done
    return 1
}

is_proxiport_subprocess() {
    if [ -n "$1" ]; then
        SEARCH_PID=$1
    else
        SEARCH_PID=$$
    fi
    PARENT_PID=$(ps -o ppid= -p "$SEARCH_PID" | tr -d ' ')
    PARENT_NAME=$(ps -p "$PARENT_PID" -o comm=)
    if [ "$PARENT_NAME" = "proxiport" ]; then
        return 0
    elif [ "$PARENT_PID" -eq 1 ]; then
        return 1
    fi
    is_proxiport_subprocess "$PARENT_PID"
}
#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  is_available
#   DESCRIPTION:  Check if a command is available on the system.
#    PARAMETERS:  command name
#       RETURNS:  0 if available, 1 otherwise
#----------------------------------------------------------------------------------------------------------------------
is_available() {
  if command -v "$1" >/dev/null 2>&1; then
    return 0
  else
    return 1
  fi
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  egress_curl
#   DESCRIPTION:  curl, over the egress path the installer's connection test
#                 settled on (EGRESS_PROXY; empty means no proxy). Every
#                 download the scripts make goes through here, so nothing they
#                 fetch travels a path the agent itself would not use.
#----------------------------------------------------------------------------------------------------------------------
egress_curl() {
  if [ -n "${EGRESS_PROXY:-}" ]; then
    curl --proxy "${EGRESS_PROXY}" "$@"
  else
    curl "$@"
  fi
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  curl_proxy_url
#   DESCRIPTION:  The agent reads socks:// and socks5:// as socks5h:// (it always
#                 hands the hostname to the proxy). curl does not: its socks5://
#                 resolves locally, which would disclose a .onion name to the
#                 host resolver. Give curl the socks5h:// spelling.
#----------------------------------------------------------------------------------------------------------------------
curl_proxy_url() {
  case "$1" in
    socks5://*) echo "socks5h://${1#socks5://}" ;;
    socks://*)  echo "socks5h://${1#socks://}" ;;
    *)          echo "$1" ;;
  esac
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  go_proxy_url
#   DESCRIPTION:  The same entry for a Go program's HTTPS_PROXY (cosign): Go
#                 spells SOCKS as socks5:// and hands the hostname to the proxy.
#----------------------------------------------------------------------------------------------------------------------
go_proxy_url() {
  case "$1" in
    socks5h://*) echo "socks5://${1#socks5h://}" ;;
    socks://*)   echo "socks5://${1#socks://}" ;;
    *)           echo "$1" ;;
  esac
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  release signature helpers
#   DESCRIPTION:  The release's checksums.txt carries a keyless Sigstore
#                 signature. It is accepted only from the ProxiPort release
#                 workflow running for a version tag (RELEASE_SIGNER).
#
#                 When cosign is not installed, a pinned cosign release is
#                 downloaded for this one check, compared against the SHA-256
#                 below, used, and deleted. When that isn't possible either
#                 (no build for this CPU, no network path, no disk space), the
#                 run stops unless -k was given, which accepts the
#                 checksum-only check. A downloaded cosign that does not match
#                 its pinned hash always stops the run.
#----------------------------------------------------------------------------------------------------------------------
COSIGN_VERSION="v3.1.4"
# RELEASE_SIGNER comes from release_vars.sh, which the server renders.

# Prints "<asset> <sha256>" for this CPU's cosign build, or fails.
cosign_release_asset() {
  case "$(uname -m)" in
    x86_64|amd64)  echo "cosign-linux-amd64 424e2c97d0b45fd7a6b608a87f090f35633f4c23ece5f092d48bba11aaf4bbfa" ;;
    aarch64|arm64) echo "cosign-linux-arm64 ade83b7aac62e131cacfe96d958948b2150cc9efec46a570a2649b8e27dedad2" ;;
    armv7l|armv7)  echo "cosign-linux-arm 09e77a313910cf5c4774508d85d017d9c60983f41bf657f83ecbd3892f7952cb" ;;
    ppc64le)       echo "cosign-linux-ppc64le 0887fca23319ea017cc827e6a845ba83722a36bf9e932f35c747ca83c14cec49" ;;
    riscv64)       echo "cosign-linux-riscv64 24f3865df0fd9b055827b888d56e13583112ac7d4c87b45967af1f0febf35455" ;;
    s390x)         echo "cosign-linux-s390x 777978d576af893a3daf1fcf3b0e9178cebcbc083a669f6125b6c97b8e1fe433" ;;
    *) return 1 ;;
  esac
}

sha256_of() {
  if is_available sha256sum; then
    sha256sum "$1" | awk '{print $1}'
  elif is_available shasum; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    return 1
  fi
}

# Prints the path of a downloaded cosign that matches its pinned hash.
# Returns 1 when none could be had, 2 when the download did not match.
fetch_cosign() {
  if ! _fc_entry=$(cosign_release_asset); then
    echo >&2 "There is no cosign ${COSIGN_VERSION} build for $(uname -m)."
    return 1
  fi
  _fc_name="${_fc_entry% *}"
  _fc_want="${_fc_entry#* }"
  _fc_parent="${PROXIPORT_COSIGN_TMPDIR:-/var/tmp}"
  if [ ! -w "${_fc_parent}" ]; then _fc_parent=/tmp; fi
  if ! _fc_dir=$(mktemp -d "${_fc_parent}/cosign.XXXXXX"); then
    return 1
  fi
  _fc_url="https://github.com/sigstore/cosign/releases/download/${COSIGN_VERSION}/${_fc_name}"
  echo >&2 "cosign not found: downloading cosign ${COSIGN_VERSION} (about 150 MB) for this check; it is deleted afterwards."
  _fc_ok=0
  if is_available curl; then
    egress_curl -fLSs "${_fc_url}" -o "${_fc_dir}/cosign" || _fc_ok=1
  elif is_available wget; then
    wget -q "${_fc_url}" -O "${_fc_dir}/cosign" || _fc_ok=1
  else
    _fc_ok=1
  fi
  if [ "${_fc_ok}" -ne 0 ]; then
    rm -rf "${_fc_dir}"
    echo >&2 "Could not download ${_fc_url}. It needs about 150 MB free in ${_fc_parent}."
    return 1
  fi
  _fc_got=$(sha256_of "${_fc_dir}/cosign" || true)
  if [ "${_fc_got}" != "${_fc_want}" ]; then
    rm -rf "${_fc_dir}"
    echo >&2 "The downloaded cosign does not match its pinned SHA-256 (expected ${_fc_want}, got ${_fc_got:-nothing})."
    return 2
  fi
  chmod 0700 "${_fc_dir}/cosign"
  echo "${_fc_dir}/cosign"
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  verify_checksums_signature
#   DESCRIPTION:  Verify the Sigstore signature over a release's checksums.txt.
#    PARAMETERS:  1) checksums.txt  2) its .sig  3) its .pem
#       RETURNS:  0 when verified, or when no cosign could be had and -k was
#                 given; 1 otherwise. Messages go to stderr.
#----------------------------------------------------------------------------------------------------------------------
verify_checksums_signature() {
  if [ "${RELEASE_VERIFY_SIGNATURE}" != 1 ]; then
    echo >&2 "Release signature check skipped: the release is served by your server over HTTPS."
    return 0
  fi
  _vs_dir=""
  if is_available cosign; then
    _vs_cosign=cosign
  else
    _vs_rc=0
    _vs_cosign=$(fetch_cosign) || _vs_rc=$?
    if [ "${_vs_rc}" -eq 2 ]; then
      return 1
    fi
    if [ "${_vs_rc}" -ne 0 ]; then
      if [ "${ALLOW_NO_COSIGN:-0}" = 1 ]; then
        throw_warning "No cosign available: the release signature over checksums.txt is NOT verified (-k). Only the SHA-256 check protects this download." >&2
        return 0
      fi
      echo >&2 "Refusing to continue without verifying the release signature. Install cosign, or rerun with -k to accept the checksum check alone."
      return 1
    fi
    _vs_dir="${_vs_cosign%/cosign}"
  fi
  echo >&2 "Verifying release signature with cosign"
  _vs_rc=0
  # cosign fetches the Sigstore trust root and the transparency-log entry on
  # its own; HTTPS_PROXY (set only with an egress chain) keeps that on the
  # chosen path too.
  env ${EGRESS_PROXY_ENV:+"HTTPS_PROXY=${EGRESS_PROXY_ENV}"} "${_vs_cosign}" verify-blob \
    --certificate "$3" \
    --signature "$2" \
    --certificate-identity-regexp "${RELEASE_SIGNER}" \
    --certificate-oidc-issuer 'https://token.actions.githubusercontent.com' \
    "$1" >/dev/null 2>&1 || _vs_rc=1
  if [ -n "${_vs_dir}" ]; then
    rm -rf "${_vs_dir}"
  fi
  if [ "${_vs_rc}" -ne 0 ]; then
    echo >&2 "cosign signature verification failed for checksums.txt."
    return 1
  fi
  echo >&2 "Signature OK (cosign)"
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  is_onion_url
#   DESCRIPTION:  True when the URL's host is a Tor onion service.
#----------------------------------------------------------------------------------------------------------------------
is_onion_url() {
  _h="${1#*://}"
  _h="${_h%%/*}"
  _h="${_h%%:*}"
  case "$_h" in
    *.onion) return 0 ;;
    *) return 1 ;;
  esac
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  set_toml_key
#   DESCRIPTION:  set_toml_key <section> <key> <value>
#                 Set "<key> = <value>" inside the [<section>] table of
#                 $CONFIG_FILE, idempotently: replace the FIRST existing
#                 occurrence of the key in that section (commented or not),
#                 dropping any later duplicates of it in the same section, and
#                 insert it if the section has none. No blind appends, so
#                 re-running over an existing config (or a template that ships
#                 several commented examples for one key) never leaves a
#                 duplicate key that fails proxiport's TOML parse.
#
#                 The value is passed to awk via the ENVIRONMENT (STK_VAL), not
#                 spliced into the awk program or a shell/sed command, so an
#                 untrusted deposit value needs no escaping and cannot inject
#                 code -- it is only ever printed as data. Pass the value already
#                 quoted where TOML needs quotes, e.g.
#                 set_toml_key client server "\"$CONNECT_URL\"".
#----------------------------------------------------------------------------------------------------------------------
#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  installed_service_user
#   DESCRIPTION:  Print the account an already-installed agent runs as, from
#                 its service unit. Empty (and non-zero) when no agent is
#                 installed.
#
#                 Read from the UNIT, never from "does a `proxiport` account
#                 exist". On a host running the ProxiPort server that account
#                 always exists, and treating it as evidence of an agent
#                 install is exactly how the agent ends up sharing it.
#----------------------------------------------------------------------------------------------------------------------
installed_service_user() {
  for UNIT in /etc/systemd/system/proxiport.service \
              /lib/systemd/system/proxiport.service \
              /usr/lib/systemd/system/proxiport.service; do
    if [ -e "$UNIT" ]; then
      sed -n 's/^[[:space:]]*User=//p' "$UNIT" | head -n1
      return 0
    fi
  done
  if [ -e /etc/init.d/proxiport ]; then
    sed -n 's/^command_user="\(.*\)"$/\1/p' /etc/init.d/proxiport | head -n1
    return 0
  fi
  return 1
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  resolve_account
#   DESCRIPTION:  Settle USER, DATA_DIR, LOG_DIR and LOG_FILE before anything
#                 uses them. Call once, after the options are parsed.
#
#                 A fresh install gets proxiport-agent (see vars.sh). An
#                 existing install keeps the account it already has: moving a
#                 running agent out of its own directories risks an install
#                 that cannot write its log or its scripts dir, which is worse
#                 than the exposure it would close, and the package upgrade is
#                 what migrates a packaged install. `-a <user>` wins over both.
#----------------------------------------------------------------------------------------------------------------------
resolve_account() {
  if [ "${USER_EXPLICIT:-0}" -eq 1 ]; then
    throw_info "Using the account you asked for: ${USER}"
  else
    EXISTING_USER=$(installed_service_user 2>/dev/null || true)
    if [ -n "$EXISTING_USER" ] && [ "$EXISTING_USER" != "$USER" ]; then
      USER="$EXISTING_USER"
      throw_info "An agent is already installed as '${USER}'. Keeping that account."
    fi
  fi

  DATA_DIR=/var/lib/${USER}
  LOG_DIR=/var/log/${USER}
  LOG_FILE=${LOG_DIR}/proxiport.log

  # The one case worth shouting about: the agent is (or would be) sharing the
  # ProxiPort server's account on a host that runs the server too.
  if [ "$USER" = "proxiport" ] && [ -e /etc/proxiport/proxiportd.conf ]; then
    throw_warning "This agent runs as 'proxiport', which is also the ProxiPort server account on this host."
    throw_warning "The agent executes operator-supplied commands as its own uid, so it can read the server's"
    throw_warning "configuration and databases. Left unchanged so the running agent keeps its directories."
    throw_hint "To separate them, uninstall the agent and reinstall it, or move it to its own account with -a."
  fi
}

set_toml_key() {
  # The staging copy holds the whole config, credential included, so it must
  # never be readable by anyone else: mktemp creates it 0600 (a plain redirect
  # used to create it with the umask, 0644 under sudo).
  _stk_tmp=$(umask 077; mktemp "${CONFIG_FILE}.stk.XXXXXX") || return 1
  STK_SECT="$1" STK_KEY="$2" STK_VAL="$3" awk '
    BEGIN {
      sect = ENVIRON["STK_SECT"]; key = ENVIRON["STK_KEY"]; val = ENVIRON["STK_VAL"]
      insec = 0; done = 0
      keyre = "^[[:space:]]*#?[[:space:]]*" key "[[:space:]]*="
    }
    /^[[:space:]]*\[[A-Za-z[]/ {
      if (insec && !done) { print "  " key " = " val; done = 1 }
      h = $0; gsub(/[[:space:]]/, "", h); insec = (h == "[" sect "]"); print; next
    }
    insec && $0 ~ keyre { if (!done) { print "  " key " = " val; done = 1 } next }
    { print }
    END { if (insec && !done) print "  " key " = " val }
  ' "$CONFIG_FILE" > "$_stk_tmp" && cat "$_stk_tmp" > "$CONFIG_FILE" && rm -f "$_stk_tmp"
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  uninstall
#   DESCRIPTION:  Uninstall everything and remove the user
#----------------------------------------------------------------------------------------------------------------------
uninstall() {
  if pgrep proxiportd >/dev/null; then
    echo 1>&2 "You are running the proxiportd server on this machine. Uninstall manually."
    exit 0
  fi
  # The pgrep guard above only sees a server that is RUNNING right now. A
  # stopped or freshly installed server is just as easy to destroy: this used
  # to `rm -rf /etc/proxiport`, which holds proxiportd.conf, and to delete the
  # `proxiport` account and /var/lib/proxiport, which hold every database, the
  # vault and the ACME key cache. Uninstalling the AGENT must never touch the
  # server's anything.
  SERVER_PRESENT=0
  if [ -e /etc/proxiport/proxiportd.conf ] \
     || [ -e /usr/local/bin/proxiportd ] || [ -e /usr/bin/proxiportd ]; then
    SERVER_PRESENT=1
    throw_info "The ProxiPort server is installed on this host; its account, config and data are left alone."
  fi
  stop_proxiport >/dev/null 2>&1 || true
  rc-service proxiport stop >/dev/null 2>&1 || true
  pkill -9 proxiport >/dev/null 2>&1 || true
  # Explicit paths: sudo's secure_path on RHEL-family hosts has no /usr/local/bin.
  { /usr/local/bin/proxiport --service uninstall || /usr/bin/proxiport --service uninstall; } >/dev/null 2>&1 || true
  FILES="/usr/local/bin/proxiport
    /etc/systemd/system/proxiport.service
    /usr/lib/systemd/system/proxiport.service
    /etc/sudoers.d/proxiport-update-status
    /etc/sudoers.d/proxiport-all-cmd
    /etc/init.d/proxiport
    /var/run/proxiport.pid
    /etc/runlevels/default/proxiport
    /etc/apt/sources.list.d/proxiport.list"
  for FILE in $FILES; do
    if [ -e "$FILE" ]; then
      rm -f "$FILE" && echo " [ DELETED ] File $FILE"
    fi
  done
  if [ "$USER" = "proxiport" ] && [ "$SERVER_PRESENT" -eq 1 ]; then
    throw_warning "Not deleting the 'proxiport' account or /var/lib/proxiport: the server uses them."
  elif id "$USER" >/dev/null 2>&1; then
    if is_available deluser; then
      deluser --remove-home "$USER" >/dev/null 2>&1 || true
      deluser --only-if-empty --group "$USER" >/dev/null 2>&1 || true
    elif is_available userdel; then
      userdel -r -f "$USER" >/dev/null 2>&1
    fi
    if is_available groupdel; then
      groupdel -f "$USER" >/dev/null 2>&1 || true
    fi
    echo " [ DELETED ] User $USER"
  fi

  # Only the agent's own directories. /etc/proxiport is SHARED with the server,
  # so remove the agent's config out of it and take the directory itself only
  # when nothing else is left in it.
  if [ -e "$CONFIG_FILE" ]; then
    rm -f "$CONFIG_FILE" && echo " [ DELETED ] File $CONFIG_FILE"
  fi
  for FOLDER in "$LOG_DIR" "$DATA_DIR"; do
    if [ "$FOLDER" = "/var/lib/proxiport" ] && [ "$SERVER_PRESENT" -eq 1 ]; then
      continue
    fi
    if [ -n "$FOLDER" ] && [ -e "$FOLDER" ]; then
      rm -rf "$FOLDER" && echo " [ DELETED ] Folder $FOLDER"
    fi
  done
  rmdir "$CONF_DIR" >/dev/null 2>&1 && echo " [ DELETED ] Folder $CONF_DIR" || true
  if dpkg -l 2>&1 | grep -q "proxiport.*Remote access"; then
      apt-get -y remove --purge proxiport
  fi
  echo "ProxiPort client successfully uninstalled."
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  print_distro
#   DESCRIPTION:  print name of the distro
#----------------------------------------------------------------------------------------------------------------------
print_distro() {
  if [ -e /etc/os-release ]; then
    # shellcheck source=/dev/null
    . /etc/os-release 2>/dev/null || true
    echo "Detected Linux Distribution: ${PRETTY_NAME}"
  fi
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  has_sudo
#   DESCRIPTION:  Check if sudo is installed and sudo rules can be managed as separated files
#       RETURNS:  0 (success,  sudo os present), 1 (fail, sudo can't be used by proxiport)
#----------------------------------------------------------------------------------------------------------------------
has_sudo() {
  if ! which sudo >/dev/null 2>&1; then
    return 1
  fi
  if [ -e /etc/sudoers.d/ ]; then
    return 0
  fi
  return 1
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  create_sudoers_all
#   DESCRIPTION:  create a sudoers file to grant full sudo right to the proxiport user
#----------------------------------------------------------------------------------------------------------------------
create_sudoers_all() {
  SUDOERS_FILE=/etc/sudoers.d/proxiport-all-cmd
  if [ -e "$SUDOERS_FILE" ]; then
    throw_info "You already have a $SUDOERS_FILE. Not changing."
    return 1
  fi

  if has_sudo; then
    echo "#
# This file has been auto-generated during the installation of the proxiport client.
# Change to your needs or delete.
#
${USER} ALL=(ALL) NOPASSWD:ALL
" >$SUDOERS_FILE
    echo "A $SUDOERS_FILE has been created. Please review and change to your needs."
  else
    echo "You don't have sudo installed. No sudo rules created. ProxiPort will not be able to get elevated right."
  fi
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  create_sudoers_updates
#   DESCRIPTION:  create a sudoers file to allow proxiport supervise the update status
#----------------------------------------------------------------------------------------------------------------------
create_sudoers_updates() {
  SUDOERS_FILE=/etc/sudoers.d/proxiport-update-status
  SUDOERS_TMP="${SUDOERS_FILE}.tmp"

  if ! has_sudo; then
    return 0
  fi

  if [ -e "$SUDOERS_FILE" ]; then
    if has_unsafe_update_rule "$SUDOERS_FILE"; then
      # Earlier versions of this installer wrote "SETENV:" into this file.
      # SETENV lets the caller put any environment on the sudo command line,
      # and a package manager will read its configuration from a file named by
      # the environment -- apt from APT_CONFIG, zypper from ZYPP_CONF -- and a
      # package-manager config can run commands. That made the rule a root
      # shell for the ${USER} account on every host it was written to.
      #
      # Rewriting is the whole point: the fix only reaches an already-installed
      # host through this function, so skipping because the file exists would
      # leave the rule in place forever.
      throw_warning "Replacing a root-equivalent SETENV rule in $SUDOERS_FILE."
    else
      throw_info "You already have a $SUDOERS_FILE. Not changing."
      return 0
    fi
  fi

  # Build the file somewhere sudo ignores and move it into place. A file in
  # /etc/sudoers.d that does not parse makes sudo refuse to run for every user
  # including root, so a partly written one must never be visible: the old
  # write-header-then-append-rules sequence had a window where it was. sudo
  # skips any name containing a dot, so the .tmp suffix is inert.
  rm -f "$SUDOERS_TMP"
  {
    echo '#'
    echo '# This file has been auto-generated during the installation of the proxiport client.'
    echo '# Change to your needs.'
    echo '#'
    echo '# Each rule names the exact command the proxiport client runs, with no'
    echo '# wildcard and no SETENV. Both matter:'
    echo '#'
    echo '#   SETENV: lets the caller set any environment on the sudo command line,'
    echo '#   and a package manager reads its configuration from a file named by the'
    echo '#   environment (apt: APT_CONFIG, zypper: ZYPP_CONF). A package-manager'
    echo '#   config can run commands, so SETENV: on any package-manager rule is a'
    echo '#   root shell for this account.'
    echo '#'
    echo '#   A wildcard in the arguments is not one argument. sudo matches the'
    echo '#   command line as a single concatenated string, so one * spans several'
    echo '#   arguments and the spaces between them.'
    if is_available apt-get; then
      echo "${USER} ALL=NOPASSWD: /usr/bin/apt-get update -o Debug\:\:NoLocking=true"
    fi
    if is_available zypper; then
      echo "${USER} ALL=NOPASSWD: /usr/bin/zypper refresh"
    fi
  } >"$SUDOERS_TMP"
  chmod 0440 "$SUDOERS_TMP"

  if ! check_sudoers_file "$SUDOERS_TMP"; then
    rm -f "$SUDOERS_TMP"
    throw_warning "Generated sudoers rules did not parse. No update-status sudo rules installed."
    return 0
  fi

  mv "$SUDOERS_TMP" "$SUDOERS_FILE"
  echo "A $SUDOERS_FILE has been created. Please review and change to your needs."
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  has_unsafe_update_rule
#   DESCRIPTION:  true if the given sudoers file has a live rule this installer must replace
#----------------------------------------------------------------------------------------------------------------------
has_unsafe_update_rule() {
  # "^[^#]*" so a rule an operator commented out is left commented: regenerating
  # over the top of a deliberate opt-out would silently hand the grant back.
  if grep -Eq '^[^#]*SETENV' "$1"; then
    return 0
  fi
  # The old zypper rule also carried a trailing wildcard.
  if grep -Eq '^[^#]*zypper refresh[[:space:]]+\*' "$1"; then
    return 0
  fi
  return 1
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  check_sudoers_file
#   DESCRIPTION:  validate a sudoers fragment with visudo, if visudo is present
#----------------------------------------------------------------------------------------------------------------------
check_sudoers_file() {
  # visudo lives in /usr/sbin, which is on root's PATH on every distribution
  # this installer supports -- but check the path too rather than skipping
  # validation because PATH is unusual.
  VISUDO=$(command -v visudo 2>/dev/null || true)
  if [ -z "$VISUDO" ] && [ -x /usr/sbin/visudo ]; then
    VISUDO=/usr/sbin/visudo
  fi
  if [ -z "$VISUDO" ]; then
    return 0
  fi
  "$VISUDO" -cf "$1" >/dev/null
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  abort
#   DESCRIPTION:  Exit the script with an error message.
#----------------------------------------------------------------------------------------------------------------------
abort() {
  echo >&2 "$1 Exit!"
  clean_up
  exit 1
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  confirm
#   DESCRIPTION:  Print a success message.
#----------------------------------------------------------------------------------------------------------------------
confirm() {
  echo "Success: $1"
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  check_prerequisites
#   DESCRIPTION:  Check if prerequisites are fulfilled.
#----------------------------------------------------------------------------------------------------------------------

check_prerequisites() {
  if [ "$(id -u)" -ne 0 ]; then
    abort "Execute as root or use sudo."
  fi

  if command -v sed >/dev/null 2>&1; then
    true
  else
    abort "sed command missing. Make sure sed is in your path."
  fi

  if command -v tar >/dev/null 2>&1; then
    true
  else
    abort "tar command missing. Make sure tar is in your path."
  fi
}

is_terminal() {
  # A terminal is one we can actually ask on: stdin is a tty. $TERM says
  # nothing about that (a cron job exports it; a console session with
  # TERM=linux is still interactive).
  if [ -t 0 ]; then
    return 0
  else
    echo 1>&2 "You are not on a terminal. Please use command line switches to avoid interactive questions."
    return 1
  fi
}

version_to_int() {
  echo "$1" |
    awk -v 'maxsections=3' -F'.' 'NF < maxsections {printf("%s",$0);for(i=NF;i<maxsections;i++)printf("%s",".0");printf("\n")} NF >= maxsections {print}' |
    awk -v 'maxdigits=3' -F'.' '{print $1*10^(maxdigits*2)+$2*10^(maxdigits)+$3}'
}

runs_with_selinux() {
  if command -v getenforce >/dev/null 2>&1 && getenforce | grep -q Enforcing; then
    return 0
  else
    return 1
  fi
}

enable_file_reception() {
  if [ "$(version_to_int "$TARGET_VERSION")" -lt 6005 ]; then
    # Version does not handle file reception yet.
    return 0
  fi
  if [ "$ENABLE_FILEREC" -eq 0 ]; then
    echo "File reception disabled."
    FILEREC_CONF="false"
  else
    echo "File reception enabled."
    FILEREC_CONF="true"
  fi
  if grep -q '\[file-reception\]' "$CONFIG_FILE"; then
    echo "File reception already configured"
  else
    cat <<EOF >>"$CONFIG_FILE"


[file-reception]
  ## Receive files pushed by the server, enabled by default
  # enabled = true
  ## The proxiport client will reject writing files to any of the following folders and its subfolders.
  ## https://docs.proxiport.net/tunnel-hosting/#file-reception
  ## Wildcards (glob) are supported.
  ## Linux defaults
  # protected = ['/bin', '/sbin', '/boot', '/usr/bin', '/usr/sbin', '/dev', '/lib*', '/run']
  ## Windows defaults
  # protected = ['C:\Windows\', 'C:\ProgramData']

EOF
  fi
  toml_set "$CONFIG_FILE" file-reception enabled $FILEREC_CONF
  # Clean up from pre-releases
  test -e /etc/sudoers.d/proxiport-filepush && rm -f /etc/sudoers.d/proxiport-filepush
  if [ "$ENABLE_FILEREC_SUDO" -eq 0 ]; then
    # File receptions sudo rules not desired, end this function here
    return 0
  fi
  # Create a sudoers file
  FILERCV_SUDO="/etc/sudoers.d/proxiport-filereception"
  if [ -e $FILERCV_SUDO ]; then
    echo "Sudo rule $FILERCV_SUDO already exists"
  else
    cat <<EOF >$FILERCV_SUDO
# The following rule allows the proxiport client to change the ownership of any file retrieved from the proxiport server
${USER} ALL=NOPASSWD: /usr/bin/chown * ${DATA_DIR}/filepush/*_proxiport_filepush

# The following rules allows the proxiport client to move copied files to any folder
${USER} ALL=NOPASSWD: /usr/bin/mv ${DATA_DIR}/filepush/*_proxiport_filepush *

EOF
  fi
}

enable_lan_monitoring() {
  if [ "$(version_to_int "$TARGET_VERSION")" -lt 5008 ]; then
    # Version does not handle network interfaces yet.
    return 0
  fi
  echo "Enabling Network monitoring"
  for IFACE in /sys/class/net/*; do
    IFACE=$(basename "${IFACE}")
    [ "$IFACE" = 'lo' ] && continue
    IFACE_INET=$(ip addr show "$IFACE" 2>/dev/null | grep -E -o 'inet [0-9.]+' | head -n1 | cut -d' ' -f2 || true)
    # An interface with no IPv4 address is neither LAN nor WAN. It used to
    # fall into the else branch and be recorded as the WAN interface, which
    # pointed monitoring at a NIC carrying no traffic.
    [ -z "$IFACE_INET" ] && continue
    # RFC1918 is 10/8, 172.16/12 and 192.168/16. The 172 range was matched as
    # the literal "172.16.", so 172.17-172.31 -- which includes the default
    # docker bridge on 172.17 -- was classified as a public address.
    if echo "$IFACE_INET" | grep -E -q '^(10\.|192\.168\.|172\.(1[6-9]|2[0-9]|3[01])\.)'; then
      NET_LAN="$IFACE"
    else
      NET_WAN="$IFACE"
    fi
  done
  # set_toml_key is idempotent (replace-or-insert), so re-running the installer
  # refreshes the interfaces in [monitoring] instead of appending duplicates.
  #
  # These must not be written as "[ -n "$VAR" ] && set_toml_key ...": install.sh
  # and update.sh run under `set -e` and call this function bare, and a trailing
  # AND-OR list whose test fails becomes the function's exit status. On a host
  # whose every interface is RFC1918 -- a LAN server, a Pi, a NAT'd VM --
  # NET_WAN is empty, so the installer aborted here, silently, after writing a
  # config holding a live agent credential but before set_file_and_dir_owner
  # and create_systemd_service ever ran.
  if [ -n "$NET_LAN" ]; then
    set_toml_key monitoring net_lan "['${NET_LAN}' , '1000' ]"
  fi
  if [ -n "$NET_WAN" ]; then
    set_toml_key monitoring net_wan "['${NET_WAN}' , '1000' ]"
  fi
  return 0
}

detect_interpreters() {
  if [ "$(version_to_int "$TARGET_VERSION")" -lt 5008 ]; then
    # Version does not handle interpreters yet.
    return 0
  fi
  if grep -q "\[interpreter\-aliases\]" "$CONFIG_FILE"; then
    # Config already updated
    true
  else
    echo "Updating config with new interpreter-aliases ..."
    echo '[interpreter-aliases]' >>"$CONFIG_FILE"
  fi
  SEARCH="bash zsh ksh csh python3 python2 perl pwsh fish"
  for ITEM in $SEARCH; do
    FOUND=$(command -v "$ITEM" 2>/dev/null || true)
    if [ -z "$FOUND" ]; then
      continue
    fi
    echo "Interpreter '$ITEM' found in '$FOUND'"
    # Idempotent: set_toml_key replaces an existing alias or inserts a new one,
    # so re-running the installer never duplicates an interpreter entry.
    set_toml_key interpreter-aliases "$ITEM" "\"$FOUND\""
  done
}

toml_set() {
  TOML_FILE="$1"
  BLOCK="$2"
  KEY="$3"
  VALUE="$4"
  if [ -w "$TOML_FILE" ]; then
    true
  else
    echo 2>&1 "$TOML_FILE does not exist or is not writable."
    return 1
  fi
  if grep -q "\[$BLOCK\]" "$TOML_FILE"; then
    true
  else
    echo 2>&1 "$TOML_FILE has no block [$BLOCK]"
    return 1
  fi
  LINE=$(grep -n -A100 "\[$BLOCK\]" "$TOML_FILE" | grep "${KEY} = ")
  if [ -z "$LINE" ]; then
    echo 2>&1 "Key $KEY not found in block $BLOCK"
    return 1
  fi
  LINE_NO=$(echo "$LINE" | cut -d'-' -f1)
  sed -i "${LINE_NO}s/.*/  ${KEY} = ${VALUE}/" "$TOML_FILE"
}

gen_uuid() {
  if [ -e /proc/sys/kernel/random/uuid ]; then
    cat /proc/sys/kernel/random/uuid
    return 0
  fi
  if which uuidgen >/dev/null 2>&1; then
    uuidgen
    return 0
  fi
  if which dbus-uuidgen >/dev/null 2>&1; then
    dbus-uuidgen
    return 0
  fi
  # Last resort, made locally. This used to ask a web service, which told a
  # third party this host's address -- the one thing an installer run with an
  # egress chain must never do.
  od -An -N16 -tx1 /dev/urandom | tr -d ' \n' \
    | sed 's/^\(.\{8\}\)\(.\{4\}\)\(.\{4\}\)\(.\{4\}\)\(.\{12\}\)$/\1-\2-\3-\4-\5/'
}

get_ip_from_fqdn() {
  if which getent >/dev/null; then
    getent hosts "$1" | awk '{ print $1 }'
    return 0
  fi
  ping "$1" -c 1 -q 2>&1 | grep -Po "(\d{1,3}\.){3}\d{1,3}"
}

start_proxiport() {
  if is_available systemctl; then
    systemctl daemon-reload
    systemctl start proxiport
    systemctl enable proxiport
  elif [ -e /etc/init/proxiport.conf ]; then
    # We are on an upstart system
    start proxiport
  elif is_available service; then
    service proxiport start
  fi
  if pidof proxiport >/dev/null 2>&1; then
      return 0
  else
      return 1
  fi
}

stop_proxiport() {
  if is_available systemctl; then
    systemctl stop proxiport
  elif [ -e /etc/init/proxiport.conf ]; then
    # We are on an upstart system
    stop proxiport
  elif is_available service; then
    service proxiport stop
  fi
}

backup_config() {
    if [ -z "$CONFIG_FILE" ]; then
        throw_fatal "backup_config() \$CONFIG_FILE undefined."
    fi
    CONFIG_BACKUP="/tmp/.proxiport-conf.$(date +%s)"
    cp "$CONFIG_FILE" "$CONFIG_BACKUP"
    throw_debug "Configuration file copied to $CONFIG_BACKUP"
}

clean_up_legacy_installation() {
    # If this is a migration from the old none deb-based installation, clean up
    if [ -e /etc/systemd/system/proxiport.service ]; then
        throw_info "Removing old systemd service /etc/systemd/system/proxiport.service"
        rm -f /etc/systemd/system/proxiport.service
        systemctl daemon-reload
    fi
    if [ -e /usr/local/bin/proxiport ]; then
        throw_info "Removing old version /usr/local/bin/proxiport"
        rm -f /usr/local/bin/proxiport
    fi
}

validate_custom_user() {
    # Keyed off the flag, not off a literal name: the default account moved to
    # proxiport-agent, so comparing against "proxiport" would have rejected
    # every default install.
    if [ "${USER_EXPLICIT:-0}" -eq 1 ]; then
        throw_fatal "RPM/DEB packages cannot be used with a custom user. Try '-p'"
    fi
}

# A package from a custom URL (-z) has no published checksums, so it cannot be
# checked the way a release download is. Say so every time one is used.
warn_unverified_pkg_url() {
    throw_warning "The file from ${PKG_URL} is NOT checked against the release's signed checksums."
    throw_warning "Install it only if you have verified it yourself."
    case "${PKG_URL}" in
    http://*) throw_warning "It is also fetched over plain HTTP, so anyone on the network path can replace it." ;;
    esac
}

validate_pkg_url() {
    if echo "${PKG_URL}" | grep -q -E "https*:\/\/.*_linux_$(uname -m)\.(tar\.gz|deb|rpm)$"; then
        true
    else
        throw_fatal "Invalid PKG_URL '$PKG_URL'."
    fi
}

download_pkg_url() {
    DL_AUTH=""
    if [ -n "$PROXIPORT_INSTALLER_DL_USERNAME" ] && [ -n "$PROXIPORT_INSTALLER_DL_PASSWORD" ]; then
        DL_AUTH="-u ${PROXIPORT_INSTALLER_DL_USERNAME}:${PROXIPORT_INSTALLER_DL_PASSWORD}"
        throw_info "Download will use HTTP basic authentication"
    fi
    throw_info "Downloading from ${PKG_URL} ..."
    PKG_DOWNLOAD=$(mktemp)
    # shellcheck disable=SC2086
    egress_curl -LSs "${PKG_URL}" ${DL_AUTH} >${PKG_DOWNLOAD}
    if [ -n "$(find "${PKG_DOWNLOAD}" -empty)" ]; then
        rm -f "${PKG_DOWNLOAD}"
        throw_fatal "Download to ${PKG_DOWNLOAD} failed"
    fi
    throw_info "Download to ${PKG_DOWNLOAD} completed"
}

install_from_deb_download() {
    validate_pkg_url
    if echo "${PKG_URL}" | grep -q "deb$"; then
        true
    else
        throw_fatal "URL not pointing to a debian package"
    fi
    download_pkg_url
    mv "${PKG_DOWNLOAD}" "${PKG_DOWNLOAD}".deb
    PKG_DOWNLOAD=${PKG_DOWNLOAD}.deb
    chmod 0644 "${PKG_DOWNLOAD}"
    throw_info "Installing debian package ${PKG_DOWNLOAD}"
    DEBIAN_FRONTEND=noninteractive apt-get --yes -o Dpkg::Options::="--force-confold" install "${PKG_DOWNLOAD}"
    rm -f "${PKG_DOWNLOAD}"
    clean_up_legacy_installation
}

install_from_rpm_download() {
    validate_pkg_url
    if echo "${PKG_URL}" | grep -q "rpm$"; then
        true
    else
        throw_fatal "URL not pointing to an rpm package"
    fi
    download_pkg_url
    throw_info "Installing rpm package"
    rpm -U "${PKG_DOWNLOAD}"
    rm -f "${PKG_DOWNLOAD}"
    clean_up_legacy_installation
}

abort_on_proxiport_subprocess() {
    if is_proxiport_subprocess; then
        throw_hint "Execute the proxiport update in a process decoupled from its parent, e.g."
        throw_hint '  nohup sh -c "curl -s https://pairing.proxiport.net/update|sh" >/tmp/proxiport-update.log 2>&1 &'
        throw_fatal "You cannot update proxiport from an proxiport subprocess."
    fi
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  goreleaser_arch
#   DESCRIPTION:  Translate `uname -m` to the arch label goreleaser
#                 uses in proximile/proxiport release asset names.
#                 Map mirrors .goreleaser.yml's archive name_template.
#----------------------------------------------------------------------------------------------------------------------
goreleaser_arch() {
  m=$(uname -m)
  case "$m" in
    x86_64|amd64) echo "x86_64" ;;
    aarch64|arm64) echo "arm64" ;;
    armv7l|armv7) echo "armv7" ;;
    armv6l|armv6) echo "armv6" ;;
    i686|i386) echo "i386" ;;
    s390x) echo "s390x" ;;
    mips64le) echo "mips64le_hardfloat" ;;
    mips64) echo "mips64_hardfloat" ;;
    mipsle) echo "mipsle_hardfloat" ;;
    mips) echo "mips_hardfloat" ;;
    *) echo "$m" ;; # last-ditch passthrough; will 404 if unsupported
  esac
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  latest_release_tag
#   DESCRIPTION:  Resolve the latest release tag (e.g. "v0.1.0") of
#                 proximile/proxiport via the GitHub API. Falls back
#                 to following the /releases/latest redirect if the
#                 API call fails (rate-limited unauthenticated).
#----------------------------------------------------------------------------------------------------------------------
latest_release_tag() {
  if [ -n "${RELEASE_TAG}" ]; then
    echo "${RELEASE_TAG}"
    return 0
  fi
  TAG=$(egress_curl -fsS "https://api.github.com/repos/${RELEASE_REPO}/releases/latest" 2>/dev/null \
        | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -1)
  if [ -z "$TAG" ]; then
    TAG=$(egress_curl -sIL "https://github.com/${RELEASE_REPO}/releases/latest" \
          | sed -n 's@^location: *.*/tag/\([^/[:space:]]*\).*@\1@Ip' | tail -1)
  fi
  if [ -z "$TAG" ]; then
    abort "Could not determine the latest ${RELEASE_REPO} release tag."
  fi
  echo "$TAG"
}
