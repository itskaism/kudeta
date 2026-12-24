// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import {
  AlertTriangleIcon,
  ChevronRightIcon,
  FilePlusIcon,
  FileTextIcon,
  FolderIcon,
  FolderOpenIcon,
  FolderPlusIcon,
  PlusIcon,
  Trash2Icon,
  UploadIcon,
} from "lucide-react";
import { toast } from "sonner";

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Sheet, SheetContent, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { Agent, MCPServer, MissingSkill, SkillCall, SkillItem } from "@/lib/types";
import { cn } from "@/lib/utils";

function formatTime(timestamp?: string) {
  if (!timestamp) return "Never called";
  return new Date(timestamp).toLocaleString("en-US", {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
  });
}

interface TreeNode {
  name: string;
  path: string;
  type: "file" | "dir";
  children: TreeNode[];
}

// The backend sends directories with a trailing slash and files as paths.
function buildTree(entries: string[]): TreeNode[] {
  const root: TreeNode[] = [];
  const directories = new Map<string, TreeNode>();

  function ensureDirectory(dirPath: string): TreeNode[] {
    const existing = directories.get(dirPath);
    if (existing) return existing.children;
    let level = root;
    let current = "";
    for (const part of dirPath.split("/")) {
      current = current ? `${current}/${part}` : part;
      let node = directories.get(current);
      if (!node) {
        node = { name: part, path: current, type: "dir", children: [] };
        level.push(node);
        directories.set(current, node);
      }
      level = node.children;
    }
    return level;
  }

  for (const entry of [...entries].sort()) {
    if (entry.endsWith("/")) {
      ensureDirectory(entry.slice(0, -1));
      continue;
    }
    const parts = entry.split("/");
    let level = root;
    let current = "";
    for (let index = 0; index < parts.length - 1; index++) {
      current = current ? `${current}/${parts[index]}` : parts[index];
      let node = directories.get(current);
      if (!node) {
        node = { name: parts[index], path: current, type: "dir", children: [] };
        level.push(node);
        directories.set(current, node);
      }
      level = node.children;
    }
    const filename = parts[parts.length - 1];
    if (filename) level.push({ name: filename, path: entry, type: "file", children: [] });
  }

  function sortLevel(nodes: TreeNode[]) {
    nodes.sort((a, b) => {
      if (a.type !== b.type) return a.type === "dir" ? -1 : 1;
      return a.name.localeCompare(b.name, undefined, { sensitivity: "base" });
    });
    for (const node of nodes) {
      if (node.children.length > 0) sortLevel(node.children);
    }
  }
  sortLevel(root);
  return root;
}

type Selected = { skill: string; path: string | null };
type Creating = { skill: string; inDir: string; kind: "file" | "dir" } | null;
type PendingDelete =
  | { kind: "skill"; skill: string }
  | { kind: "file"; skill: string; path: string }
  | { kind: "dir"; skill: string; path: string }
  | null;

