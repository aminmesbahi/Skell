package skell

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/aminmesbahi/skell/internal/lockfile"
	"github.com/aminmesbahi/skell/internal/manifest"
	"github.com/aminmesbahi/skell/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApplyCmd_ReviewsSkillsTheBaselineAdds(t *testing.T) {
	src := t.TempDir()
	dir := filepath.Join(src, "skills", "demo")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "scripts"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"),
		[]byte("---\nname: demo\ndescription: demo skill. Use when testing.\n---\nv1\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "scripts", "run.sh"), []byte("echo hi\n"), 0o755))

	baseline := filepath.Join(t.TempDir(), "baseline.toml")
	require.NoError(t, os.WriteFile(baseline, []byte(fmt.Sprintf(
		"target = \"claude\"\n[registries]\nsrc = %q\n[skills.demo]\nregistry = \"src\"\n", filepath.ToSlash(src))), 0o644))

	repo := t.TempDir()
	_, err := executeCmd(t, "init", "--repo", repo, "--target", "claude", "--yes")
	require.NoError(t, err)

	// Without a terminal a skill that ships scripts is refused, and nothing changes.
	out, err := executeCmd(t, "apply", baseline, "--repo", repo)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--yes")
	assert.Contains(t, out, "scripts/run.sh")
	m, merr := manifest.Read(manifest.LocalPath(repo))
	require.NoError(t, merr)
	assert.Empty(t, m.Skills)
	assert.Empty(t, m.Registries)
	assert.NoDirExists(t, filepath.Join(repo, ".claude", "skills", "demo"))

	// --yes approves it.
	_, err = executeCmd(t, "apply", baseline, "--repo", repo, "--yes")
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(repo, ".claude", "skills", "demo", "scripts", "run.sh"))
}

func TestApplyCmd_ReviewsEveryRepoBeforeChangingAnyRepo(t *testing.T) {
	src := t.TempDir()
	dir := filepath.Join(src, "skills", "demo")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "scripts"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"),
		[]byte("---\nname: demo\ndescription: demo skill. Use when testing.\n---\nv1\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "scripts", "run.sh"), []byte("echo hi\n"), 0o755))

	baseline := filepath.Join(t.TempDir(), "baseline.toml")
	require.NoError(t, os.WriteFile(baseline, []byte(fmt.Sprintf(
		"target = \"claude\"\nmirrors = [\"copilot\"]\n[registries]\nsrc = %q\n[skills.demo]\nregistry = \"src\"\n",
		filepath.ToSlash(src))), 0o644))

	approved := t.TempDir()
	_, err := executeCmd(t, "init", "--repo", approved, "--target", "claude", "--yes")
	require.NoError(t, err)
	require.NoError(t, manifest.Write(manifest.LocalPath(approved), &manifest.Manifest{
		Target:     "claude",
		Registries: map[string]string{"src": filepath.ToSlash(src)},
		Skills:     map[string]manifest.SkillEntry{"demo": {Registry: "src"}},
	}))
	approvedSkill := filepath.Join(approved, ".claude", "skills", "demo")
	require.NoError(t, os.MkdirAll(approvedSkill, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(approvedSkill, "SKILL.md"),
		[]byte("---\nname: demo\ndescription: demo skill. Use when testing.\n---\nv1\n"), 0o644))
	require.NoError(t, lockfile.Write(lockfile.Path(approved), &lockfile.LockFile{
		Skills: []model.InstalledSkill{{Name: "demo", Registry: "src"}},
	}))

	declined := t.TempDir()
	_, err = executeCmd(t, "init", "--repo", declined, "--target", "claude", "--yes")
	require.NoError(t, err)

	_, err = executeCmd(t, "apply", baseline, "--repo", approved, "--repo", declined)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--yes")

	m, err := manifest.Read(manifest.LocalPath(approved))
	require.NoError(t, err)
	assert.Empty(t, m.Mirrors, "an earlier repository must not be changed before all reviews finish")
	assert.NoDirExists(t, filepath.Join(approved, ".github", "skills", "demo"))
}
