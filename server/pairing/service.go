package pairing

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/gorilla/mux"

	chshare "github.com/proximile/proxiport/share"
)

const (
	// RoutePrefix is where the scripts and releases are served, outside of the
	// API: the machines that fetch them have nothing but a pairing code.
	RoutePrefix = "/pairing"

	maxFieldLength = 1024
)

// BanList counts failed attempts per IP address. The ban list of the API
// fits: a wrong pairing code counts like a failed login.
type BanList interface {
	AddBadAttempt(visitorKey string)
	IsBanned(visitorKey string) bool
}

// Service is the built-in pairing service.
type Service struct {
	cfg     Config
	store   *store
	limiter *limiter
	bans    BanList
	logf    func(format string, args ...any)
	now     func() time.Time
}

// New returns the pairing service. bans may be nil.
func New(cfg Config, bans BanList, logf func(format string, args ...any)) *Service {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Service{
		cfg:     cfg,
		store:   newStore(),
		limiter: newLimiter(2, 30),
		bans:    bans,
		logf:    logf,
		now:     time.Now,
	}
}

// Response is the answer to a deposit. It has the same shape as the answer of
// the ProxiPort pairing service, which the user interface expects.
type Response struct {
	PairingCode string    `json:"pairing_code"`
	Expires     time.Time `json:"expires"`
	Installers  struct {
		Linux   string `json:"linux"`
		Windows string `json:"windows"`
	} `json:"installers"`
}

// Create stores d under a new pairing code and returns the commands that
// install the agent with it. The caller must have checked that the
// credentials, the connect URL and the fingerprint are valid for this server.
func (s *Service) Create(d Deposit) (*Response, error) {
	if err := validateDeposit(d); err != nil {
		return nil, err
	}
	code, expires, err := s.store.add(d, s.cfg.CodeTTL)
	if err != nil {
		return nil, err
	}
	installerURL := d.BaseURL + RoutePrefix + "/" + code
	resp := &Response{PairingCode: code, Expires: expires.UTC()}
	// The same two-line form the ProxiPort pairing service returns: the user
	// interface adds installer switches to the second line and a proxy to the
	// first. A wrong code is answered with a shell comment, so running what
	// curl saved does nothing.
	resp.Installers.Linux = fmt.Sprintf("curl %s > proxiport-installer.sh\nsudo sh proxiport-installer.sh", installerURL)
	resp.Installers.Windows = fmt.Sprintf(`[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
$url="%s"
Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile "proxiport-installer.ps1"
powershell -ExecutionPolicy Bypass -File .\proxiport-installer.ps1`, installerURL)
	return resp, nil
}

func validateDeposit(d Deposit) error {
	for name, v := range map[string]string{
		"connect_url": d.ConnectURL,
		"fingerprint": d.Fingerprint,
		"client_id":   d.ClientID,
		"password":    d.Password,
		"base_url":    d.BaseURL,
	} {
		if v == "" {
			return fmt.Errorf("%s is required", name)
		}
		if len(v) > maxFieldLength || hasControl(v) {
			return fmt.Errorf("%s is not valid", name)
		}
	}
	if _, err := NormalizeBaseURL(d.BaseURL); err != nil {
		return err
	}
	return nil
}

// hasControl reports whether s holds a control character. A line break would
// end the assignment in the script it is inserted into.
func hasControl(s string) bool {
	return strings.IndexFunc(s, unicode.IsControl) >= 0
}

