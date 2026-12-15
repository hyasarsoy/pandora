package pairing

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const checksumsFile = "checksums.txt"

var (
	tagRegex       = regexp.MustCompile(`^v(\d{1,6})\.(\d{1,6})\.(\d{1,6})$`)
	assetNameRegex = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,200}$`)
)

// releaseSource tells the scripts where the agent is downloaded from. Its
// fields are inserted into the scripts by release_vars.sh and release_vars.ps1.
type releaseSource struct {
	DownloadBase    string
	Tag             string
	Repo            string
	Signer          string
	VerifySignature string
}

// releaseSource returns this server as the download source when it holds a
// release, and the GitHub releases of ReleaseRepo otherwise.
func (s *Service) releaseSource(baseURL string) releaseSource {
	src := releaseSource{
		Repo:   s.cfg.ReleaseRepo,
		Signer: releaseSigner(s.cfg.ReleaseRepo),
	}
	if tag, ok := s.servedTag(); ok {
		src.DownloadBase = baseURL + RoutePrefix + "/releases"
		src.Tag = tag
		src.VerifySignature = "0"
		return src
	}
	src.DownloadBase = "https://github.com/" + s.cfg.ReleaseRepo + "/releases/download"
	src.Tag = s.cfg.ReleaseTag
	src.VerifySignature = "1"
	return src
}

// releaseSigner is the identity in the certificate of a release signed by the
// release workflow of repo for a version tag.
func releaseSigner(repo string) string {
	return `^https://github\.com/` + regexp.QuoteMeta(repo) + `/\.github/workflows/release\.yml@refs/tags/v[0-9]+\.[0-9]+\.[0-9]+$`
}

// servedTag returns the release this server serves: release_tag when this
// server holds it, else the newest release in releases_dir.
func (s *Service) servedTag() (string, bool) {
	if s.cfg.ReleaseTag != "" {
		if s.hasRelease(s.cfg.ReleaseTag) {
			return s.cfg.ReleaseTag, true
		}
		return "", false
	}
	dirEntries, err := os.ReadDir(s.cfg.ReleasesDir)
	if err != nil {
		return "", false
	}
	best := ""
	for _, e := range dirEntries {
		name := e.Name()
		if !e.IsDir() || !tagRegex.MatchString(name) || !s.hasRelease(name) {
			continue
		}
		if best == "" || compareTags(name, best) > 0 {
			best = name
		}
	}
	return best, best != ""
}

func (s *Service) hasRelease(tag string) bool {
	fi, err := os.Stat(filepath.Join(s.cfg.ReleasesDir, tag, checksumsFile))
	return err == nil && fi.Mode().IsRegular()
}

// compareTags compares two tags that match tagRegex.
func compareTags(a, b string) int {
	ma, mb := tagRegex.FindStringSubmatch(a), tagRegex.FindStringSubmatch(b)
	for i := 1; i <= 3; i++ {
		na, _ := strconv.Atoi(ma[i])
		nb, _ := strconv.Atoi(mb[i])
		if na != nb {
			if na < nb {
				return -1
			}
			return 1
		}
	}
	return 0
}

// listedAssets returns the file names checksums.txt of a release lists.
func (s *Service) listedAssets(tag string) (map[string]bool, error) {
	f, _, err := s.openReleaseFile(tag, checksumsFile)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	assets := make(map[string]bool)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if assetNameRegex.MatchString(name) {
			assets[name] = true
		}
	}
	return assets, scanner.Err()
}

// serveReleaseFile serves a file of a release this server holds: its
// checksums.txt, the signature of it, or a file checksums.txt lists. Nothing
// else in releases_dir is reachable.
func (s *Service) serveReleaseFile(w http.ResponseWriter, r *http.Request, tag, name string) {
	if !tagRegex.MatchString(tag) || !assetNameRegex.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	switch name {
	case checksumsFile, checksumsFile + ".sig", checksumsFile + ".pem":
	default:
		assets, err := s.listedAssets(tag)
		if err != nil || !assets[name] {
			http.NotFound(w, r)
			return
		}
	}

	f, fi, err := s.openReleaseFile(tag, name)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.logf("pairing: cannot serve release file %s/%s: %v", tag, name, err)
		}
		http.NotFound(w, r)
		return
	}
	defer func() { _ = f.Close() }()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	http.ServeContent(w, r, name, fi.ModTime(), f)
}

// openReleaseFile opens a file of a release for reading if it is a regular
// file, not a link or a directory. The file is opened through an os.Root, so
// nothing outside releases_dir can be reached, whatever tag and name hold;
// both are also checked against tagRegex and assetNameRegex by the callers.
func (s *Service) openReleaseFile(tag, name string) (*os.File, os.FileInfo, error) {
	root, err := os.OpenRoot(s.cfg.ReleasesDir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()

	rel := filepath.Join(tag, name)
	lfi, err := root.Lstat(rel)
	if err != nil {
		return nil, nil, err
	}
	if !lfi.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", rel)
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil || !os.SameFile(lfi, fi) {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%s changed while it was opened", rel)
	}
	return f, fi, nil
}
