package chserver

import (
	"net/http"

	"github.com/proximile/proxiport/server/api"
	"github.com/proximile/proxiport/server/pairing"
	chshare "github.com/proximile/proxiport/share"
)

func (al *APIListener) handleGetStatus(w http.ResponseWriter, req *http.Request) {
	countActive := al.clientService.CountActive()

	countDisconnected, err := al.clientService.CountDisconnected()
	if err != nil {
		al.jsonErrorResponse(w, http.StatusInternalServerError, err)
		return
	}

	var twoFADelivery string
	if al.twoFASrv.MsgSrv != nil {
		twoFADelivery = al.twoFASrv.MsgSrv.DeliveryMethod()
	} else if al.config.API.TotPEnabled {
		twoFADelivery = "totp_authenticator_app"
	}

	response := api.NewSuccessPayload(map[string]interface{}{
		"version":                   chshare.BuildVersion,
		"clients_connected":         countActive,
		"clients_disconnected":      countDisconnected,
		"fingerprint":               al.fingerprint,
		"fingerprint_sha256":        al.fingerprintSHA256,
		"connect_url":               al.config.Server.URL,
		"pairing_url":               al.pairingURL(req),
		"clients_auth_source":       al.clientAuthProvider.Source(),
		"clients_auth_mode":         al.getClientsAuthMode(),
		"users_auth_source":         al.userService.GetProviderType(),
		"group_permissions_enabled": al.userService.SupportsGroupPermissions(),
		"two_fa_enabled":            al.config.API.IsTwoFAOn() || al.config.API.TotPEnabled,
		"two_fa_delivery_method":    twoFADelivery,
		"auditlog":                  al.auditLog.Status(),
		"auth_header":               al.config.API.AuthHeader != "",
		"tunnel_host":               al.config.Server.InternalTunnelProxyConfig.Host,
		"tunnel_proxy_enabled":      al.config.Server.InternalTunnelProxyConfig.Enabled,
		"ssh_terminal_enabled":      al.config.Server.InternalTunnelProxyConfig.Enabled && al.config.Server.InternalTunnelProxyConfig.GuacdAddress != "",
		"caddy_integration_enabled": al.config.Caddy.Enabled,
		"excluded_ports":            al.config.Server.ExcludedPortsRaw,
		"used_ports":                al.config.Server.UsedPortsRaw,
		"monitoring_enabled":        al.config.Monitoring.Enabled,
		"password_min_length":       al.config.API.PasswordMinLength,
	})

	al.writeJSONResponse(w, http.StatusOK, response)
}

// pairingURL is where machines fetch their installer: the built-in pairing
// service, or the external one of server.pairing_url. Empty when there is none.
func (al *APIListener) pairingURL(req *http.Request) string {
	if al.pairingService == nil {
		return al.config.Server.PairingURL
	}
	baseURL, err := pairing.NormalizeBaseURL(al.config.API.BaseURL)
	if err != nil {
		if baseURL, err = pairing.BaseURLFromRequest(req); err != nil {
			return ""
		}
	}
	return baseURL + pairing.RoutePrefix
}
