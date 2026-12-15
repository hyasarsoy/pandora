set -e
#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  prepare
#   DESCRIPTION:  Create a temporary folder and prepare the system to execute the installation
#----------------------------------------------------------------------------------------------------------------------
prepare() {
  # A private, unpredictable directory (mktemp: 0700, random suffix). The old
  # fixed /tmp path let any local account block every install by planting an
  # entry there, and took its mode from the umask.
  TMP_FOLDER=$(mktemp -d "${TMP_FOLDER}.XXXXXX")
  cd "${TMP_FOLDER}"
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  cleanup
#   DESCRIPTION:  Remove the temporary folder and cleanup any leftovers after script has ended
#----------------------------------------------------------------------------------------------------------------------
clean_up() {
  cd /tmp
  rm -rf "${TMP_FOLDER}"
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  add_egress
#   DESCRIPTION:  Append one entry to the agent's egress chain (-o / -e). The
#                 entry ends up in the agent config and on a curl command line,
#                 so it is checked here, as it is parsed, before either.
#    PARAMETERS:  "direct" or a proxy URL (socks5h://, socks5://, socks://, http://)
#----------------------------------------------------------------------------------------------------------------------
add_egress() {
  _entry="$1"
  case "$_entry" in
    direct) ;;
    socks5h://*|socks5://*|socks://*|http://*) ;;
    https://*) abort "Egress entry '${_entry}': https:// proxies are not supported. Use socks5h:// or http://." ;;
    *) abort "Egress entry '${_entry}' is neither 'direct' nor a socks5h://, socks5://, socks:// or http:// URL." ;;
  esac
  case "$_entry" in
    *[[:space:]]*|*\"*|*\'*|*\\*) abort "Egress entry '${_entry}' contains whitespace, a quote or a backslash." ;;
    socks5h://|socks5://|socks://|http://) abort "Egress entry '${_entry}' has no host." ;;
  esac
  for _e in $EGRESS; do
    if [ "$_e" = "direct" ]; then
      abort "Egress entry 'direct' must be the last one: nothing can be tried after the open internet."
    fi
    if [ "$_e" = "$_entry" ]; then
      abort "Egress entry '${_entry}' is listed twice."
    fi
  done
  EGRESS="${EGRESS:+${EGRESS} }${_entry}"
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  egress_toml_list
#   DESCRIPTION:  The chain as the TOML array the agent config takes.
#----------------------------------------------------------------------------------------------------------------------
egress_toml_list() {
  _list=""
  for _e in $EGRESS; do
    _list="${_list:+${_list}, }\"${_e}\""
  done
  echo "[${_list}]"
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  test_connection
#   DESCRIPTION:  Check if the ProxiPort server is reachable or abort.
#----------------------------------------------------------------------------------------------------------------------
test_connection() {
  if [ -n "$EGRESS" ]; then
    test_connection_via_chain
    return 0
  fi
  CONN_TEST=$(curl -vIs -m5 "${CONNECT_URL}" 2>&1 || true)
  if echo "${CONN_TEST}" | grep -q "Connected to"; then
    confirm "${CONNECT_URL} is reachable. All good."
  else
    echo "$CONN_TEST"
    echo ""
    echo "Testing the connection to the ProxiPort server on ${CONNECT_URL} failed."
    echo "* Check your internet connection and firewall rules."
    echo "* Check if a transparent HTTP proxy is sniffing and blocking connections."
    echo "* Check if a virus scanner is inspecting HTTP connections."
    abort "FATAL: No connection to the ProxiPort server."
  fi
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  test_connection_via_chain
#   DESCRIPTION:  Probe the server over each egress entry in order, as the
#                 agent will, and keep the first that answers. That entry then
#                 carries every download this installer makes. A .onion server
#                 is never probed directly: the name alone must not reach the
#                 host resolver.
#----------------------------------------------------------------------------------------------------------------------
test_connection_via_chain() {
  EGRESS_ACTIVE=""
  : > "${TMP_FOLDER}/probe.failed"
  for _entry in $EGRESS; do
    if [ "$_entry" = "direct" ]; then
      if is_onion_url "$CONNECT_URL"; then
        throw_warning "Skipping 'direct': a .onion address is never looked up or dialed outside Tor."
        continue
      fi
      _code=$(curl -sS -I -k -m5 -o /dev/null -w '%{http_code}' "${CONNECT_URL}" 2>"${TMP_FOLDER}/probe.err" || true)
    else
      # 20 s rather than 5: a fresh Tor circuit takes a few seconds to build.
      _code=$(curl -sS -I -k -m20 -o /dev/null -w '%{http_code}' --proxy "$(curl_proxy_url "$_entry")" "${CONNECT_URL}" 2>"${TMP_FOLDER}/probe.err" || true)
    fi
    if [ -n "$_code" ] && [ "$_code" != "000" ]; then
      EGRESS_ACTIVE="$_entry"
      break
    fi
    _why=$(tr '\n' ' ' <"${TMP_FOLDER}/probe.err")
    printf '  %s: %s\n' "$_entry" "${_why:-no answer}" >>"${TMP_FOLDER}/probe.failed"
  done
  if [ -z "$EGRESS_ACTIVE" ]; then
    echo "Testing the connection to the ProxiPort server on ${CONNECT_URL} failed over every egress entry:"
    cat "${TMP_FOLDER}/probe.failed"
    echo "* Is the proxy running, and reachable from this host? For Tor: 'systemctl status tor'."
    echo "* A VPN must expose a SOCKS5 or HTTP proxy for the agent to use; a bare tunnel interface is not an entry."
    echo "* Without 'direct' in the chain the open internet is never tried. Add '-e direct' only if that is acceptable."
    abort "FATAL: No connection to the ProxiPort server."
  fi
  if [ "$EGRESS_ACTIVE" = "direct" ]; then
    EGRESS_PROXY=""
    EGRESS_PROXY_ENV=""
    throw_warning "${CONNECT_URL} was reached over the open internet: every proxy before 'direct' failed."
    throw_warning "The agent will do the same and log 'ANONYMITY DOWNGRADE:' each time. This installer's downloads go direct as well."
  else
    EGRESS_PROXY=$(curl_proxy_url "$EGRESS_ACTIVE")
    EGRESS_PROXY_ENV=$(go_proxy_url "$EGRESS_ACTIVE")
    confirm "${CONNECT_URL} is reachable via ${EGRESS_ACTIVE}. Downloads take the same path."
  fi
}

# NOTE: goreleaser_arch() and latest_release_tag() are defined in
# functions.sh (shared with the update script).

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  download_and_extract
#   DESCRIPTION:  Download the tarball from github.com/proximile/proxiport
#                 releases and unpack to the temp folder. Resolves the
#                 latest tag dynamically and maps the host arch to the
#                 goreleaser label embedded in the asset name.
#----------------------------------------------------------------------------------------------------------------------
download_and_extract() {
  cd "${TMP_FOLDER}"
  TAG=$(latest_release_tag)
  VERSION=${TAG#v}                       # v0.1.0 -> 0.1.0
  GREL_ARCH=$(goreleaser_arch)
  ASSET="proxiport_${VERSION}_linux_${GREL_ARCH}.tar.gz"
  URL="${RELEASE_DOWNLOAD_BASE}/${TAG}/${ASSET}"
  echo "Downloading ${URL}"
  if is_available curl; then
    egress_curl -fLSs "${URL}" -o proxiport.tar.gz
  elif is_available wget; then
    wget -q "${URL}" -O proxiport.tar.gz
  else
    abort "No download tool found. Install curl or wget."
  fi
  if [ ! -s proxiport.tar.gz ]; then
    abort "Downloaded asset is empty: ${URL}"
  fi
  verify_checksum "proxiport.tar.gz" "${ASSET}" "${TAG}"
  # -o: do not restore the archive's owner and group. Extracting as root
  # would otherwise hand every member to whichever local account has the uid
  # the archive was built with.
  tar -xzof proxiport.tar.gz
}

# verify_signature <tag>
# Sigstore verification of checksums.txt (verify_checksums_signature): this is
# what defends against a same-channel attacker who can rewrite both the
# artifact and checksums.txt. Without cosign on the host a pinned cosign is
# fetched for the check; only -k lets the install go ahead with the SHA-256
# check alone, which protects against corruption, not a substituted-but-
# consistent release.
verify_signature() {
  _tag="$1"
  if [ "${RELEASE_VERIFY_SIGNATURE}" != 1 ]; then
    verify_checksums_signature
    return 0
  fi
  _base="${RELEASE_DOWNLOAD_BASE}/${_tag}"
  _sig_dl() {
    if is_available curl; then egress_curl -fLSs "$1" -o "$2"; else wget -q "$1" -O "$2"; fi
  }
  if ! _sig_dl "${_base}/checksums.txt.sig" checksums.txt.sig || ! _sig_dl "${_base}/checksums.txt.pem" checksums.txt.pem; then
    abort "The release signature/certificate could not be downloaded — refusing to install."
  fi
  if ! verify_checksums_signature checksums.txt checksums.txt.sig checksums.txt.pem; then
    abort "The release signature over checksums.txt could not be verified — refusing to install a possibly-tampered release."
  fi
}

# verify_checksum <local-file> <asset-name> <tag>
# Fetches the release's checksums.txt, verifies its signature (see
# verify_signature), then confirms the downloaded asset's SHA-256 matches the
# published one, aborting if the file was tampered with in transit or at the
# origin. checksums.txt is produced by the release pipeline (goreleaser) for
# every release.
verify_checksum() {
  _file="$1"; _asset="$2"; _tag="$3"
  _sumsurl="${RELEASE_DOWNLOAD_BASE}/${_tag}/checksums.txt"
  echo "Verifying checksum against ${_sumsurl}"
  if is_available curl; then
    egress_curl -fLSs "${_sumsurl}" -o checksums.txt || abort "Could not download checksums.txt — refusing to install an unverified binary."
  else
    wget -q "${_sumsurl}" -O checksums.txt || abort "Could not download checksums.txt — refusing to install an unverified binary."
  fi

  verify_signature "${_tag}"

  _expected=$(grep " ${_asset}\$" checksums.txt | awk '{print $1}')
  if [ -z "${_expected}" ]; then
    abort "No checksum listed for ${_asset} — refusing to install an unverified binary."
  fi

  if is_available sha256sum; then
    _actual=$(sha256sum "${_file}" | awk '{print $1}')
  elif is_available shasum; then
    _actual=$(shasum -a 256 "${_file}" | awk '{print $1}')
  else
    abort "No sha256 tool (sha256sum/shasum) found — cannot verify the download."
  fi

  if [ "${_expected}" != "${_actual}" ]; then
    abort "Checksum mismatch for ${_asset}: expected ${_expected}, got ${_actual}. The download may have been tampered with; not installing."
  fi
  echo "Checksum OK (${_actual})"
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  download_and_extract_from_url
#   DESCRIPTION:  Download the package from any URL and unpack to the temp folder
#----------------------------------------------------------------------------------------------------------------------
download_and_extract_from_url() {
    cd "${TMP_FOLDER}"
    ARCH=$(uname -m)
    DL_AUTH=""
    DL="proxiport.tar.gz"
    # Use a specific version
    if echo "$PKG_URL" | grep -q -E "^https?:\/\/.*\_linux_${ARCH}.tar.gz"; then
        DOWNLOAD_URL="$PKG_URL"
    else
        echo "PKG_URL does not match 'http(s)://... _linux_${ARCH}.tar.gz'"
        abort "Invalid download URL."
    fi
    if [ -n "$PROXIPORT_INSTALLER_DL_USERNAME" ] && [ -n "$PROXIPORT_INSTALLER_DL_PASSWORD" ]; then
        DL_AUTH="-u ${PROXIPORT_INSTALLER_DL_USERNAME}:${PROXIPORT_INSTALLER_DL_PASSWORD}"
        confirm "Download will use HTTP basic authentication"
    fi
    echo "Downloading from ${DOWNLOAD_URL}"
    [ -e "${DL}" ] && rm -f "${DL}"
    # shellcheck disable=SC2086
    egress_curl -LSs "${DOWNLOAD_URL}" -o "${DL}" ${DL_AUTH}
    FILES_IN_TAR=$(tar tzf "${DL}")
    confirm "Package contains $(echo "$FILES_IN_TAR" | wc -w) files"
    tar -xzof "${DL}" proxiport
    tar -xzof "${DL}" proxiport.example.conf
    rm -f "${DL}"
}
#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  install_bin
#   DESCRIPTION:  Install a binary located in the temp folder to /usr/local/bin
#    PARAMETERS:  binary name relative to the temp folder
#----------------------------------------------------------------------------------------------------------------------
install_bin() {
  EXEC_BIN=/usr/local/bin/${1}
  if [ -e "$EXEC_BIN" ]; then
    if [ "$FORCE" -eq 0 ]; then
      abort "${EXEC_BIN} already exists. Use -f to overwrite."
    fi
  fi
  # root runs the binary right after this, so it is root's before it moves,
  # whatever the archive said about it.
  chown root:root "${TMP_FOLDER}/${1}"
  chmod 0755 "${TMP_FOLDER}/${1}"
  mv "${TMP_FOLDER}/${1}" "${EXEC_BIN}"
  confirm "${1} installed to ${EXEC_BIN}"
  TARGET_VERSION=$(${EXEC_BIN} --version | awk '{print $2}')
  confirm "ProxiPort $TARGET_VERSION installed to $EXEC_BIN"
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  install_config
#   DESCRIPTION:  Install an example config located in the temp folder to /etc/proxiport
#    PARAMETERS:  config name relative to the temp folder without suffix .example.conf
#----------------------------------------------------------------------------------------------------------------------
install_config() {
    test -e "$CONF_DIR" || mkdir "$CONF_DIR"
    CONFIG_FILE=${CONF_DIR}/${1}.conf
    if [ -e "${CONFIG_FILE}" ]; then
        # An existing config (a re-install, or one placed by hand) receives
        # the credential next; whatever its owner and mode were, make it
        # root's and unreadable to others before that happens.
        chown root "${CONFIG_FILE}"
        chmod o-rwx "${CONFIG_FILE}"
    elif [ -e "${TMP_FOLDER}/proxiport.example.conf" ]; then
        # prepare_config writes the agent credential into this file before
        # set_file_and_dir_owner runs, so it must not spend that time owned by
        # the archive's uid or readable by everyone.
        chown root:root "${TMP_FOLDER}/proxiport.example.conf"
        chmod 0640 "${TMP_FOLDER}/proxiport.example.conf"
        mv "${TMP_FOLDER}/proxiport.example.conf" "${CONFIG_FILE}"
    else
        throw_hint "If you have used the ProxiPort RPM or DEB package previously, remove it first using the package manager."
        throw_fatal "No proxiport.conf file found."
    fi
    confirm "${CONFIG_FILE} created."
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  create_user
#   DESCRIPTION:  Create a system user "proxiport"
#----------------------------------------------------------------------------------------------------------------------
create_user() {
  confirm "ProxiPort will run as user ${USER}"
  if id "${USER}" >/dev/null 2>&1; then
    confirm "User ${USER} already exist."
  else
    if is_available useradd; then
      useradd -r -d "${DATA_DIR}" -m -s /bin/false -U -c "System user for proxiport client" "$USER"
    elif is_available adduser; then
      addgroup "$USER"
      adduser -h "${DATA_DIR}" -s /bin/false -G "$USER" -S -D "$USER"
    else
      abort "No command found to add a user"
    fi
  fi
}

set_file_and_dir_owner() {
    test -e "$LOG_DIR" || mkdir -p "$LOG_DIR"
    test -e "${DATA_DIR}" || mkdir -p "${DATA_DIR}"
    test -e "${DATA_DIR}/scripts" || mkdir -p "${DATA_DIR}/scripts"
    chown "${USER}":root "$LOG_DIR"
    chown "${USER}":root "${DATA_DIR}"
    chown "${USER}":root "${DATA_DIR}/scripts"
    # 0700 is not tidiness: the agent writes a command into this directory and
    # then executes it, so anyone who can write here runs code as the agent.
    # The agent refuses to run anything at all if the mode is wider.
    chmod 0700 "${DATA_DIR}/scripts"
    chown "${USER}":root "$CONFIG_FILE"
    chmod 0640 "$CONFIG_FILE"
    if [ -e /usr/local/bin/proxiport ]; then
        chown root:root /usr/local/bin/proxiport
        chmod 0755 /usr/local/bin/proxiport
    fi
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  create_systemd_service
#   DESCRIPTION:  Install a systemd service file
#----------------------------------------------------------------------------------------------------------------------
create_systemd_service() {
    if [ -e /lib/systemd/system/proxiport.service ]; then
        echo "Systemd service already present."
    else
        echo "Installing systemd service for proxiport"
        test -e /etc/systemd/system/proxiport.service && rm -f /etc/systemd/system/proxiport.service
        /usr/local/bin/proxiport --service install --service-user "${USER}" --config /etc/proxiport/proxiport.conf
    fi
    # Start each install with a fresh client log so verify_and_terminate's error
    # scan (check_log) only sees this run, not stale errors from a previous
    # config or server -- otherwise old failures make a good install report as
    # failed. (use_alternative_machineid clears it the same way before its retry.)
    rm -f "$LOG_FILE"
    start_proxiport
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  create_openrc_service
#   DESCRIPTION:  Install a oprnrc service file
#----------------------------------------------------------------------------------------------------------------------
create_openrc_service() {
  echo "Installing openrc service for proxiport"
  cat <<EOF >/etc/init.d/proxiport
#!/sbin/openrc-run
command="/usr/local/bin/proxiport"
command_args="-c /etc/proxiport/proxiport.conf"
command_user="${USER}"
command_background=true
pidfile=/var/run/proxiport.pid
EOF
  chmod 0755 /etc/init.d/proxiport
  rc-service proxiport start
  rc-update add proxiport default
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  prepare_server_cofnig
#   DESCRIPTION:  Make changes to the example config to give the user a better starting point
#----------------------------------------------------------------------------------------------------------------------
prepare_config() {
  echo "Preparing $CONFIG_FILE"
  # These four values come from the (untrusted) deposit. set_toml_key (defined in
  # functions.sh) passes each through the environment into awk -- never spliced
  # into a shell or sed command -- so no escaping is needed and a crafted value
  # cannot inject a command. It sets each key idempotently: replace the first
  # existing (commented or not) occurrence in [client] and drop any duplicate, so
  # multiple commented examples (e.g. two #fingerprint lines) or a re-install over
  # an existing config never leave a duplicate key that fails the config parse.
  set_toml_key client server "\"${CONNECT_URL}\""
  set_toml_key client auth "\"${CLIENT_ID}:${PASSWORD}\""
  set_toml_key client fingerprint "\"${FINGERPRINT}\""
  # Both of these follow the account, so set them explicitly rather than just
  # uncommenting whatever the shipped example happens to say. An install that
  # keeps a legacy account needs the legacy paths, and a new one needs the new
  # ones; leaving the example's value in place gives the agent directories it
  # does not own.
  set_toml_key logging log_file "\"${LOG_FILE}\""
  set_toml_key client data_dir "\"${DATA_DIR}\""
  sed -i "s|#updates_interval = '4h'|updates_interval = '4h'|g" "$CONFIG_FILE"
  if [ -n "$EGRESS" ]; then
    set_egress_config
  fi
  if [ "$ENABLE_COMMANDS" -eq 1 ]; then
    sed -i "s/#allow = .*/allow = ['.*']/g" "$CONFIG_FILE"
    sed -i "s/#deny = .*/deny = []/g" "$CONFIG_FILE"
    set_toml_key remote-scripts enabled true
    # There is no script_dir key. The agent joins data_dir and "scripts"
    # (GetScriptsDir), so data_dir above is what decides where scripts land.
    # The line that used to be here sed'd for a commented `script_dir` that no
    # shipped config has ever contained, so it did nothing at all.
  else
    set_toml_key remote-commands enabled false
  fi

  # Set the hostname.
  if grep -Eq "\s+use_hostname = true" "$CONFIG_FILE"; then
    # For versions >= 0.5.9
    # Just insert an example.
    sed -i "s/#name = .*/#name = \"$(get_hostname)\"/g" "$CONFIG_FILE"
  else
    # Older versions
    # Insert a hardcoded name
    sed -i "s/#*name = .*/name = \"$(get_hostname)\"/g" "$CONFIG_FILE"
  fi

  # Set the machine_id
  if [ -n "$MACHINE_ID" ]; then
    #User wants a hard-coded client id
    sed -i "s/.*use_system_id = .*/  use_system_id = false/g" "$CONFIG_FILE"
    sed -i "s/#id = .*/id = \"$MACHINE_ID\"/g" "$CONFIG_FILE"
    echo "Using a random hard-coded client id not based on /etc/machine-id"
  else
    if grep -Eq "\s+use_system_id = true" "$CONFIG_FILE" && [ -e /etc/machine-id ]; then
      # Versions >= 0.5.9 read it dynamically, nothing to do here
      echo "Using /etc/machine-id as proxiport client id"
    else
      # Older versions need a hard-coded id in the proxiport.conf, preferably based on /etc/machine-id
      sed -i "s/#id = .*/id = \"$(machine_id)\"/g" "$CONFIG_FILE"
    fi
  fi

  # Activate client attributes
    if get_geodata; then
        LABELS="\"city\":\"${CITY}\", \"country\":\"${COUNTRY}\""
    fi
    if [ -n "$XTAG" ]; then
        XTAG="\"$XTAG\""
    fi
    CLIENT_ATTRIBUTES="${DATA_DIR}/client_attributes.json"
    if [ -e "${DATA_DIR}" ]; then
        true
    else
        mkdir -p "${DATA_DIR}"
        chown "${USER}":root "${DATA_DIR}"
    fi
    cat <<EOF >$CLIENT_ATTRIBUTES
{
  "tags": [${XTAG}],
  "labels": { ${LABELS} }
}
EOF
    sed -i "s|#attributes_file_path = \"/var/.*|attributes_file_path = \"${CLIENT_ATTRIBUTES}\"|g" "$CONFIG_FILE"
    chown "${USER}" "${CLIENT_ATTRIBUTES}"
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  set_egress_config
#   DESCRIPTION:  Write the egress chain (-o / -e) into the agent config, with
#                 the settings an agent that hides its address needs next to it.
#----------------------------------------------------------------------------------------------------------------------
set_egress_config() {
  set_toml_key client transports "$(egress_toml_list)"
  # With a chain the SSH host-key pin is usually all that authenticates the
  # server (no CA issues a certificate for a .onion), so insist on it.
  set_toml_key client require_fingerprint true
  # Package-manager refreshes are subprocesses that no proxy setting can
  # route, so an agent that must not originate direct traffic keeps them off.
  set_toml_key client updates_interval 0
  # The external-IP lookup builds its own connection and the agent refuses to
  # start with both set; a re-install over an existing config may carry it.
  sed -i 's/^\([[:space:]]*\)ip_api_url\([[:space:]]*=\)/\1#ip_api_url\2/' "$CONFIG_FILE"
  confirm "Egress chain written: transports = $(egress_toml_list)"
  case " $EGRESS " in
    *" direct "*)
      throw_warning "'direct' is in the chain: when every proxy fails the agent reaches the server over the open internet and logs 'ANONYMITY DOWNGRADE:' each time. Remove it from transports to fail closed." ;;
    *)
      throw_info "No 'direct' entry: this agent never uses the open internet to reach the server. If every proxy is down it keeps retrying them and stays disconnected." ;;
  esac
  throw_info "Also set: require_fingerprint = true, updates_interval = 0 (no package-manager refreshes). The geolocation lookup is skipped."
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  get_hostname
#   DESCRIPTION:  Try to get the hostname from various sources
#----------------------------------------------------------------------------------------------------------------------
get_hostname() {
  hostname -f 2>/dev/null && return 0
  hostname 2>/dev/null && return 0
  cat /etc/hostname 2>/dev/null && return 0
  LANG=en hostnamectl | grep hostname | grep -v 'n/a' | cut -d':' -f2 | tr -d ' '
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  machine_id
#   DESCRIPTION:  Try to get a unique machine id form different locations.
#                 Generate one based on the hostname as a fallback.
#----------------------------------------------------------------------------------------------------------------------
machine_id() {
  if [ -e /etc/machine-id ]; then
    cat /etc/machine-id
    return 0
  fi

  if [ -e /var/lib/dbus/machine-id ]; then
    cat /var/lib/dbus/machine-id
    return 0
  fi

  alt_machine_id
}

alt_machine_id() {
  ip a | grep ether | md5sum | awk '{print $1}'
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  install_client
#   DESCRIPTION:  Execute all needed steps to install the proxiport client
#----------------------------------------------------------------------------------------------------------------------
install_client() {
  echo "Installing proxiport client"
  print_distro
  if runs_with_selinux && [ "$SELINUX_FORCE" -ne 1 ]; then
    echo ""
    echo "Your system has SELinux enabled. This installer will not create the needed policies."
    echo "ProxiPort will not connect without the right policies."
    echo "Read more https://docs.proxiport.net/install/#installer-switches"
    echo "Execute '$0 ${RAW_ARGS} -l' to skip this warning and install anyway. You must create the policies later."
    exit 1
  fi
  test_connection
  if [ -n "$PKG_URL" ]; then
          warn_unverified_pkg_url
          # The file type decides how it is installed, not the distribution:
          # a list of distribution names goes out of date with every release.
          case "$PKG_URL" in
          *.deb)
              is_available apt-get || abort "A .deb needs apt-get, which this host does not have. Give -z a tar.gz instead."
              install_from_deb_download
              ;;
          *.rpm)
              is_available rpm || abort "An .rpm needs rpm, which this host does not have. Give -z a tar.gz instead."
              if grep -q "VERSION=.[6-7]" /etc/os-release; then
                  abort "RHEL/CentOS 6 and 7 are too old for the rpm. Give -z a tar.gz instead."
              fi
              install_from_rpm_download
              ;;
          *)
              download_and_extract_from_url
              install_bin proxiport
              ;;
          esac
      else
          # ProxiPort publishes no Debian or RPM repository. Use the
          # GitHub-releases tarball on every distro; the binary is
          # statically linked.
          download_and_extract
          install_bin proxiport
  fi
#  install_bin proxiport
  create_user
  install_config proxiport
  prepare_config
  enable_lan_monitoring
  detect_interpreters
  enable_file_reception
  set_file_and_dir_owner
  if is_available openrc; then
    create_openrc_service
  else
    create_systemd_service
  fi
  create_sudoers_updates
  [ "$ENABLE_SUDO" -eq 1 ] && create_sudoers_all
  verify_and_terminate
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  verify_and_terminate
#   DESCRIPTION:  Verify the installation has succeeded
#----------------------------------------------------------------------------------------------------------------------
verify_and_terminate() {
  sleep 1
  if pgrep proxiport >/dev/null 2>&1; then
    if [ -n "$EGRESS" ] && wait_for_connected; then
      finish
      return 0
    elif check_log; then
      finish
      return 0
    elif [ $? -eq 1 ] && [ "$USE_ALTERNATIVE_MACHINEID" -ne 1 ]; then
      USE_ALTERNATIVE_MACHINEID=1
      use_alternative_machineid
      verify_and_terminate
      return 0
    fi
  fi
  fail
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  wait_for_connected
#   DESCRIPTION:  With an egress chain the first connection takes a while (a
#                 Tor circuit, a VPN handshake) and the attempts before it are
#                 logged as errors, which check_log would read as a failed
#                 install. Give the agent up to 90 s to report "Connected to"
#                 before the log is judged.
#----------------------------------------------------------------------------------------------------------------------
wait_for_connected() {
  _i=0
  while [ "$_i" -lt 30 ]; do
    if [ -e "$LOG_FILE" ] && grep -q "Connected to " "$LOG_FILE"; then
      if grep -q "ANONYMITY DOWNGRADE:" "$LOG_FILE"; then
        throw_warning "The agent reached the server over the open internet: every proxy in the chain failed. See 'ANONYMITY DOWNGRADE' in $LOG_FILE."
      else
        confirm "The agent connected through the egress chain."
      fi
      return 0
    fi
    if [ -e "$LOG_FILE" ] && grep -qE "client is already connected|client id .* is already in use" "$LOG_FILE"; then
      return 1
    fi
    if [ "$_i" -eq 0 ]; then
      echo "Waiting for the agent to connect through the egress chain (up to 90 s) ..."
    fi
    _i=$((_i + 1))
    sleep 3
  done
  return 1
}

use_alternative_machineid() {
  # If the /etc/machine-id is already used, use an alternative unique id
  stop_proxiport
  rm -f "$LOG_FILE"
  echo "Creating a unique id based on the mac addresses of the network cards."
  sed -i "s/^id = .*/id = \"$(alt_machine_id)\"/g" "$CONFIG_FILE"
  start_proxiport
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  get_geodata
#   DESCRIPTION:  Retrieve the Country and the city of the currently used public IP address
#----------------------------------------------------------------------------------------------------------------------
get_geodata() {
  # Direct, the lookup hands this host's real address to a third party;
  # through a proxy it would label the client with the exit's city instead.
  # With an egress chain there is nothing correct to ask.
  if [ -n "$EGRESS" ]; then
    return 1
  fi
  GEODATA=""
  GEOSERVICE_URL="http://ip-api.com/line/?fields=status,country,city"
  if is_available curl; then
    GEODATA=$(curl -m2 -Ss "${GEOSERVICE_URL}" 2>/dev/null)
  else
    GEODATA=$(wget --timeout=2 -O - -q "${GEOSERVICE_URL}" 2>/dev/null)
  fi
  if echo "$GEODATA" | grep -q "^success"; then
    CITY="$(echo "$GEODATA" | head -n3 | tail -n1)"
    COUNTRY="$(echo "$GEODATA" | head -n2 | tail -n1)"
    GEODATA="1"
    return 0
  else
    return 1
  fi
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  check_log
#   DESCRIPTION:  Check the log file for proper operation or common errors
#----------------------------------------------------------------------------------------------------------------------
check_log() {
  if [ -e "$LOG_FILE" ]; then
    true
  else
    echo 2>&1 "[!] Logfile $LOG_FILE does not exist."
    echo 2>&1 "[!] ProxiPort very likely failed to start."
    return 4
  fi
  if grep -qE "client is already connected|previous session was not properly closed|client id .* is already in use" "$LOG_FILE"; then
    echo ""
    echo 2>&1 "[!] The client id is already connected / in use on the server."
    echo 2>&1 "[!] Likely a duplicated /etc/machine-id (e.g. hosts cloned from one image)."
    echo 2>&1 "[!] Retrying with a unique id derived from the network cards ..."
    echo ""
    return 1
  elif grep -q "Connection error: websocket: bad handshake" "$LOG_FILE"; then
    echo ""
    echo 2>&1 "[!] Connection error: websocket: bad handshake"
    echo "Check if transparent proxies are interfering outgoing http connections."
    return 2
  elif tac "$LOG_FILE" | grep error; then
    return 3
  fi

  return 0
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  help
#   DESCRIPTION:  print a help message and exit
#----------------------------------------------------------------------------------------------------------------------
help() {
  cat <<EOF
Usage $0 [OPTION(s)]

Options:
-h  Print this help message.
-f  Force  overwriting existing files and configurations.
-t  No effect: there are no unstable releases. The latest release is installed.
-u  Uninstall the proxiport client and all configurations and logs.
-x  Enable unrestricted command execution in proxiport.conf.
-s  Create sudo rules to grant full root access to the proxiport user.
-r  Enable file reception. (sending files from server to client)
-b  Create sudo rule for file reception to give full filesystem write access. Requires -r.
-a  <USER> Use a different user account than 'proxiport-agent'. Will be created if not present.
    Its directories follow the name: /var/lib/<USER> and /var/log/<USER>.
-l  Install with SELinux enabled.
-g <TAG> Add an extra tag to the client.
-d Do not use /etc/machine-id to identify this machine. A random UUID will be used instead.
-p  No effect. It is accepted so that existing command lines keep working.
-k  If cosign is not installed and the pinned cosign can't be downloaded (no build for this CPU,
    no network path, under 150 MB free in /var/tmp), install with the SHA-256 check only instead of stopping.
-z  Install the file at the given URL instead of the GitHub release. It is NOT checked
    against the release's signed checksums. A tar.gz works on every host; a .deb needs
    apt-get and an .rpm needs rpm. See environment variables.
-o  Connect over Tor: reach the server through the local tor daemon (socks5h://127.0.0.1:9050).
    Shorthand for -e socks5h://127.0.0.1:9050.
-e <ENTRY> Add an entry to the agent's egress chain, in the order given: a proxy URL
    (socks5h://host:port or http://host:port, e.g. a VPN sidecar's proxy) or the word 'direct'.
    The agent tries the entries in order and keeps the first that connects. Without 'direct'
    it never uses the open internet; 'direct' must come last. This installer's own connection
    test and downloads take the same path. Also sets require_fingerprint = true and
    updates_interval = 0, and skips the geolocation lookup. A .onion server implies -o.

Environment variables:
  PROXIPORT_COSIGN_TMPDIR: where a downloaded cosign is kept during the check (default /var/tmp).
  If PROXIPORT_INSTALLER_DL_USERNAME and PROXIPORT_INSTALLER_DL_PASSWORD are set, downloads of custom packages triggered with
  '-z' are initiated with HTTP basic authentication.

Learn more https://docs.proxiport.net/install/#installer-switches
Tor / VPN  https://docs.proxiport.net/anonymous-transport/
EOF
  exit 0
}

#---  FUNCTION  -------------------------------------------------------------------------------------------------------
#          NAME:  finish
#   DESCRIPTION:  print some information
#----------------------------------------------------------------------------------------------------------------------
finish() {
  EGRESS_NOTE=""
  if [ -n "$EGRESS" ]; then
    EGRESS_NOTE="
#  Egress chain: transports = $(egress_toml_list), reached via ${EGRESS_ACTIVE}.
#  Alert on 'ANONYMITY DOWNGRADE:' in the log. https://docs.proxiport.net/anonymous-transport/
#"
  fi
  echo "
#
#  Installation of proxiport finished.
#
#  This client is now connected to $CONNECT_URL
#${EGRESS_NOTE}
#  Look at $CONFIG_FILE and explore all options.
#  ProxiPort runs as the '$USER' account.
#  Logs are written to $LOG_FILE.
#
#  READ THE DOCS ON https://docs.proxiport.net/
#
# +++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++
#  Give us a star on https://github.com/proximile/proxiport
# +++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++
#

Thanks for using
 ____                _ ____            _
|  _ \ _ __ _____  _(_)  _ \ ___  _ __| |_
| |_) | '__/ _ \ \/ / | |_) / _ \| '__| __|
|  __/| | | (_) >  <| |  __/ (_) | |  | |_
|_|   |_|  \___/_/\_\_|_|   \___/|_|   \__|

"
}

fail() {
  echo "
#
# -------------!!   ERROR  !!-------------
#
# Installation of proxiport finished with errors.
#

Try the following to investigate:
1) systemctl status proxiport

2) tail $LOG_FILE

3) Ask for help on https://github.com/proximile/proxiport/issues
"
  if runs_with_selinux; then
    echo "
4) Check your SELinux settings and create a policy for proxiport."
  fi
  if [ -n "$EGRESS" ]; then
    echo "
Also: the agent connects through ${EGRESS_ACTIVE:-the egress chain}. Check that the proxy (tor, the VPN sidecar)
is still up, and read the 'Trying to connect' lines in $LOG_FILE."
  fi
}

#----------------------------------------------------------------------------------------------------------------------
#                                               END OF FUNCTION DECLARATION
#----------------------------------------------------------------------------------------------------------------------

#
# Check for prerequisites
#
check_prerequisites

MANDATORY="CONNECT_URL FINGERPRINT CLIENT_ID PASSWORD"
for VAR in $MANDATORY; do
  if eval "[ -z \"\$${VAR}\" ]"; then
    abort "Variable \$${VAR} not set."
  fi
done

#
# Read the command line options and map to a function call
#
RAW_ARGS=$*
ACTION=install_client
ENABLE_COMMANDS=0
ENABLE_SUDO=0
SELINUX_FORCE=0
ENABLE_FILEREC=0
ENABLE_FILEREC_SUDO=0
XTAG=""
USER_EXPLICIT=0
EGRESS=""
EGRESS_ACTIVE=""
EGRESS_PROXY=""
EGRESS_PROXY_ENV=""
ALLOW_NO_COSIGN=0
while getopts 'phvfcsuxstldrboka:e:g:z:' opt; do
  case "${opt}" in

  h)
    help
    exit 0
    ;;
  f) FORCE=1 ;;
  v)
    echo "$0 -- Version $VERSION"
    exit 0
    ;;
  c) ACTION=install_client ;;
  u) ACTION=uninstall ;;
  x) ENABLE_COMMANDS=1 ;;
  s) ENABLE_SUDO=1 ;;
  t) echo "-t was given, but ProxiPort publishes no unstable releases. Installing the latest release." ;;
  l) SELINUX_FORCE=1 ;;
  r) ENABLE_FILEREC=1 ;;
  b) ENABLE_FILEREC_SUDO=1 ;;
  a) USER=${OPTARG}; USER_EXPLICIT=1 ;;
  g) XTAG=${OPTARG} ;;
  z) export PKG_URL="${OPTARG}" ;;
  d) MACHINE_ID=$(gen_uuid) ;;
  p) : ;; # No effect; kept so that existing command lines keep working.
  k) ALLOW_NO_COSIGN=1 ;;
  o) add_egress "socks5h://127.0.0.1:9050" ;;
  e) add_egress "${OPTARG}" ;;

  \?)
    echo "Option does not exist."
    exit 1
    ;;
  esac # --- end of case ---
done
shift $((OPTIND - 1))
# A Tor onion service is only reachable through Tor, so a .onion server is
# the policy by itself. -e still wins, for a tor daemon on another address.
if [ -z "$EGRESS" ] && is_onion_url "$CONNECT_URL"; then
  EGRESS="socks5h://127.0.0.1:9050"
  throw_info "${CONNECT_URL} is a Tor onion service: connecting through the local tor daemon (socks5h://127.0.0.1:9050), as with -o."
fi
if [ -n "$EGRESS" ]; then
  if ! is_available curl; then
    abort "-o / -e need curl: wget cannot use a SOCKS proxy, so the downloads could not follow the egress chain."
  fi
  if [ "$EGRESS" = "direct" ]; then
    throw_warning "The egress chain is only 'direct', which is how the agent connects anyway. -e is meant for a proxy."
  fi
fi
# Settle USER / DATA_DIR / LOG_DIR before anything reads them: -a has been
# parsed by now, and an existing install keeps its own account.
resolve_account
prepare  # Prepare the system
$ACTION  # Execute the function according to the users decision
clean_up # Clean up the system
