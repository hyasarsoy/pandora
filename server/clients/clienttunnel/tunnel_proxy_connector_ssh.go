package clienttunnel

import (
	_ "embed" //to embed html templates
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"

	"github.com/gorilla/mux"
	"github.com/wwt/guac"

	chshare "github.com/proximile/proxiport/share"
)

const (
	queryParTicket     = "ticket"
	queryParSession    = "session"
	queryParCredential = "credential"
	queryParPrivateKey = "private-key"
	queryParPassphrase = "passphrase"
	queryParFontSize   = "font-size"

	sshDefaultWidth    = 1024
	sshDefaultHeight   = 768
	sshDefaultFontSize = 12
	sshMaxFormBytes    = 64 * 1024
)

//go:embed guac/ssh-index.html
var sshIndexHTML string

//go:embed guac/ssh-start-tunnel.html
var sshStartTunnelHTML string

//go:embed guac/guacamole-common.min.js
var guacamoleCommonJS []byte

type sshSession struct {
	username string
}

// TunnelProxyConnectorSSH brings a ssh tunnel as a terminal into the browser via guacd (Guacamole server).
//
// The terminal is opened from the web UI only: the API gives a signed-in user,
// who may open tunnels to the client, a single-use ticket for this tunnel, and
// the web UI opens the terminal page with it. The page gets a session, which
// it sends back as a form field with each further request. Every request
// checks again that the user may still use the client, and the websocket is
// opened with a single-use token that only the connection form hands out.
type TunnelProxyConnectorSSH struct {
	tunnelProxy         *InternalTunnelProxy
	guacWebsocketServer *guac.WebsocketServer
	sessions            *expiringStore[sshSession]
	tokens              *expiringStore[*sshToken]
}

func NewTunnelConnectorSSH(tp *InternalTunnelProxy) *TunnelProxyConnectorSSH {
	tpc := &TunnelProxyConnectorSSH{
		tunnelProxy: tp,
		sessions:    newExpiringStore[sshSession](sshSessionIdleTTL, sshSessionMaxTTL),
		tokens:      newExpiringStore[*sshToken](sshTokenTTL, sshTokenTTL),
	}
	tpc.guacWebsocketServer = guac.NewWebsocketServer(tpc.connectToGuacamole)

	return tpc
}

// InitRouter called when tunnel proxy is started
func (tc *TunnelProxyConnectorSSH) InitRouter(router *mux.Router) *mux.Router {
	router.Use(tc.tunnelProxy.noCache)
	router.Use(sshSecurityHeaders)
	router.Use(tc.handleFormValues)

	router.Handle("/websocket-tunnel", tc.sameOriginOnly(tc.guacWebsocketServer))
	router.HandleFunc("/js/guacamole-common.min.js", serveGuacamoleCommonJS)

	router.HandleFunc("/", tc.serveIndex).Methods(http.MethodGet, http.MethodPost)
	router.HandleFunc("/createToken", tc.serveTunnelStarter).Methods(http.MethodPost)

	return router
}

// sshSecurityHeaders keeps the pages of the terminal out of frames, their URLs
// out of the referrers sent to other sites, and their scripts to those of the
// tunnel proxy itself. The referrer policy is same-origin, not no-referrer:
// with no-referrer, browsers send "Origin: null" with the forms of the page,
// which sameOrigin then rightly refuses.
func sshSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'")
		next.ServeHTTP(w, r)
	})
}

func serveGuacamoleCommonJS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(guacamoleCommonJS)
}

