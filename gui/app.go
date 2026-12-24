package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// SkellResult is the JSON-shaped result returned to the frontend for skell invocations.
type SkellResult struct {
	Stdout  string `json:"stdout"`
	Stderr  string `json:"stderr"`
	Success bool   `json:"success"`
}

// FileEntry represents a filesystem entry (file or directory).
type FileEntry struct {
	Name  string `json:"name"`
	IsDir bool   `json:"is_dir"`
	Path  string `json:"path"`
}

// App is the Wails application service. All exported methods are bound to the frontend.
type App struct {
	ctx   context.Context
	guard pathGuard
}

func NewApp() *App { return &App{} }

func (a *App) ServiceStartup(ctx context.Context, options application.ServiceOptions) error {
	a.ctx = ctx
	return nil
}

var lookPath = exec.LookPath
var currentExecutable = os.Executable

func skellBin() (string, error) {
	return resolveToolBinary("skell", "SKELL_BIN", "Install skell first: https://github.com/aminmesbahi/Skell")
}

func resolveToolBinary(name, envVar, installHint string) (string, error) {
	if custom := strings.TrimSpace(os.Getenv(envVar)); custom != "" {
		if isSelfExecutable(custom) {
			return "", fmt.Errorf("%s points to the running GUI executable %q", envVar, custom)
		}
		if binaryExists(custom) {
			return custom, nil
		}
		return "", fmt.Errorf("%s points to %q, but that file was not found", envVar, custom)
	}

	for _, candidate := range candidateToolPaths(name) {
		if isSelfExecutable(candidate) {
			continue
		}
		if binaryExists(candidate) {
			if isSelfExecutable(candidate) {
				continue
			}
			// Reject any Windows GUI subsystem binary — the CLI is always a
			// console binary (subsystem 3). This is the definitive guard when
			// isSelfExecutable fails due to unusual path representations.
			if isWindowsGUIBinary(candidate) {
				continue
			}
			return candidate, nil
		}
	}

	// No CLI beside the app or in the usual places: use the one the app was
	// built with, unpacked on first use, before looking further.
	if name == "skell" {
		if p, err := ensureEmbeddedCLI(); err == nil {
			return p, nil
		}
	}

	if bin, err := lookPath(name); err == nil {
		if isSelfExecutable(bin) {
			return "", fmt.Errorf("%s resolved to the running GUI executable %q", name, bin)
		}
		if isWindowsGUIBinary(bin) {
			return "", fmt.Errorf("%s resolved via PATH to a Windows GUI application %q, not the skell CLI", name, bin)
		}
		return bin, nil
	}

	return "", fmt.Errorf("%s binary not found in PATH or common install locations. %s", name, installHint)
}

// isSelfExecutable returns true if the given path refers to the same file as the
// currently running GUI executable. It is the single source of truth used by
// resolveToolBinary to prevent ever exec'ing the GUI binary as if it were the
// "skell" CLI (the root cause of the fork-bomb / hundreds of Skell + WebView2
// processes on Windows when no separate CLI is installed yet).
func isSelfExecutable(p string) bool {
	if p == "" {
		return false
	}
	self, _ := currentExecutable()
	if self == "" {
		return false
	}
	if sameExecutablePath(p, self) {
		return true
	}
	// Ultimate safety net using robust (handle-based on Windows) file identity.
	// This ignores *all* path string differences. If the two paths refer to the
	// exact same on-disk file, we refuse to treat it as the skell CLI.
	if sameFileRobust(p, self) {
		return true
	}
	return false
}

// extraToolSearchDirs returns the home- and system-level directories searched
// for the CLI binary, in priority order. It is a package var so tests can
// isolate resolution from a system-installed binary (e.g. /usr/local/bin/skell).
var extraToolSearchDirs = func() []string {
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin"))
	}
	if goruntime.GOOS == "darwin" {
		dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
	}
	return dirs
}

func candidateToolPaths(name string) []string {
	var candidates []string
	binName := toolFilename(name)
	if execPath, err := currentExecutable(); err == nil {
		execDir := filepath.Dir(execPath)
		// Development builds keep the CLI in its own directory: on Windows,
		// skell.exe and the GUI's Skell.exe would otherwise collide.
		if name == "skell" {
			if p := realToolPathInDir(filepath.Join(execDir, "cli"), binName); p != "" {
				candidates = append(candidates, p)
			}
		}
		if p := realToolPathInDir(execDir, binName); p != "" {
			candidates = append(candidates, p)
		}
		if goruntime.GOOS == "darwin" {
			// In release bundles the CLI sits next to Skell.app, while the actual
			// running executable lives inside Skell.app/Contents/MacOS/.
			bundleParent := filepath.Clean(filepath.Join(execDir, "..", "..", ".."))
			if p := realToolPathInDir(bundleParent, binName); p != "" {
				candidates = append(candidates, p)
			}
		}
	}

	for _, dir := range extraToolSearchDirs() {
		if p := realToolPathInDir(dir, binName); p != "" {
			candidates = append(candidates, p)
		}
	}

	return dedupePaths(candidates)
}

func toolFilename(name string) string {
	if goruntime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(name), ".exe") {
		return name + ".exe"
	}
	return name
}

// realToolPathInDir returns the path to a matching tool binary in dir, preferring
// the actual on-disk filename casing (important on Windows where "skell.exe" lookup
// can case-insensitively match the GUI's "Skell.exe"). This makes sameExecutablePath's
// string fallback (EqualFold) and Stat much more reliable when the only "skell" in the
// GUI's own directory is the GUI itself.
func realToolPathInDir(dir, baseName string) string {
	if dir == "" {
		return ""
	}
	constructed := filepath.Join(dir, baseName)

	if goruntime.GOOS == "windows" {
		lowerWant := strings.ToLower(baseName)
		if !strings.HasSuffix(lowerWant, ".exe") {
			lowerWant += ".exe"
		}
		if ents, err := os.ReadDir(dir); err == nil {
			for _, e := range ents {
				if e.IsDir() {
					continue
				}
				if strings.ToLower(e.Name()) == lowerWant {
					// Return with the real casing from the filesystem listing.
					return filepath.Join(dir, e.Name())
				}
			}
		}
		// No match via listing; return constructed so binaryExists can still decide.
		return constructed
	}

	// Non-Windows: return the constructed path (case-sensitive FS means only exact will exist).
	return constructed
}

func binaryExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func normalizeWinPath(p string) string {
	// Always strip; harmless on non-Windows and makes cross-platform unit tests
	// for path-variant rejection possible without GOOS=windows.
	p = strings.TrimPrefix(p, `\\?\`)
	p = strings.TrimPrefix(p, `\\.\`)
	return p
}

func sameExecutablePath(left, right string) bool {
	if left == "" || right == "" {
		return false
	}

	// Direct check on raw inputs first (covers many cases before any path mangling).
	if sameFileRobust(left, right) {
		return true
	}

	// Strip Windows extended-length prefixes early (\\?\ or \\.\). This makes
	// mixed-prefix cases (os.Executable vs LookPath results) comparable on both
	// real Windows and in cross-platform unit tests. Safe noop on other OSes.
	left = normalizeWinPath(left)
	right = normalizeWinPath(right)

	leftPath := filepath.Clean(left)
	rightPath := filepath.Clean(right)
	if resolved, err := filepath.EvalSymlinks(leftPath); err == nil {
		leftPath = resolved
	}
	if resolved, err := filepath.EvalSymlinks(rightPath); err == nil {
		rightPath = resolved
	}

	// Use robust same-file check (on Windows this uses handle + ByHandleFileInformation
	// to get reliable VolumeSerial + FileIndex, because plain os.Stat often doesn't
	// populate the ID fields used by os.SameFile).
	if sameFileRobust(leftPath, rightPath) {
		return true
	}

	// Fallback string compare benefits from Abs + (further) normalization
	if lab, err := filepath.Abs(leftPath); err == nil {
		leftPath = lab
	}
	if rab, err := filepath.Abs(rightPath); err == nil {
		rightPath = rab
	}
	l2 := normalizeWinPath(leftPath)
	r2 := normalizeWinPath(rightPath)
	if goruntime.GOOS == "windows" {
		return strings.EqualFold(l2, r2)
	}
	// On non-win also accept post-normalize equality (aids testing Win variants).
	if l2 == r2 {
		return true
	}
	return leftPath == rightPath
}

func dedupePaths(paths []string) []string {
	seen := make(map[string]bool, len(paths))
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		out = append(out, path)
	}
	return out
}

// allowedSkellCommands are the CLI subcommands the webview may run. RunSkell is
// bound into a page that renders untrusted registry content, so it is limited
// to what the app's screens actually use; anything else (apply, mcp, gui,
// completion, gen-docs, ...) is refused.
var allowedSkellCommands = map[string]bool{
	"add": true, "cache": true, "catalog": true, "diff": true, "doctor": true,
	"info": true, "init": true, "install": true, "link": true, "list": true,
	"mirror": true, "new": true, "pin": true, "remove": true, "review": true,
	"search": true, "selfupdate": true, "status": true, "sync": true,
	"targets": true, "unpin": true, "upgrade": true, "validate": true,
	// Security, trust and reporting screens. keygen and sign (which handle
	// private keys) are deliberately CLI-only.
	"scan": true, "verify": true, "trust": true, "bundle": true, "report": true, "test": true,
	"--version": true, "-v": true,
}

// blockedSkellFlags are flags the webview may not pass even to an allowed
// command: --webhook would let a page send a report to any address.
var blockedSkellFlags = []string{"--webhook"}

func blockedFlag(args []string) string {
	for _, a := range args {
		for _, b := range blockedSkellFlags {
			if a == b || strings.HasPrefix(a, b+"=") {
				return b
			}
		}
	}
	return ""
}

func (a *App) RunSkell(args []string) SkellResult {
	// Never invoke the `gui` subcommand from inside the GUI — that would launch
	// a new GUI instance which would then call RunSkell again → fork bomb.
	if len(args) > 0 && strings.EqualFold(args[0], "gui") {
		return SkellResult{
			Stderr:  "refusing to run `skell gui` from inside the GUI process",
			Success: false,
		}
	}
	if len(args) == 0 || !allowedSkellCommands[args[0]] {
		first := ""
		if len(args) > 0 {
			first = args[0]
		}
		return SkellResult{
			Stderr:  fmt.Sprintf("refusing to run %q: not a command the desktop app uses", first),
			Success: false,
		}
	}

	if f := blockedFlag(args); f != "" {
		return SkellResult{
			Stderr:  fmt.Sprintf("refusing to run with %s: not available from the desktop app", f),
			Success: false,
		}
	}

	bin, err := skellBin()
	if err != nil {
		return SkellResult{
			Stderr:  err.Error(),
			Success: false,
		}
	}

	// Absolute last-resort guard: if by any means the resolved binary is a
	// Windows GUI application (PE subsystem 2), refuse to spawn it. Spawning
	// the GUI itself would open another window whose frontend immediately calls
	// RunSkell again, creating an exponential process storm.
	if isSelfExecutable(bin) || isWindowsGUIBinary(bin) {
		return SkellResult{
			Stderr:  fmt.Sprintf("resolved binary %q is the GUI executable or a Windows GUI app; refusing to spawn to prevent a process loop", bin),
			Success: false,
		}
	}

	// Each skell invocation is given a generous timeout to prevent a hung CLI
	// process from blocking the GUI event loop indefinitely. The timeout is
	// chosen to accommodate slow network operations (git clone, large syncs)
	// while still providing a safety net.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, args...) //nolint:gosec // args come from trusted frontend
	hideConsoleWindow(cmd)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err = cmd.Run()
	if ctx.Err() != nil {
		return SkellResult{
			Stderr:  fmt.Sprintf("skell command timed out after %v: %s", 5*time.Minute, ctx.Err()),
			Success: false,
		}
	}
	stderrText := stderr.String()
	if err != nil && strings.TrimSpace(stderrText) == "" {
		stderrText = err.Error()
	}
	return SkellResult{
		Stdout:  stdout.String(),
		Stderr:  stderrText,
		Success: err == nil,
	}
}

// ── Skill validation (skell validate bridge) ──────────────────────────────────

// SkillValidationFinding mirrors one validator finding for the frontend.
type SkillValidationFinding struct {
	Severity string `json:"severity"`
	Category string `json:"category"`
	Message  string `json:"message"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

// SkillAnalysis holds the offline quality metrics surfaced to the GUI (mirrors
// internal/validator.Analysis). Nil when only structure checks ran.
type SkillAnalysis struct {
	WordCount              int      `json:"word_count"`
	CodeBlockRatio         float64  `json:"code_block_ratio"`
	ImperativeRatio        float64  `json:"imperative_ratio"`
	InformationDensity     float64  `json:"information_density"`
	InstructionSpecificity float64  `json:"instruction_specificity"`
	SectionCount           int      `json:"section_count"`
	ListItemCount          int      `json:"list_item_count"`
	HasContent             bool     `json:"has_content"`
	ContaminationScore     float64  `json:"contamination_score"`
	ContaminationLevel     string   `json:"contamination_level"`
	CodeLanguages          []string `json:"code_languages"`
	MismatchedCategories   []string `json:"mismatched_categories"`
	LanguageMismatch       bool     `json:"language_mismatch"`
	HasContamination       bool     `json:"has_contamination"`
	TotalTokens            int      `json:"total_tokens"`
	SkillTokens            int      `json:"skill_tokens"`
}

// SkillValidationResult is the per-skill validation outcome surfaced to the GUI.
type SkillValidationResult struct {
	Target   string                   `json:"target,omitempty"`
	Name     string                   `json:"name"`
	Errors   int                      `json:"errors"`
	Warnings int                      `json:"warnings"`
	Findings []SkillValidationFinding `json:"findings"`
	Analysis *SkillAnalysis           `json:"analysis,omitempty"`
}

// ValidateSkill runs `skell validate` for one skill (or all skills when
// skillName is empty) in repoPath and returns the parsed results. When full is
// true, offline content and contamination analysis are included. Results are
// returned even when validation reports errors (a non-zero CLI exit).
func (a *App) ValidateSkill(repoPath, skillName string, full bool) ([]SkillValidationResult, error) {
	return a.ValidateSkillFor(repoPath, skillName, full, "")
}

func (a *App) ValidateSkillFor(repoPath, skillName string, full bool, targetID string) ([]SkillValidationResult, error) {
	var args []string
	if repoPath == "global" {
		args = []string{"validate", "--global", "--json"}
	} else {
		args = []string{"validate", "--repo", repoPath, "--json"}
	}
	if full {
		args = append(args, "--full")
	}
	if skillName != "" {
		args = append(args, skillName)
	}
	if targetID != "" {
		args = append(args, "--target", targetID)
	}
	res := a.RunSkell(args)

	out := strings.TrimSpace(res.Stdout)
	if out == "" {
		if res.Stderr != "" {
			return nil, fmt.Errorf("%s", strings.TrimSpace(res.Stderr))
		}
		return []SkillValidationResult{}, nil
	}
	return parseValidationOutput(out)
}

// parseValidationOutput parses the JSON produced by `skell validate --json`.
// The command prints one JSON array per repo; the GUI passes a single --repo,
// so the first non-empty line is parsed.
func parseValidationOutput(out string) ([]SkillValidationResult, error) {
	var named []struct {
		Name   string `json:"name"`
		Target string `json:"target"`
		Result struct {
			Errors   int                      `json:"errors"`
			Warnings int                      `json:"warnings"`
			Findings []SkillValidationFinding `json:"findings"`
			Analysis *SkillAnalysis           `json:"analysis"`
		} `json:"result"`
	}
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	if err := json.Unmarshal([]byte(line), &named); err != nil {
		return nil, fmt.Errorf("failed to parse validation output: %w", err)
	}

	results := make([]SkillValidationResult, 0, len(named))
	for _, n := range named {
		findings := n.Result.Findings
		if findings == nil {
			findings = []SkillValidationFinding{}
		}
		results = append(results, SkillValidationResult{
			Name:     n.Name,
			Target:   n.Target,
			Errors:   n.Result.Errors,
			Warnings: n.Result.Warnings,
			Findings: findings,
			Analysis: n.Result.Analysis,
		})
	}
	return results, nil
}

// ReadFileContent reads and returns the contents of a file.
func (a *App) ReadFileContent(path string) (string, error) {
	safe, err := a.guard.check(path)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(safe)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return string(data), nil
}

// ListDirectory returns the immediate children of a directory.
func (a *App) ListDirectory(path string) ([]FileEntry, error) {
	safe, err := a.guard.check(path)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(safe)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []FileEntry{}, nil
		}
		return nil, err
	}
	result := make([]FileEntry, 0, len(entries))
	for _, e := range entries {
		result = append(result, FileEntry{
			Name:  e.Name(),
			IsDir: e.IsDir(),
			Path:  filepath.Join(path, e.Name()),
		})
	}
	return result, nil
}

