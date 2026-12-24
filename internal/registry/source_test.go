package registry

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

func writeSkill(t *testing.T, root, rel, body string) {
	t.Helper()
	dir := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	content := "---\nname: " + filepath.Base(dir) + "\ndescription: test\n---\n" + body + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644))
}

// newUpstream creates a git repo with two commits of skills/demo and returns
// the repo path plus both commit SHAs.
func newUpstream(t *testing.T) (string, string, string) {
	t.Helper()
	up := t.TempDir()
	gitRun(t, up, "init", "-q")
	gitRun(t, up, "config", "user.email", "t@t")
	gitRun(t, up, "config", "user.name", "t")
	gitRun(t, up, "config", "core.autocrlf", "false")
	writeSkill(t, up, "skills/demo", "v1")
	gitRun(t, up, "add", ".")
	gitRun(t, up, "commit", "-qm", "v1")
	c1 := gitRun(t, up, "rev-parse", "HEAD")
	writeSkill(t, up, "skills/demo", "v2")
	gitRun(t, up, "commit", "-qam", "v2")
	c2 := gitRun(t, up, "rev-parse", "HEAD")
	return up, c1, c2
}

// remoteReg returns a registry whose URL looks remote but whose cache was
// pre-populated by cloning the local upstream (so no network is used).
func remoteReg(t *testing.T, up string, shallow bool) (*Adapter, Registry) {
	t.Helper()
	cache := t.TempDir()
	args := []string{"clone", "-q"}
	if shallow {
		args = append(args, "--depth=1")
	}
	args = append(args, "file://"+filepath.ToSlash(up), filepath.Join(cache, "demo-reg"))
	gitRun(t, cache, args...)
	// Make the clone look like it came from the registry's URL (as a real one
	// would), while still resolving that URL to the local upstream.
	const fake = "https://example.invalid/demo-reg.git"
	dir := filepath.Join(cache, "demo-reg")
	gitRun(t, dir, "remote", "set-url", "origin", fake)
	gitRun(t, dir, "config", "url.file://"+filepath.ToSlash(up)+".insteadOf", fake)
	return NewAdapter(cache), Registry{Alias: "demo-reg", URL: fake}
}

func TestSource_ReportsRelPathAndCommit(t *testing.T) {
	up, _, c2 := newUpstream(t)
	a, reg := remoteReg(t, up, false)
	src, err := a.Source(reg, "demo")
	require.NoError(t, err)
	assert.Equal(t, "skills/demo", src.RelPath)
	assert.Equal(t, c2, src.Commit)
}

func TestCopySkillAt_InstallsOlderCommit(t *testing.T) {
	up, c1, _ := newUpstream(t)
	for _, shallow := range []bool{false, true} {
		a, reg := remoteReg(t, up, shallow)
		dest := filepath.Join(t.TempDir(), "skills", "demo")
		require.NoError(t, a.CopySkillAt(reg, "demo", c1, "skills/demo", dest), "shallow=%v", shallow)
		data, err := os.ReadFile(filepath.Join(dest, "SKILL.md"))
		require.NoError(t, err)
		assert.Contains(t, string(data), "v1", "shallow=%v", shallow)
	}
}

func TestCopySkillAt_RejectsBadInput(t *testing.T) {
	up, _, _ := newUpstream(t)
	a, reg := remoteReg(t, up, false)
	dest := filepath.Join(t.TempDir(), "demo")
	assert.Error(t, a.CopySkillAt(reg, "demo", "--upload-pack=evil", "", dest))
	assert.Error(t, a.CopySkillAt(reg, "demo", "0123456789abcdef0123456789abcdef01234567", "../escape", dest))
}

func TestWriteArchiveFileLimitRejectsOversizedContent(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, root.Close()) })

	err = writeArchiveFileLimit(root, "large.txt", strings.NewReader("123456"), 0o644, 5)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeds the 5 byte limit")
}

