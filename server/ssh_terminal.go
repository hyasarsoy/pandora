package chserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"

	"github.com/gorilla/mux"

	"github.com/proximile/proxiport/server/api"
	errors2 "github.com/proximile/proxiport/server/api/errors"
	"github.com/proximile/proxiport/server/api/users"
	"github.com/proximile/proxiport/server/auditlog"
	"github.com/proximile/proxiport/server/clients/clienttunnel"
	"github.com/proximile/proxiport/server/routes"
)

// SSHTerminalTicketResponse is the answer to a request for a terminal ticket.
// The web UI opens the tunnel's address with "/?ticket=<ticket>" appended.
type SSHTerminalTicketResponse struct {
	Ticket    string `json:"ticket"`
	ExpiresIn int    `json:"expires_in"`
}

// handlePostClientTunnelTerminal issues a single-use ticket that opens the
// browser terminal of a ssh tunnel for the signed-in user. The route sits
// behind the tunnels permission and the client access checks.
func (al *APIListener) handlePostClientTunnelTerminal(w http.ResponseWriter, req *http.Request) {
	vars := mux.Vars(req)
	clientID := vars[routes.ParamClientID]
	tunnelID := vars["tunnel_id"]

	cfg := &al.config.Server.InternalTunnelProxyConfig
	if !cfg.Enabled || cfg.GuacdAddress == "" || cfg.SSHTerminalTickets == nil {
		al.jsonErrorResponseWithTitle(w, http.StatusConflict, "The browser terminal needs the tunnel proxy and guacd to be configured.")
		return
	}

	client, err := al.clientService.GetActiveByID(clientID)
	if err != nil {
		al.jsonErrorResponse(w, http.StatusInternalServerError, err)
		return
	}
	if client == nil {
		al.jsonErrorResponseWithTitle(w, http.StatusNotFound, fmt.Sprintf("client with id %s not found", clientID))
		return
	}

	tunnel := al.clientService.FindTunnel(client, tunnelID)
	if tunnel == nil {
		al.jsonErrorResponseWithTitle(w, http.StatusNotFound, "tunnel not found")
		return
	}
	if tunnel.InternalTunnelProxy == nil || tunnel.Scheme == nil || *tunnel.Scheme != "ssh" {
		al.jsonErrorResponseWithTitle(w, http.StatusBadRequest, "The tunnel is not a ssh tunnel with the browser terminal (scheme ssh and http_proxy).")
		return
	}

	curUser, err := al.getUserModelForAuth(req.Context())
	if err != nil {
		al.jsonError(w, err)
		return
	}

	ticket, err := cfg.SSHTerminalTickets.Issue(curUser.Username, clientID, tunnel.ID)
	if err != nil {
		al.jsonErrorResponse(w, http.StatusServiceUnavailable, err)
		return
	}

	al.auditLog.Entry(auditlog.ApplicationClientTunnel, auditlog.ActionTerminalOpen).
		WithHTTPRequest(req).
		WithClientID(clientID).
		WithID(tunnel.ID).
		Save()

	w.Header().Set("Cache-Control", "no-store")
	al.writeJSONResponse(w, http.StatusOK, api.NewSuccessPayload(SSHTerminalTicketResponse{
		Ticket:    ticket,
		ExpiresIn: int(clienttunnel.SSHTerminalTicketTTL.Seconds()),
	}))
}

// AuthorizeSSHTerminal implements clienttunnel.SSHTerminalAuthority.
func (al *APIListener) AuthorizeSSHTerminal(ctx context.Context, username, clientID string) error {
	_, err := al.sshTerminalUser(ctx, username, clientID)
	return err
}

// ListSSHCredentials implements clienttunnel.SSHTerminalAuthority.
// It returns the vault entries with a key like "ssh:<username>" of the client
// and those not bound to a client, as far as the user may read them.
func (al *APIListener) ListSSHCredentials(ctx context.Context, username, clientID string) ([]clienttunnel.SSHCredentialRef, error) {
	user, err := al.sshCredentialsUser(ctx, username, clientID)
	if err != nil {
		return nil, err
	}

	keys, err := al.vaultManager.ListKeys(ctx)
	if err != nil {
		return nil, err
	}

	refs := []clienttunnel.SSHCredentialRef{}
	for _, key := range keys {
		if !isMemberOf(user, key.RequiredGroup) {
			continue
		}
		if ref, ok := sshCredentialRef(key.ID, key.ClientID, key.Key, clientID); ok {
			refs = append(refs, ref)
		}
	}
	sort.SliceStable(refs, func(i, j int) bool {
		if refs[i].Global != refs[j].Global {
			return !refs[i].Global
		}
		return refs[i].Username < refs[j].Username
	})

	return refs, nil
}