// SkellVersion returns the output of `skell --version`.
func (a *App) SkellVersion() string {
	r := a.RunSkell([]string{"--version"})
	if !r.Success {
		return ""
	}
	return strings.TrimSpace(r.Stdout)
}

// SkellPresent returns true if a usable skell binary can be resolved.
// The GUI uses this (and catches the not-found error from RunSkell) to show
// friendly "install the CLI first" guidance instead of generic errors or
// perpetual spinners on brand-new machines (where only the GUI is installed).
func (a *App) SkellPresent() bool {
	_, err := skellBin()
	return err == nil
}

// SelectDirectory opens a native directory picker dialog and returns the selected path.
func (a *App) SelectDirectory() string {
	dialog := application.Get().Dialog.OpenFileWithOptions(&application.OpenFileDialogOptions{})
	dialog.
		SetTitle("Select Repository").
		SetMessage("Select a repository directory").
		CanChooseDirectories(true).
		CanChooseFiles(false).
		CanCreateDirectories(true)

	if currentWindow := application.Get().Window.Current(); currentWindow != nil {
		dialog.AttachToWindow(currentWindow)
	}

	path, err := dialog.PromptForSingleSelection()
	if err != nil {
		return ""
	}
	a.guard.grant(path)
	return path
}

// AuditLogPath returns the platform-correct path to ~/.skell/audit.log.
func (a *App) AuditLogPath() string {
	home, err := skellHome()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "audit.log")
}