// authorize returns the session of the request and checks that its user may
// still open a terminal on the client. It writes the answer on failure.
func (tc *TunnelProxyConnectorSSH) authorize(w http.ResponseWriter, r *http.Request) (string, sshSession, bool) {
	tp := tc.tunnelProxy
	if tp.Config.GuacdAddress == "" {
		tp.sendHTML(w, http.StatusBadRequest, "No guacd configured.")
		return "", sshSession{}, false
	}
	authority := tp.Config.SSHTerminal
	tickets := tp.Config.SSHTerminalTickets
	if authority == nil || tickets == nil {
		tp.sendHTML(w, http.StatusServiceUnavailable, "The ssh terminal is not available.")
		return "", sshSession{}, false
	}
	if r.Method != http.MethodGet && !sameOrigin(r) {
		tp.Logger.Infof("TunnelProxyConnectorSSH: rejected request from another origin %q", r.Header.Get("Origin"))
		tp.sendHTML(w, http.StatusForbidden, "This form can be sent from this page only.")
		return "", sshSession{}, false
	}

	var sessionID string
	var session sshSession
	if ticket := r.Form.Get(queryParTicket); ticket != "" && r.Method == http.MethodGet {
		username, ok := tickets.Redeem(ticket, tp.ClientID, tp.Tunnel.ID)
		if !ok {
			tp.Logger.Infof("TunnelProxyConnectorSSH: rejected unknown or expired ticket from %s", chshare.RemoteIP(r))
			tp.sendHTML(w, http.StatusUnauthorized, "This link has expired or was used already. Open the terminal again from the web interface.")
			return "", sshSession{}, false
		}
		session = sshSession{username: username}
		id, err := tc.sessions.add(session)
		if err != nil {
			tp.sendHTML(w, http.StatusServiceUnavailable, err.Error())
			return "", sshSession{}, false
		}
		sessionID = id
		tp.Logger.Infof("TunnelProxyConnectorSSH: terminal opened by user %q from %s", username, chshare.RemoteIP(r))
	} else {
		var ok bool
		sessionID = r.PostForm.Get(queryParSession)
		session, ok = tc.sessions.get(sessionID)
		if !ok {
			tp.sendHTML(w, http.StatusUnauthorized, "Open the terminal from the web interface.")
			return "", sshSession{}, false
		}
	}

	err := authority.AuthorizeSSHTerminal(r.Context(), session.username, tp.ClientID)
	switch {
	case err == nil:
		return sessionID, session, true
	case errors.Is(err, ErrSSHTerminalForbidden):
		tc.sessions.take(sessionID)
		tp.sendHTML(w, http.StatusForbidden, "Your user is not allowed to open a terminal on this client.")
	default:
		tp.Logger.Errorf("TunnelProxyConnectorSSH: cannot authorize user %q: %v", session.username, err)
		tp.sendHTML(w, http.StatusInternalServerError, "The permissions of your user could not be checked.")
	}
	return "", sshSession{}, false
}

func (tc *TunnelProxyConnectorSSH) serveIndex(w http.ResponseWriter, r *http.Request) {
	sessionID, session, ok := tc.authorize(w, r)
	if !ok {
		return
	}
	tc.renderIndex(w, r, sessionID, session, r.PostForm.Get(queryParGuacError))
}

func (tc *TunnelProxyConnectorSSH) renderIndex(w http.ResponseWriter, r *http.Request, sessionID string, session sshSession, errorMessage string) {
	credentials, credentialsHint := tc.listCredentials(r, session)

	templateData := map[string]interface{}{
		queryParSession:   sessionID,
		queryParUsername:  r.Form.Get(queryParUsername),
		queryParTitle:     r.Form.Get(queryParTitle),
		queryParFontSize:  r.Form.Get(queryParFontSize),
		"errorMessage":    errorMessage,
		"isError":         errorMessage != "",
		"credentials":     credentials,
		"hasCredentials":  len(credentials) > 0,
		"credentialsHint": credentialsHint,
	}

	tc.tunnelProxy.serveTemplate(w, r, sshIndexHTML, templateData)
}

