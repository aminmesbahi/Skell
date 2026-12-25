import { Call } from "@wailsio/runtime";
import {
  RunSkell,
  ReadFileContent,
  ListDirectory,
  SkellVersion,
  AuditLogPath,
  GlobalRootDir,
  IsRepoInitialized,
  SupportedTargets,
  DetectTargets,
  ActiveTarget,
  ListSkillSources,
  AddSkillSource,
  RemoveSkillSource,
  PreviewRegistrySkill,
  ValidateSkill,
  SkellPresent as _SkellPresent,
} from "../../bindings/skell-gui/app";
import type * as wailsModels from "../../bindings/skell-gui/models";
import type {
  InstalledSkill,
  ScanReport,
  VerifyEntry,
  TrustedKey,
  BundleInfo,
  FleetReport,
  SkillTestRun,
  RegistrySkill,
  StatusEntry,
  InfoResult,
  DiagnosticEntry,
  SyncReport,
  FileEntry,
  AuditEntry,
  SkellResult,
  AddResult,
  SkillPreview,
  SkillValidationResult,
  SkillReview,
  SkillDiff,
  CatalogSource,
  MirrorReport,
} from "./types";

function run(args: string[]): Promise<SkellResult> {
  return RunSkell(args);
}

async function runJSON<T>(args: string[]): Promise<T> {
  const result = await run([...args, "--json"]);
  const text = result.stdout.trim();

  // Always try to parse stdout as JSON first — some commands (e.g. doctor,
  // validate) exit non-zero when they find issues but still write valid JSON
  // to stdout. Only fall back to error/plain-text handling when parse fails.
  if (text) {
    try {
      return JSON.parse(text) as T;
    } catch {
      // fall through to plain-text / error handling below
    }
  }

  // Non-zero exit with no parseable stdout → surface the error message.
  if (!result.success) throw new Error(result.stderr || "skell command failed");

  // Plain-text "nothing to report" responses — treat as empty list.
  if (
    !text ||
    text.includes("no skills found") ||
    text.includes("no issues found") ||
    text.includes("already up to date") ||
    text.includes("ok ") // doctor "  ok  <path> — no issues found"
  ) {
    return [] as unknown as T;
  }

  throw new SyntaxError(`Unexpected skell output: ${text.slice(0, 120)}`);
}

export async function listInstalled(repo: string, target?: string): Promise<InstalledSkill[]> {
  const args = repo === "global" ? ["list", "--global"] : ["list", "--repo", repo];
  if (target) args.push("--target", target);
  return runJSON<InstalledSkill[]>(args);
}

export async function listInstalledGlobal(): Promise<InstalledSkill[]> {
  return runJSON<InstalledSkill[]>(["list", "--global"]);
}

/**
 * Skills offered by the configured sources. With a project, this is what
 * 'skell search' shows there: the project's own sources plus the shared ones
 * (each skill is stamped "local" or "global"). Without one, only the shared
 * sources — the app does not run inside any project folder, so asking the CLI
 * without --repo would never see sources added to a project.
 */
export async function listRegistry(repo?: string): Promise<RegistrySkill[]> {
  if (repo && repo !== "global") return runJSON<RegistrySkill[]>(["search", "--repo", repo]);
  return runJSON<RegistrySkill[]>(["list", "--source", "registry"]);
}

export async function getStatus(repo: string, target?: string): Promise<StatusEntry[]> {
  const args = repo === "global" ? ["status", "--global"] : ["status", "--repo", repo];
  if (target) args.push("--target", target);
  return runJSON<StatusEntry[]>(args);
}

export async function getInfo(
  skillName: string,
  repo?: string,
  target?: string
): Promise<InfoResult> {
  const args = ["info", skillName];
  if (repo === "global") {
    // `skell info` has no --global flag; resolve the actual root path instead.
    const globalRoot = await getGlobalRootDir();
    args.push("--repo", globalRoot);
  } else if (repo) {
    args.push("--repo", repo);
  }
  if (target) args.push("--target", target);
  return runJSON<InfoResult>(args);
}

