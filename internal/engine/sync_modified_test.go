package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aminmesbahi/skell/internal/manifest"
	"github.com/aminmesbahi/skell/internal/model"
	"github.com/aminmesbahi/skell/internal/target"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSyncCheck_AllowModifiedToleratesDeliberateEdits(t *testing.T) {
	f := newGitRegistryFixture(t)
	require.NoError(t, f.eng.InstallTo(f.repo, "demo", "demo", "", "", false))

	skill := filepath.Join(f.repo, ".claude", "skills", "demo", "SKILL.md")
	orig, err := os.ReadFile(skill)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(skill, append(orig, []byte("customised\n")...), 0o644))

	_, err = f.eng.SyncWith(f.repo, SyncOptions{CheckOnly: true})
	var diff *SyncDiffError
	require.ErrorAs(t, err, &diff)
	assert.Equal(t, []string{"demo"}, diff.Modified)

	_, err = f.eng.SyncWith(f.repo, SyncOptions{CheckOnly: true, AllowModified: true})
	require.NoError(t, err)
}

func TestModifiedSkills_ReportsHashVerificationError(t *testing.T) {
	repo := t.TempDir()
	claude := target.MustLookup("claude")
	installed := []model.InstalledSkill{{
		Name:        "missing",
		ContentHash: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}}
	m := &manifest.Manifest{Skills: map[string]manifest.SkillEntry{"missing": {}}}

	_, err := modifiedSkills(repo, claude, installed, m)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to verify installed skill")
}
