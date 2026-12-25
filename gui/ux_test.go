package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidationOutputPreservesAgentIdentity(t *testing.T) {
	results, err := parseValidationOutput(`[{"name":"same-name","target":"cursor","result":{"errors":0,"warnings":1,"findings":[]}}]`)
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.Equal(t, "cursor", results[0].Target)
	require.Equal(t, 1, results[0].Warnings)
}

func TestFolderAndValidationRejectMissingPaths(t *testing.T) {
	app := NewApp()
	path := filepath.Join(t.TempDir(), "missing")
	require.Error(t, app.OpenSkillFolder(path))
	_, err := app.ValidateDirectory(path)
	require.Error(t, err)
}

func TestFilesystemBindingsRejectUngrantedPaths(t *testing.T) {
	app := NewApp()
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("---\nname: secret\n---\n"), 0o600))

	_, err := app.ReadSkillMetadata(root)
	require.Error(t, err)
	_, err = app.ValidateDirectory(root)
	require.Error(t, err)
	require.Error(t, app.OpenSkillFolder(root))
}

func TestReadSkillMetadataAllowsAgentSkillsDir(t *testing.T) {
	app := NewApp()
	root := filepath.Join(t.TempDir(), ".claude", "skills", "demo")
	require.NoError(t, os.MkdirAll(root, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("---\nname: demo\ndescription: visible\n---\n"), 0o600))

	meta, err := app.ReadSkillMetadata(root)
	require.NoError(t, err)
	assert.Equal(t, "visible", meta.Description)
}