export async function installSkill(opts: {
  skillName: string;
  repo: string;
  registry?: string;
  registryURL?: string;
  dryRun?: boolean;
  noValidate?: boolean;
  target?: string;
}): Promise<SkellResult> {
  const args = ["install", opts.skillName];
  if (opts.repo === "global") {
    args.push("--global");
  } else {
    args.push("--repo", opts.repo);
  }
  if (opts.registry) args.push("--registry", opts.registry);
  if (opts.registryURL) args.push("--registry-url", opts.registryURL);
  if (opts.dryRun) args.push("--dry-run");
  if (opts.noValidate) args.push("--no-validate");
  if (opts.target) args.push("--target", opts.target);
  // The GUI shows its own review dialog (see reviewSkill) before calling this,
  // so the CLI must not wait for terminal confirmation.
  args.push("--yes");
  return run(args);
}

/**
 * Review what installing a skill would bring in (files, scripts, allowed tools,
 * links, warnings). Returns null when the review isn't available (e.g. an
 * older CLI), in which case callers install without a review step.
 */
export async function reviewSkill(opts: {
  skillName: string;
  repo?: string;
  registry?: string;
}): Promise<SkillReview | null> {
  const args = ["review", opts.skillName];
  if (opts.repo && opts.repo !== "global") args.push("--repo", opts.repo);
  if (opts.registry) args.push("--registry", opts.registry);
  try {
    const review = await runJSON<SkillReview>(args);
    return review && !Array.isArray(review) ? review : null;
  } catch {
    return null;
  }
}

/** True when a review has warnings the user should see before installing. */
export function reviewNeedsConfirmation(review: SkillReview | null | undefined): boolean {
  return Boolean(review?.warnings?.length);
}

/** Installed → latest diff for one skill. Pass refresh to fetch the source first. */
export async function diffSkill(opts: {
  skillName: string;
  repo: string;
  refresh?: boolean;
}): Promise<SkillDiff> {
  const args = ["diff", opts.skillName];
  if (opts.repo !== "global") args.push("--repo", opts.repo);
  if (opts.refresh) args.push("--refresh");
  return runJSON<SkillDiff>(args);
}

/** Well-known skill sources (works offline from the copy built into the CLI). */
export async function listCatalog(refresh = false): Promise<CatalogSource[]> {
  const args = ["catalog"];
  if (refresh) args.push("--refresh");
  const result = await runJSON<CatalogSource[] | null>(args);
  return Array.isArray(result) ? result : [];
}

/** Add a source (catalog id, owner/repo, URL or folder) to a project. */
export async function addSource(opts: { source: string; repo: string; alias?: string }): Promise<AddResult[]> {
  const args = ["add", opts.source, "--repo", opts.repo, "--yes"];
  if (opts.alias) args.push("--alias", opts.alias);
  return runJSON<AddResult[]>(args);
}

/** Mirror targets of a project (agents that receive a copy of every skill). */
export async function listMirrors(repo: string): Promise<string[]> {
  const report = await runJSON<MirrorReport>(["mirror", "list", "--repo", repo]);
  return report?.targets ?? [];
}

export async function setMirror(repo: string, target: string, enabled: boolean): Promise<MirrorReport> {
  return runJSON<MirrorReport>(["mirror", enabled ? "add" : "remove", target, "--repo", repo]);
}

/** Run `skell doctor --fix` (reinstall missing skills, refresh mirrors). */
export async function doctorFix(repo: string): Promise<DiagnosticEntry[]> {
  return runJSON<DiagnosticEntry[]>(["doctor", "--fix", "--repo", repo]);
}

export async function upgradeSkill(opts: {
  skillName?: string;
  repo: string;
  target?: string;
  force?: boolean;
  dryRun?: boolean;
}): Promise<SkellResult> {
  const args = ["upgrade"];
  if (opts.skillName) args.push(opts.skillName);
  if (opts.repo === "global") {
    args.push("--global");
  } else {
    args.push("--repo", opts.repo);
  }
  if (opts.target) args.push("--target", opts.target);
  if (opts.force) args.push("--force");
  if (opts.dryRun) args.push("--dry-run");
  return run(args);
}

