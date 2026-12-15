package chserver

import (
	"net/http"
	"strings"

	"github.com/proximile/proxiport/server/pairing"
	chshare "github.com/proximile/proxiport/share"
)

// allowedNetworksMiddleware answers 403 to every request to the API and the
// web UI that does not come from api.allowed_networks, before any login is
// tried. The scripts and releases of the built-in pairing service stay
// reachable from everywhere, as the machines being paired fetch them; a
// pairing code protects the installer.
//
// Agents connect to the separate client listener (server.address) and are not
// affected. Behind a reverse proxy, set api.trusted_proxies, or every request
// has the address of the proxy.
func (al *APIListener) allowedNetworksMiddleware(next http.Handler) http.Handler {
	networks := al.config.API.AllowedNetworksParsed
	if len(networks) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if al.pairingService != nil && isPairingScriptRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		ip := chshare.RemoteIP(r)
		if !chshare.NetworksContain(networks, ip) {
			al.Debugf("request to %s from %s rejected: not in api.allowed_networks", r.URL.Path, ip)
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isPairingScriptRequest reports whether r fetches something from the routes
// of the pairing service for machines being paired.
func isPairingScriptRequest(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, pairing.RoutePrefix+"/")
	return ok && rest != "" && !strings.Contains(rest, "..")
}