func TestStageAndSwapRestoresExistingInstallWhenReplacementFails(t *testing.T) {
	parent := t.TempDir()
	dest := filepath.Join(parent, "demo")
	require.NoError(t, os.MkdirAll(dest, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dest, "SKILL.md"), []byte("old"), 0o644))

	renameCalls := 0
	rename := func(oldPath, newPath string) error {
		renameCalls++
		if renameCalls == 2 {
			return assert.AnError
		}
		return os.Rename(oldPath, newPath)
	}
	err := stageAndSwapUsing(dest, func(stage string) error {
		require.NoError(t, os.MkdirAll(stage, 0o755))
		return os.WriteFile(filepath.Join(stage, "SKILL.md"), []byte("new"), 0o644)
	}, rename)
	require.Error(t, err)
	data, readErr := os.ReadFile(filepath.Join(dest, "SKILL.md"))
	require.NoError(t, readErr)
	assert.Equal(t, "old", string(data))
	assert.Equal(t, 3, renameCalls)
}

func TestStageAndSwapPreservesBackupWhenRestoreAlsoFails(t *testing.T) {
	parent := t.TempDir()
	dest := filepath.Join(parent, "demo")
	require.NoError(t, os.MkdirAll(dest, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dest, "SKILL.md"), []byte("old"), 0o644))

	renameCalls := 0
	rename := func(oldPath, newPath string) error {
		renameCalls++
		if renameCalls > 1 {
			return assert.AnError
		}
		return os.Rename(oldPath, newPath)
	}
	err := stageAndSwapUsing(dest, func(stage string) error {
		require.NoError(t, os.MkdirAll(stage, 0o755))
		return os.WriteFile(filepath.Join(stage, "SKILL.md"), []byte("new"), 0o644)
	}, rename)
	require.Error(t, err)

	stagingDirs, globErr := filepath.Glob(filepath.Join(parent, ".skell-copy-*"))
	require.NoError(t, globErr)
	require.Len(t, stagingDirs, 1)
	data, readErr := os.ReadFile(filepath.Join(stagingDirs[0], "previous", "SKILL.md"))
	require.NoError(t, readErr)
	assert.Equal(t, "old", string(data))
}