export async function removeSkill(opts: {
  skillName: string;
  repo: string;
  target?: string;
  dryRun?: boolean;
}): Promise<SkellResult> {
  const args = ["remove", opts.skillName];
  if (opts.repo === "global") {
    args.push("--global");
  } else {
    args.push("--repo", opts.repo);
  }
  if (opts.target) args.push("--target", opts.target);
  if (opts.dryRun) args.push("--dry-run");
  return run(args);
}

export async function pinSkill(opts: {
  skillName: string;
  repo: string;
  target?: string;
  version?: string;
}): Promise<SkellResult> {
  const args = ["pin", opts.skillName];
  if (opts.repo === "global") {
    args.push("--global");
  } else {
    args.push("--repo", opts.repo);
  }
  if (opts.target) args.push("--target", opts.target);
  if (opts.version) args.push("--version", opts.version);
  return run(args);
}

export async function unpinSkill(opts: {
  skillName: string;
  repo: string;
  target?: string;
}): Promise<SkellResult> {
  const args = ["unpin", opts.skillName];
  if (opts.repo === "global") {
    args.push("--global");
  } else {
    args.push("--repo", opts.repo);
  }
  if (opts.target) args.push("--target", opts.target);
  return run(args);
}

export async function syncRepo(opts: {
  repo: string;
  check?: boolean;
  dryRun?: boolean;
}): Promise<SyncReport> {
  const args = ["sync"];
  if (opts.repo === "global") {
    args.push("--global");
  } else {
    args.push("--repo", opts.repo);
  }
  if (opts.check) args.push("--check");
  if (opts.dryRun) args.push("--dry-run");
  return runJSON<SyncReport>(args);
}

export async function initRepo(repo: string, target?: string): Promise<SkellResult> {
  const args = ["init", "--repo", repo];
  if (target) args.push("--target", target);
  return run(args);
}

export type AgentTarget = wailsModels.AgentTarget;

/** Extract the target ID from an installed_path like ".cursor/skills/blueprint". */
export function targetFromInstalledPath(installedPath: string): string {
  if (!installedPath) return "";
  const segments = installedPath.split(/[/\\]/);
  const seg = segments.find((part) => /^\.(claude|codex|github|cursor|windsurf|opencode|cline|grok)$/.test(part)) ?? segments[0];
  if (!seg) return "";
  // Strip leading dot: ".cursor" → "cursor"
  const id = seg.startsWith(".") ? seg.slice(1) : seg;
  return id === "github" ? "copilot" : id;
}

export async function listSupportedTargets(): Promise<AgentTarget[]> {
  const result = await SupportedTargets();
  return result ?? [];
}

export async function detectRepoTargets(repo: string): Promise<AgentTarget[]> {
  const result = await DetectTargets(repo);
  return result ?? [];
}

export async function activeRepoTarget(repo: string): Promise<string> {
  return await ActiveTarget(repo);
}

export async function searchSkills(opts: {
  query?: string;
  lifecycle?: string;
  owner?: string;
  tag?: string;
  repo?: string;
}): Promise<RegistrySkill[]> {
  const args = ["search"];
  if (opts.query) args.push(opts.query);
  if (opts.lifecycle) args.push("--lifecycle", opts.lifecycle);
  if (opts.owner) args.push("--owner", opts.owner);
  if (opts.tag) args.push("--tag", opts.tag);
  if (opts.repo) args.push("--repo", opts.repo);
  return runJSON<RegistrySkill[]>(args);
}

export async function doctorCheck(repo: string): Promise<DiagnosticEntry[]> {
  if (repo === "global") return runJSON<DiagnosticEntry[]>(["doctor", "--global"]);
  return runJSON<DiagnosticEntry[]>(["doctor", "--repo", repo]);
}

/**
 * Validate installed skills in a repo against the Agent Skills spec.
 * Pass skillName to validate a single skill, or "" for all. When full is true,
 * offline content & contamination analysis is included.
 */
export async function validateSkills(
  repo: string,
  skillName = "",
  full = false,
  target = ""
): Promise<SkillValidationResult[]> {
  if (target) return Call.ByName("main.App.ValidateSkillFor", repo, skillName, full, target);
  return (await ValidateSkill(repo, skillName, full) ?? []) as SkillValidationResult[];
}