// IsRepoInitialized returns true when the given directory contains a Skell
// manifest in any supported AI-agent layout (.claude, .codex, .github, .cursor),
// meaning `skell init` has already been run for some target.
func (a *App) IsRepoInitialized(repoPath string) bool {
	root := filepath.Clean(repoPath)
	for _, dir := range agentDirs {
		if _, err := os.Stat(filepath.Join(root, dir, "skell.toml")); err == nil {
			return true
		}
	}
	return false
}

// AgentTarget describes a supported AI-agent platform layout for the GUI.
type AgentTarget struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Dir         string `json:"dir"`
	Detected    bool   `json:"detected"`
}

// agentDirs is the on-disk lookup order kept in sync with internal/target.
var agentDirs = []string{".claude", ".codex", ".github", ".cursor", ".windsurf", ".opencode", ".cline", ".grok"}

var agentTargets = []AgentTarget{
	{ID: "claude", DisplayName: "Anthropic Claude Code", Dir: ".claude"},
	{ID: "codex", DisplayName: "OpenAI Codex", Dir: ".codex"},
	{ID: "copilot", DisplayName: "GitHub Copilot / VS Code", Dir: ".github"},
	{ID: "cursor", DisplayName: "Cursor", Dir: ".cursor"},
	{ID: "windsurf", DisplayName: "Windsurf / Cascade", Dir: ".windsurf"},
	{ID: "opencode", DisplayName: "OpenCode", Dir: ".opencode"},
	{ID: "cline", DisplayName: "Cline", Dir: ".cline"},
	{ID: "grok", DisplayName: "xAI Grok", Dir: ".grok"},
}

// SupportedTargets returns the static list of platforms the GUI offers as
// choices in the init dialog.
func (a *App) SupportedTargets() []AgentTarget {
	out := make([]AgentTarget, len(agentTargets))
	copy(out, agentTargets)
	return out
}

// DetectTargets returns the platform(s) already present in repoPath. A target
// is reported as "detected" when its directory contains either skell.toml or a
// skills/ subdirectory.
func (a *App) DetectTargets(repoPath string) []AgentTarget {
	root := filepath.Clean(repoPath)
	out := make([]AgentTarget, 0, len(agentTargets))
	for _, t := range agentTargets {
		t.Detected = false
		if _, err := os.Stat(filepath.Join(root, t.Dir, "skell.toml")); err == nil {
			t.Detected = true
		} else if info, err := os.Stat(filepath.Join(root, t.Dir, "skills")); err == nil && info.IsDir() {
			t.Detected = true
		}
		out = append(out, t)
	}
	return out
}

// ActiveTarget returns the id of the target currently in use for repoPath, or
// the empty string when none is detected.
func (a *App) ActiveTarget(repoPath string) string {
	root := filepath.Clean(repoPath)
	// Prefer a directory that already has skell.toml.
	for _, t := range agentTargets {
		if _, err := os.Stat(filepath.Join(root, t.Dir, "skell.toml")); err == nil {
			return t.ID
		}
	}
	for _, t := range agentTargets {
		if info, err := os.Stat(filepath.Join(root, t.Dir, "skills")); err == nil && info.IsDir() {
			return t.ID
		}
	}
	return ""
}

// GlobalRootDir returns the global Skell root directory (~/.skell) and ensures
// the global manifest exists so that `skell search --repo <path>` can resolve it.
func (a *App) GlobalRootDir() string {
	root, err := skellHome()
	if err != nil {
		return ""
	}
	manifestDir := filepath.Join(root, ".claude")
	manifestPath := filepath.Join(manifestDir, "skell.toml")
	if _, err := os.Stat(manifestPath); os.IsNotExist(err) {
		if mkErr := os.MkdirAll(manifestDir, 0700); mkErr == nil {
			_ = os.WriteFile(manifestPath, []byte("[registries]\n[skills]\n"), 0600)
		}
	}
	return root
}

// ──────────────────────────────────────────────────────────────────────────────
// Metadata contribution feature
// ──────────────────────────────────────────────────────────────────────────────

// SkillMetadataFields holds the user-editable subset of SKILL.md frontmatter.
type SkillMetadataFields struct {
	Description string `json:"description"`
	Tags        string `json:"tags"`
	Lifecycle   string `json:"lifecycle"`
	Owner       string `json:"owner"`
	Version     string `json:"version"`
}

// ContributeParams describes a metadata-contribution PR request.
type ContributeParams struct {
	InstalledPath string              `json:"installedPath"`
	SourceRepo    string              `json:"sourceRepo"`
	SkillName     string              `json:"skillName"`
	Metadata      SkillMetadataFields `json:"metadata"`
}

// ContributeResult is returned after attempting to open a PR.
type ContributeResult struct {
	PrURL   string `json:"prUrl"`
	Success bool   `json:"success"`
	Error   string `json:"error,omitempty"`
}