// NormalizeBaseURL checks that raw is an http or https URL of a host, with
// nothing but an optional port after it, and returns it without a trailing
// slash.
func NormalizeBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil {
		return "", fmt.Errorf("invalid base URL %q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("invalid base URL %q: the scheme must be http or https", raw)
	}
	if u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", fmt.Errorf("invalid base URL %q: it must hold a host and optionally a port only", raw)
	}
	if !validHost(u.Host) {
		return "", fmt.Errorf("invalid base URL %q: invalid host", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

func validHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	if net.ParseIP(host) != nil {
		return true
	}
	if host == "" || len(host) > 253 {
		return false
	}
	for _, r := range host {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '.' {
			return false
		}
	}
	return true
}

// BaseURLFromRequest returns the address the client used to reach this server.
func BaseURLFromRequest(r *http.Request) (string, error) {
	scheme := "http"
	if chshare.IsHTTPS(r) {
		scheme = "https"
	}
	return NormalizeBaseURL(scheme + "://" + r.Host)
}

// RegisterRoutes adds the routes for the machines being paired. They need no
// login: a pairing code is the only secret, and the other routes hand out
// nothing that is secret.
func (s *Service) RegisterRoutes(r *mux.Router, baseURL string) {
	sub := r.PathPrefix(RoutePrefix).Subrouter()
	sub.Use(s.guard)
	sub.HandleFunc("/update", s.scriptHandler(baseURL, "proxiport-update", renderUpdateFor)).Methods(http.MethodGet)
	sub.HandleFunc("/uninstall", s.scriptHandler(baseURL, "proxiport-uninstaller", renderUninstallFor)).Methods(http.MethodGet)
	sub.HandleFunc("/releases/{tag}/{file}", func(w http.ResponseWriter, r *http.Request) {
		vars := mux.Vars(r)
		s.serveReleaseFile(w, r, vars["tag"], vars["file"])
	}).Methods(http.MethodGet, http.MethodHead)
	sub.HandleFunc(fmt.Sprintf("/{code:[0-9a-zA-Z]{%d}}", CodeLength), s.handleInstaller).Methods(http.MethodGet)
}

// guard rejects banned and too frequent callers, and keeps any cache from
// storing what the pairing routes answer.
func (s *Service) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Vary", "User-Agent")
		ip := chshare.RemoteIP(r)
		if s.bans != nil && s.bans.IsBanned(ip) {
			http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
			return
		}
		if !s.limiter.allow(ip) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Service) handleInstaller(w http.ResponseWriter, r *http.Request) {
	code := mux.Vars(r)["code"]
	ip := chshare.RemoteIP(r)
	d, ok := s.store.pop(code)
	if !ok {
		if s.bans != nil {
			s.bans.AddBadAttempt(ip)
		}
		s.logf("pairing: unknown or expired pairing code requested from %s", ip)
		http.Error(w, "# No pairing found for this code. Pairing codes can be used once and expire after a few minutes.", http.StatusNotFound)
		return
	}
	clientOS := clientOSOf(r)
	body, err := renderInstaller(clientOS, d, s.releaseSource(d.BaseURL))
	if err != nil {
		s.logf("pairing: rendering the installer failed: %v", err)
		http.Error(w, "# The installer could not be created.", http.StatusInternalServerError)
		return
	}
	s.logf("pairing: installer for client %q handed out to %s", d.ClientID, ip)
	writeScript(w, clientOS, "proxiport-installer", body)
}

type renderFunc func(s *Service, clientOS, baseURL string) ([]byte, error)

func renderUpdateFor(s *Service, clientOS, baseURL string) ([]byte, error) {
	return renderUpdate(clientOS, s.releaseSource(baseURL))
}

func renderUninstallFor(_ *Service, clientOS, _ string) ([]byte, error) {
	return renderUninstall(clientOS)
}

func (s *Service) scriptHandler(baseURL, name string, render renderFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		base := baseURL
		if base == "" {
			var err error
			if base, err = BaseURLFromRequest(r); err != nil {
				http.Error(w, "# Invalid host.", http.StatusBadRequest)
				return
			}
		}
		clientOS := clientOSOf(r)
		body, err := render(s, clientOS, base)
		if err != nil {
			s.logf("pairing: rendering a script failed: %v", err)
			http.Error(w, "# The script could not be created.", http.StatusInternalServerError)
			return
		}
		writeScript(w, clientOS, name, body)
	}
}

func clientOSOf(r *http.Request) string {
	if strings.Contains(r.UserAgent(), "PowerShell") {
		return osWindows
	}
	return osLinux
}

func writeScript(w http.ResponseWriter, clientOS, name string, body []byte) {
	ext := ".sh"
	if clientOS == osWindows {
		ext = ".ps1"
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name+ext))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(body)
}