export async function cacheStatus(): Promise<SkellResult> {
  return run(["cache", "status"]);
}

export async function cacheRefresh(repo?: string): Promise<SkellResult> {
  const args = ["cache", "refresh"];
  if (repo) args.push("--repo", repo);
  return run(args);
}

export async function cacheClear(): Promise<SkellResult> {
  return run(["cache", "clear"]);
}

export async function selfUpdateCheck(): Promise<SkellResult> {
  return run(["selfupdate", "--check"]);
}

export async function selfUpdate(): Promise<SkellResult> {
  return run(["selfupdate"]);
}

// ─────────────────────────────────────────────────────────────────────────────
// Global Skill Sources (managed in Settings)
// ─────────────────────────────────────────────────────────────────────────────

export async function listSkillSources(): Promise<any[]> {
  const result = await ListSkillSources();
  return result ?? [];
}

export async function addSkillSource(alias: string, url: string): Promise<void> {
  await AddSkillSource(alias, url);
}

export async function removeSkillSource(alias: string): Promise<void> {
  await RemoveSkillSource(alias);
}

// ---------------------------------------------------------------------------
// File system helpers (Wails native)
// ---------------------------------------------------------------------------

export function readFileContent(path: string): Promise<string> {
  return ReadFileContent(path);
}

export async function listDirectory(path: string): Promise<FileEntry[]> {
  const result = await ListDirectory(path);
  return result ?? [];
}

export function getSkellVersion(): Promise<string> {
  return SkellVersion();
}

// skellPresent is the preferred way for UI to detect a usable CLI without
// triggering a full command (and its error toast side effects).
export function skellPresent(): Promise<boolean> {
  if (typeof _SkellPresent === "function") {
    return _SkellPresent();
  }
  // Fallback for dev snapshots before bindings are regenerated: assume present
  // (the actual RunSkell paths will surface the friendly not-found message).
  return Promise.resolve(true);
}

// ---------------------------------------------------------------------------
// Audit log (reads ~/.skell/audit.log via Go backend)
// ---------------------------------------------------------------------------

export async function readAuditLog(): Promise<AuditEntry[]> {
  try {
    const auditPath = await AuditLogPath();
    if (!auditPath) return [];
    const content = await ReadFileContent(auditPath);
    if (!content) return [];

    return content
      .trim()
      .split("\n")
      .filter(Boolean)
      .map((line: string) => {
        try {
          return JSON.parse(line) as AuditEntry;
        } catch {
          return null;
        }
      })
      .filter((e: AuditEntry | null): e is AuditEntry => e !== null)
      .reverse(); // newest first
  } catch (error) {
    if (/not exist|cannot find|no such file/i.test(String(error))) return [];
    throw error;
  }
}

export function getGlobalRootDir(): Promise<string> {
  return GlobalRootDir();
}

/** Returns the platform path to ~/.skell/audit.log (for display/diagnostics). */
export function getAuditLogPath(): Promise<string> {
  return AuditLogPath();
}

/** Returns true when the given repo path contains a Skell manifest (.claude/skell.toml). */
export function isRepoInitialized(repoPath: string): Promise<boolean> {
  if (!repoPath || repoPath === "global") return Promise.resolve(true);
  return IsRepoInitialized(repoPath);
}

export async function previewRegistrySkill(
  registryAlias: string,
  registryURL: string,
  skillName: string
): Promise<SkillPreview> {
  return PreviewRegistrySkill(registryAlias, registryURL, skillName) as Promise<SkillPreview>;
}

export async function addSkillFromURL(opts: {
  url: string;
  repo?: string;
  dryRun?: boolean;
}): Promise<AddResult[]> {
  const args = ["add", opts.url];
  if (opts.repo === "global") {
    args.push("--global");
  } else if (opts.repo) {
    args.push("--repo", opts.repo);
  }
  if (opts.dryRun) args.push("--dry-run");
  return runJSON<AddResult[]>(args);
}

export function openSkillFolder(path: string): Promise<void> { return Call.ByName("main.App.OpenSkillFolder", path); }
export function validateDirectory(path: string): Promise<SkillValidationResult[]> { return Call.ByName("main.App.ValidateDirectory", path); }

