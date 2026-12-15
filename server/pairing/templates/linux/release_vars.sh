#
# Where the agent is downloaded from, inserted by the Pandora server.
#
# RELEASE_DOWNLOAD_BASE holds one directory per release tag, laid out like the
# release downloads of GitHub: <base>/<tag>/<asset> and <base>/<tag>/checksums.txt.
# RELEASE_TAG is the release to install; when empty, the latest release of
# RELEASE_REPO on GitHub is used.
# RELEASE_VERIFY_SIGNATURE=1 requires the cosign signature over checksums.txt
# from RELEASE_SIGNER. It is 0 when the server itself serves the release: the
# installer was fetched from the same server over HTTPS, so the signature adds
# no protection, and machines without internet access can still be paired.
RELEASE_DOWNLOAD_BASE="{{ .DownloadBase}}"
RELEASE_TAG="{{ .Tag}}"
RELEASE_REPO="{{ .Repo}}"
RELEASE_SIGNER='{{ .Signer}}'
RELEASE_VERIFY_SIGNATURE="{{ .VerifySignature}}"