// ReadSkillMetadata parses the SKILL.md in the given directory and returns
// the editable metadata fields.
func (a *App) ReadSkillMetadata(installedPath string) (SkillMetadataFields, error) {
	allowed, err := a.guard.check(installedPath)
	if err != nil {
		return SkillMetadataFields{}, err
	}
	skillFile := filepath.Join(allowed, "SKILL.md")
	data, err := os.ReadFile(skillFile)
	if err != nil {
		return SkillMetadataFields{}, err
	}
	return parseSkillMetadataFields(strings.ReplaceAll(string(data), "\r\n", "\n")), nil
}

// SkillPreview describes a not-yet-installed skill: its SKILL.md content and
// the on-disk location it was read from. Found is false when the registry
// cache hasn't been populated yet — the caller can still render the metadata
// it already has from the registry listing.
type SkillPreview struct {
	ReadmeContent string `json:"readme_content"`
	SourcePath    string `json:"source_path"`
	SourceURL     string `json:"source_url"`
	SourceType    string `json:"source_type"`
	Found         bool   `json:"found"`
}

// PreviewRegistrySkill returns the SKILL.md contents and disk path for a skill
// in a (cached or local-folder) registry, without installing it. Used by the
// Discover Skills preview modal.
func (a *App) PreviewRegistrySkill(registryAlias, registryURL, skillName string) (SkillPreview, error) {
	preview := SkillPreview{SourceURL: registryURL}
	if skillName == "" {
		return preview, fmt.Errorf("skill name is required")
	}

	var root string
	if isLocalRegistryURL(registryURL) {
		preview.SourceType = "local"
		root = strings.TrimPrefix(registryURL, "file://")
		if abs, err := filepath.Abs(root); err == nil {
			root = abs
		}
	} else {
		preview.SourceType = "git"
		if registryAlias == "" {
			return preview, nil
		}
		cache, err := skellCacheDir(registryAlias)
		if err != nil {
			return preview, err
		}
		root = cache
	}

	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return preview, nil
	}

	skillDir := findCachedSkillDir(root, skillName)
	if skillDir == "" {
		return preview, nil
	}
	preview.SourcePath = skillDir
	preview.Found = true
	a.guard.grant(skillDir)

	data, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
	if err == nil {
		preview.ReadmeContent = string(data)
	}
	return preview, nil
}

// isLocalRegistryURL is the GUI's local copy of the predicate in
// internal/registry — we don't import that package here to keep app.go's
// dependency surface narrow.
func isLocalRegistryURL(raw string) bool {
	if raw == "" {
		return false
	}
	if strings.HasPrefix(raw, "file:") {
		return true
	}
	if strings.HasPrefix(raw, "/") {
		return true
	}
	if len(raw) >= 3 && raw[1] == ':' && (raw[2] == '/' || raw[2] == '\\') {
		c := raw[0]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return true
		}
	}
	return false
}

// ResolveSkillSourceRepoURL tries to upgrade a repo-root source URL into the
// nested skill folder URL by consulting the local registry cache.
func (a *App) ResolveSkillSourceRepoURL(sourceRepo, registryAlias, skillName string) string {
	sourceRepo = strings.TrimSpace(sourceRepo)
	if sourceRepo == "" || registryAlias == "" || skillName == "" || strings.Contains(sourceRepo, "/tree/") {
		return sourceRepo
	}

	ghURL, err := parseGitHubRepoURL(sourceRepo)
	if err != nil {
		return sourceRepo
	}

	branch := "main"
	if repoData, err := ghAPIGet(ghURL.Host, fmt.Sprintf("repos/%s/%s", ghURL.Owner, ghURL.Repo)); err == nil {
		if defaultBranch, ok := repoData["default_branch"].(string); ok && defaultBranch != "" {
			branch = defaultBranch
		}
	}

	cacheDir, err := skellCacheDir(registryAlias)
	if err != nil {
		return sourceRepo
	}
	skillDir := findCachedSkillDir(cacheDir, skillName)
	if skillDir == "" {
		return sourceRepo
	}
	rel, err := filepath.Rel(cacheDir, skillDir)
	if err != nil || rel == "." {
		return sourceRepo
	}
	return strings.TrimRight(sourceRepo, "/") + "/tree/" + branch + "/" + filepath.ToSlash(rel)
}

// parseSkillMetadataFields extracts editable fields from SKILL.md YAML frontmatter.
// It handles both root-level keys and keys inside the metadata: block (the common layout).
func parseSkillMetadataFields(content string) SkillMetadataFields {
	var f SkillMetadataFields
	if !strings.HasPrefix(content, "---\n") {
		return f
	}
	endIdx := strings.Index(content[4:], "\n---")
	if endIdx == -1 {
		return f
	}
	fm := content[4 : 4+endIdx]

	inMeta := false
	for _, line := range strings.Split(fm, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "metadata:") {
			inMeta = true
			continue
		}
		if inMeta && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") && trim != "" {
			inMeta = false // left the metadata block
		}

		key, val, ok := strings.Cut(trim, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)

		switch key {
		case "description":
			f.Description = unquoteYAML(val)
		case "tags":
			f.Tags = unquoteYAML(val)
		case "lifecycle":
			f.Lifecycle = unquoteYAML(val)
		case "owner":
			f.Owner = unquoteYAML(val)
		case "version":
			// version is almost always under metadata:, but support root too
			if inMeta || f.Version == "" {
				f.Version = strings.Trim(val, `"'`)
			}
		}
	}
	return f
}

// unquoteYAML strips one layer of YAML quoting from a scalar so values written
// by yamlScalar round-trip through the editor unchanged.
func unquoteYAML(v string) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		if u, err := strconv.Unquote(v); err == nil {
			return u
		}
	}
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
	}
	return v
}