// listCredentials returns the stored credentials the user can use and a hint if there are none.
func (tc *TunnelProxyConnectorSSH) listCredentials(r *http.Request, session sshSession) ([]SSHCredentialRef, string) {
	credentials, err := tc.tunnelProxy.Config.SSHTerminal.ListSSHCredentials(r.Context(), session.username, tc.tunnelProxy.ClientID)
	switch {
	case err == nil && len(credentials) == 0:
		return nil, "No stored credentials for this client. Add a vault entry with the key ssh:<username> to store one."
	case err == nil:
		return credentials, ""
	case errors.Is(err, ErrSSHCredentialsForbidden):
		return nil, "Your user is not allowed to use stored credentials."
	case errors.Is(err, ErrSSHCredentialsVaultLocked):
		return nil, "The vault is locked. Unlock it to use stored credentials."
	default:
		tc.tunnelProxy.Logger.Errorf("TunnelProxyConnectorSSH: cannot list stored credentials: %v", err)
		return nil, "Stored credentials are not available."
	}
}

func (tc *TunnelProxyConnectorSSH) serveTunnelStarter(w http.ResponseWriter, r *http.Request) {
	sessionID, session, ok := tc.authorize(w, r)
	if !ok {
		return
	}

	token := &sshToken{
		username:   r.PostForm.Get(queryParUsername),
		password:   r.PostForm.Get(queryParPassword),
		privateKey: r.PostForm.Get(queryParPrivateKey),
		passphrase: r.PostForm.Get(queryParPassphrase),
		width:      r.PostForm.Get(queryParWidth),
		height:     r.PostForm.Get(queryParHeight),
		fontSize:   r.PostForm.Get(queryParFontSize),
	}
	if token.privateKey != "" {
		token.privateKey = normalizePrivateKey(token.privateKey)
	}

	if credentialID := r.PostForm.Get(queryParCredential); credentialID != "" {
		credential, errMsg := tc.loadCredential(r, session, credentialID)
		if errMsg != "" {
			tc.renderIndex(w, r, sessionID, session, errMsg)
			return
		}
		token.username = credential.Username
		token.password = credential.Password
		token.privateKey = credential.PrivateKey
		token.passphrase = ""
	}

	if token.username == "" {
		tc.renderIndex(w, r, sessionID, session, "A username is required.")
		return
	}

	id, err := tc.tokens.add(token)
	if err != nil {
		tc.renderIndex(w, r, sessionID, session, err.Error())
		return
	}

	templateData := map[string]interface{}{
		"token":          id,
		queryParSession:  sessionID,
		queryParUsername: token.username,
		queryParTitle:    r.PostForm.Get(queryParTitle),
		queryParFontSize: token.fontSize,
	}

	tc.tunnelProxy.serveTemplate(w, r, sshStartTunnelHTML, templateData)
}

// loadCredential reads a stored credential. It returns a message for the user on failure.
func (tc *TunnelProxyConnectorSSH) loadCredential(r *http.Request, session sshSession, credentialID string) (*SSHCredential, string) {
	id, err := strconv.Atoi(credentialID)
	if err != nil || id <= 0 {
		return nil, "Invalid stored credential."
	}

	credential, err := tc.tunnelProxy.Config.SSHTerminal.GetSSHCredential(r.Context(), session.username, tc.tunnelProxy.ClientID, id, chshare.RemoteIP(r))
	switch {
	case err == nil && credential != nil:
		return credential, ""
	case errors.Is(err, ErrSSHCredentialsForbidden):
		return nil, "Your user is not allowed to use this stored credential."
	case errors.Is(err, ErrSSHCredentialsVaultLocked):
		return nil, "The vault is locked. Unlock it to use stored credentials."
	case err == nil, errors.Is(err, ErrSSHCredentialNotFound):
		return nil, "The stored credential does not exist for this client."
	default:
		tc.tunnelProxy.Logger.Errorf("TunnelProxyConnectorSSH: cannot read stored credential %d: %v", id, err)
		return nil, "The stored credential could not be read."
	}
}

