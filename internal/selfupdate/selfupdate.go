// Package selfupdate checks for a newer skell release on GitHub and replaces
// the running executable in-place.
package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ChecksumsAssetName is the release asset (produced by goreleaser) that lists
// the SHA-256 of every other asset.
const ChecksumsAssetName = "checksums.txt"

const defaultAPIBase = "https://api.github.com"

// httpTimeout caps a single HTTP request to the GitHub API or asset download.
const httpTimeout = 30 * time.Second

// maxArchiveBytes caps the size of a downloaded release archive.
const maxArchiveBytes = 300 << 20

// maxExtractedBinaryBytes caps a single binary extracted from a release archive.
const maxExtractedBinaryBytes int64 = 200 << 20

// Release contains the fields we need from a GitHub release response.
type Release struct {
	TagName string  `json:"tag_name"`
	Assets  []Asset `json:"assets"`
}

// Asset is a single downloadable file attached to a GitHub release.
type Asset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size,omitempty"`
}

// Updater checks for new versions and downloads the appropriate binary.
type Updater struct {
	Owner      string
	Repo       string
	APIBaseURL string
	HTTPClient *http.Client
}

// New returns an Updater targeting the given GitHub owner/repo.
func New(owner, repo string) *Updater {
	return &Updater{
		Owner:      owner,
		Repo:       repo,
		APIBaseURL: defaultAPIBase,
		HTTPClient: &http.Client{Timeout: httpTimeout},
	}
}

// LatestRelease queries the GitHub Releases API and returns the latest release.
func (u *Updater) LatestRelease() (*Release, error) {
	url := fmt.Sprintf("%s/repos/%s/%s/releases/latest", u.APIBaseURL, u.Owner, u.Repo)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("selfupdate: failed to build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "skell-cli")

	resp, err := u.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("selfupdate: GitHub API request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("selfupdate: GitHub API returned HTTP %d", resp.StatusCode)
	}

	var rel Release
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, fmt.Errorf("selfupdate: failed to parse release JSON: %w", err)
	}
	return &rel, nil
}

// ExpectedAssetName returns the release asset filename for the given release
// tag on the running OS/arch. The leading "v" of version is stripped to match
// goreleaser output (skell_cli_<ver>_<os>_<arch>.tar.gz, .zip on Windows).
func ExpectedAssetName(version string) string {
	v := strings.TrimPrefix(version, "v")
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("skell_cli_%s_windows_%s.zip", v, runtime.GOARCH)
	}
	return fmt.Sprintf("skell_cli_%s_%s_%s.tar.gz", v, runtime.GOOS, runtime.GOARCH)
}

// legacyAssetName is the name releases used before the command-line archives
// were called skell_cli_… (skell_<ver>_<os>_<arch>.tar.gz).
func legacyAssetName(version string) string {
	v := strings.TrimPrefix(version, "v")
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("skell_%s_windows_%s.zip", v, runtime.GOARCH)
	}
	return fmt.Sprintf("skell_%s_%s_%s.tar.gz", v, runtime.GOOS, runtime.GOARCH)
}

// binaryNameInArchive returns the file name of the skell binary inside a
// release archive.
func binaryNameInArchive() string {
	if runtime.GOOS == "windows" {
		return "skell.exe"
	}
	return "skell"
}

// FindAsset returns the release asset matching the current platform, or nil
// if none is found.
func FindAsset(rel *Release) *Asset {
	// The current name wins; the old one keeps older releases updatable.
	for _, want := range []string{ExpectedAssetName(rel.TagName), legacyAssetName(rel.TagName)} {
		for i := range rel.Assets {
			if rel.Assets[i].Name == want {
				return &rel.Assets[i]
			}
		}
	}
	return nil
}

// IsNewer returns true when latest represents a higher semantic version than
// current. Both strings may carry an optional leading "v". An invalid current
// development version is older than any valid release, while an invalid latest
// value is never considered newer.
func IsNewer(current, latest string) bool {
	cur, currentOK := parseSemver(current)
	lat, latestOK := parseSemver(latest)
	if !latestOK {
		return false
	}
	if !currentOK {
		return true
	}
	return compareSemver(lat, cur) > 0
}

type semanticVersion struct {
	major      string
	minor      string
	patch      string
	prerelease []string
}