func TestDiffDirs(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(a, "SKILL.md"), []byte("one\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(b, "SKILL.md"), []byte("two\n"), 0o644))
	out, err := DiffDirs(a, b, false)
	require.NoError(t, err)
	assert.Contains(t, out, "-one")
	assert.Contains(t, out, "+two")

	same, err := DiffDirs(a, a, false)
	require.NoError(t, err)
	assert.Empty(t, same)
}

// A cache folder is keyed by alias, so a clone of a different repository that
// once used the alias must be replaced rather than served as the new source.
func TestSource_ReplacesCacheClonedFromAnotherRepo(t *testing.T) {
	other := t.TempDir()
	gitRun(t, other, "init", "-q")
	gitRun(t, other, "config", "user.email", "t@t")
	gitRun(t, other, "config", "user.name", "t")
	writeSkill(t, other, "skills/wordpress-only", "x")
	gitRun(t, other, "add", ".")
	gitRun(t, other, "commit", "-qm", "other")

	up, _, c2 := newUpstream(t)
	cache := t.TempDir()
	gitRun(t, cache, "clone", "-q", "file://"+filepath.ToSlash(other), filepath.Join(cache, "demo-reg"))
	a := NewAdapter(cache)

	// "file://" URLs count as local folders, so give the registry a remote-looking
	// URL and let git resolve it to the upstream, as it would over the network.
	const fake = "https://example.invalid/demo-reg.git"
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url.file://"+filepath.ToSlash(up)+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", fake)
	reg := Registry{Alias: "demo-reg", URL: fake}

	assert.True(t, a.cacheStale(reg), "a clone of another repository is stale")
	src, err := a.Source(reg, "demo")
	require.NoError(t, err)
	assert.Equal(t, c2, src.Commit)
	assert.False(t, a.cacheStale(reg), "the replacement clone matches the registry")
	_, err = os.Stat(filepath.Join(cache, "demo-reg", "skills", "wordpress-only"))
	assert.True(t, os.IsNotExist(err), "files from the other repository are gone")
}

// repoWithEntries commits the given entries (mode 100644 for files, 120000 for
// symbolic links, whose content is the link target) without needing the file
// system to support links, and returns the repo and the commit.
func repoWithEntries(t *testing.T, entries map[string][2]string) (string, string) {
	t.Helper()
	repo := t.TempDir()
	gitRun(t, repo, "init", "-q")
	gitRun(t, repo, "config", "user.email", "t@example.com")
	gitRun(t, repo, "config", "user.name", "t")
	blobs := t.TempDir()
	for path, e := range entries {
		mode, content := e[0], e[1]
		blob := filepath.Join(blobs, strings.ReplaceAll(path, "/", "_"))
		require.NoError(t, os.WriteFile(blob, []byte(content), 0o600))
		sha := gitRun(t, repo, "hash-object", "-w", blob)
		gitRun(t, repo, "update-index", "--add", "--cacheinfo", mode+","+sha+","+path)
	}
	gitRun(t, repo, "commit", "-q", "-m", "entries")
	return repo, gitRun(t, repo, "rev-parse", "HEAD")
}

func TestExtractCommitTree_RejectsASymlinkChainThatLeavesTheSkill(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need extra rights on Windows")
	}
	// a/l1 points at the skill folder itself, so "a/l1/.." is the folder
	// above it. Read as text it looks like "a", which stays inside.
	repo, commit := repoWithEntries(t, map[string][2]string{
		"skills/s/SKILL.md": {"100644", "---\nname: s\ndescription: x\n---\n"},
		"skills/s/a/l1":     {"120000", ".."},
		"skills/s/l2":       {"120000", "a/l1/.."},
	})
	dest := filepath.Join(t.TempDir(), "out")
	err := extractCommitTree(repo, commit, "skills/s", dest)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "escapes the skill directory")
	assert.NoFileExists(t, filepath.Join(filepath.Dir(dest), "l2"))
}

func TestExtractCommitTree_KeepsHarmlessLinksAndRejectsAbsoluteOnes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need extra rights on Windows")
	}
	repo, commit := repoWithEntries(t, map[string][2]string{
		"skills/s/SKILL.md": {"100644", "---\nname: s\ndescription: x\n---\n"},
		"skills/s/current":  {"120000", "SKILL.md"},
	})
	dest := filepath.Join(t.TempDir(), "out")
	require.NoError(t, extractCommitTree(repo, commit, "skills/s", dest))
	target, err := os.Readlink(filepath.Join(dest, "current"))
	require.NoError(t, err)
	assert.Equal(t, "SKILL.md", target)

	repo, commit = repoWithEntries(t, map[string][2]string{
		"skills/s/SKILL.md": {"100644", "x"},
		"skills/s/passwd":   {"120000", "/etc/passwd"},
	})
	err = extractCommitTree(repo, commit, "skills/s", filepath.Join(t.TempDir(), "out"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "absolute path")
}

func TestResolvesInside(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need extra rights on Windows")
	}
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "a"), 0o755))
	require.NoError(t, os.Symlink("..", filepath.Join(root, "a", "up"))) // a/up -> root

	assert.True(t, resolvesInside(root, root, "a"))
	assert.True(t, resolvesInside(root, filepath.Join(root, "a"), "../a/./x"))
	assert.True(t, resolvesInside(root, filepath.Join(root, "a"), "up/a"))
	assert.False(t, resolvesInside(root, root, "a/up/.."), "a/up is the root, so .. leaves it")
	assert.False(t, resolvesInside(root, root, ".."))
	assert.False(t, resolvesInside(filepath.Join(root, "missing"), root, "a"))
}
