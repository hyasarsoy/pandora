package auditlog

const (
	ActionCreate       = "create"
	ActionDelete       = "delete"
	ActionUpdate       = "update"
	ActionRead         = "read"
	ActionExecuteStart = "execute.start"
	ActionExecuteDone  = "execute.done"
	ActionSuccess      = "success"
	ActionFailed       = "failed"
	// ActionTerminalOpen is logged when a user gets a ticket for the browser terminal of a ssh tunnel.
	ActionTerminalOpen = "terminal.open"
	// ActionSSHCredentialUse is logged when the browser terminal reads a ssh credential from the vault.
	ActionSSHCredentialUse = "ssh.credential.use" //nolint:gosec // an audit log action, not a credential
)

const (
	ApplicationAuthUser        = "auth.user"
	ApplicationAuthUserMe      = "auth.user.me"
	ApplicationAuthUserMeToken = "auth.user.me.token" //nolint:gosec
	ApplicationAuthUserToken   = "auth.user.token"    //nolint:gosec
	ApplicationAuthUserTokens  = "auth.user.tokens"   //nolint:gosec
	ApplicationAuthUserTotP    = "auth.user.totp"
	ApplicationAuthUserGroup   = "auth.user.group"
	ApplicationAuthAPISession  = "auth.api.session"
	ApplicationAuthAPISessions = "auth.api.sessions"
	ApplicationClient          = "client"
	ApplicationClientACL       = "client.acl"
	ApplicationClientAuth      = "client.auth"
	ApplicationClientPairing   = "client.pairing"
	ApplicationClientGroup     = "client.group"
	ApplicationClientTunnel    = "client.tunnel"
	ApplicationClientCommand   = "client.command"
	ApplicationClientScript    = "client.script"
	ApplicationLibraryCommand  = "library.command"
	ApplicationLibraryScript   = "library.script"
	ApplicationVault           = "vault"
	ApplicationSchedule        = "schedule"
	ApplicationUploads         = "uploads"
)