func parseSemver(v string) (semanticVersion, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if v == "" {
		return semanticVersion{}, false
	}
	versionParts := strings.SplitN(v, "+", 2)
	withoutBuild := versionParts[0]
	if len(versionParts) == 2 {
		build := strings.Split(versionParts[1], ".")
		for _, id := range build {
			if !validSemverIdentifier(id, false) {
				return semanticVersion{}, false
			}
		}
	}
	parts := strings.SplitN(withoutBuild, "-", 2)
	core := strings.Split(parts[0], ".")
	if len(core) != 3 {
		return semanticVersion{}, false
	}
	for i := range core {
		if !validSemverIdentifier(core[i], true) {
			return semanticVersion{}, false
		}
		if !isNumericIdentifier(core[i]) {
			return semanticVersion{}, false
		}
	}
	parsed := semanticVersion{major: core[0], minor: core[1], patch: core[2]}
	if len(parts) == 2 {
		parsed.prerelease = strings.Split(parts[1], ".")
		if len(parsed.prerelease) == 0 {
			return semanticVersion{}, false
		}
		for _, id := range parsed.prerelease {
			if !validSemverIdentifier(id, true) {
				return semanticVersion{}, false
			}
		}
	}
	return parsed, true
}

func validSemverIdentifier(id string, enforceNumericLeadingZero bool) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		if r >= '0' && r <= '9' {
			continue
		}
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r != '-' {
			return false
		}
	}
	return !enforceNumericLeadingZero || !isNumericIdentifier(id) || len(id) == 1 || id[0] != '0'
}

func isNumericIdentifier(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func compareNumericIdentifiers(a, b string) int {
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return strings.Compare(a, b)
}

func compareSemver(a, b semanticVersion) int {
	for _, pair := range [][2]string{{a.major, b.major}, {a.minor, b.minor}, {a.patch, b.patch}} {
		if cmp := compareNumericIdentifiers(pair[0], pair[1]); cmp != 0 {
			return cmp
		}
	}
	if len(a.prerelease) == 0 && len(b.prerelease) == 0 {
		return 0
	}
	if len(a.prerelease) == 0 {
		return 1
	}
	if len(b.prerelease) == 0 {
		return -1
	}
	for i := 0; i < len(a.prerelease) && i < len(b.prerelease); i++ {
		ai, bi := a.prerelease[i], b.prerelease[i]
		if ai == bi {
			continue
		}
		an, bn := isNumericIdentifier(ai), isNumericIdentifier(bi)
		switch {
		case an && bn:
			return compareNumericIdentifiers(ai, bi)
		case an && !bn:
			return -1
		case !an && bn:
			return 1
		case ai < bi:
			return -1
		default:
			return 1
		}
	}
	if len(a.prerelease) < len(b.prerelease) {
		return -1
	}
	if len(a.prerelease) > len(b.prerelease) {
		return 1
	}
	return 0
}

// Download fetches the release archive at the given URL, extracts the skell
// binary from it, and writes the binary to destPath. The archive is removed
// after extraction. No integrity check is performed; prefer DownloadVerified.
func (u *Updater) Download(asset *Asset, destPath string) error {
	return u.download(asset, destPath, "")
}

// DownloadVerified is like Download but first resolves the expected SHA-256 of
// the asset from the release's checksums.txt and verifies the downloaded
// archive against it before extraction. If the release publishes no
// checksums.txt asset the download is rejected (fail-closed) so a tampered or
// truncated artifact can never silently replace the running binary.
func (u *Updater) DownloadVerified(rel *Release, asset *Asset, destPath string) error {
	expected, found, err := u.ChecksumFor(rel, asset.Name)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("selfupdate: no checksum published for %q — refusing to apply an unverifiable update", asset.Name)
	}
	return u.download(asset, destPath, expected)
}

// download fetches asset, optionally verifies it against expectedHex (a hex
// SHA-256), and extracts the skell binary to destPath.
func (u *Updater) download(asset *Asset, destPath, expectedHex string) error {
	req, err := http.NewRequestWithContext(
		context.Background(), http.MethodGet, asset.BrowserDownloadURL, nil,
	)
	if err != nil {
		return fmt.Errorf("selfupdate: failed to build download request: %w", err)
	}

	resp, err := u.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("selfupdate: download failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("selfupdate: download returned HTTP %d", resp.StatusCode)
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
		return fmt.Errorf("selfupdate: cannot prepare destination dir: %w", err)
	}

	archivePath := destPath + ".archive"
	archive, err := createSecure(archivePath, 0600)
	if err != nil {
		return fmt.Errorf("selfupdate: cannot create temp file: %w", err)
	}
	n, err := io.Copy(archive, io.LimitReader(resp.Body, maxArchiveBytes+1))
	if err == nil && n > maxArchiveBytes {
		err = fmt.Errorf("archive exceeds %d bytes", maxArchiveBytes)
	}
	if err != nil {
		_ = archive.Close()
		_ = os.Remove(archivePath)
		return fmt.Errorf("selfupdate: write failed: %w", err)
	}
	if err := archive.Close(); err != nil {
		_ = os.Remove(archivePath)
		return fmt.Errorf("selfupdate: close failed: %w", err)
	}
	defer func() { _ = os.Remove(archivePath) }()

	if expectedHex != "" {
		if err := verifyFileSHA256(archivePath, expectedHex); err != nil {
			return err
		}
	}

	if err := extractSkellBinary(archivePath, asset.Name, destPath); err != nil {
		_ = os.Remove(destPath)
		return err
	}
	return nil
}

