package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractFromTarGz_Success(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "asset.tar.gz")
	require.NoError(t, os.WriteFile(archivePath, buildTarGzArchive(t, "wanted-bin", []byte("tar content")), 0600))

	destPath := filepath.Join(t.TempDir(), "skell")
	require.NoError(t, extractFromTarGz(archivePath, "wanted-bin", destPath))

	data, err := os.ReadFile(destPath)
	require.NoError(t, err)
	assert.Equal(t, "tar content", string(data))
}

func TestExtractFromTarGz_BinaryMissing(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "asset.tar.gz")
	require.NoError(t, os.WriteFile(archivePath, buildTarGzArchive(t, "other", []byte("tar content")), 0600))

	err := extractFromTarGz(archivePath, "wanted-bin", filepath.Join(t.TempDir(), "skell"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found in archive")
}

func TestExtractFromTarGz_RejectsOversizedBinary(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "asset.tar.gz")
	require.NoError(t, os.WriteFile(archivePath, buildTarGzArchive(t, "wanted-bin", []byte("too large")), 0600))

	destPath := filepath.Join(t.TempDir(), "skell")
	err := extractFromTarGzLimit(archivePath, "wanted-bin", destPath, 3)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeds the 3 byte limit")
	assert.NoFileExists(t, destPath)
}

func TestExtractFromTarGz_InvalidArchive(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "asset.tar.gz")
	require.NoError(t, os.WriteFile(archivePath, []byte("not gzip"), 0600))

	err := extractFromTarGz(archivePath, "wanted-bin", filepath.Join(t.TempDir(), "skell"))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid gzip stream")
}

func TestExtractFromZip_Success(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "asset.zip")
	require.NoError(t, os.WriteFile(archivePath, buildZipArchive(t, "wanted-bin", []byte("zip content")), 0600))

	destPath := filepath.Join(t.TempDir(), "skell.exe")
	require.NoError(t, extractFromZip(archivePath, "wanted-bin", destPath))

	data, err := os.ReadFile(destPath)
	require.NoError(t, err)
	assert.Equal(t, "zip content", string(data))
}

func TestExtractFromZip_BinaryMissing(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "asset.zip")
	require.NoError(t, os.WriteFile(archivePath, buildZipArchive(t, "other", []byte("zip content")), 0600))

	err := extractFromZip(archivePath, "wanted-bin", filepath.Join(t.TempDir(), "skell.exe"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found in archive")
}

func TestExtractFromZip_RejectsOversizedBinary(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "asset.zip")
	require.NoError(t, os.WriteFile(archivePath, buildZipArchive(t, "wanted-bin", []byte("too large")), 0600))

	destPath := filepath.Join(t.TempDir(), "skell.exe")
	err := extractFromZipLimit(archivePath, "wanted-bin", destPath, 3)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeds the 3 byte limit")
	assert.NoFileExists(t, destPath)
}

func TestExtractFromZip_InvalidArchive(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "asset.zip")
	require.NoError(t, os.WriteFile(archivePath, []byte("not zip"), 0600))

	err := extractFromZip(archivePath, "wanted-bin", filepath.Join(t.TempDir(), "skell.exe"))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "cannot open zip")
}

func TestExtractSkellBinary_BareBinaryFallsBackToMove(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "asset.bin")
	require.NoError(t, os.WriteFile(archivePath, []byte("plain binary"), 0600))

	destPath := filepath.Join(t.TempDir(), "skell")
	require.NoError(t, extractSkellBinary(archivePath, "skell_linux_amd64", destPath))

	data, err := os.ReadFile(destPath)
	require.NoError(t, err)
	assert.Equal(t, "plain binary", string(data))
}

func TestMoveFile_Success(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src.bin")
	dst := filepath.Join(t.TempDir(), "dst.bin")
	require.NoError(t, os.WriteFile(src, []byte("moved"), 0600))

	require.NoError(t, moveFile(src, dst))
	_, err := os.Stat(src)
	assert.True(t, os.IsNotExist(err))
	data, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "moved", string(data))
}

func TestMoveFile_FallsBackWhenDestinationExists(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src.bin")
	dst := filepath.Join(t.TempDir(), "dst.bin")
	require.NoError(t, os.WriteFile(src, []byte("moved"), 0600))
	require.NoError(t, os.WriteFile(dst, []byte("old"), 0600))

	require.NoError(t, moveFile(src, dst))
	data, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "moved", string(data))
}

func TestMoveFile_SourceMissing(t *testing.T) {
	err := moveFile(filepath.Join(t.TempDir(), "missing.bin"), filepath.Join(t.TempDir(), "dst.bin"))
	assert.Error(t, err)
}

func TestCopyFileContents_Success(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src.bin")
	dst := filepath.Join(t.TempDir(), "dst.bin")
	require.NoError(t, os.WriteFile(src, []byte("copied"), 0600))

	require.NoError(t, copyFileContents(src, dst))
	data, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "copied", string(data))
}

func TestCopyFileContents_SourceMissing(t *testing.T) {
	err := copyFileContents(filepath.Join(t.TempDir(), "missing.bin"), filepath.Join(t.TempDir(), "dst.bin"))
	assert.Error(t, err)
}

func TestPlaceBinary_Success(t *testing.T) {
	src := filepath.Join(t.TempDir(), "new.bin")
	dst := filepath.Join(t.TempDir(), "current.bin")
	require.NoError(t, os.WriteFile(src, []byte("replacement"), 0600))

	require.NoError(t, placeBinary(src, dst))
	data, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "replacement", string(data))
}