function SkillsOverview({
  skills,
  missing,
  onSelect,
}: {
  skills: SkillItem[];
  missing: MissingSkill[];
  onSelect: (name: string) => void;
}) {
  const aggregate = React.useMemo(() => {
    const totalCalls = skills.reduce((sum, skill) => sum + skill.calls, 0);
    const used = skills.filter((skill) => skill.calls > 0);
    const ranked = [...used].sort((a, b) => b.calls - a.calls);
    const neverUsed = skills.filter((skill) => skill.calls === 0);
    const recent = skills
      .filter((skill) => Boolean(skill.last_used))
      .sort((a, b) => ((a.last_used ?? "") < (b.last_used ?? "") ? 1 : -1))
      .slice(0, 6);
    return {
      totalCalls,
      usedCount: used.length,
      ranked,
      topCalls: ranked[0]?.calls ?? 0,
      neverUsed,
      recent,
      missingCalls: missing.reduce((sum, entry) => sum + entry.calls, 0),
    };
  }, [skills, missing]);

  if (skills.length === 0) {
    return (
      <div className="flex h-full items-center justify-center">
        <p className="text-muted-foreground text-sm">
          No skills yet. Click &quot;Create&quot; or &quot;Upload archive&quot; on the left to get started
        </p>
      </div>
    );
  }

  const stats = [
    { label: "Total skills", value: skills.length, hint: `${aggregate.usedCount} have been called` },
    { label: "Total calls", value: aggregate.totalCalls },
    {
      label: "Unused",
      value: aggregate.neverUsed.length,
      hint: aggregate.neverUsed.length > 0 ? "never loaded by any agent" : "all used",
    },
    {
      label: "Missed calls",
      value: aggregate.missingCalls,
      hint: missing.length > 0 ? `${missing.length} missing skills` : "none",
    },
  ];

  return (
    <div className="mx-auto w-full max-w-3xl space-y-6">
      <div>
        <h2 className="text-base font-semibold">Skill library overview</h2>
        <p className="text-muted-foreground text-sm">
          Select a skill on the left to view details and call history, or get a quick picture of overall usage here.
        </p>
      </div>

      <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
        {stats.map((stat) => (
          <div key={stat.label} className="rounded-lg border p-3">
            <p className="text-2xl font-semibold tabular-nums">{stat.value}</p>
            <p className="text-xs font-medium">{stat.label}</p>
            {stat.hint && <p className="text-muted-foreground mt-0.5 text-[11px]">{stat.hint}</p>}
          </div>
        ))}
      </div>

      <div className="space-y-2">
        <Label className="text-muted-foreground text-xs">Call ranking</Label>
        {aggregate.ranked.length === 0 ? (
          <p className="text-muted-foreground rounded-lg border border-dashed p-4 text-center text-xs">
            No skill call records yet.
          </p>
        ) : (
          <div className="space-y-1.5">
            {aggregate.ranked.slice(0, 8).map((skill) => (
              <button
                key={skill.name}
                type="button"
                onClick={() => onSelect(skill.name)}
                className="hover:bg-muted group flex w-full items-center gap-3 rounded-md px-2 py-1.5 text-left"
              >
                <span className="w-40 shrink-0 truncate font-mono text-xs" title={skill.name}>
                  {skill.name}
                </span>
                <span className="bg-muted relative h-2 flex-1 overflow-hidden rounded-full">
                  <span
                    className="bg-primary/70 absolute inset-y-0 left-0 rounded-full"
                    style={{ width: `${aggregate.topCalls > 0 ? (skill.calls / aggregate.topCalls) * 100 : 0}%` }}
                  />
                </span>
                <span className="text-muted-foreground w-16 shrink-0 text-right text-xs tabular-nums">
                  {skill.calls} calls
                </span>
              </button>
            ))}
          </div>
        )}
      </div>

      <div className="grid gap-6 sm:grid-cols-2">
        <div className="space-y-2">
          <Label className="text-muted-foreground text-xs">Recent calls</Label>
          {aggregate.recent.length === 0 ? (
            <p className="text-muted-foreground text-xs">No records yet.</p>
          ) : (
            <div className="space-y-1">
              {aggregate.recent.map((skill) => (
                <button
                  key={skill.name}
                  type="button"
                  onClick={() => onSelect(skill.name)}
                  className="hover:bg-muted flex w-full items-center gap-2 rounded px-1.5 py-1 text-left"
                >
                  <span className="min-w-0 flex-1 truncate font-mono text-xs" title={skill.name}>
                    {skill.name}
                  </span>
                  <span className="text-muted-foreground shrink-0 text-[11px] tabular-nums">
                    {formatTime(skill.last_used)}
                  </span>
                </button>
              ))}
            </div>
          )}
        </div>

        <div className="space-y-2">
          <Label className="text-muted-foreground text-xs">
            Unused skills
            {aggregate.neverUsed.length > 0 && (
              <span className="ml-1 font-normal"> ({aggregate.neverUsed.length})</span>
            )}
          </Label>
          {aggregate.neverUsed.length === 0 ? (
            <p className="text-muted-foreground text-xs">All skills have been called.</p>
          ) : (
            <div className="flex flex-wrap gap-1.5">
              {aggregate.neverUsed.map((skill) => (
                <button key={skill.name} type="button" onClick={() => onSelect(skill.name)} title={skill.name}>
                  <Badge
                    variant="outline"
                    className="hover:bg-muted max-w-[12rem] cursor-pointer truncate font-mono text-xs font-normal"
                  >
                    {skill.name}
                  </Badge>
                </button>
              ))}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

function SkillVisibility({ name, agents }: { name: string; agents: Agent[] }) {
  const [ids, setIds] = React.useState<string[]>([]);
  const [saving, setSaving] = React.useState(false);
  const [state, setState] = React.useState<"loading" | "ready" | "unavailable">("loading");
  const request = React.useRef(0);
  const load = React.useCallback(async () => {
    const id = ++request.current;
    setState("loading");
    try {
      const result = await api.skillVisibility(name);
      if (id !== request.current) return;
      setIds(result);
      setState("ready");
    } catch {
      if (id === request.current) setState("unavailable");
    }
  }, [name]);
  React.useEffect(() => {
    void load();
  }, [load]);

  async function toggle(agent: Agent, enabled: boolean) {
    if (saving || state !== "ready") return;
    setSaving(true);
    try {
      await api.toggleSkillVisibility(agent.id, name, enabled);
      setIds((current) => (enabled ? [...current, agent.id] : current.filter((id) => id !== agent.id)));
    } catch (error) {
      toast.error(`Could not update visibility: ${(error as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  if (state === "loading") return <span className="text-xs">Loading visibility…</span>;
  if (state === "unavailable")
    return (
      <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
        Could not load visibility.{" "}
        <Button type="button" variant="outline" size="sm" onClick={load}>
          Retry
        </Button>
      </div>
    );
  if (!agents.length) return <span className="text-xs">No agents.</span>;
  return agents.map((agent) => (
    <label key={agent.id} className="flex items-center gap-2 text-sm">
      <Checkbox
        checked={ids.includes(agent.id)}
        disabled={saving}
        onCheckedChange={(next) => toggle(agent, next === true)}
      />
      {agent.name}
    </label>
  ));
}

export default function SkillsPage() {
  const [skills, setSkills] = React.useState<SkillItem[]>([]);
  const [agents, setAgents] = React.useState<Agent[]>([]);
  const [selected, setSelected] = React.useState<Selected | null>(null);
  const [expanded, setExpanded] = React.useState<Set<string>>(new Set());
  const [editor, setEditor] = React.useState<{
    target: Selected;
    content: string;
    revision: number;
    savedRevision: number;
    saving: boolean;
  } | null>(null);
  const [readFailure, setReadFailure] = React.useState<Selected | null>(null);
  const [pendingSelection, setPendingSelection] = React.useState<Selected | null>(null);
  const file = editor?.target === selected ? editor : null;
  const dirty = !!file && file.revision !== file.savedRevision;

  function select(next: Selected) {
    if (next.path === selected?.path && next.skill === selected.skill) return;
    if (dirty) setPendingSelection(next);
    else setSelected(next);
  }

  React.useEffect(() => {
    if (!dirty) return;
    function warn(event: BeforeUnloadEvent) {
      event.preventDefault();
      event.returnValue = true;
    }
    window.addEventListener("beforeunload", warn);
    return () => window.removeEventListener("beforeunload", warn);
  }, [dirty]);
  const [creating, setCreating] = React.useState<Creating>(null);
  const [newEntryName, setNewEntryName] = React.useState("");
  const inlineRef = React.useRef<HTMLInputElement>(null);
  const cancelRef = React.useRef(false);
  const [newOpen, setNewOpen] = React.useState(false);
  const [newName, setNewName] = React.useState("");
  const [newDesc, setNewDesc] = React.useState("");
  const [newLicense, setNewLicense] = React.useState("");
  const [newCompat, setNewCompat] = React.useState("");
  const [newInst, setNewInst] = React.useState("");
  const [newMcps, setNewMcps] = React.useState<string[]>([]);
  const [newVisibility, setNewVisibility] = React.useState<string[]>([]);
  const [mcpOptions, setMcpOptions] = React.useState<MCPServer[]>([]);
  const [creatingSkill, setCreatingSkill] = React.useState(false);
  const [uploading, setUploading] = React.useState(false);
  const uploadRef = React.useRef<HTMLInputElement>(null);
  const [detailMcps, setDetailMcps] = React.useState<string[]>([]);
  const [pendingDelete, setPendingDelete] = React.useState<PendingDelete>(null);
  const [deleting, setDeleting] = React.useState(false);
  const [usageCalls, setUsageCalls] = React.useState<SkillCall[]>([]);
  const [usageLoading, setUsageLoading] = React.useState(false);
  const [missing, setMissing] = React.useState<MissingSkill[]>([]);

  const [state, setState] = React.useState<"loading" | "ready" | "unavailable">("loading");
  const request = React.useRef(0);
  const load = React.useCallback(async () => {
    const id = ++request.current;
    setState("loading");
    try {
      const result = await Promise.all([api.skills(), api.agents(), api.mcpServers(), api.missingSkills()]);
      if (id !== request.current) return;
      setSkills(result[0]);
      setAgents(result[1]);
      setMcpOptions(result[2]);
      setMissing(result[3]);
      setState("ready");
    } catch {
      if (id === request.current) setState("unavailable");
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  async function uploadZip(file: File, overwrite = false) {
    setUploading(true);
    try {
      const result = await api.uploadSkill(file, overwrite);
      toast.success(`Skill installed: ${result.name} (${result.files} files)`);
      void load();
    } catch (error) {
      const message = (error as Error).message;
      if (!overwrite && message.includes("already exists")) {
        if (window.confirm(`${message}\n\nOverwrite the skill with the same name?`)) {
          await uploadZip(file, true);
          return;
        }
      } else {
        toast.error(`Upload failed: ${message}`);
      }
    } finally {
      setUploading(false);
    }
  }

  function pickUpload(event: React.ChangeEvent<HTMLInputElement>) {
    const file = event.target.files?.[0];
    event.target.value = "";
    if (file) void uploadZip(file);
  }

  React.useEffect(() => {
    if (creating) {
      // Let the input mount before focusing it.
      setTimeout(() => inlineRef.current?.focus(), 20);
    }
  }, [creating]);

  React.useEffect(() => {
    if (!selected || selected.path !== null) return;
    setDetailMcps(skills.find((skill) => skill.name === selected.skill)?.mcps ?? []);
  }, [selected, skills]);

  const [usageFailed, setUsageFailed] = React.useState(false);
  const retryUsageGeneration = React.useRef(0);
  const retryUsage = React.useCallback(() => {
    if (!selected || selected.path !== null) return;
    const generation = ++retryUsageGeneration.current;
    setUsageLoading(true);
    setUsageFailed(false);
    api
      .skillUsage(selected.skill, 20)
      .then((calls) => {
        if (generation === retryUsageGeneration.current) setUsageCalls(calls);
      })
      .catch(() => {
        if (generation === retryUsageGeneration.current) setUsageFailed(true);
      })
      .finally(() => {
        if (generation === retryUsageGeneration.current) setUsageLoading(false);
      });
  }, [selected]);
  React.useEffect(() => {
    retryUsage();
    return () => {
      retryUsageGeneration.current++;
    };
  }, [retryUsage]);

  React.useEffect(() => {
    setEditor(null);
    setReadFailure(null);
    if (!selected || selected.path === null) return;
    let active = true;
    api
      .readSkillFile(selected.skill, selected.path)
      .then((content) => {
        if (active) setEditor({ target: selected, content, revision: 0, savedRevision: 0, saving: false });
      })
      .catch(() => {
        if (active) setReadFailure(selected);
      });
    return () => {
      active = false;
    };
  }, [selected]);

  function toggleExpanded(key: string) {
    setExpanded((current) => {
      const next = new Set(current);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  }

  function ensureExpanded(skill: string, dirPath: string) {
    setExpanded((current) => {
      const next = new Set(current);
      next.add(skill);
      if (dirPath) {
        let currentPath = "";
        for (const part of dirPath.split("/")) {
          currentPath = currentPath ? `${currentPath}/${part}` : part;
          next.add(`${skill}:${currentPath}`);
        }
      }
      return next;
    });
  }

  function startCreate(skill: string, inDir: string, kind: "file" | "dir") {
    cancelRef.current = false;
    ensureExpanded(skill, inDir);
    setCreating({ skill, inDir, kind });
    setNewEntryName("");
  }

  const creatingRef = React.useRef<Creating>(null);
  const newEntryRef = React.useRef("");
  React.useEffect(() => {
    creatingRef.current = creating;
  }, [creating]);
  React.useEffect(() => {
    newEntryRef.current = newEntryName;
  }, [newEntryName]);

  async function commitCreate() {
    if (cancelRef.current) {
      cancelRef.current = false;
      return;
    }
    const target = creatingRef.current;
    const name = newEntryRef.current.trim();
    setCreating(null);
    setNewEntryName("");
    if (!target || !name) return;
    const fullPath = target.inDir ? `${target.inDir}/${name}` : name;
    try {
      if (target.kind === "dir") {
        await api.createSkillDir(target.skill, fullPath);
        toast.success(`Folder created: ${fullPath}`);
        ensureExpanded(target.skill, fullPath);
      } else {
        await api.writeSkillFile(target.skill, fullPath, "");
        toast.success(`File created: ${fullPath}`);
        if (!selected) setSelected((current) => current ?? { skill: target.skill, path: fullPath });
        ensureExpanded(target.skill, target.inDir);
      }
      void load();
    } catch (error) {
      toast.error(`Create failed: ${(error as Error).message}`);
    }
  }

  function cancelCreate() {
    cancelRef.current = true;
    setCreating(null);
    setNewEntryName("");
  }

  async function deletePath(skill: string, path: string) {
    try {
      await api.deleteSkillPath(skill, path);
      toast.success(`Deleted: ${path}`);
      setSelected((current) =>
        current?.skill === skill && (current.path === path || current.path?.startsWith(path + "/")) ? null : current,
      );
      void load();
    } catch (error) {
      toast.error(`Delete failed: ${(error as Error).message}`);
    }
  }

  async function deleteSkill(name: string) {
    try {
      await api.deleteSkill(name);
      toast.success(`Skill deleted: ${name}`);
      setSelected((current) => (current?.skill === name ? null : current));
      void load();
    } catch (error) {
      toast.error(`Delete failed: ${(error as Error).message}`);
    }
  }

  async function runPendingDelete() {
    const pending = pendingDelete;
    if (!pending) return;
    setDeleting(true);
    try {
      if (pending.kind === "skill") await deleteSkill(pending.skill);
      else await deletePath(pending.skill, pending.path);
    } finally {
      setDeleting(false);
      setPendingDelete(null);
    }
  }

  async function saveFile() {
    if (!file || file.saving || !dirty || file.target.path === null) return;
    setEditor({ ...file, saving: true });
    try {
      await api.writeSkillFile(file.target.skill, file.target.path, file.content);
      setEditor((current) =>
        current?.target === file.target ? { ...current, savedRevision: file.revision, saving: false } : current,
      );
    } catch (error) {
      setEditor((current) => (current?.target === file.target ? { ...current, saving: false } : current));
      toast.error(`Could not save ${file.target.skill}/${file.target.path}: ${(error as Error).message}`);
    }
  }

  async function toggleSkillMcp(skillName: string, mcpName: string, on: boolean) {
    const previous = detailMcps;
    const next = on ? [...detailMcps, mcpName] : detailMcps.filter((name) => name !== mcpName);
    setDetailMcps(next);
    try {
      await api.updateSkillMeta(skillName, { mcps: next });
      toast.success(`${on ? "Linked" : "Unlinked"} "${mcpName}"`);
      void load();
    } catch (error) {
      setDetailMcps(previous);
      toast.error(`Operation failed: ${(error as Error).message}`);
    }
  }

  async function createNewSkill() {
    if (!newName.trim()) {
      toast.error("Please fill in the name");
      return;
    }
    if (!newDesc.trim()) {
      toast.error("description is required");
      return;
    }
    setCreatingSkill(true);
    try {
      const name = newName.trim();
      await api.createSkill({
        name,
        description: newDesc.trim(),
        license: newLicense.trim() || undefined,
        compatibility: newCompat.trim() || undefined,
        mcps: newMcps.length ? newMcps : undefined,
        instructions: newInst.trim() || undefined,
      });
      await Promise.all(newVisibility.map((id) => api.toggleSkillVisibility(id, name, true)));
      toast.success("Skill created");
      setNewOpen(false);
      setNewName("");
      setNewDesc("");
      setNewLicense("");
      setNewCompat("");
      setNewInst("");
      setNewMcps([]);
      setNewVisibility([]);
      void load();
    } catch (error) {
      toast.error(`Create failed: ${(error as Error).message}`);
    } finally {
      setCreatingSkill(false);
    }
  }

  // A plain function, not a component, so re-renders do not remount the input.
  function inlineInput(indent: number) {
    return (
      <div key="__inline_create__" className="flex items-center gap-1 py-0.5 pr-2" style={{ paddingLeft: indent }}>
        {creating?.kind === "dir" ? (
          <FolderIcon className="size-3.5 shrink-0 text-amber-500" />
        ) : (
          <FileTextIcon className="text-muted-foreground size-3.5 shrink-0" />
        )}
        <Input
          ref={inlineRef}
          className="h-6 flex-1 px-1 py-0 font-mono text-xs"
          placeholder={creating?.kind === "dir" ? "folder-name" : "filename.py"}
          value={newEntryName}
          onChange={(event) => setNewEntryName(event.target.value)}
          onKeyDown={(event) => {
            if (event.key === "Enter") {
              cancelRef.current = false;
              void commitCreate();
            }
            if (event.key === "Escape") cancelCreate();
          }}
          onBlur={() => void commitCreate()}
        />
      </div>
    );
  }

  function renderTree(nodes: TreeNode[], skill: string, depth: number): React.ReactNode {
    const indent = 8 + (depth + 1) * 14;
    return nodes.map((node) => {
      if (node.type === "dir") {
        const key = `${skill}:${node.path}`;
        const open = expanded.has(key);
        return (
          <div key={node.path}>
            <div
              className="group hover:bg-muted relative flex items-center gap-1 rounded py-0.5 pr-1 text-sm select-none"
              style={{ paddingLeft: indent }}
            >
              <button
                type="button"
                className="flex min-w-0 flex-1 items-center gap-1 rounded text-left focus-visible:outline-2 focus-visible:outline-ring"
                aria-expanded={open}
                onClick={() => toggleExpanded(key)}
              >
                <ChevronRightIcon className={cn("size-3.5 shrink-0 transition-transform", open && "rotate-90")} />
                {open ? (
                  <FolderOpenIcon className="size-3.5 shrink-0 text-amber-500" />
                ) : (
                  <FolderIcon className="size-3.5 shrink-0 text-amber-500" />
                )}
                <span className="min-w-0 flex-1 truncate" title={node.path}>
                  {node.name}
                </span>
              </button>
              <span className="bg-muted absolute inset-y-0 right-1 hidden items-center gap-0.5 rounded pl-1 group-hover:flex group-focus-within:flex">
                <Button
                  size="icon"
                  variant="ghost"
                  className="size-5"
                  title="New file"
                  onClick={(event) => {
                    event.stopPropagation();
                    startCreate(skill, node.path, "file");
                  }}
                >
                  <FilePlusIcon className="text-muted-foreground size-3" />
                </Button>
                <Button
                  size="icon"
                  variant="ghost"
                  className="size-5"
                  title="New folder"
                  onClick={(event) => {
                    event.stopPropagation();
                    startCreate(skill, node.path, "dir");
                  }}
                >
                  <FolderPlusIcon className="text-muted-foreground size-3" />
                </Button>
                <Button
                  size="icon"
                  variant="ghost"
                  className="size-5"
                  title="Delete folder"
                  onClick={(event) => {
                    event.stopPropagation();
                    setPendingDelete({ kind: "dir", skill, path: node.path });
                  }}
                >
                  <Trash2Icon className="text-destructive size-3" />
                </Button>
              </span>
            </div>
            {open && (
              <>
                {renderTree(node.children, skill, depth + 1)}
                {creating?.skill === skill && creating.inDir === node.path && inlineInput(indent + 14)}
              </>
            )}
          </div>
        );
      }

      const isSelected = selected?.skill === skill && selected.path === node.path;
      return (
        <div
          key={node.path}
          className={cn(
            "group relative flex items-center gap-1 rounded py-0.5 pr-1 text-sm select-none",
            isSelected ? "bg-accent text-accent-foreground" : "hover:bg-muted",
          )}
          style={{ paddingLeft: indent + 16 }}
        >
          <button
            type="button"
            className="flex min-w-0 flex-1 items-center gap-1 rounded text-left focus-visible:outline-2 focus-visible:outline-ring"
            aria-pressed={isSelected}
            onClick={() => select({ skill, path: node.path })}
          >
            <FileTextIcon className="text-muted-foreground size-3.5 shrink-0" />
            <span className="min-w-0 flex-1 truncate font-mono text-xs" title={node.path}>
              {node.name}
            </span>
          </button>
          <span
            className={cn(
              "absolute inset-y-0 right-1 hidden items-center rounded pl-1 group-hover:flex group-focus-within:flex",
              isSelected ? "bg-accent" : "bg-muted",
            )}
          >
            <Button
              size="icon"
              variant="ghost"
              className="size-5"
              title="Delete file"
              onClick={(event) => {
                event.stopPropagation();
                setPendingDelete({ kind: "file", skill, path: node.path });
              }}
            >
              <Trash2Icon className="text-destructive size-3" />
            </Button>
          </span>
        </div>
      );
    });
  }

  const selectedSkill = selected ? (skills.find((skill) => skill.name === selected.skill) ?? null) : null;

  return (
    <div data-content-padding="false" className="flex flex-1 flex-col overflow-hidden">
      <div className="flex flex-wrap items-center gap-3 border-b px-4 py-2.5 lg:px-6">
        <div className="flex flex-col gap-0.5">
          <h1 className="text-2xl font-semibold tracking-tight">Skills</h1>
          <p className="text-muted-foreground text-xs">
            Skill library · agentskills.io spec · visibility granted per agent
          </p>
        </div>
        {missing.length > 0 && (
          <Popover>
            <PopoverTrigger asChild>
              <Button size="sm" variant="outline" className="ml-auto">
                <AlertTriangleIcon className="size-3.5 text-amber-500" />
                {missing.length} missed calls
              </Button>
            </PopoverTrigger>
            <PopoverContent align="end" className="w-80">
              <p className="text-muted-foreground mb-2 text-xs">
                Skills agents invoke by name that do not exist in the library. Sorted by invocation count.
              </p>
              <div className="space-y-1">
                {missing.map((entry) => (
                  <div key={entry.skill} className="flex items-center gap-2 text-sm">
                    <code className="min-w-0 flex-1 truncate font-mono text-xs" title={entry.skill}>
                      {entry.skill}
                    </code>
                    <span className="text-muted-foreground shrink-0 text-xs tabular-nums">{entry.calls} calls</span>
                    <span className="text-muted-foreground shrink-0 text-xs">{formatTime(entry.last_used)}</span>
                  </div>
                ))}
              </div>
            </PopoverContent>
          </Popover>
        )}
      </div>

      {state === "unavailable" && (
        <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
          Could not load the skill library.{" "}
          <Button type="button" variant="outline" size="sm" onClick={load}>
            Retry
          </Button>
        </div>
      )}
      {state === "loading" && <p className="p-4 text-sm">Loading skill library…</p>}
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden md:flex-row">
        <div className="flex h-56 w-full shrink-0 flex-col border-b md:h-auto md:w-64 md:border-r md:border-b-0">
          <div className="flex flex-col gap-2 border-b p-2">
            <Button
              size="sm"
              variant="outline"
              className="w-full"
              disabled={state !== "ready"}
              onClick={() => setNewOpen(true)}
            >
              <PlusIcon className="size-3.5" />
              Create skill
            </Button>
            <input ref={uploadRef} type="file" accept=".zip,application/zip" className="hidden" onChange={pickUpload} />
            <Button
              size="sm"
              variant="outline"
              className="w-full"
              disabled={uploading || state !== "ready"}
              onClick={() => uploadRef.current?.click()}
              title="Upload a .zip archive containing SKILL.md"
            >
              <UploadIcon className="size-3.5" />
              {uploading ? "Uploading…" : "Upload archive"}
            </Button>
          </div>
          {/* The Radix viewport wraps children in a table div; block it so names truncate. */}
          <ScrollArea className="flex-1 [&>[data-slot=scroll-area-viewport]>div]:!block">
            <div className="p-1">
              {state === "ready" &&
                skills.map((skill) => {
                  const isOpen = expanded.has(skill.name);
                  const tree = buildTree(skill.files);
                  const isSkillSelected = selected?.skill === skill.name && selected.path === null;
                  return (
                    <div key={skill.name}>
                      <div
                        className={cn(
                          "group relative flex items-center gap-1 rounded px-2 py-1 text-sm select-none",
                          isSkillSelected ? "bg-accent text-accent-foreground" : "hover:bg-muted",
                        )}
                      >
                        <button
                          type="button"
                          className="flex min-w-0 flex-1 items-center gap-1 rounded text-left focus-visible:outline-2 focus-visible:outline-ring"
                          aria-expanded={isOpen}
                          onClick={() => {
                            if (!dirty) toggleExpanded(skill.name);
                            select({ skill: skill.name, path: null });
                          }}
                        >
                          <ChevronRightIcon
                            className={cn("size-3.5 shrink-0 transition-transform", isOpen && "rotate-90")}
                          />
                          {isOpen ? (
                            <FolderOpenIcon className="size-3.5 shrink-0 text-blue-500" />
                          ) : (
                            <FolderIcon className="size-3.5 shrink-0 text-blue-500" />
                          )}
                          <span className="min-w-0 flex-1 truncate font-semibold" title={skill.name}>
                            {skill.name}
                          </span>
                          {skill.calls > 0 && (
                            <span
                              className="bg-muted text-muted-foreground shrink-0 rounded px-1 text-[10px] tabular-nums"
                              title={`Called ${skill.calls} times · last ${formatTime(skill.last_used)}`}
                            >
                              {skill.calls}
                            </span>
                          )}
                        </button>
                        <span
                          className={cn(
                            "bg-muted absolute inset-y-0 right-1 hidden items-center gap-0.5 rounded pl-1 group-hover:flex group-focus-within:flex",
                            isSkillSelected && "bg-accent",
                          )}
                        >
                          <Button
                            size="icon"
                            variant="ghost"
                            className="size-5"
                            title="New file"
                            onClick={(event) => {
                              event.stopPropagation();
                              startCreate(skill.name, "", "file");
                            }}
                          >
                            <FilePlusIcon className="text-muted-foreground size-3" />
                          </Button>
                          <Button
                            size="icon"
                            variant="ghost"
                            className="size-5"
                            title="New folder"
                            onClick={(event) => {
                              event.stopPropagation();
                              startCreate(skill.name, "", "dir");
                            }}
                          >
                            <FolderPlusIcon className="text-muted-foreground size-3" />
                          </Button>
                          <Button
                            size="icon"
                            variant="ghost"
                            className="size-5"
                            title="Delete skill"
                            onClick={(event) => {
                              event.stopPropagation();
                              setPendingDelete({ kind: "skill", skill: skill.name });
                            }}
                          >
                            <Trash2Icon className="text-destructive size-3" />
                          </Button>
                        </span>
                      </div>

                      {isOpen && (
                        <>
                          {renderTree(tree, skill.name, 0)}
                          {creating?.skill === skill.name && creating.inDir === "" && inlineInput(22)}
                        </>
                      )}
                    </div>
                  );
                })}

              {state === "ready" && skills.length === 0 && (
                <p className="text-muted-foreground p-3 text-xs">
                  No skills yet. Create a skill or upload a ZIP archive.
                </p>
              )}
            </div>
          </ScrollArea>
        </div>

        <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-auto p-4">
          {state === "ready" && !selected && (
            <SkillsOverview
              skills={skills}
              missing={missing}
              onSelect={(name) => select({ skill: name, path: null })}
            />
          )}

          {state === "ready" && selected && selected.path === null && selectedSkill && (
            <div className="max-w-5xl space-y-5">
              <div>
                <h2 className="font-mono text-base font-semibold">{selectedSkill.name}</h2>
                {selectedSkill.description && (
                  <p className="text-muted-foreground mt-1 text-sm">{selectedSkill.description}</p>
                )}
                <div className="mt-2 flex flex-wrap gap-2">
                  {selectedSkill.license && (
                    <Badge variant="outline" className="text-xs font-normal">
                      License: {selectedSkill.license}
                    </Badge>
                  )}
                  {selectedSkill.compatibility && (
                    <Badge variant="secondary" className="text-xs font-normal">
                      {selectedSkill.compatibility}
                    </Badge>
                  )}
                </div>
              </div>

              <div className="flex flex-col gap-6 lg:flex-row-reverse lg:items-start">
                <div className="space-y-2 lg:w-80 lg:shrink-0">
                  <Label className="text-muted-foreground text-xs">Call stats</Label>
                  <div className="grid grid-cols-3 gap-2">
                    <div className="rounded-md border p-2">
                      <p className="text-lg font-semibold tabular-nums">{selectedSkill.calls}</p>
                      <p className="text-muted-foreground text-xs">Total calls</p>
                    </div>
                    <div className="rounded-md border p-2">
                      <p className="text-lg font-semibold tabular-nums">{selectedSkill.tasks}</p>
                      <p className="text-muted-foreground text-xs">Tasks covered</p>
                    </div>
                    <div className="rounded-md border p-2">
                      <p className="truncate text-sm font-medium" title={formatTime(selectedSkill.last_used)}>
                        {formatTime(selectedSkill.last_used)}
                      </p>
                      <p className="text-muted-foreground text-xs">Last called</p>
                    </div>
                  </div>
                  {selectedSkill.usage_agents.length > 0 && (
                    <div className="flex flex-wrap items-center gap-1">
                      <span className="text-muted-foreground text-xs">Called by:</span>
                      {selectedSkill.usage_agents.map((agentKey) => (
                        <Badge key={agentKey} variant="secondary" className="text-xs font-normal">
                          {agentKey}
                        </Badge>
                      ))}
                    </div>
                  )}
                  {usageLoading ? (
                    <p className="text-muted-foreground text-xs">Loading call details…</p>
                  ) : usageFailed ? (
                    <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
                      Could not load calls.{" "}
                      <Button type="button" variant="outline" size="sm" onClick={retryUsage}>
                        Retry
                      </Button>
                    </div>
                  ) : usageCalls.length > 0 ? (
                    <div className="rounded-md border">
                      <div className="text-muted-foreground border-b px-2 py-1 text-xs">
                        Last {usageCalls.length} calls
                      </div>
                      <div className="max-h-56 overflow-y-auto">
                        {usageCalls.map((call, index) => (
                          <div
                            key={`${call.ts}-${index}`}
                            className="flex items-center gap-2 border-b px-2 py-1 text-xs last:border-b-0"
                          >
                            <span className="text-muted-foreground tabular-nums">{formatTime(call.ts)}</span>
                            <Badge variant="outline" className="font-normal">
                              {call.agent_key || "-"}
                            </Badge>
                            <span className="text-muted-foreground ml-auto">
                              {call.task_id > 0 ? `Task #${call.task_id}` : call.session_id ? "Chat session" : "-"}
                            </span>
                          </div>
                        ))}
                      </div>
                    </div>
                  ) : (
                    <p className="text-muted-foreground text-xs">No call records yet.</p>
                  )}
                </div>

                <div className="space-y-5 lg:min-w-0 lg:flex-1">
                  <div className="space-y-2">
                    <Label className="text-muted-foreground text-xs">
                      Linked MCP
                      <span className="ml-1 font-normal">
                        {" "}
                        (tools are disclosed/unlocked only when the skill loads)
                      </span>
                    </Label>
                    {mcpOptions.length === 0 ? (
                      <p className="text-muted-foreground text-xs">
                        No MCP servers yet; add one on the &quot;MCP&quot; page.
                      </p>
                    ) : (
                      <div className="flex flex-wrap gap-x-4 gap-y-2">
                        {mcpOptions.map((server) => (
                          <label key={server.id} className="flex cursor-pointer items-center gap-2 text-sm">
                            <Checkbox
                              checked={detailMcps.includes(server.name)}
                              onCheckedChange={(on) => toggleSkillMcp(selectedSkill.name, server.name, !!on)}
                            />
                            {server.name}
                          </label>
                        ))}
                      </div>
                    )}
                  </div>

                  <div className="space-y-2">
                    <Label className="text-muted-foreground text-xs">Visibility (granted per agent)</Label>
                    <div className="space-y-2">
                      <SkillVisibility key={selectedSkill.name} name={selectedSkill.name} agents={agents} />
                    </div>
                  </div>
                </div>
              </div>
            </div>
          )}

          {selected && selected.path !== null && (
            <div className="flex h-full flex-col gap-2">
              <div className="text-muted-foreground flex flex-wrap break-all items-center gap-2 text-xs">
                <span className="text-foreground font-medium">{selected.skill}</span>
                <span>/</span>
                <span className="font-mono">{selected.path}</span>
                {dirty && <span>Unsaved changes</span>}
                <Button size="sm" className="ml-auto" onClick={saveFile} disabled={!file || !dirty || file.saving}>
                  {file?.saving ? "Saving…" : "Save"}
                </Button>
              </div>
              {readFailure === selected ? (
                <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
                  Could not read this file.{" "}
                  <Button type="button" variant="outline" size="sm" onClick={() => setSelected({ ...selected })}>
                    Retry
                  </Button>
                </div>
              ) : !file ? (
                <p className="text-muted-foreground text-xs">Loading…</p>
              ) : (
                <Textarea
                  className="flex-1 resize-none font-mono text-xs"
                  aria-label={selected.path}
                  value={file.content}
                  onChange={(event) => setEditor({ ...file, content: event.target.value, revision: file.revision + 1 })}
                />
              )}
            </div>
          )}
        </div>
      </div>

      <AlertDialog
        open={pendingSelection !== null}
        onOpenChange={(open) => {
          if (!open) setPendingSelection(null);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Discard unsaved edits?</AlertDialogTitle>
            <AlertDialogDescription>Changes to {selected?.path} will be lost.</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={() => setSelected(pendingSelection)}>Discard</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog
        open={!!pendingDelete}
        onOpenChange={(open) => {
          if (!open) setPendingDelete(null);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {pendingDelete?.kind === "skill" && `Delete skill "${pendingDelete.skill}"?`}
              {pendingDelete?.kind === "dir" && `Delete folder "${pendingDelete.path}"?`}
              {pendingDelete?.kind === "file" && `Delete file "${pendingDelete.path}"?`}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {dirty &&
                selected?.skill === pendingDelete?.skill &&
                "Any unsaved changes in deleted files will be lost. "}
              {pendingDelete?.kind === "skill"
                ? "This deletes all of the skill's files, MCP links and visibility config. This action cannot be undone."
                : pendingDelete?.kind === "dir"
                  ? "This also deletes all files under the folder. This action cannot be undone."
                  : "This action cannot be undone."}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>Cancel</AlertDialogCancel>
            <AlertDialogAction
              disabled={deleting}
              onClick={(event) => {
                event.preventDefault();
                void runPendingDelete();
              }}
            >
              {deleting ? "Deleting…" : "Delete"}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <Sheet open={newOpen} onOpenChange={setNewOpen}>
        <SheetContent side="right" className="flex w-full! flex-col gap-0 data-[side=right]:sm:max-w-xl">
          <SheetHeader className="px-4 pt-4">
            <SheetTitle>Create skill</SheetTitle>
          </SheetHeader>
          <Tabs defaultValue="basic" className="flex min-h-0 flex-1 flex-col">
            <div className="mx-4 mt-2 shrink-0 overflow-x-auto py-1">
              <TabsList className="h-auto w-max">
                <TabsTrigger value="basic">Basics</TabsTrigger>
                <TabsTrigger value="mcp">
                  Linked MCP
                  {newMcps.length > 0 && (
                    <span className="bg-primary text-primary-foreground ml-1.5 rounded-full px-1.5 py-0.5 text-[10px] leading-none">
                      {newMcps.length}
                    </span>
                  )}
                </TabsTrigger>
                <TabsTrigger value="visibility">
                  Visibility
                  {newVisibility.length > 0 && (
                    <span className="bg-primary text-primary-foreground ml-1.5 rounded-full px-1.5 py-0.5 text-[10px] leading-none">
                      {newVisibility.length}
                    </span>
                  )}
                </TabsTrigger>
              </TabsList>
            </div>

            <TabsContent
              value="basic"
              className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto px-4 pt-4 pb-4 data-[state=inactive]:hidden"
            >
              <div className="grid gap-1.5">
                <Label htmlFor="sk-name">
                  Name <span className="text-destructive">*</span>
                </Label>
                <Input
                  id="sk-name"
                  placeholder="sqli-deepdive"
                  value={newName}
                  onChange={(event) => setNewName(event.target.value)}
                />
                <p className="text-muted-foreground text-xs">Lowercase letters / digits / hyphens, 1-64 characters</p>
              </div>
              <div className="grid gap-1.5">
                <Label htmlFor="sk-desc">
                  Description <span className="text-destructive">*</span>
                </Label>
                <Textarea
                  id="sk-desc"
                  rows={2}
                  className="resize-none"
                  placeholder="What this skill does and when to use it."
                  value={newDesc}
                  onChange={(event) => setNewDesc(event.target.value)}
                />
              </div>
              <div className="grid grid-cols-2 gap-3">
                <div className="grid gap-1.5">
                  <Label className="text-muted-foreground text-xs">license</Label>
                  <Input
                    placeholder="MIT / Proprietary"
                    value={newLicense}
                    onChange={(event) => setNewLicense(event.target.value)}
                  />
                </div>
                <div className="grid gap-1.5">
                  <Label className="text-muted-foreground text-xs">compatibility</Label>
                  <Input
                    placeholder="Requires sqlmap, python3"
                    value={newCompat}
                    onChange={(event) => setNewCompat(event.target.value)}
                  />
                </div>
              </div>
              <div className="flex min-h-0 flex-1 flex-col gap-1.5">
                <Label htmlFor="sk-inst">
                  Body{" "}
                  <span className="text-muted-foreground text-xs font-normal">
                    (skeleton generated automatically when empty)
                  </span>
                </Label>
                <Textarea
                  id="sk-inst"
                  className="min-h-40 flex-1 resize-none font-mono text-sm leading-relaxed"
                  placeholder={
                    "## How to run\n\n1. Probe for errors first\n2. Distinguish blind injection types\n\nScripts go in the scripts/ directory."
                  }
                  value={newInst}
                  onChange={(event) => setNewInst(event.target.value)}
                />
              </div>
            </TabsContent>

            <TabsContent value="mcp" className="overflow-y-auto px-4 pt-4 pb-4 data-[state=inactive]:hidden">
              <p className="text-muted-foreground mb-3 text-xs">
                The selected MCP&apos;s tools are disclosed and unlocked only when the skill loads.
              </p>
              {mcpOptions.length === 0 ? (
                <p className="text-muted-foreground text-xs">
                  No MCP servers yet; add one on the &quot;MCP&quot; page.
                </p>
              ) : (
                <div className="flex flex-col gap-2">
                  {mcpOptions.map((server) => (
                    <label key={server.id} className="flex cursor-pointer items-center gap-2 text-sm">
                      <Checkbox
                        checked={newMcps.includes(server.name)}
                        onCheckedChange={(on) =>
                          setNewMcps((current) =>
                            on ? [...current, server.name] : current.filter((name) => name !== server.name),
                          )
                        }
                      />
                      {server.name}
                    </label>
                  ))}
                </div>
              )}
            </TabsContent>

            <TabsContent value="visibility" className="overflow-y-auto px-4 pt-4 pb-4 data-[state=inactive]:hidden">
              <p className="text-muted-foreground mb-3 text-xs">
                The selected agents will see this skill once it is created.
              </p>
              {agents.length === 0 ? (
                <p className="text-muted-foreground text-xs">(no agents)</p>
              ) : (
                <div className="flex flex-col gap-2">
                  {agents.map((agent) => (
                    <label key={agent.key} className="flex cursor-pointer items-center gap-2 text-sm">
                      <Checkbox
                        checked={newVisibility.includes(agent.id)}
                        onCheckedChange={(on) =>
                          setNewVisibility((current) =>
                            on ? [...current, agent.id] : current.filter((id) => id !== agent.id),
                          )
                        }
                      />
                      {agent.name}
                    </label>
                  ))}
                </div>
              )}
            </TabsContent>
          </Tabs>

          <SheetFooter className="flex-row justify-end gap-2 border-t px-4 py-3">
            <Button variant="outline" onClick={() => setNewOpen(false)}>
              Cancel
            </Button>
            <Button onClick={createNewSkill} disabled={creatingSkill}>
              {creatingSkill ? "Creating…" : "Create"}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>
    </div>
  );
}
