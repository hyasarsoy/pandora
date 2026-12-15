package pairing

import (
	"bytes"
	"embed"
	"fmt"
	"strings"
	"text/template"
)

//go:embed templates
var templates embed.FS

const (
	osLinux   = "linux"
	osWindows = "windows"
)

// script assembles a script from embedded files and rendered templates. The
// whole script is built before anything is sent, so a failure never hands a
// truncated script to a shell.
type script struct {
	buf bytes.Buffer
	err error
}

// raw appends a file unchanged.
func (s *script) raw(name string) {
	if s.err != nil {
		return
	}
	b, err := templates.ReadFile(name)
	if err != nil {
		s.err = err
		return
	}
	s.buf.Write(b)
	s.buf.WriteByte('\n')
}

// file appends a file between comments that name it.
func (s *script) file(name string) {
	if s.err != nil {
		return
	}
	b, err := templates.ReadFile(name)
	if err != nil {
		s.err = err
		return
	}
	fmt.Fprintf(&s.buf, "\n# BEGINNING of %s %s|\n\n", name, strings.Repeat("-", max(0, 102-len(name))))
	s.buf.Write(b)
	fmt.Fprintf(&s.buf, "\n# END of %s %s|\n\n", name, strings.Repeat("-", max(0, 108-len(name))))
}

// render appends a template rendered with data. data must already be escaped
// for the language of the script.
func (s *script) render(name string, data any) {
	if s.err != nil {
		return
	}
	tpl, err := template.ParseFS(templates, name)
	if err != nil {
		s.err = err
		return
	}
	fmt.Fprintf(&s.buf, "## BEGINNING of rendered template %s\n", name)
	// #nosec G708 -- the template is embedded in the binary and every value is
	// validated and escaped for the script language before it gets here.
	if err := tpl.Execute(&s.buf, data); err != nil {
		s.err = err
		return
	}
	fmt.Fprintf(&s.buf, "\n## END of rendered template %s\n\n", name)
}

func (s *script) bytes() ([]byte, error) {
	return s.buf.Bytes(), s.err
}

type installerVars struct {
	Fingerprint string
	ConnectUrl  string //nolint:revive // the name is used by the templates
	ClientId    string //nolint:revive // the name is used by the templates
	Password    string
}

func renderInstaller(clientOS string, d Deposit, src releaseSource) ([]byte, error) {
	vars := installerVars{
		Fingerprint: d.Fingerprint,
		ConnectUrl:  d.ConnectURL,
		ClientId:    d.ClientID,
		Password:    d.Password,
	}
	s := &script{}
	switch clientOS {
	case osWindows:
		s.raw("templates/windows/installer_init.ps1")
		s.file("templates/header.txt")
		s.render("templates/windows/vars.ps1", escapeVars(vars, escapePowerShell))
		s.render("templates/windows/release_vars.ps1", escapeRelease(src, escapePowerShell))
		s.file("templates/windows/functions.ps1")
		s.file("templates/windows/install.ps1")
	default:
		s.raw("templates/linux/init.sh")
		s.file("templates/header.txt")
		s.render("templates/linux/installer_vars.sh", escapeVars(vars, escapeShell))
		s.render("templates/linux/release_vars.sh", escapeRelease(src, escapeShell))
		s.file("templates/linux/vars.sh")
		s.file("templates/linux/functions.sh")
		s.file("templates/linux/install.sh")
	}
	return s.bytes()
}

func renderUpdate(clientOS string, src releaseSource) ([]byte, error) {
	s := &script{}
	switch clientOS {
	case osWindows:
		s.raw("templates/windows/update_init.ps1")
		s.file("templates/header.txt")
		s.render("templates/windows/release_vars.ps1", escapeRelease(src, escapePowerShell))
		s.file("templates/windows/functions.ps1")
		s.file("templates/windows/update.ps1")
	default:
		s.raw("templates/linux/init.sh")
		s.file("templates/header.txt")
		s.render("templates/linux/release_vars.sh", escapeRelease(src, escapeShell))
		s.file("templates/linux/vars.sh")
		s.file("templates/linux/functions.sh")
		s.file("templates/linux/update.sh")
	}
	return s.bytes()
}

func renderUninstall(clientOS string) ([]byte, error) {
	s := &script{}
	switch clientOS {
	case osWindows:
		s.file("templates/header.txt")
		s.file("templates/windows/uninstall.ps1")
	default:
		s.raw("templates/linux/init.sh")
		s.file("templates/header.txt")
		s.file("templates/linux/vars.sh")
		s.file("templates/linux/functions.sh")
		s.file("templates/linux/uninstall.sh")
	}
	return s.bytes()
}

func escapeVars(v installerVars, escape func(string) string) installerVars {
	return installerVars{
		Fingerprint: escape(v.Fingerprint),
		ConnectUrl:  escape(v.ConnectUrl),
		ClientId:    escape(v.ClientId),
		Password:    escape(v.Password),
	}
}

// escapeRelease escapes the values that end up in double quotes. Signer is put
// in single quotes and must not contain one; it is built from a repository
// name that is validated against repoRegex.
func escapeRelease(src releaseSource, escape func(string) string) releaseSource {
	return releaseSource{
		DownloadBase:    escape(src.DownloadBase),
		Tag:             escape(src.Tag),
		Repo:            escape(src.Repo),
		Signer:          strings.ReplaceAll(src.Signer, "'", ""),
		VerifySignature: escape(src.VerifySignature),
	}
}

// escapeShell escapes a value for a double-quoted string of a POSIX shell,
// where backslash, backtick, double quote and dollar keep their meaning.
// Values are also free of control characters (see hasControl), so no line
// break can end the assignment.
func escapeShell(in string) string {
	return strings.NewReplacer(`\`, `\\`, "`", "\\`", `"`, `\"`, `$`, `\$`).Replace(in)
}

// escapePowerShell escapes a value for a double-quoted string of PowerShell,
// whose escape character is the backtick. PowerShell also takes the typographic
// double quotes as quotes, so they are escaped too.
func escapePowerShell(in string) string {
	return strings.NewReplacer("`", "``", `"`, "`\"", "$", "`$",
		"“", "`“", "”", "`”", "„", "`„").Replace(in)
}