// sameOrigin reports whether a request was sent by a page of the tunnel proxy itself.
// Browsers send the Origin header with every POST request.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return u.Host == r.Host
}

// sameOriginOnly refuses requests that pages of other origins sent. The
// websocket library accepts any origin.
func (tc *TunnelProxyConnectorSSH) sameOriginOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !sameOrigin(r) {
			tc.tunnelProxy.Logger.Infof("TunnelProxyConnectorSSH: rejected websocket from another origin %q", r.Header.Get("Origin"))
			tc.tunnelProxy.sendHTML(w, http.StatusForbidden, "Another origin cannot open this terminal.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// connectToGuacamole creates the tunnel to the remote machine (via guacd)
func (tc *TunnelProxyConnectorSSH) connectToGuacamole(r *http.Request) (guac.Tunnel, error) {
	tc.tunnelProxy.Logger.Infof("TunnelProxyConnectorSSH: connect to tunnel: %s", tc.tunnelProxy.TunnelAddr())

	token, ok := tc.tokens.take(r.Form.Get(queryParToken))
	if !ok {
		tc.tunnelProxy.Logger.Infof("TunnelProxyConnectorSSH: unknown or expired token")
		return nil, errors.New("unknown or expired token")
	}

	config := newSSHGuacConfig(tc.tunnelProxy.TunnelHost, tc.tunnelProxy.TunnelPort, token)

	addr, err := net.ResolveTCPAddr("tcp", tc.tunnelProxy.Config.GuacdAddress)
	if err != nil {
		tc.tunnelProxy.Logger.Errorf("error while resolving guacd address:%v", err)
		return nil, err
	}

	conn, err := net.DialTCP("tcp", nil, addr)
	if err != nil {
		tc.tunnelProxy.Logger.Errorf("error while connecting to guacd:%v", err)
		return nil, err
	}

	stream := guac.NewStream(conn, guac.SocketTimeout)

	// the configuration holds secrets, so it is not logged
	err = stream.Handshake(config)
	if err != nil {
		_ = conn.Close()
		tc.tunnelProxy.Logger.Errorf("Handshaking with guacd failed with %v", err)
		return nil, err
	}

	return guac.NewSimpleTunnel(stream), nil
}

func newSSHGuacConfig(host, port string, token *sshToken) *guac.Config {
	config := guac.NewGuacamoleConfiguration()

	config.Protocol = "ssh"
	config.Parameters["hostname"] = host
	config.Parameters["port"] = port
	config.Parameters[queryParUsername] = token.username
	if token.privateKey != "" {
		config.Parameters[queryParPrivateKey] = token.privateKey
		if token.passphrase != "" {
			config.Parameters[queryParPassphrase] = token.passphrase
		}
	} else {
		config.Parameters[queryParPassword] = token.password
	}
	config.Parameters[queryParFontSize] = strconv.Itoa(intInRange(token.fontSize, 6, 48, sshDefaultFontSize))
	config.Parameters["scrollback"] = "5000"
	config.Parameters["terminal-type"] = "xterm-256color"

	config.OptimalScreenWidth = intInRange(token.width, 200, 8192, sshDefaultWidth)
	config.OptimalScreenHeight = intInRange(token.height, 100, 8192, sshDefaultHeight)
	config.OptimalResolution = 96

	return config
}

func intInRange(value string, minValue, maxValue, fallback int) int {
	n, err := strconv.Atoi(value)
	if err != nil || n < minValue || n > maxValue {
		return fallback
	}
	return n
}

// handleFormValues middleware to handle parsing form values
func (tc *TunnelProxyConnectorSSH) handleFormValues(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, sshMaxFormBytes)
		err := r.ParseForm()
		if err != nil {
			tc.tunnelProxy.Logger.Errorf("Error parsing form values: %v", err)
			tc.tunnelProxy.sendHTML(w, http.StatusBadRequest, "Cannot parse form values")
			return
		}
		next.ServeHTTP(w, r)
	})
}