// ----- Security, trust, bundles, fleet, tests -------------------------------

function repoArgs(repo: string): string[] {
  return repo === "global" ? ["--global"] : ["--repo", repo];
}

/** Security scan of installed skills (all, or one). Never fails on risky results. */
export async function scanSkills(repo: string, skillName?: string): Promise<ScanReport[]> {
  const args = ["scan", ...(skillName ? [skillName] : []), ...repoArgs(repo), "--fail-on", ""];
  const result = await runJSON<ScanReport[] | null>(args);
  return Array.isArray(result) ? result : [];
}

/** Signature check of installed skills against the trusted publishers. */
export async function verifySkills(repo: string, skillName?: string): Promise<VerifyEntry[]> {
  const args = ["verify", ...(skillName ? [skillName] : []), ...repoArgs(repo)];
  const result = await runJSON<VerifyEntry[] | null>(args);
  return Array.isArray(result) ? result : [];
}

export async function listTrustedKeys(): Promise<TrustedKey[]> {
  const result = await runJSON<TrustedKey[] | null>(["trust", "list"]);
  return Array.isArray(result) ? result : [];
}

/** Trust a publisher. `key` is the text of a .pub file or the base64 key. */
export async function addTrustedKey(publisher: string, key: string): Promise<SkellResult> {
  return run(["trust", "add", publisher, key.trim()]);
}

export async function removeTrustedKey(publisherOrId: string): Promise<SkellResult> {
  return run(["trust", "remove", publisherOrId]);
}

export async function listBundles(repo: string): Promise<BundleInfo[]> {
  const result = await runJSON<BundleInfo[] | null>(["bundle", "list", ...repoArgs(repo)]);
  return Array.isArray(result) ? result : [];
}

export async function saveBundle(opts: { repo: string; name: string; description?: string; skills: string[] }): Promise<SkellResult> {
  const args = ["bundle", "create", opts.name, ...opts.skills, ...repoArgs(opts.repo)];
  if (opts.description) args.push("--description", opts.description);
  return run(args);
}

export async function deleteBundle(repo: string, name: string): Promise<SkellResult> {
  return run(["bundle", "delete", name, ...repoArgs(repo)]);
}

/** Install every missing skill of a bundle (and what they require). */
export async function installBundle(repo: string, name: string): Promise<SkellResult> {
  // The app reviews the skills itself; --yes only skips the terminal prompt.
  return run(["bundle", "install", name, ...repoArgs(repo), "--yes"]);
}

/** Fleet report over every repository under `root` (or the given projects). */
export async function fleetReport(opts: { root?: string; repos?: string[]; checkUpdates?: boolean }): Promise<FleetReport> {
  const args = ["report"];
  if (opts.root) args.push("--all-repos", opts.root);
  for (const repo of opts.repos ?? []) args.push("--repo", repo);
  if (opts.checkUpdates) args.push("--check-updates");
  return runJSON<FleetReport>(args);
}

/** Write a fleet report file (html, md or csv) and return the CLI's confirmation. */
export async function exportFleetReport(opts: { root?: string; repos?: string[]; format: "html" | "md" | "csv"; out: string }): Promise<SkellResult> {
  const args = ["report", "--format", opts.format, "--out", opts.out];
  if (opts.root) args.push("--all-repos", opts.root);
  for (const repo of opts.repos ?? []) args.push("--repo", repo);
  return run(args);
}

/**
 * Run the eval cases skills ship with. Without an agent command only the suite
 * itself is checked and cases come back as "skipped".
 */
export async function runSkillTests(opts: { repo: string; skillName?: string; agent?: string }): Promise<SkillTestRun> {
  const args = ["test", ...(opts.skillName ? [opts.skillName] : []), ...repoArgs(opts.repo)];
  if (opts.agent?.trim()) args.push("--agent", opts.agent.trim());
  // `skell test` exits non-zero when cases fail but still prints the results as JSON.
  const result = await runJSON<SkillTestRun | null>(args);
  return result && !Array.isArray(result) ? { results: result.results ?? [], without_evals: result.without_evals ?? [] } : { results: [], without_evals: [] };
}