func TestApplyToPath_BackupRenameFailure(t *testing.T) {
	dir := t.TempDir()
	currentExe := filepath.Join(dir, "skell.exe")
	newBin := filepath.Join(dir, "skell-new.exe")
	backupPath := currentExe + ".old"
	require.NoError(t, os.WriteFile(currentExe, []byte("old"), 0755))
	require.NoError(t, os.WriteFile(newBin, []byte("new"), 0755))
	require.NoError(t, os.MkdirAll(backupPath, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(backupPath, "blocker"), []byte("x"), 0600))

	err := ApplyToPath(currentExe, newBin)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot back up current executable")

	data, readErr := os.ReadFile(currentExe)
	require.NoError(t, readErr)
	assert.Equal(t, "old", string(data))
}

func TestPlaceBinary_FallsBackWhenDestinationExists(t *testing.T) {
	src := filepath.Join(t.TempDir(), "new.bin")
	dst := filepath.Join(t.TempDir(), "current.bin")
	require.NoError(t, os.WriteFile(src, []byte("replacement"), 0600))
	require.NoError(t, os.WriteFile(dst, []byte("old"), 0600))

	require.NoError(t, placeBinary(src, dst))
	data, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "replacement", string(data))
}

func TestExtractSkellBinary_DispatchesZip(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "asset.zip")
	require.NoError(t, os.WriteFile(archivePath, buildZipArchive(t, binaryNameInArchive(), []byte("zip dispatch")), 0600))
	destPath := filepath.Join(t.TempDir(), "skell.exe")

	require.NoError(t, extractSkellBinary(archivePath, "asset.zip", destPath))
	data, err := os.ReadFile(destPath)
	require.NoError(t, err)
	assert.Equal(t, "zip dispatch", string(data))
}

func TestExtractSkellBinary_DispatchesTarGz(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "asset.tar.gz")
	require.NoError(t, os.WriteFile(archivePath, buildTarGzArchive(t, binaryNameInArchive(), []byte("tar dispatch")), 0600))
	destPath := filepath.Join(t.TempDir(), "skell")

	require.NoError(t, extractSkellBinary(archivePath, "asset.tar.gz", destPath))
	data, err := os.ReadFile(destPath)
	require.NoError(t, err)
	assert.Equal(t, "tar dispatch", string(data))
}

func buildTarGzArchive(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: int64(len(content))}))
	_, err := tw.Write(content)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

func buildZipArchive(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	require.NoError(t, err)
	_, err = w.Write(content)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

// TestCreateSecure_RefusesPreplantedSymlink: TempPath-derived paths are
// predictable from public release info, so createSecure must never follow a
// symlink an attacker planted at that exact path ahead of time — it should
// remove the symlink itself and create a fresh regular file, never write
// through to whatever the symlink pointed at.
func TestCreateSecure_RefusesPreplantedSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation is not reliable on windows without elevated privileges")
	}
	secretDir := t.TempDir()
	secret := filepath.Join(secretDir, "secret.txt")
	require.NoError(t, os.WriteFile(secret, []byte("do not touch"), 0600))

	linkPath := filepath.Join(t.TempDir(), "skell_update_asset")
	require.NoError(t, os.Symlink(secret, linkPath))

	f, err := createSecure(linkPath, 0600)
	require.NoError(t, err)
	_, err = f.WriteString("downloaded content")
	require.NoError(t, err)
	require.NoError(t, f.Close())

	// The symlink must have been replaced by a regular file...
	info, err := os.Lstat(linkPath)
	require.NoError(t, err)
	assert.Zero(t, info.Mode()&os.ModeSymlink, "linkPath must now be a regular file, not a symlink")

	// ...and the file it used to point at must be untouched.
	data, err := os.ReadFile(secret)
	require.NoError(t, err)
	assert.Equal(t, "do not touch", string(data))
}

func TestCreateSecure_FailsOverExistingDirectory(t *testing.T) {
	dirPath := filepath.Join(t.TempDir(), "adir")
	require.NoError(t, os.Mkdir(dirPath, 0755))

	_, err := createSecure(dirPath, 0600)
	assert.Error(t, err)

	// The directory must not have been removed.
	info, statErr := os.Stat(dirPath)
	require.NoError(t, statErr)
	assert.True(t, info.IsDir())
}

func TestCreateSecure_ReplacesStaleRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stale.bin")
	require.NoError(t, os.WriteFile(path, []byte("old"), 0600))

	f, err := createSecure(path, 0600)
	require.NoError(t, err)
	_, err = f.WriteString("new")
	require.NoError(t, err)
	require.NoError(t, f.Close())

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "new", string(data))
}

func TestIsNewer_PrereleaseSupersededByRelease(t *testing.T) {
	if !IsNewer("v1.0.0-beta", "v1.0.0") {
		t.Error("final release should be newer than its pre-release")
	}
	if IsNewer("v1.0.0", "v1.0.0-beta") {
		t.Error("pre-release must not be newer than the final release")
	}
}

func TestIsNewer_FollowsSemverPrereleaseOrdering(t *testing.T) {
	for _, tc := range []struct {
		current string
		latest  string
		want    bool
	}{
		{"1.0.0-alpha", "1.0.0-alpha.1", true},
		{"1.0.0-alpha.1", "1.0.0-alpha.beta", true},
		{"1.0.0-beta.11", "1.0.0-rc.1", true},
		{"1.0.0-rc.1", "1.0.0-beta.11", false},
		{"1.0.0-99999999999999999999", "1.0.0-100000000000000000000", true},
		{"1.0.0+build.1", "1.0.0+build.2", false},
		{"1.0.0", "1.0.01", false},
	} {
		assert.Equal(t, tc.want, IsNewer(tc.current, tc.latest), "%s -> %s", tc.current, tc.latest)
	}
}