// ChecksumFor downloads the release's checksums.txt asset and returns the
// expected hex SHA-256 for assetName. found is false when the release has no
// checksums asset at all.
func (u *Updater) ChecksumFor(rel *Release, assetName string) (hexsum string, found bool, err error) {
	var checksumsURL string
	for i := range rel.Assets {
		if rel.Assets[i].Name == ChecksumsAssetName {
			checksumsURL = rel.Assets[i].BrowserDownloadURL
			break
		}
	}
	if checksumsURL == "" {
		return "", false, nil
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, checksumsURL, nil)
	if err != nil {
		return "", false, fmt.Errorf("selfupdate: failed to build checksums request: %w", err)
	}
	resp, err := u.HTTPClient.Do(req)
	if err != nil {
		return "", false, fmt.Errorf("selfupdate: checksums download failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("selfupdate: checksums download returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", false, fmt.Errorf("selfupdate: reading checksums failed: %w", err)
	}

	sum := parseChecksums(string(data))[assetName]
	if sum == "" {
		return "", false, nil
	}
	return sum, true, nil
}

// parseChecksums parses goreleaser's "<sha256>  <filename>" lines into a
// filename → hex-hash map. A leading "*" on the filename (binary mode) is
// stripped.
func parseChecksums(content string) map[string]string {
	out := map[string]string{}
	for line := range strings.SplitSeq(content, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) != 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		out[name] = strings.ToLower(fields[0])
	}
	return out
}

// verifyFileSHA256 returns an error unless the file at path hashes to expectedHex.
func verifyFileSHA256(path, expectedHex string) error {
	f, err := os.Open(path) //nolint:gosec
	if err != nil {
		return fmt.Errorf("selfupdate: cannot open file for checksum: %w", err)
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("selfupdate: checksum read failed: %w", err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, expectedHex) {
		return fmt.Errorf("selfupdate: checksum mismatch — expected %s, got %s (download corrupted or tampered)", expectedHex, got)
	}
	return nil
}

// extractSkellBinary unpacks the skell binary out of a release archive.
// Supports .tar.gz and .zip; bare-binary fallback is used for any other name.
func extractSkellBinary(archivePath, assetName, destPath string) error {
	binName := binaryNameInArchive()
	switch {
	case strings.HasSuffix(assetName, ".tar.gz") || strings.HasSuffix(assetName, ".tgz"):
		return extractFromTarGz(archivePath, binName, destPath)
	case strings.HasSuffix(assetName, ".zip"):
		return extractFromZip(archivePath, binName, destPath)
	default:
		return moveFile(archivePath, destPath)
	}
}

func extractFromTarGz(archivePath, binName, destPath string) error {
	return extractFromTarGzLimit(archivePath, binName, destPath, maxExtractedBinaryBytes)
}

func extractFromTarGzLimit(archivePath, binName, destPath string, limit int64) error {
	f, err := os.Open(archivePath) //nolint:gosec
	if err != nil {
		return fmt.Errorf("selfupdate: cannot open archive: %w", err)
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("selfupdate: invalid gzip stream: %w", err)
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("selfupdate: tar read failed: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if filepath.Base(hdr.Name) != binName {
			continue
		}
		if hdr.Size > limit {
			return fmt.Errorf("selfupdate: extracted binary exceeds the %d byte limit", limit)
		}
		out, err := createSecure(destPath, 0755)
		if err != nil {
			return fmt.Errorf("selfupdate: cannot create binary file: %w", err)
		}
		n, copyErr := io.Copy(out, io.LimitReader(tr, limit+1))
		if copyErr != nil || n > limit {
			_ = out.Close()
			_ = os.Remove(destPath)
			if copyErr != nil {
				return fmt.Errorf("selfupdate: tar extract failed: %w", copyErr)
			}
			return fmt.Errorf("selfupdate: extracted binary exceeds the %d byte limit", limit)
		}
		return out.Close()
	}
	return fmt.Errorf("selfupdate: %q not found in archive", binName)
}

func extractFromZip(archivePath, binName, destPath string) error {
	return extractFromZipLimit(archivePath, binName, destPath, maxExtractedBinaryBytes)
}

func extractFromZipLimit(archivePath, binName, destPath string, limit int64) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("selfupdate: cannot open zip: %w", err)
	}
	defer func() { _ = zr.Close() }()

	for _, zf := range zr.File {
		if filepath.Base(zf.Name) != binName {
			continue
		}
		if zf.UncompressedSize64 > uint64(limit) {
			return fmt.Errorf("selfupdate: extracted binary exceeds the %d byte limit", limit)
		}
		rc, err := zf.Open()
		if err != nil {
			return fmt.Errorf("selfupdate: cannot open zip entry: %w", err)
		}
		out, err := createSecure(destPath, 0755)
		if err != nil {
			_ = rc.Close()
			return fmt.Errorf("selfupdate: cannot create binary file: %w", err)
		}
		n, copyErr := io.Copy(out, io.LimitReader(rc, limit+1))
		if copyErr != nil || n > limit {
			_ = rc.Close()
			_ = out.Close()
			_ = os.Remove(destPath)
			if copyErr != nil {
				return fmt.Errorf("selfupdate: zip extract failed: %w", copyErr)
			}
			return fmt.Errorf("selfupdate: extracted binary exceeds the %d byte limit", limit)
		}
		_ = rc.Close()
		return out.Close()
	}
	return fmt.Errorf("selfupdate: %q not found in archive", binName)
}

