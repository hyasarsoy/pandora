#
# Where the agent is downloaded from, inserted by the Pandora server.
# See release_vars.sh of the Linux installer for the meaning of each value.
#
$ReleaseDownloadBase = "{{ .DownloadBase}}"
$ReleaseTag = "{{ .Tag}}"
$ReleaseRepo = "{{ .Repo}}"
$ReleaseSigner = '{{ .Signer}}'
$ReleaseVerifySignature = "{{ .VerifySignature}}"
