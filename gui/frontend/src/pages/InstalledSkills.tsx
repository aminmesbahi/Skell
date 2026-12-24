import { useEffect, useState, useCallback, useMemo } from "react";
import { useNavigate } from "react-router";
import {
  Package,
  RefreshCw,
  Search,
  ArrowUp,
  Trash2,
  Pin,
  PinOff,
  Info,
  Filter,
  Link,
  AlertTriangle,
  FilePlus,
  GitPullRequest,
  Terminal,
  Monitor,
} from "lucide-react";
import { useRepoStore, useUIStore } from "@/store";
import {
  listInstalled,
  getStatus,
  upgradeSkill,
  removeSkill,
  pinSkill,
  unpinSkill,
  listInstalledGlobal,
  isRepoInitialized,
  initRepo,
  skellPresent,
  targetFromInstalledPath,
  listSupportedTargets,
  type AgentTarget,
} from "@/lib/skell";
import type { InstalledSkill, StatusEntry, SkillStatus } from "@/lib/types";
import { STATUS_CONFIG, SkillBadge, ScopeBadge } from "@/components/Badges";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { AddFromURLDialog } from "@/components/AddFromURLDialog";
import { UpgradeDiffDialog } from "@/components/UpgradeDiffDialog";
import { versionLabel } from "@/lib/format";
import { LoadState } from "@/components/LoadState";

type Scope = "local" | "global";

interface SkillRow extends InstalledSkill {
  statusEntry?: StatusEntry;
  scope: Scope;
  repoPath: string;
}

const ALL_STATUSES: SkillStatus[] = [
  "up-to-date",
  "outdated",
  "pinned",
  "deprecated",
  "archived",
  "locally-modified",
  "unknown",
  "missing-metadata",
  "unversioned",
];

const PAGE_SIZE = 50;