func parseFrontmatterName(content string) string {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(content, "---\n") {
		return ""
	}
	endIdx := strings.Index(content[4:], "\n---")
	if endIdx == -1 {
		return ""
	}
	fm := content[4 : 4+endIdx]
	for _, line := range strings.Split(fm, "\n") {
		key, val, ok := strings.Cut(line, ":")
		if ok && strings.TrimSpace(key) == "name" {
			return strings.TrimSpace(val)
		}
	}
	return ""
}

func skellCacheDir(registryAlias string) (string, error) {
	if registryAlias == "" || registryAlias == "." || registryAlias == ".." || strings.ContainsAny(registryAlias, "/\\") {
		return "", fmt.Errorf("invalid registry alias %q", registryAlias)
	}
	home, err := skellHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "cache", registryAlias), nil
}

func findCachedSkillDir(root, skillName string) string {
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return ""
	}

	found := ""
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || found != "" {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() || d.Name() != "SKILL.md" {
			return nil
		}
		dir := filepath.Dir(path)
		if filepath.Base(dir) == skillName {
			found = dir
			return filepath.SkipAll
		}
		data, readErr := os.ReadFile(path)
		if readErr == nil && parseFrontmatterName(string(data)) == skillName {
			found = dir
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// ContributeMetadata creates a GitHub PR to improve the metadata of a skill.
// It relies on an existing GitHub CLI login and only forks when the current
// account cannot push a branch to the upstream repository.
func (a *App) ContributeMetadata(params ContributeParams) ContributeResult {
	if _, err := exec.LookPath("gh"); err != nil {
		return ContributeResult{
			Success: false,
			Error:   "GitHub CLI (gh) is required for contributions. Install it from https://cli.github.com and run 'gh auth login'.",
		}
	}

	ghURL, err := parseGitHubRepoURL(params.SourceRepo)
	if err != nil {
		return ContributeResult{Error: "invalid source repo URL: " + err.Error()}
	}

	login, err := ghGetLogin(ghURL.Host)
	if err != nil {
		return ContributeResult{Error: "GitHub CLI auth failed: " + err.Error()}
	}

	repoData, err := ghAPIGet(ghURL.Host, fmt.Sprintf("repos/%s/%s", ghURL.Owner, ghURL.Repo))
	if err != nil {
		return ContributeResult{Error: "failed to get repo info: " + err.Error()}
	}
	defaultBranch, _ := repoData["default_branch"].(string)
	if defaultBranch == "" {
		defaultBranch = "main"
	}
	baseBranch := ghURL.Branch
	if baseBranch == "" {
		baseBranch = defaultBranch
	}

	workOwner := ghURL.Owner
	branchName := fmt.Sprintf("skell/metadata-%s-%d", sanitizeBranchComponent(params.SkillName), time.Now().Unix())
	if err := ghCreateBranch(ghURL.Host, workOwner, ghURL.Repo, baseBranch, branchName); err != nil {
		if strings.EqualFold(login, ghURL.Owner) {
			return ContributeResult{Error: "failed to create branch in source repo: " + err.Error()}
		}
		if err := ghEnsureFork(ghURL.Host, ghURL.Owner, ghURL.Repo, login); err != nil {
			return ContributeResult{Error: "failed to fork repo: " + err.Error()}
		}
		workOwner = login
		if err := ghCreateBranch(ghURL.Host, workOwner, ghURL.Repo, baseBranch, branchName); err != nil {
			return ContributeResult{Error: "failed to create branch in fork: " + err.Error()}
		}
	}

	filePath := "SKILL.md"
	if ghURL.SubPath != "" {
		filePath = ghURL.SubPath + "/SKILL.md"
	}
	fileContent, fileSHA, err := ghGetFileContent(ghURL.Host, workOwner, ghURL.Repo, filePath, baseBranch)
	if err != nil {
		return ContributeResult{Error: "failed to read SKILL.md from GitHub: " + err.Error()}
	}

	updated := applyFrontmatterEdits(fileContent, params.Metadata)
	encoded := base64.StdEncoding.EncodeToString([]byte(updated))
	if _, err := ghAPIPut(
		ghURL.Host,
		fmt.Sprintf("repos/%s/%s/contents/%s", workOwner, ghURL.Repo, filePath),
		map[string]string{
			"message": "fix(metadata): update metadata for " + params.SkillName,
			"content": encoded,
			"sha":     fileSHA,
			"branch":  branchName,
		},
	); err != nil {
		return ContributeResult{Error: "failed to commit changes: " + err.Error()}
	}

	headRef := branchName
	if workOwner != ghURL.Owner {
		headRef = workOwner + ":" + branchName
	}
	prData, err := ghAPIPost(
		ghURL.Host,
		fmt.Sprintf("repos/%s/%s/pulls", ghURL.Owner, ghURL.Repo),
		map[string]string{
			"title": "fix(metadata): update metadata for " + params.SkillName,
			"body":  "Automated metadata improvement contributed via Skell GUI.",
			"head":  headRef,
			"base":  baseBranch,
		},
	)
	if err != nil {
		return ContributeResult{Error: "failed to create PR: " + err.Error()}
	}

	prURL, _ := prData["html_url"].(string)
	if prURL == "" {
		return ContributeResult{Error: "PR created but no URL returned"}
	}
	return ContributeResult{PrURL: prURL, Success: true}
}

// ── Global Skill Sources (for Settings page) ──────────────────────────────────

// SkillSource represents a persistent skill source (git or local folder).
type SkillSource struct {
	Alias   string `json:"alias"`
	URL     string `json:"url"`
	IsLocal bool   `json:"is_local"`
}

func sourcesConfigPath() (string, error) {
	home, err := skellHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "config.toml"), nil
}

// ListSkillSources returns the globally configured skill sources from ~/.skell/config.toml.
func (a *App) ListSkillSources() ([]SkillSource, error) {
	path, err := sourcesConfigPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []SkillSource{}, nil
		}
		return nil, err
	}

	type sourcesFile struct {
		Sources map[string]string `toml:"sources"`
	}
	var sf sourcesFile
	if _, err := toml.Decode(string(data), &sf); err != nil {
		return nil, err
	}

	out := make([]SkillSource, 0, len(sf.Sources))
	for alias, u := range sf.Sources {
		isLocal := strings.HasPrefix(u, "file:") || strings.HasPrefix(u, "/") || (len(u) > 2 && u[1] == ':') // windows drive
		out = append(out, SkillSource{Alias: alias, URL: u, IsLocal: isLocal})
	}
	return out, nil
}