// moveFile relocates src to dst, falling back to a copy across filesystems.
func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src) //nolint:gosec
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := createSecure(dst, 0755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = os.Remove(src)
	return nil
}

// Apply replaces the currently running executable with the file at newBinaryPath.
func Apply(newBinaryPath string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("selfupdate: cannot locate current executable: %w", err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return fmt.Errorf("selfupdate: cannot resolve symlink: %w", err)
	}
	return ApplyToPath(exe, newBinaryPath)
}

// ApplyToPath replaces currentExe with newBinaryPath atomically: backup the
// current exe, place the new one (falling back to copy across filesystems),
// and restore the backup on any failure. Exported for tests.
func ApplyToPath(currentExe, newBinaryPath string) error {
	if _, err := os.Stat(newBinaryPath); err != nil {
		return fmt.Errorf("selfupdate: new binary not found: %w", err)
	}
	if _, err := os.Stat(currentExe); err != nil {
		return fmt.Errorf("selfupdate: current executable not found: %w", err)
	}

	backupPath := currentExe + ".old"
	_ = os.Remove(backupPath)

	if err := os.Rename(currentExe, backupPath); err != nil {
		return fmt.Errorf("selfupdate: cannot back up current executable: %w", err)
	}

	if err := placeBinary(newBinaryPath, currentExe); err != nil {
		_ = os.Rename(backupPath, currentExe)
		return fmt.Errorf("selfupdate: cannot place new binary at %s: %w", currentExe, err)
	}

	if err := os.Chmod(currentExe, 0755); err != nil { //nolint:gosec
		// The new binary is already in place but isn't executable — restore
		// the previous working binary rather than leaving the install
		// half-updated and broken.
		_ = os.Remove(currentExe)
		_ = os.Rename(backupPath, currentExe)
		return fmt.Errorf("selfupdate: cannot set executable permissions on new binary; restored previous version: %w", err)
	}

	// Windows can't unlink a running binary, so keep the .old backup there.
	if runtime.GOOS != "windows" {
		_ = os.Remove(backupPath)
	}
	return nil
}

// placeBinary moves src to dst, falling back to copy+remove when os.Rename
// fails with EXDEV (cross-filesystem rename, e.g. /tmp → /usr/local/bin).
func placeBinary(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := copyFileContents(src, dst); err != nil {
		return err
	}
	_ = os.Remove(src)
	return nil
}

// copyFileContents copies src to dst with an fsync before close.
func copyFileContents(src, dst string) error {
	in, err := os.Open(src) //nolint:gosec
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755) //nolint:gosec
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// TempPath returns a suitable temporary file path for the downloaded binary.
// The path is predictable (derived from the public release asset name) by
// design, so it must always be opened via createSecure, never os.Create.
func TempPath(assetName string) string {
	return filepath.Join(os.TempDir(), "skell_update_"+assetName)
}

// createSecure opens path for writing without following a pre-existing
// symlink left at that location. TempPath (and paths derived from it, like
// the ".archive" download and the extracted binary) is predictable — an
// attacker on a shared multi-user machine could pre-plant a symlink there
// pointing at a file the victim can write. os.Create/os.OpenFile with
// O_TRUNC alone would follow that symlink and let the download silently
// overwrite an arbitrary target with attacker-influenced content.
//
// os.Lstat + os.Remove never follow a symlink (Lstat reports the link itself,
// and Remove unlinks it rather than its target), so removing whatever
// non-directory entry sits at path first and then creating with O_EXCL
// closes the window: if the path is repopulated in the gap between the two
// calls, O_CREATE|O_EXCL fails closed instead of writing through a
// newly-planted symlink. A directory already at path is left alone so the
// subsequent create still fails the way opening a directory for writing
// always would.
func createSecure(path string, mode os.FileMode) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil && !info.IsDir() {
		_ = os.Remove(path)
	}
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode) //nolint:gosec
}