export function InstalledSkills() {
  const navigate = useNavigate();
  const { selectedRepo, repos } = useRepoStore();
  const { notify } = useUIStore();

  const [skills, setSkills] = useState<SkillRow[]>([]);
  const [loading, setLoading] = useState(true);
  const [search, setSearch] = useState("");
  const [statusFilter, setStatusFilter] = useState<SkillStatus | "">("");
  const [targetFilter, setTargetFilter] = useState("");
  const [availableTargets, setAvailableTargets] = useState<AgentTarget[]>([]);
  const [removing, setRemoving] = useState<SkillRow | null>(null);
  const [acting, setActing] = useState<string | null>(null);
  const [addDialogOpen, setAddDialogOpen] = useState(false);
  const [diffTarget, setDiffTarget] = useState<SkillRow | null>(null);
  const [repoInited, setRepoInited] = useState<boolean | null>(null);
  const [initRunning, setInitRunning] = useState(false);
  const [page, setPage] = useState(1);

  // Proactive missing-CLI state so we can avoid the "loading forever" perception
  // (and show guidance) on a fresh PC before any list* calls are attempted.
  const [skellMissing, setSkellMissing] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);

  const loadSkills = useCallback(async () => {
    setLoading(true);
    setLoadError(null);
    try {
      let rows: SkillRow[] = [];
      const errors: unknown[] = [];

      const buildRows = async (
        repoPath: string,
        scope: Scope,
        fetchFn: () => Promise<InstalledSkill[]>
      ) => {
        const [installedResult, statusesResult] = await Promise.allSettled([
          fetchFn(),
          getStatus(repoPath),
        ]);
        const installed = installedResult.status === "fulfilled" ? installedResult.value : [];
        const statuses = statusesResult.status === "fulfilled" ? statusesResult.value : [];
        if (installedResult.status === "rejected") errors.push(installedResult.reason);
        if (statusesResult.status === "rejected") errors.push(statusesResult.reason);
        return installed.map((sk) => ({
          ...sk,
          statusEntry: statuses.find(
            (s) => s.name === sk.name &&
              (!s.target || !targetFromInstalledPath(sk.installed_path) ||
                s.target === targetFromInstalledPath(sk.installed_path))
          ),
          scope,
          repoPath,
        }));
      };

      if (selectedRepo === "global") {
        rows = await buildRows("global", "global", listInstalledGlobal);
      } else if (selectedRepo) {
        rows = await buildRows(selectedRepo, "local", () =>
          listInstalled(selectedRepo)
        );
      } else {
        // Show all repos combined
        const allRows = await Promise.all(
          repos.map((repo) =>
            buildRows(repo, "local", () => listInstalled(repo))
          )
        );
        rows = allRows.flat();
      }

      setSkills(rows);
      if (errors.length > 0) {
        const first = errors[0];
        setLoadError(first instanceof Error ? first.message : String(first));
      }
    } finally {
      setLoading(false);
    }
  }, [selectedRepo, repos]);

  useEffect(() => {
    void loadSkills();
  }, [loadSkills]);

  useEffect(() => {
    setRepoInited(null);
    isRepoInitialized(selectedRepo)
      .then(setRepoInited)
      .catch(() => setRepoInited(false));
  }, [selectedRepo]);

  useEffect(() => {
    skellPresent()
      .then((present) => {
        if (!present) setSkellMissing(true);
      })
      .catch(() => {});
    listSupportedTargets().then(setAvailableTargets).catch(() => {});
  }, []);

  async function handleInitHere() {
    if (!selectedRepo || selectedRepo === "global") return;
    setInitRunning(true);
    try {
      const result = await initRepo(selectedRepo);
      if (result.success) {
        notify({ kind: "success", title: "Project initialized", detail: result.stdout.trim() });
        setRepoInited(true);
        void loadSkills();
      } else {
        notify({ kind: "error", title: "Init failed", detail: result.stderr });
      }
    } finally {
      setInitRunning(false);
    }
  }

  const filtered = useMemo(() => {
    let list = skills;
    if (search) {
      const q = search.toLowerCase();
      list = list.filter(
        (s) =>
          s.name.toLowerCase().includes(q) ||
          s.registry.toLowerCase().includes(q)
      );
    }
    if (statusFilter) {
      list = list.filter((s) => {
        const status = s.statusEntry?.status;
        if (statusFilter === "pinned") return s.pinned;
        return status === statusFilter;
      });
    }
    if (targetFilter) {
      list = list.filter((s) => targetFromInstalledPath(s.installed_path) === targetFilter);
    }
    return list;
  }, [skills, search, statusFilter, targetFilter]);

  const paged = useMemo(() => filtered.slice(0, page * PAGE_SIZE), [filtered, page]);

  async function handleUpgrade(sk: SkillRow, force = false) {
    setActing(sk.name);
    try {
      const target = targetFromInstalledPath(sk.installed_path);
      const result = await upgradeSkill({
        skillName: sk.name,
        repo: sk.repoPath,
        ...(target ? { target } : {}),
        force,
      });
      if (result.success) {
        notify({ kind: "success", title: `Upgraded ${sk.name}` });
        void loadSkills();
      } else {
        notify({ kind: "error", title: "Upgrade failed", detail: result.stderr });
      }
    } finally {
      setActing(null);
    }
  }

  async function handlePin(sk: SkillRow) {
    setActing(sk.name);
    try {
      const target = targetFromInstalledPath(sk.installed_path);
      const result = await (sk.pinned
        ? unpinSkill({ skillName: sk.name, repo: sk.repoPath, ...(target ? { target } : {}) })
        : pinSkill({ skillName: sk.name, repo: sk.repoPath, ...(target ? { target } : {}) }));
      if (result.success) {
        notify({
          kind: "success",
          title: sk.pinned ? `Unpinned ${sk.name}` : `Pinned ${sk.name}`,
        });
        void loadSkills();
      } else {
        notify({ kind: "error", title: "Pin operation failed", detail: result.stderr });
      }
    } finally {
      setActing(null);
    }
  }

  async function doRemove(sk: SkillRow) {
    setRemoving(null);
    setActing(sk.name);
    try {
      const target = targetFromInstalledPath(sk.installed_path);
      const result = await removeSkill({
        skillName: sk.name,
        repo: sk.repoPath,
        ...(target ? { target } : {}),
      });
      if (result.success) {
        notify({ kind: "success", title: `Removed ${sk.name}` });
        void loadSkills();
      } else {
        notify({ kind: "error", title: "Remove failed", detail: result.stderr });
      }
    } finally {
      setActing(null);
    }
  }

  const repoLabel =
    selectedRepo === "global"
      ? "Shared Library"
      : selectedRepo
      ? selectedRepo.split(/[/\\]/).at(-1)
      : "All Repos";

  return (
    <div className="p-6 space-y-5 max-w-6xl mx-auto">
      {/* Header */}
      <div className="flex items-center justify-between">
        <div>
          <h1 className="text-2xl font-bold text-slate-200">My Skills</h1>
          <p className="text-sm text-slate-500 mt-0.5">
            {repoLabel} · {filtered.length} skill{filtered.length !== 1 ? "s" : ""}
          </p>
        </div>
        <div className="flex items-center gap-2">
          <button
            onClick={() => navigate("/catalog")}
            className="btn-primary"
          >
            <Search size={15} />
            Browse &amp; Install
          </button>
          <button
            onClick={() => setAddDialogOpen(true)}
            className="btn-ghost"
            disabled={repoInited === false}
            aria-label={repoInited === false ? "Initialize this project first" : undefined} title={repoInited === false ? "Initialize this project first" : undefined}
          >
            <Link size={14} />
            Add from URL or Path
          </button>
          <button onClick={() => void loadSkills()} className="btn-ghost" disabled={loading}>
            <RefreshCw size={14} className={loading ? "animate-spin" : ""} />
            Refresh
          </button>
        </div>
      </div>

      {/* Not-initialized banner */}
      {repoInited === false && selectedRepo !== "global" && (
        <div className="flex items-center gap-3 rounded-xl border border-amber-500/30 bg-amber-500/10 px-4 py-3 text-sm">
          <AlertTriangle size={16} className="text-amber-400 shrink-0" />
          <p className="flex-1 text-amber-300">
            This project hasn't been initialized yet — run{" "}
            <code className="font-mono text-amber-200 bg-amber-500/20 px-1 rounded">skell init</code>{" "}
            before installing skills.
          </p>
          <button
            onClick={() => void handleInitHere()}
            disabled={initRunning}
            className="shrink-0 flex items-center gap-1.5 text-xs font-medium px-3 py-1.5 rounded-lg bg-amber-500/20 hover:bg-amber-500/30 text-amber-200 border border-amber-500/30 transition-colors disabled:opacity-50"
          >
            <FilePlus size={13} />
            {initRunning ? "Initializing…" : "Initialize now"}
          </button>
        </div>
      )}

      {/* Skell CLI missing banner (fresh PC) */}
      {skellMissing && (
        <div className="rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-3 text-sm">
          <div className="flex items-start gap-3">
            <Terminal size={18} className="text-amber-400 mt-0.5 shrink-0" />
            <div className="flex-1 text-amber-200">
              <p className="font-medium">Skell CLI not found</p>
              <p className="mt-0.5 text-amber-300/90">
                Install the <code className="font-mono">skell</code> CLI tool to manage and list skills.
              </p>
              <a
                href="https://github.com/aminmesbahi/Skell"
                target="_blank"
                rel="noreferrer"
                className="mt-1 inline-block text-xs underline hover:text-amber-100"
              >
                Get the CLI →
              </a>
            </div>
            <button
              onClick={() => {
                setSkellMissing(false);
                void loadSkills();
              }}
              className="shrink-0 rounded-lg border border-amber-500/40 bg-amber-500/20 px-3 py-1 text-xs text-amber-200 hover:bg-amber-500/30"
            >
              Retry
            </button>
          </div>
        </div>
      )}

      <LoadState loading={false} error={loadError ?? undefined} retry={() => void loadSkills()} />

      {/* Filters */}
      <div className="flex items-center gap-3 flex-wrap">
        <div className="relative flex-1 min-w-48">
          <Search size={14} className="absolute left-3 top-1/2 -translate-y-1/2 text-slate-500" />
          <input
            className="input pl-8"
            placeholder="Search skills..."
            value={search}
            onChange={(e) => { setSearch(e.target.value); setPage(1); }}
          />
        </div>
        <div className="flex items-center gap-2">
          <Filter size={14} className="text-slate-500" />
          <select
            className="input w-44"
            value={statusFilter}
            onChange={(e) => { setStatusFilter(e.target.value as SkillStatus | ""); setPage(1); }}
          >
            <option value="">All statuses</option>
            {ALL_STATUSES.map((s) => (
              <option key={s} value={s}>
                {STATUS_CONFIG[s]?.label ?? s}
              </option>
            ))}
          </select>
        </div>
        <div className="flex items-center gap-2">
          <Monitor size={14} className="text-slate-500" />
          <select
            className="input w-44"
            value={targetFilter}
            onChange={(e) => { setTargetFilter(e.target.value); setPage(1); }}
          >
            <option value="">All targets</option>
            {availableTargets.map((t) => (
              <option key={t.id} value={t.id}>{t.displayName}</option>
            ))}
          </select>
        </div>
      </div>

      {/* Table */}
      {loading ? (
        <div className="flex justify-center py-20">
          <div className="spinner w-8 h-8" />
        </div>
      ) : filtered.length === 0 ? (
        <div className="card flex flex-col items-center py-16 text-center">
          <Package size={40} className="text-slate-700 mb-3" />
          <p className="text-slate-500 text-sm">
            {skellMissing
              ? "Install the Skell CLI to list and manage skills."
              : skills.length === 0
              ? "No skills installed in this repo."
              : "No skills match the current filter."}
          </p>
        </div>
      ) : (
        <div className="card p-0 overflow-hidden">
          <table className="data-table">
            <thead>
              <tr>
                <th>Skill</th>
                <th>Version</th>
                <th>Status</th>
                <th>Target</th>
                <th>Registry</th>
                <th>Scope</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {paged.map((sk) => {
                const status =
                  sk.pinned ? "pinned" : sk.statusEntry?.status ?? "unknown";
                const isOutdated =
                  !sk.pinned && sk.statusEntry?.status === "outdated";
                const isBusy = acting === sk.name;
                const targetId = targetFromInstalledPath(sk.installed_path);
                const targetLabel = availableTargets.find((t) => t.id === targetId)?.displayName ?? targetId;

                return (
                  <tr key={`${targetId}-${sk.repoPath}-${sk.name}`}>
                    <td>
                      <button
                        onClick={() =>
                          navigate(`/skills/${encodeURIComponent(sk.name)}`, {
                            state: { repo: sk.repoPath },
                          })
                        }
                        className="font-medium text-brand-400 hover:text-brand-300 transition-colors cursor-pointer"
                      >
                        {sk.name}
                      </button>
                    </td>
                    <td className="font-mono text-xs">
                      {versionLabel(sk.version, sk.commit)}
                      {isOutdated && sk.statusEntry?.latest && sk.statusEntry.latest !== sk.version && (
                        <span className="ml-2 text-amber-400">
                          → {sk.statusEntry.latest}
                        </span>
                      )}
                      {isOutdated && sk.statusEntry?.changed && (!sk.statusEntry.latest || sk.statusEntry.latest === sk.version) && (
                        <span className="ml-2 font-sans text-amber-400" title="The source files changed without a version bump">
                          content changed
                        </span>
                      )}
                    </td>
                    <td>
                      <SkillBadge status={status as typeof status} size="sm" />
                    </td>
                    <td className="text-slate-400 text-xs">{targetLabel || "—"}</td>
                    <td className="text-slate-400 text-xs">{sk.registry || "—"}</td>
                    <td>
                      <ScopeBadge scope={sk.scope} />
                    </td>
                    <td>
                      <div className="flex items-center gap-1">
                        <button
                          onClick={() =>
                            navigate(`/skills/${encodeURIComponent(sk.name)}`, {
                              state: { repo: sk.repoPath },
                            })
                          }
                          className="p-1.5 rounded-lg text-slate-500 hover:text-blue-400 hover:bg-blue-500/10 transition-colors"
                          aria-label="Info" title="Info"
                          disabled={isBusy}
                        >
                          <Info size={13} />
                        </button>
                        {isOutdated && (
                          <button
                            onClick={() => setDiffTarget(sk)}
                            className="p-1.5 rounded-lg text-slate-500 hover:text-amber-400 hover:bg-amber-500/10 transition-colors"
                            aria-label="Review changes and upgrade" title="Review changes and upgrade"
                            disabled={isBusy}
                          >
                            <ArrowUp size={13} />
                          </button>
                        )}
                        <button
                          onClick={() => void handlePin(sk)}
                          className="p-1.5 rounded-lg text-slate-500 hover:text-blue-400 hover:bg-blue-500/10 transition-colors"
                          aria-label={sk.pinned ? "Unpin" : "Pin"} title={sk.pinned ? "Unpin" : "Pin"}
                          disabled={isBusy}
                        >
                          {sk.pinned ? <PinOff size={13} /> : <Pin size={13} />}
                        </button>
                        <button
                          onClick={() => setRemoving(sk)}
                          className="p-1.5 rounded-lg text-slate-500 hover:text-red-400 hover:bg-red-500/10 transition-colors"
                          aria-label="Remove" title="Remove"
                          disabled={isBusy}
                        >
                          <Trash2 size={13} />
                        </button>
                        <button
                          onClick={() =>
                            navigate(
                              `/contribute/${encodeURIComponent(sk.name)}`,
                              {
                                state: {
                                  installedPath: sk.installed_path,
                                  sourceRepo: sk.source_repo,
                                  registryAlias: sk.registry,
                                },
                              }
                            )
                          }
                          className="p-1.5 rounded-lg text-slate-500 hover:text-indigo-400 hover:bg-indigo-500/10 transition-colors"
                          aria-label="Contribute metadata improvement" title="Contribute metadata improvement"
                          disabled={isBusy}
                        >
                          <GitPullRequest size={13} />
                        </button>
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}

      {paged.length < filtered.length && (
        <div className="flex justify-center">
          <button
            onClick={() => setPage((p) => p + 1)}
            className="btn-ghost"
          >
            Load more ({filtered.length - paged.length} remaining)
          </button>
        </div>
      )}

      {/* Remove confirm */}
      <ConfirmDialog
        open={removing !== null}
        aria-label={`Remove "${removing?.name}"?`} title={`Remove "${removing?.name}"?`}
        description="This will delete the skill files and remove it from skell.toml and skell.lock."
        confirmLabel="Remove"
        danger
        onConfirm={() => removing && void doRemove(removing)}
        onCancel={() => setRemoving(null)}
      />

      {/* Review changes, then upgrade */}
      <UpgradeDiffDialog
        skillName={diffTarget?.name ?? null}
        repo={diffTarget?.repoPath ?? ""}
        onCancel={() => setDiffTarget(null)}
        onUpgrade={(force) => {
          const sk = diffTarget;
          setDiffTarget(null);
          if (sk) void handleUpgrade(sk, force);
        }}
      />

      {/* Add from URL */}
      <AddFromURLDialog
        open={addDialogOpen}
        onClose={() => setAddDialogOpen(false)}
        onSuccess={() => void loadSkills()}
      />
    </div>
  );
}