// updateSourcesConfig applies edit to the [sources] table of config.toml and
// writes the file back. The file is handled as a generic document so every
// other table (notably [policy], which gates which sources may be used at all)
// and any key this GUI does not know about survives the round trip.
func updateSourcesConfig(edit func(sources map[string]any)) error {
	path, err := sourcesConfigPath()
	if err != nil {
		return err
	}
	doc := map[string]any{}
	if data, err := os.ReadFile(path); err == nil {
		if _, err := toml.Decode(string(data), &doc); err != nil {
			return fmt.Errorf("existing sources config at %s is corrupt: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	sources, _ := doc["sources"].(map[string]any)
	if sources == nil {
		sources = map[string]any{}
	}
	edit(sources)
	if len(sources) == 0 {
		delete(doc, "sources")
	} else {
		doc["sources"] = sources
	}

	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(doc); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return atomicWriteFile(path, buf.Bytes(), 0600)
}

// AddSkillSource adds or updates a global skill source (git URL or local folder).
func (a *App) AddSkillSource(alias, url string) error {
	if alias == "" || url == "" {
		return errors.New("alias and url/path are required")
	}
	return updateSourcesConfig(func(sources map[string]any) { sources[alias] = url })
}

// RemoveSkillSource removes a global skill source by alias.
func (a *App) RemoveSkillSource(alias string) error {
	path, err := sourcesConfigPath()
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return updateSourcesConfig(func(sources map[string]any) { delete(sources, alias) })
}

// atomicWriteFile writes data to path by staging it in a temp file in the
// same directory and renaming it into place, so a crash mid-write (or the
// GUI being killed) never leaves ~/.skell/config.toml truncated.
func atomicWriteFile(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".skell-tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }() // best-effort cleanup; no-op once renamed

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

// ── GitHub API helpers ────────────────────────────────────────────────────────

type ghRepoURL struct {
	Host    string
	Owner   string
	Repo    string
	Branch  string
	SubPath string
}

func parseGitHubRepoURL(rawURL string) (ghRepoURL, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ghRepoURL{}, fmt.Errorf("empty repository URL")
	}

	parsedInput := rawURL
	if !strings.Contains(parsedInput, "://") {
		parsedInput = "https://" + strings.TrimPrefix(parsedInput, "/")
	}
	parsed, err := url.Parse(parsedInput)
	if err != nil {
		return ghRepoURL{}, fmt.Errorf("parse URL: %w", err)
	}

	host := parsed.Host
	pathValue := strings.Trim(parsed.Path, "/")
	if host == "" {
		host = "github.com"
		pathValue = strings.Trim(rawURL, "/")
	}

	parts := strings.Split(pathValue, "/")
	if len(parts) < 2 {
		return ghRepoURL{}, fmt.Errorf("expected <host>/owner/repo, got: %s", rawURL)
	}
	owner := parts[0]
	repo := strings.TrimSuffix(parts[1], ".git")
	var branch, subPath string
	if len(parts) > 3 && parts[2] == "tree" {
		branch = parts[3]
		if len(parts) > 4 {
			subPath = strings.Join(parts[4:], "/")
		}
	}
	return ghRepoURL{Host: host, Owner: owner, Repo: repo, Branch: branch, SubPath: subPath}, nil
}

func sanitizeBranchComponent(value string) string {
	clean := strings.ToLower(strings.TrimSpace(value))
	clean = regexp.MustCompile(`[^a-z0-9._-]+`).ReplaceAllString(clean, "-")
	clean = strings.Trim(clean, "-./")
	if clean == "" {
		return "skill"
	}
	return clean
}

func ghBin() (string, error) {
	bin, err := lookPath("gh")
	if err != nil {
		return "", fmt.Errorf("GitHub CLI not found in PATH; install 'gh' and run 'gh auth login'")
	}
	return bin, nil
}

func runGH(host string, args ...string) ([]byte, error) {
	bin, err := ghBin()
	if err != nil {
		return nil, err
	}
	fullArgs := append([]string{}, args...)
	if host != "" {
		fullArgs = append(fullArgs[:1], append([]string{"--hostname", host}, fullArgs[1:]...)...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, fullArgs...) //nolint:gosec
	hideConsoleWindow(cmd)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("GitHub CLI timed out after 2m: %w", ctx.Err())
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("%s", msg)
	}
	return []byte(stdout.String()), nil
}

func ghAPIGet(host, endpoint string) (map[string]any, error) {
	data, err := runGH(host, "api", endpoint)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func ghAPIPost(host, endpoint string, payload map[string]string) (map[string]any, error) {
	args := []string{"api", "--method", "POST", endpoint}
	for key, value := range payload {
		args = append(args, "-f", key+"="+value)
	}
	data, err := runGH(host, args...)
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return map[string]any{}, nil
	}
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func ghAPIPut(host, endpoint string, payload map[string]string) (map[string]any, error) {
	args := []string{"api", "--method", "PUT", endpoint}
	for key, value := range payload {
		args = append(args, "-f", key+"="+value)
	}
	data, err := runGH(host, args...)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func ghGetLogin(host string) (string, error) {
	data, err := runGH(host, "api", "user", "--jq", ".login")
	if err != nil {
		return "", err
	}
	login := strings.TrimSpace(string(data))
	if login == "" {
		return "", fmt.Errorf("no authenticated GitHub account found")
	}
	return login, nil
}

func ghGetBranchSHA(host, owner, repo, branch string) (string, error) {
	res, err := ghAPIGet(host, fmt.Sprintf("repos/%s/%s/git/ref/heads/%s", owner, repo, branch))
	if err != nil {
		return "", err
	}
	obj, ok := res["object"].(map[string]any)
	if !ok {
		return "", fmt.Errorf("unexpected ref response")
	}
	sha, ok := obj["sha"].(string)
	if !ok {
		return "", fmt.Errorf("no sha in ref response")
	}
	return sha, nil
}

func ghCreateBranch(host, owner, repo, baseBranch, branchName string) error {
	sha, err := ghGetBranchSHA(host, owner, repo, baseBranch)
	if err != nil {
		return err
	}
	_, err = ghAPIPost(
		host,
		fmt.Sprintf("repos/%s/%s/git/refs", owner, repo),
		map[string]string{
			"ref": "refs/heads/" + branchName,
			"sha": sha,
		},
	)
	return err
}

func ghEnsureFork(host, owner, repo, login string) error {
	if _, err := ghAPIPost(host, fmt.Sprintf("repos/%s/%s/forks", owner, repo), map[string]string{}); err != nil {
		return err
	}
	for attempt := 0; attempt < 10; attempt++ {
		if _, err := ghAPIGet(host, fmt.Sprintf("repos/%s/%s", login, repo)); err == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("fork did not become available in time")
}

func ghGetFileContent(host, owner, repo, filePath, ref string) (string, string, error) {
	res, err := ghAPIGet(host, fmt.Sprintf("repos/%s/%s/contents/%s?ref=%s", owner, repo, filePath, ref))
	if err != nil {
		return "", "", err
	}
	encoded, ok := res["content"].(string)
	if !ok {
		return "", "", fmt.Errorf("no content in file response")
	}
	fileSHA, _ := res["sha"].(string)
	encoded = strings.ReplaceAll(encoded, "\n", "")
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", "", fmt.Errorf("base64 decode: %w", err)
	}
	return string(decoded), fileSHA, nil
}

// ── Frontmatter editing ───────────────────────────────────────────────────────

var (
	rxFMDescription = regexp.MustCompile(`(?m)^description\s*:.*$`)
	rxFMOwner       = regexp.MustCompile(`(?m)^( {2}|\t)owner\s*:.*$`)
	rxFMLifecycle   = regexp.MustCompile(`(?m)^( {2}|\t)lifecycle\s*:.*$`)
	rxFMTags        = regexp.MustCompile(`(?m)^( {2}|\t)tags\s*:.*$`)
	rxFMVersion     = regexp.MustCompile(`(?m)^( {2}|\t)version\s*:.*$`)
	rxFMMetaBlock   = regexp.MustCompile(`(?m)^metadata\s*:\s*$`)
	rxFMNameField   = regexp.MustCompile(`(?m)^name\s*:.*$`)
)

// applyFrontmatterEdits rewrites the YAML frontmatter block with the provided
// field values. Fields left empty are not modified.
func applyFrontmatterEdits(content string, fields SkillMetadataFields) string {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(content, "---\n") {
		return content
	}
	endIdx := strings.Index(content[4:], "\n---")
	if endIdx == -1 {
		return content
	}
	fm := content[4 : 4+endIdx]
	rest := content[4+endIdx:]

	if fields.Description != "" {
		fm = fmReplaceOrInsert(fm, rxFMDescription, "description", fields.Description, "")
	}
	if fields.Owner != "" {
		fm = fmReplaceOrInsert(fm, rxFMOwner, "owner", fields.Owner, "  ")
	}
	if fields.Lifecycle != "" {
		fm = fmReplaceOrInsert(fm, rxFMLifecycle, "lifecycle", fields.Lifecycle, "  ")
	}
	if fields.Tags != "" {
		fm = fmReplaceOrInsert(fm, rxFMTags, "tags", fields.Tags, "  ")
	}
	if fields.Version != "" {
		fm = fmReplaceOrInsert(fm, rxFMVersion, "version", fields.Version, "  ")
	}
	return "---\n" + fm + rest
}

// fmReplaceOrInsert replaces the field if found, otherwise inserts it in the
// right position (metadata block for indented fields, after name: for root fields).
func fmReplaceOrInsert(fm string, rx *regexp.Regexp, key, value, indent string) string {
	newLine := indent + key + ": " + yamlScalar(value)
	if rx.MatchString(fm) {
		// Literal replacement: the value is user text and must not be
		// interpreted as a regexp template ("$1", "${name}").
		return rx.ReplaceAllLiteralString(fm, newLine)
	}
	if indent != "" {
		// Indented field → put under metadata: block
		if rxFMMetaBlock.MatchString(fm) {
			return rxFMMetaBlock.ReplaceAllStringFunc(fm, func(s string) string {
				return s + "\n" + newLine
			})
		}
		return fm + "\nmetadata:\n" + newLine
	}
	// Root field → insert after name: line
	if rxFMNameField.MatchString(fm) {
		return rxFMNameField.ReplaceAllStringFunc(fm, func(s string) string {
			return s + "\n" + newLine
		})
	}
	return newLine + "\n" + fm
}

// yamlScalar renders user text as a single-line YAML scalar. Control
// characters (including newlines, which would inject extra frontmatter keys)
// become spaces, and values containing YAML-significant characters are
// double-quoted.
func yamlScalar(v string) string {
	v = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, v)), " ")
	if v == "" {
		return `""`
	}
	if strings.ContainsAny(v, ":#[]{}&*!|>'\"%@`,") || strings.ContainsAny(v[:1], "-?") {
		return strconv.Quote(v)
	}
	return v
}