// GetSSHCredential implements clienttunnel.SSHTerminalAuthority.
func (al *APIListener) GetSSHCredential(ctx context.Context, username, clientID string, id int, remoteIP string) (*clienttunnel.SSHCredential, error) {
	user, err := al.sshCredentialsUser(ctx, username, clientID)
	if err != nil {
		return nil, err
	}

	value, found, err := al.vaultManager.GetOne(ctx, id, user)
	if err != nil {
		var apiErr errors2.APIError
		if errors.As(err, &apiErr) && apiErr.HTTPStatus == http.StatusForbidden {
			return nil, clienttunnel.ErrSSHCredentialsForbidden
		}
		return nil, err
	}
	if !found {
		return nil, clienttunnel.ErrSSHCredentialNotFound
	}

	ref, ok := sshCredentialRef(value.ID, value.ClientID, value.Key, clientID)
	if !ok {
		return nil, clienttunnel.ErrSSHCredentialNotFound
	}

	al.Infof("stored ssh credential %d used by user %q for client %q", ref.ID, user.Username, clientID)
	if entry := al.auditLog.Entry(auditlog.ApplicationVault, auditlog.ActionSSHCredentialUse); entry != nil {
		entry.Username = user.Username
		entry.RemoteIP = remoteIP
		entry.WithID(ref.ID).WithClientID(clientID).WithRequest(map[string]string{"key": value.Key}).Save()
	}

	return clienttunnel.NewSSHCredential(ref, value.Value), nil
}

// isMemberOf reports whether the user is a member of the group. An empty group has all users as members.
func isMemberOf(user *users.User, group string) bool {
	if group == "" {
		return true
	}
	for _, g := range user.GetGroups() {
		if g == group {
			return true
		}
	}
	return false
}

// sshCredentialRef returns the reference of a vault entry if it is a ssh credential usable for the client.
func sshCredentialRef(id int, entryClientID, key, clientID string) (clienttunnel.SSHCredentialRef, bool) {
	username, ok := clienttunnel.SSHUsernameFromVaultKey(key)
	if !ok || clientID == "" {
		return clienttunnel.SSHCredentialRef{}, false
	}
	if entryClientID != "" && entryClientID != clientID {
		return clienttunnel.SSHCredentialRef{}, false
	}
	return clienttunnel.SSHCredentialRef{ID: id, Username: username, Global: entryClientID == ""}, true
}

// sshTerminalUser returns the user, if the user still exists and may open tunnels to the client.
func (al *APIListener) sshTerminalUser(ctx context.Context, username, clientID string) (*users.User, error) {
	user, err := al.userService.GetByUsername(username)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, clienttunnel.ErrSSHTerminalForbidden
	}

	if al.userService.SupportsGroupPermissions() {
		if err := al.userService.CheckPermission(user, users.PermissionTunnels); err != nil {
			return nil, clienttunnel.ErrSSHTerminalForbidden
		}
	}

	clientGroups, err := al.clientGroupProvider.GetAll(ctx)
	if err != nil {
		return nil, err
	}
	if err := al.clientService.CheckClientAccess(clientID, user, clientGroups); err != nil {
		var apiErr errors2.APIError
		if errors.As(err, &apiErr) && (apiErr.HTTPStatus == http.StatusForbidden || apiErr.HTTPStatus == http.StatusNotFound) {
			return nil, clienttunnel.ErrSSHTerminalForbidden
		}
		return nil, err
	}

	return user, nil
}

// sshCredentialsUser returns the user, if the user may open tunnels to the client and read the vault.
func (al *APIListener) sshCredentialsUser(ctx context.Context, username, clientID string) (*users.User, error) {
	user, err := al.sshTerminalUser(ctx, username, clientID)
	if err != nil {
		if errors.Is(err, clienttunnel.ErrSSHTerminalForbidden) {
			return nil, clienttunnel.ErrSSHCredentialsForbidden
		}
		return nil, err
	}

	if al.userService.SupportsGroupPermissions() {
		if err := al.userService.CheckPermission(user, users.PermissionVault); err != nil {
			return nil, clienttunnel.ErrSSHCredentialsForbidden
		}
	}

	if al.vaultManager == nil || al.vaultManager.IsLocked() {
		return nil, clienttunnel.ErrSSHCredentialsVaultLocked
	}

	return user, nil
}

var _ clienttunnel.SSHTerminalAuthority = (*APIListener)(nil)
