// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { EyeIcon, GitCompareIcon, PencilIcon, RotateCcwIcon, SaveIcon, Trash2Icon, XIcon } from "lucide-react";
import { toast } from "sonner";

import { Markdown } from "@/components/markdown";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Separator } from "@/components/ui/separator";
import { Switch } from "@/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { api } from "@/lib/api";
import type {
  Agent,
  AgentDetail,
  AgentTrigger,
  MCPServer,
  PromptVar,
  PromptVersion,
  Settings,
  SkillItem,
  Tool,
} from "@/lib/types";
import { cn } from "@/lib/utils";

// Host tools gated by the global traffic capture switch (kept in sync with
// traffic.SeedToolMetas): bindable, usable only while capture is on.
const TRAFFIC_TOOL_KEYS = new Set(["traffic_search", "traffic_get", "traffic_blob", "traffic_passive_scan"]);

export function AgentEditor({ agentKey, onSaved }: { agentKey: string; onSaved?: () => void }) {
  const [detail, setDetail] = React.useState<AgentDetail | null>(null);
  const [versions, setVersions] = React.useState<PromptVersion[]>([]);
  const [variables, setVariables] = React.useState<PromptVar[]>([]);
  const [mcpServers, setMcpServers] = React.useState<MCPServer[]>([]);
  const [skills, setSkills] = React.useState<SkillItem[]>([]);
  const [tools, setTools] = React.useState<Tool[]>([]);
  const [state, setState] = React.useState<"loading" | "ready" | "missing" | "unavailable">("loading");
  const request = React.useRef(0);
  const [viewVersion, setViewVersion] = React.useState<PromptVersion | null>(null);
  const [diffVersion, setDiffVersion] = React.useState<PromptVersion | null>(null);

  const [prompt, setPrompt] = React.useState("");
  const [visibleMcp, setVisibleMcp] = React.useState<number[]>([]);
  const [visibleSkills, setVisibleSkills] = React.useState<string[]>([]);
  const [preview, setPreview] = React.useState("");
  const [maxTurns, setMaxTurns] = React.useState("0");
  const [runSeconds, setRunSeconds] = React.useState("600");
  const [llmProfileId, setLlmProfileId] = React.useState("");
  const [llmProfiles, setLlmProfiles] = React.useState<NonNullable<AgentDetail["llm_profiles"]>>([]);
  const [webSearch, setWebSearch] = React.useState(false);
  const [interactiveShell, setInteractiveShell] = React.useState(false);
  const [wrapup, setWrapup] = React.useState("");
  const [wrapupDefault, setWrapupDefault] = React.useState("");
  const [wrapupTurns, setWrapupTurns] = React.useState("0");
  const [wrapupTurnsDefault, setWrapupTurnsDefault] = React.useState(5);
  const [taskTimeoutSupported, setTaskTimeoutSupported] = React.useState(false);
  const [taskTimeoutWrapup, setTaskTimeoutWrapup] = React.useState("");
  const [taskTimeoutDefault, setTaskTimeoutDefault] = React.useState("");
  const [taskTimeoutTurns, setTaskTimeoutTurns] = React.useState("0");
  const [taskTimeoutTurnsDefault, setTaskTimeoutTurnsDefault] = React.useState(5);
  const [settings, setSettings] = React.useState<Settings | null>(null);

  const [resources, setResources] = React.useState<"loading" | "ready" | "unavailable">("loading");
  const loadResources = React.useCallback(async () => {
    setResources("loading");
    try {
      const [servers, library, available, config] = await Promise.all([
        api.mcpServers(),
        api.skills(),
        api.tools(),
        api.settings(),
      ]);
      setMcpServers(servers);
      setSkills(library);
      setTools(available);
      setSettings(config);
      setResources("ready");
    } catch {
      setResources("unavailable");
    }
  }, []);
  React.useEffect(() => {
    void loadResources();
  }, [loadResources]);

  const captureOn = !!settings?.traffic_capture;
  const webSearchGlobalOn = !!settings?.web_search_enabled;

  const reload = React.useCallback(() => {
    const id = ++request.current;
    setState((previous) => (previous === "ready" ? previous : "loading"));
    api
      .getAgent(agentKey)
      .then((data) => {
        if (id !== request.current) return;
        setState("ready");
        setDetail(data);
        setPrompt(data.prompt ?? "");
        setVariables(data.variables ?? []);
        setVersions(data.versions ?? []);
        setVisibleMcp(data.visibility?.mcp ?? []);
        setVisibleSkills(data.visibility?.skill ?? []);
        setMaxTurns(String(data.agent?.max_turns ?? 0));
        setRunSeconds(String(data.agent?.run_seconds ?? 600));
        setLlmProfileId(data.agent?.llm_profile_id != null ? String(data.agent.llm_profile_id) : "");
        setLlmProfiles(data.llm_profiles ?? []);
        setWebSearch(!!data.agent?.web_search);
        setInteractiveShell(!!data.agent?.interactive_shell);
        setWrapup(data.wrapup_prompt ?? "");
        setWrapupDefault(data.wrapup_default ?? "");
        setWrapupTurns(String(data.wrapup_max_turns ?? 0));
        setWrapupTurnsDefault(data.wrapup_max_turns_default ?? 5);
        setTaskTimeoutSupported(!!data.task_timeout_wrapup_supported);
        setTaskTimeoutWrapup(data.task_timeout_wrapup_prompt ?? "");
        setTaskTimeoutDefault(data.task_timeout_wrapup_default ?? "");
        setTaskTimeoutTurns(String(data.task_timeout_wrapup_max_turns ?? 0));
        setTaskTimeoutTurnsDefault(data.task_timeout_wrapup_max_turns_default ?? 5);
      })
      .catch((cause: { status?: number }) => {
        if (id === request.current) setState(cause.status === 404 ? "missing" : "unavailable");
      });
  }, [agentKey]);

  React.useEffect(() => {
    reload();
    return () => {
      request.current++;
    };
  }, [reload]);

  async function doPreview() {
    try {
      const result = await api.previewAgentPrompt(agentKey, prompt);
      setPreview(result.error ? `Render error: ${result.error}` : result.rendered);
    } catch (error) {
      setPreview(`Preview failed: ${(error as Error).message}`);
    }
  }

  async function savePrompt() {
    try {
      const result = await api.saveAgentPrompt(agentKey, prompt);
      toast.success(`Saved as version v${result.version}`);
      reload();
      onSaved?.();
    } catch (error) {
      toast.error(`Save failed: ${(error as Error).message}`);
    }
  }

  async function resetPrompt() {
    try {
      const result = await api.resetAgentPrompt(agentKey);
      toast.success(`Restored to built-in default (v${result.version})`);
      reload();
    } catch (error) {
      toast.error(`Restore failed: ${(error as Error).message}`);
    }
  }

  async function saveWrapup() {
    try {
      const turns = Math.max(0, Math.floor(Number(wrapupTurns) || 0));
      await api.saveAgentWrapup(agentKey, wrapup, turns);
      toast.success(
        wrapup.trim() || turns > 0
          ? "Wrap-up config saved (takes effect on the next run)"
          : "Cleared; the built-in default will be used",
      );
      reload();
    } catch (error) {
      toast.error(`Save failed: ${(error as Error).message}`);
    }
  }

  async function resetWrapup() {
    try {
      await api.resetAgentWrapup(agentKey);
      toast.success("Restored to built-in default");
      reload();
    } catch (error) {
      toast.error(`Restore failed: ${(error as Error).message}`);
    }
  }

  async function saveTaskTimeoutWrapup() {
    try {
      const turns = Math.max(0, Math.floor(Number(taskTimeoutTurns) || 0));
      await api.saveAgentTaskTimeoutWrapup(agentKey, taskTimeoutWrapup, turns);
      toast.success("Task timeout wrap-up config saved (takes effect on the next run)");
      reload();
    } catch (error) {
      toast.error(`Save failed: ${(error as Error).message}`);
    }
  }

  async function resetTaskTimeoutWrapup() {
    try {
      await api.resetAgentTaskTimeoutWrapup(agentKey);
      toast.success("Restored to built-in default");
      reload();
    } catch (error) {
      toast.error(`Restore failed: ${(error as Error).message}`);
    }
  }

  async function saveConfig() {
    try {
      // Submit only the fields this agent shows, so hidden values stay untouched.
      const patch: Parameters<typeof api.saveAgentConfig>[1] = {
        llm_profile_id: llmProfileId === "" ? null : Number(llmProfileId),
      };
      if (showConfig) {
        patch.max_turns = Math.max(0, Math.floor(Number(maxTurns) || 0));
        patch.run_seconds = Math.max(0, Math.floor(Number(runSeconds) || 0));
      }
      if (showWebSearch) patch.web_search = webSearch;
      if (showInteractiveShell) patch.interactive_shell = interactiveShell;
      await api.saveAgentConfig(agentKey, patch);
      toast.success("Run config saved (effective immediately)");
      reload();
    } catch (error) {
      toast.error(`Save failed: ${(error as Error).message}`);
    }
  }

  // Optimistic visibility update, reverted when persistence fails.
  async function applyVisibility(nextMcp: number[], nextSkills: string[], message: string) {
    const previousMcp = visibleMcp;
    const previousSkills = visibleSkills;
    setVisibleMcp(nextMcp);
    setVisibleSkills(nextSkills);
    try {
      await api.setAgentVisibility(agentKey, nextMcp, nextSkills);
      toast.success(message);
      onSaved?.();
    } catch (error) {
      setVisibleMcp(previousMcp);
      setVisibleSkills(previousSkills);
      toast.error(`Save failed: ${(error as Error).message}`);
    }
  }

  function toggleMcp(id: number) {
    const on = visibleMcp.includes(id);
    const name = mcpServers.find((server) => server.id === id)?.name ?? String(id);
    void applyVisibility(
      on ? visibleMcp.filter((entry) => entry !== id) : [...visibleMcp, id],
      visibleSkills,
      `${on ? "Revoked" : "Granted"} MCP "${name}" visibility`,
    );
  }

  function toggleSkill(name: string) {
    const on = visibleSkills.includes(name);
    void applyVisibility(
      visibleMcp,
      on ? visibleSkills.filter((entry) => entry !== name) : [...visibleSkills, name],
      `${on ? "Revoked" : "Granted"} Skill "${name}" visibility`,
    );
  }

  async function toggleTool(tool: Tool) {
    const on = tool.agents.includes(agentKey);
    const nextAgents = on ? tool.agents.filter((key) => key !== agentKey) : [...tool.agents, agentKey];
    setTools((current) => current.map((entry) => (entry.key === tool.key ? { ...entry, agents: nextAgents } : entry)));
    try {
      await api.saveTool(tool.key, {
        description: tool.description,
        schema: tool.schema,
        agents: nextAgents,
        enabled: tool.enabled,
      });
      toast.success(`${on ? "Unbound" : "Bound"} tool "${tool.key}"`);
      onSaved?.();
    } catch (error) {
      toast.error(`Failed to save tool bindings: ${(error as Error).message}`);
      reload();
      api
        .tools()
        .then(setTools)
        .catch((error: Error) => toast.error(`Failed to reload tools: ${error.message}`));
    }
  }

  if (state === "missing") return <p className="p-4 text-sm">Agent not found: {agentKey}</p>;
  if (state === "unavailable")
    return (
      <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
        Could not load agent {agentKey}.{" "}
        <Button type="button" variant="outline" size="sm" onClick={reload}>
          Retry
        </Button>
      </div>
    );
  if (resources === "unavailable")
    return (
      <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
        Could not load agent resources.{" "}
        <Button type="button" variant="outline" size="sm" onClick={loadResources}>
          Retry
        </Button>
      </div>
    );
  if (!detail || state === "loading" || resources === "loading") return <p className="p-4 text-sm">Loading agent…</p>;

  // Config is meaningless for the conversational main agent and the fixed-budget
  // goals decomposer; every other agent honours it.
  const showConfig = agentKey !== "mainagent" && agentKey !== "goals";
  const showWebSearch = agentKey !== "goals";
  const showInteractiveShell = agentKey !== "goals";
  const isCustom = !!detail && !detail.agent?.builtin;

  return (
    <Tabs defaultValue="prompt" className="flex min-h-0 min-w-0 flex-1 flex-col">
      <div className="mx-4 mt-2 shrink-0 overflow-x-auto py-1">
        <TabsList className="h-auto w-max">
          <TabsTrigger value="prompt">Config &amp; Prompt</TabsTrigger>
          <TabsTrigger value="wrapup">Wrap-up Prompt</TabsTrigger>
          <TabsTrigger value="mcp">MCP</TabsTrigger>
          <TabsTrigger value="skill">Skill</TabsTrigger>
          <TabsTrigger value="tools">Tools</TabsTrigger>
          {isCustom && <TabsTrigger value="triggers">Triggers</TabsTrigger>}
        </TabsList>
      </div>

      <TabsContent value="prompt" className="min-h-0 flex-1 overflow-y-auto px-4 pb-4">
        <div className="grid gap-4">
          <div className="grid gap-3 rounded-md border p-3">
            <div className="grid gap-1.5">
              <Label htmlFor="llm-profile" className="text-xs">
                Default model (LLM profile)
              </Label>
              <div className="flex flex-wrap items-center gap-3">
                <Select
                  value={llmProfileId || "__follow__"}
                  onValueChange={(value) => setLlmProfileId(value === "__follow__" ? "" : value)}
                >
                  <SelectTrigger id="llm-profile" className="h-8 w-72">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="__follow__">Follow task / globally active profile</SelectItem>
                    {llmProfiles.map((profile) => (
                      <SelectItem key={profile.id} value={String(profile.id)}>
                        {profile.name} ({profile.model}){profile.is_default ? " · default" : ""}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                <span className="text-muted-foreground max-w-md text-xs">
                  Bind a fixed LLM profile to this Agent (click &quot;Save config&quot; to apply). Priority: Agent
                  binding &gt; task/session override &gt; global active.
                </span>
              </div>
            </div>
            <div className="flex flex-wrap items-end gap-3">
              {showConfig && (
                <>
                  <div className="grid gap-1.5">
                    <Label htmlFor="max-turns" className="text-xs">
                      Max loop turns (0 = unlimited)
                    </Label>
                    <Input
                      id="max-turns"
                      type="number"
                      min={0}
                      className="h-8 w-32"
                      value={maxTurns}
                      onChange={(event) => setMaxTurns(event.target.value)}
                    />
                  </div>
                  <div className="grid gap-1.5">
                    <Label htmlFor="run-seconds" className="text-xs">
                      Run duration (seconds, 0 = unlimited)
                    </Label>
                    <Input
                      id="run-seconds"
                      type="number"
                      min={0}
                      className="h-8 w-32"
                      value={runSeconds}
                      onChange={(event) => setRunSeconds(event.target.value)}
                    />
                  </div>
                </>
              )}
              <Button size="sm" variant="outline" onClick={saveConfig}>
                <SaveIcon /> Save config
              </Button>
            </div>
            {showWebSearch && (
              <div className="flex items-center gap-3 border-t pt-3">
                <Switch
                  id="web-search"
                  checked={webSearch}
                  disabled={!webSearchGlobalOn}
                  onCheckedChange={setWebSearch}
                />
                <div className="grid gap-0.5">
                  <Label htmlFor="web-search" className="text-sm">
                    Web search
                  </Label>
                  <span className="text-muted-foreground text-xs">
                    {webSearchGlobalOn
                      ? "Once enabled for this Agent (click Save above to apply), web_search can search the internet"
                      : "Enable web search in System settings and configure a backend before enabling it here"}
                  </span>
                </div>
              </div>
            )}
            {showInteractiveShell && (
              <div className="flex items-center gap-3 border-t pt-3">
                <Switch id="interactive-shell" checked={interactiveShell} onCheckedChange={setInteractiveShell} />
                <div className="grid gap-0.5">
                  <Label htmlFor="interactive-shell" className="text-sm">
                    Interactive shell
                  </Label>
                  <span className="text-muted-foreground text-xs">
                    Once enabled for this Agent (click Save above to apply), persistent PTY session tools
                    (shell_open/send/read/close/list) can drive interactive programs such as msfconsole/ssh/REPL
                  </span>
                </div>
              </div>
            )}
          </div>

          <div className="grid gap-2">
            <Label className="text-muted-foreground text-xs">
              Variables (click to insert a placeholder; replaced with runtime data when rendered)
            </Label>
            <div className="flex flex-wrap gap-2">
              {variables.map((variable) => (
                <Tooltip key={variable.name}>
                  <TooltipTrigger asChild>
                    <button
                      type="button"
                      onClick={() => setPrompt((current) => `${current}{{.${variable.name}}}`)}
                      className="hover:bg-muted bg-muted/40 inline-flex items-center gap-1 rounded-md border px-2 py-1 font-mono text-xs"
                    >
                      {`{{.${variable.name}}}`}
                      <Badge variant="secondary" className="px-1 py-0 text-[10px]">
                        {variable.source}
                      </Badge>
                    </button>
                  </TooltipTrigger>
                  <TooltipContent className="max-w-xs">
                    <p className="font-medium">{variable.description}</p>
                    <p className="text-muted-foreground mt-1">Example: {variable.example}</p>
                  </TooltipContent>
                </Tooltip>
              ))}
              {variables.length === 0 && <span className="text-muted-foreground text-xs">(no variables)</span>}
            </div>
          </div>

          <Textarea
            className="font-mono text-xs"
            rows={16}
            value={prompt}
            placeholder="Leave empty to use the built-in default prompt"
            onChange={(event) => setPrompt(event.target.value)}
          />

          <div className="flex flex-wrap gap-2">
            <Dialog>
              <DialogTrigger asChild>
                <Button variant="outline" size="sm" onClick={doPreview}>
                  <EyeIcon /> Render preview
                </Button>
              </DialogTrigger>
              <DialogContent className="sm:max-w-2xl">
                <DialogHeader>
                  <DialogTitle>Render preview</DialogTitle>
                  <DialogDescription>
                    All {`{{.Var}}`} have been replaced by the backend with sample values.
                  </DialogDescription>
                </DialogHeader>
                <div className="bg-muted/30 max-h-[60vh] overflow-auto rounded-md border p-3">
                  <Markdown text={preview} />
                </div>
              </DialogContent>
            </Dialog>
            <Button size="sm" onClick={savePrompt}>
              <SaveIcon /> Save as new version
            </Button>
            <Button variant="outline" size="sm" onClick={resetPrompt}>
              <RotateCcwIcon /> Restore default
            </Button>
          </div>

          <Separator />
          <div className="grid gap-2">
            <Label className="text-muted-foreground text-xs">Version history</Label>
            <ul className="grid gap-1">
              {versions.map((version, index) => (
                <li
                  key={version.version}
                  className="hover:bg-muted/50 flex items-center gap-2 rounded-md px-1 py-0.5 text-xs"
                >
                  <span className="shrink-0 font-mono">v{version.version}</span>
                  {index === 0 && (
                    <Badge variant="secondary" className="shrink-0 px-1.5 py-0">
                      Current
                    </Badge>
                  )}
                  <span className="text-muted-foreground flex-1 truncate">{version.note}</span>
                  {version.ts && (
                    <span className="text-muted-foreground/60 shrink-0 tabular-nums">
                      {new Date(version.ts).toLocaleDateString("en-US", {
                        month: "2-digit",
                        day: "2-digit",
                        hour: "2-digit",
                        minute: "2-digit",
                      })}
                    </span>
                  )}
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    className="size-6 shrink-0"
                    onClick={() => setViewVersion(version)}
                  >
                    <EyeIcon className="size-3" />
                  </Button>
                  {index > 0 && versions[0] && (
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      className="size-6 shrink-0"
                      onClick={() => setDiffVersion(version)}
                    >
                      <GitCompareIcon className="size-3" />
                    </Button>
                  )}
                </li>
              ))}
              {versions.length === 0 && (
                <li className="text-muted-foreground text-xs">(no saved versions; using the built-in default)</li>
              )}
            </ul>
          </div>

          <Dialog
            open={!!viewVersion}
            onOpenChange={(open) => {
              if (!open) setViewVersion(null);
            }}
          >
            <DialogContent className="sm:max-w-2xl">
              <DialogHeader>
                <DialogTitle>
                  v{viewVersion?.version}
                  {viewVersion?.version === versions[0]?.version && (
                    <Badge variant="secondary" className="ml-2 px-1.5 py-0 align-middle">
                      Current
                    </Badge>
                  )}
                </DialogTitle>
                <DialogDescription>
                  {viewVersion?.note || "(no note)"}
                  {viewVersion?.ts && (
                    <span className="text-muted-foreground/60 ml-2">
                      {new Date(viewVersion.ts).toLocaleString("en-US")}
                    </span>
                  )}
                </DialogDescription>
              </DialogHeader>
              <pre className="bg-muted max-h-[55vh] overflow-auto rounded-md p-3 font-mono text-xs whitespace-pre-wrap">
                {viewVersion?.template_text || "(empty)"}
              </pre>
              <div className="flex justify-end gap-2">
                {viewVersion && viewVersion.version !== versions[0]?.version && (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => {
                      if (viewVersion) {
                        setDiffVersion(viewVersion);
                        setViewVersion(null);
                      }
                    }}
                  >
                    <GitCompareIcon className="mr-1 size-3.5" /> Compare with current
                  </Button>
                )}
                <Button
                  size="sm"
                  onClick={() => {
                    if (viewVersion) {
                      setPrompt(viewVersion.template_text);
                      setViewVersion(null);
                      toast.success(
                        `Loaded v${viewVersion.version} into the editor; click "Save as new version" to confirm`,
                      );
                    }
                  }}
                >
                  Load into editor
                </Button>
              </div>
            </DialogContent>
          </Dialog>

          <Dialog
            open={!!diffVersion}
            onOpenChange={(open) => {
              if (!open) setDiffVersion(null);
            }}
          >
            <DialogContent className="sm:max-w-3xl">
              <DialogHeader>
                <DialogTitle>
                  Version diff: v{diffVersion?.version} → v{versions[0]?.version} (current)
                </DialogTitle>
                <DialogDescription>
                  <span className="inline-flex items-center gap-3 text-xs">
                    <span className="rounded bg-red-500/15 px-1.5 py-0.5 text-red-600 dark:text-red-400">
                      - removed
                    </span>
                    <span className="rounded bg-green-500/15 px-1.5 py-0.5 text-green-600 dark:text-green-400">
                      + added
                    </span>
                  </span>
                </DialogDescription>
              </DialogHeader>
              <DiffView oldText={diffVersion?.template_text ?? ""} newText={versions[0]?.template_text ?? ""} />
            </DialogContent>
          </Dialog>
        </div>
      </TabsContent>

      <TabsContent value="wrapup" className="min-h-0 flex-1 overflow-y-auto px-4 pb-4">
        <div className="grid gap-3">
          <p className="text-muted-foreground text-xs leading-relaxed">
            When this Agent is terminated due to <b>timeout</b> or <b>exhausted turns</b>, the system injects this
            &quot;wrap-up prompt&quot; for one wrap-up round: it first writes back anything identified but not yet
            stored, then outputs a one-line summary (to avoid an abrupt ending). Leave empty to use the built-in
            default.
          </p>
          <div className="flex items-center gap-2">
            <Label className="text-xs">Wrap-up prompt body</Label>
            {wrapup.trim() ? (
              <Badge variant="secondary" className="px-1.5 py-0">
                Custom
              </Badge>
            ) : (
              <Badge variant="outline" className="px-1.5 py-0">
                Using built-in default
              </Badge>
            )}
          </div>
          <Textarea
            className="font-mono text-xs"
            rows={10}
            value={wrapup}
            placeholder={wrapupDefault || "Leave empty to use the built-in default wrap-up prompt"}
            onChange={(event) => setWrapup(event.target.value)}
          />
          <div className="grid gap-1.5">
            <Label htmlFor="wrapup-turns" className="text-xs">
              Wrap-up turns (max turns for the wrap-up phase itself; 0 = built-in default of {wrapupTurnsDefault} turns)
            </Label>
            <Input
              id="wrapup-turns"
              type="number"
              min={0}
              className="h-8 w-32"
              value={wrapupTurns}
              onChange={(event) => setWrapupTurns(event.target.value)}
            />
          </div>
          <div className="flex gap-2">
            <Button size="sm" onClick={saveWrapup}>
              Save
            </Button>
            <Button size="sm" variant="outline" onClick={resetWrapup}>
              Restore default
            </Button>
          </div>
          {wrapupDefault && (
            <>
              <Separator />
              <div className="grid gap-1.5">
                <Label className="text-muted-foreground text-xs">Built-in default (read-only, for reference)</Label>
                <pre className="text-muted-foreground bg-muted/30 max-h-40 overflow-y-auto rounded-md border p-2 text-xs whitespace-pre-wrap">
                  {wrapupDefault}
                </pre>
              </div>
            </>
          )}

          {taskTimeoutSupported && (
            <>
              <Separator className="my-2" />
              <p className="text-muted-foreground text-xs leading-relaxed">
                <b>Task timeout wrap-up</b> (<b>separate</b> from the per-run wrap-up above): injected when the{" "}
                <b>entire task</b> hits its timeout cap and is about to end. Its semantics are often the opposite of
                per-run (e.g. planner: per-run says &quot;don&apos;t stop, keep planning&quot;, task timeout says
                &quot;time&apos;s up, stop and make the final call&quot;). Leave empty to use the built-in default.
              </p>
              <div className="flex items-center gap-2">
                <Label className="text-xs">Task timeout wrap-up prompt body</Label>
                {taskTimeoutWrapup.trim() ? (
                  <Badge variant="secondary" className="px-1.5 py-0">
                    Custom
                  </Badge>
                ) : (
                  <Badge variant="outline" className="px-1.5 py-0">
                    Using built-in default
                  </Badge>
                )}
              </div>
              <Textarea
                className="font-mono text-xs"
                rows={10}
                value={taskTimeoutWrapup}
                placeholder={
                  taskTimeoutDefault || "Leave empty to use the built-in default task timeout wrap-up prompt"
                }
                onChange={(event) => setTaskTimeoutWrapup(event.target.value)}
              />
              <div className="grid gap-1.5">
                <Label htmlFor="tt-turns" className="text-xs">
                  Wrap-up turns (0 = built-in default of {taskTimeoutTurnsDefault} turns)
                </Label>
                <Input
                  id="tt-turns"
                  type="number"
                  min={0}
                  className="h-8 w-32"
                  value={taskTimeoutTurns}
                  onChange={(event) => setTaskTimeoutTurns(event.target.value)}
                />
              </div>
              <div className="flex gap-2">
                <Button size="sm" onClick={saveTaskTimeoutWrapup}>
                  Save
                </Button>
                <Button size="sm" variant="outline" onClick={resetTaskTimeoutWrapup}>
                  Restore default
                </Button>
              </div>
              {taskTimeoutDefault && (
                <div className="grid gap-1.5">
                  <Label className="text-muted-foreground text-xs">Built-in default (read-only, for reference)</Label>
                  <pre className="text-muted-foreground bg-muted/30 max-h-40 overflow-y-auto rounded-md border p-2 text-xs whitespace-pre-wrap">
                    {taskTimeoutDefault}
                  </pre>
                </div>
              )}
            </>
          )}
        </div>
      </TabsContent>

      <TabsContent value="mcp" className="min-h-0 flex-1 overflow-y-auto px-4 pb-4">
        <p className="text-muted-foreground mb-3 text-xs">Check the MCP servers visible to this Agent.</p>
        <div className="grid gap-2">
          {mcpServers.map((server) => (
            <label key={server.id} className="flex items-center gap-2 rounded-md border p-2 text-sm">
              <Checkbox checked={visibleMcp.includes(server.id)} onCheckedChange={() => toggleMcp(server.id)} />
              {server.name}
              <span className="text-muted-foreground ml-auto text-xs">{server.transport}</span>
            </label>
          ))}
          {mcpServers.length === 0 && <span className="text-muted-foreground text-xs">(no MCP servers)</span>}
        </div>
      </TabsContent>

      <TabsContent value="skill" className="min-h-0 flex-1 overflow-y-auto px-4 pb-4">
        <p className="text-muted-foreground mb-3 text-xs">Check the Skills visible to this Agent.</p>
        <div className="grid gap-2">
          {skills.map((skill) => (
            <label key={skill.name} className="flex items-center gap-2 rounded-md border p-2 text-sm">
              <Checkbox checked={visibleSkills.includes(skill.name)} onCheckedChange={() => toggleSkill(skill.name)} />
              <span className="font-mono text-xs">{skill.name}</span>
              {skill.description && (
                <span className="text-muted-foreground ml-auto truncate text-xs">{skill.description}</span>
              )}
            </label>
          ))}
          {skills.length === 0 && <span className="text-muted-foreground text-xs">(no Skills)</span>}
        </div>
      </TabsContent>

      <TabsContent value="tools" className="min-h-0 flex-1 overflow-y-auto px-4 pb-4">
        <p className="text-muted-foreground mb-3 text-xs">Check the built-in tools bound to this Agent.</p>
        <div className="grid gap-2">
          {tools.map((tool) => {
            const isTraffic = TRAFFIC_TOOL_KEYS.has(tool.key);
            const gated = isTraffic && !captureOn;
            return (
              <label
                key={tool.key}
                className={cn("flex items-center gap-2 rounded-md border p-2 text-sm", gated && "opacity-60")}
              >
                <Checkbox
                  checked={tool.agents.includes(agentKey)}
                  disabled={gated}
                  onCheckedChange={() => toggleTool(tool)}
                />
                <span className="font-mono text-xs">{tool.key}</span>
                {isTraffic && (
                  <Badge variant="secondary" className="px-1 py-0 text-[9px]">
                    Traffic
                  </Badge>
                )}
                {!tool.enabled && (
                  <Badge variant="outline" className="text-destructive px-1 py-0 text-[9px]">
                    Disabled
                  </Badge>
                )}
                {gated ? (
                  <span className="text-muted-foreground ml-auto text-xs">Requires traffic capture</span>
                ) : (
                  tool.description && (
                    <span className="text-muted-foreground ml-auto line-clamp-1 max-w-[55%] text-xs">
                      {tool.description}
                    </span>
                  )
                )}
              </label>
            );
          })}
          {tools.length === 0 && <span className="text-muted-foreground text-xs">(no tools)</span>}
        </div>
      </TabsContent>

      {isCustom && (
        <TabsContent value="triggers" className="min-h-0 flex-1 overflow-y-auto px-4 pb-4">
          <AgentTriggersTab agentKey={agentKey} agent={detail?.agent} />
        </TabsContent>
      )}
    </Tabs>
  );
}

type DiffLine = { type: "same" | "add" | "del"; text: string };

function computeDiff(oldText: string, newText: string): DiffLine[] {
  const before = oldText.split("\n");
  const after = newText.split("\n");
  const rows = before.length;
  const columns = after.length;
  const matrix: number[][] = Array.from({ length: rows + 1 }, () => new Array(columns + 1).fill(0));
  for (let i = 1; i <= rows; i++) {
    for (let j = 1; j <= columns; j++) {
      matrix[i][j] =
        before[i - 1] === after[j - 1] ? matrix[i - 1][j - 1] + 1 : Math.max(matrix[i - 1][j], matrix[i][j - 1]);
    }
  }
  const result: DiffLine[] = [];
  let i = rows;
  let j = columns;
  while (i > 0 || j > 0) {
    if (i > 0 && j > 0 && before[i - 1] === after[j - 1]) {
      result.unshift({ type: "same", text: before[i - 1] });
      i--;
      j--;
    } else if (j > 0 && (i === 0 || matrix[i][j - 1] >= matrix[i - 1][j])) {
      result.unshift({ type: "add", text: after[j - 1] });
      j--;
    } else {
      result.unshift({ type: "del", text: before[i - 1] });
      i--;
    }
  }
  return result;
}

function DiffView({ oldText, newText }: { oldText: string; newText: string }) {
  const lines = React.useMemo(() => computeDiff(oldText, newText), [oldText, newText]);
  return (
    <pre className="bg-muted/30 max-h-[60vh] overflow-auto rounded-md border p-2 font-mono text-xs leading-5">
      {lines.map((line, index) => (
        <div
          key={index}
          className={cn(
            "px-1 whitespace-pre-wrap",
            line.type === "del" && "bg-red-500/15 text-red-700 dark:text-red-400",
            line.type === "add" && "bg-green-500/15 text-green-700 dark:text-green-400",
            line.type === "same" && "text-muted-foreground",
          )}
        >
          <span className="mr-1 opacity-50 select-none">
            {line.type === "del" ? "-" : line.type === "add" ? "+" : " "}
          </span>
          {line.text}
        </div>
      ))}
    </pre>
  );
}

function AgentTriggersTab({ agentKey, agent }: { agentKey: string; agent?: Agent }) {
  const [triggers, setTriggers] = React.useState<AgentTrigger[]>([]);
  const [tools, setTools] = React.useState<Tool[]>([]);
  const [runMode, setRunMode] = React.useState<"serial" | "parallel">(agent?.trigger_run_mode ?? "serial");
  const [mergeMode, setMergeMode] = React.useState<"by_task" | "all" | "none">(agent?.trigger_merge_mode ?? "all");
  const [maxParallel, setMaxParallel] = React.useState(String(agent?.trigger_max_parallel ?? 5));

  React.useEffect(() => {
    setRunMode(agent?.trigger_run_mode ?? "serial");
    setMergeMode(agent?.trigger_merge_mode ?? "all");
    setMaxParallel(String(agent?.trigger_max_parallel ?? 5));
  }, [agent?.trigger_run_mode, agent?.trigger_merge_mode, agent?.trigger_max_parallel]);

  async function saveBehavior(patch: {
    trigger_run_mode?: "serial" | "parallel";
    trigger_merge_mode?: "by_task" | "all" | "none";
    trigger_max_parallel?: number;
  }) {
    try {
      await api.saveAgentConfig(agentKey, patch);
    } catch (error) {
      toast.error(`Failed to save policy: ${(error as Error).message}`);
    }
  }

  const [onInterval, setOnInterval] = React.useState(false);
  const [intervalSeconds, setIntervalSeconds] = React.useState("60");
  const [onFinding, setOnFinding] = React.useState(false);
  const [onGoalMet, setOnGoalMet] = React.useState(false);
  const [onTaskTimeout, setOnTaskTimeout] = React.useState(false);
  const [onToolCall, setOnToolCall] = React.useState(false);
  const [onTaskCreate, setOnTaskCreate] = React.useState(false);
  const [intervalMessage, setIntervalMessage] = React.useState("");
  const [findingMessage, setFindingMessage] = React.useState("");
  const [goalMessage, setGoalMessage] = React.useState("");
  const [taskTimeoutMessage, setTaskTimeoutMessage] = React.useState("");
  const [toolCallMessage, setToolCallMessage] = React.useState("");
  const [taskCreateMessage, setTaskCreateMessage] = React.useState("");
  const [toolNames, setToolNames] = React.useState<string[]>([]);
  const [saving, setSaving] = React.useState(false);
  const [editingId, setEditingId] = React.useState<number | null>(null);

  const reload = React.useCallback(() => {
    api
      .agentTriggers(agentKey)
      .then(setTriggers)
      .catch(() => setTriggers([]));
  }, [agentKey]);

  React.useEffect(() => {
    reload();
  }, [reload]);

  React.useEffect(() => {
    api
      .tools()
      .then(setTools)
      .catch(() => setTools([]));
  }, []);

  function toggleTool(key: string) {
    setToolNames((current) => (current.includes(key) ? current.filter((entry) => entry !== key) : [...current, key]));
  }

  function resetForm() {
    setEditingId(null);
    setOnInterval(false);
    setIntervalSeconds("60");
    setOnFinding(false);
    setOnGoalMet(false);
    setOnTaskTimeout(false);
    setOnToolCall(false);
    setOnTaskCreate(false);
    setIntervalMessage("");
    setFindingMessage("");
    setGoalMessage("");
    setTaskTimeoutMessage("");
    setToolCallMessage("");
    setTaskCreateMessage("");
    setToolNames([]);
  }

  function startEdit(trigger: AgentTrigger) {
    setEditingId(trigger.id);
    setOnInterval(trigger.interval_sec > 0);
    setIntervalSeconds(trigger.interval_sec > 0 ? String(trigger.interval_sec) : "60");
    setOnFinding(trigger.on_finding);
    setOnGoalMet(trigger.on_goal_met);
    setOnTaskTimeout(trigger.on_task_timeout);
    setOnToolCall(trigger.on_tool_call);
    setOnTaskCreate(trigger.on_task_create);
    setIntervalMessage(trigger.interval_message);
    setFindingMessage(trigger.finding_message);
    setGoalMessage(trigger.goal_message);
    setTaskTimeoutMessage(trigger.task_timeout_message);
    setToolCallMessage(trigger.tool_call_message);
    setTaskCreateMessage(trigger.task_create_message);
    setToolNames(trigger.tool_names ?? []);
  }

  async function submit() {
    const interval = onInterval ? Math.max(1, Math.floor(Number(intervalSeconds) || 0)) : 0;
    if (interval === 0 && !onFinding && !onGoalMet && !onTaskTimeout && !onToolCall && !onTaskCreate) {
      toast.error("Select at least one trigger condition");
      return;
    }
    if (onToolCall && toolNames.length === 0) {
      toast.error("Tool-call triggers require at least one tool");
      return;
    }
    const body = {
      interval_sec: interval,
      on_finding: onFinding,
      on_goal_met: onGoalMet,
      on_task_timeout: onTaskTimeout,
      on_tool_call: onToolCall,
      on_task_create: onTaskCreate,
      interval_message: intervalMessage.trim(),
      finding_message: findingMessage.trim(),
      goal_message: goalMessage.trim(),
      task_timeout_message: taskTimeoutMessage.trim(),
      tool_call_message: toolCallMessage.trim(),
      task_create_message: taskCreateMessage.trim(),
      tool_names: onToolCall ? toolNames : [],
    };
    setSaving(true);
    try {
      if (editingId != null) {
        const current = triggers.find((trigger) => trigger.id === editingId);
        await api.updateTrigger(editingId, { ...body, enabled: current?.enabled ?? true });
        toast.success("Changes saved");
      } else {
        await api.createTrigger(agentKey, { ...body, enabled: true });
        toast.success("Trigger added");
      }
      resetForm();
      reload();
    } catch (error) {
      toast.error(`${editingId != null ? "Save failed: " : "Add failed: "}${(error as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  async function toggleEnabled(trigger: AgentTrigger) {
    try {
      await api.updateTrigger(trigger.id, {
        enabled: !trigger.enabled,
        interval_sec: trigger.interval_sec,
        on_finding: trigger.on_finding,
        on_goal_met: trigger.on_goal_met,
        on_task_timeout: trigger.on_task_timeout,
        on_tool_call: trigger.on_tool_call,
        on_task_create: trigger.on_task_create,
        interval_message: trigger.interval_message,
        finding_message: trigger.finding_message,
        goal_message: trigger.goal_message,
        task_timeout_message: trigger.task_timeout_message,
        tool_call_message: trigger.tool_call_message,
        task_create_message: trigger.task_create_message,
        tool_names: trigger.tool_names,
      });
      reload();
    } catch (error) {
      toast.error(`Save failed: ${(error as Error).message}`);
    }
  }

  async function remove(id: number) {
    try {
      await api.deleteTrigger(id);
      if (editingId === id) resetForm();
      reload();
    } catch (error) {
      toast.error(`Delete failed: ${(error as Error).message}`);
    }
  }

  function condLabel(trigger: AgentTrigger): string {
    const parts: string[] = [];
    if (trigger.interval_sec > 0) parts.push(`every ${trigger.interval_sec}s`);
    if (trigger.on_finding) parts.push("finding found");
    if (trigger.on_goal_met) parts.push("goal met");
    if (trigger.on_task_timeout) parts.push("task timeout");
    if (trigger.on_tool_call) parts.push(`tool call (${trigger.tool_names.length})`);
    if (trigger.on_task_create) parts.push("task created");
    return parts.join(" · ") || "(no conditions)";
  }

  return (
    <div className="grid gap-4">
      <p className="text-muted-foreground text-xs">
        Triggers make this custom Agent run automatically: each trigger <b>starts a new conversation</b> (visible on the
        Chat page). Multiple trigger conditions can be selected; the system automatically appends &quot;why this fired +
        related task/finding/goal&quot; to the base message you write.
      </p>

      <div className="grid gap-3 rounded-md border p-3">
        <Label className="text-muted-foreground text-xs">
          Post-trigger handling policy (how triggers are queued/merged to run)
        </Label>
        <div className="flex flex-wrap items-center gap-4">
          <div className="grid gap-1">
            <Label className="text-xs">Run mode</Label>
            <Select
              value={runMode}
              onValueChange={(value) => {
                const mode = value as "serial" | "parallel";
                setRunMode(mode);
                void saveBehavior({ trigger_run_mode: mode });
              }}
            >
              <SelectTrigger size="sm" className="h-8 w-40">
                <SelectValue />
              </SelectTrigger>
              <SelectContent position="popper">
                <SelectItem value="serial">Serial (queued, one at a time)</SelectItem>
                <SelectItem value="parallel">Parallel (independent concurrent sessions)</SelectItem>
              </SelectContent>
            </Select>
          </div>

          <div className="grid gap-1">
            <Label className="text-xs">Merge mode</Label>
            <Select
              value={mergeMode}
              disabled={runMode === "parallel"}
              onValueChange={(value) => {
                const mode = value as "by_task" | "all" | "none";
                setMergeMode(mode);
                void saveBehavior({ trigger_merge_mode: mode });
              }}
            >
              <SelectTrigger size="sm" className="h-8 w-44">
                <SelectValue />
              </SelectTrigger>
              <SelectContent position="popper">
                <SelectItem value="by_task">Merge by task</SelectItem>
                <SelectItem value="all">Merge all into one</SelectItem>
                <SelectItem value="none">No merge</SelectItem>
              </SelectContent>
            </Select>
          </div>

          {runMode === "parallel" && (
            <div className="grid gap-1">
              <Label htmlFor="tr-maxpar" className="text-xs">
                Max concurrency (0 = unlimited)
              </Label>
              <Input
                id="tr-maxpar"
                type="number"
                min={0}
                className="h-8 w-28"
                value={maxParallel}
                onChange={(event) => setMaxParallel(event.target.value)}
                onBlur={() => {
                  const value = Math.max(0, Math.floor(Number(maxParallel) || 0));
                  setMaxParallel(String(value));
                  void saveBehavior({ trigger_max_parallel: value });
                }}
              />
            </div>
          )}
        </div>
        <p className="text-muted-foreground text-xs">
          {runMode === "parallel"
            ? "Parallel: each trigger immediately starts its own concurrent session, no merging; triggers beyond the max concurrency queue for a free slot."
            : mergeMode === "by_task"
              ? "Serial · merge by task: one run at a time per agent; queued events for the same task merge into one conversation."
              : mergeMode === "all"
                ? "Serial · merge all: one run at a time per agent; when dequeuing, all currently queued triggers merge into one conversation."
                : "Serial · no merge: one run at a time per agent; each trigger gets its own conversation."}
        </p>
      </div>

      <div className="grid gap-3 rounded-md border p-3">
        <Label className="text-muted-foreground text-xs">
          {editingId != null
            ? `Edit trigger #${editingId} (click "Save changes" when done)`
            : "New trigger (each condition can have its own user message)"}
        </Label>

        <div className="grid gap-1.5">
          <label className="flex items-center gap-2 text-sm">
            <Checkbox checked={onInterval} onCheckedChange={(value) => setOnInterval(!!value)} /> Scheduled trigger
          </label>
          {onInterval && (
            <div className="grid gap-1.5">
              <div className="flex items-center gap-2">
                <Label htmlFor="tr-interval" className="text-xs">
                  Every
                </Label>
                <Input
                  id="tr-interval"
                  type="number"
                  min={1}
                  className="h-8 w-24"
                  value={intervalSeconds}
                  onChange={(event) => setIntervalSeconds(event.target.value)}
                />
                <span className="text-muted-foreground text-xs">seconds</span>
              </div>
              <Textarea
                className="text-xs"
                rows={2}
                value={intervalMessage}
                placeholder="Message sent to the agent when the schedule fires, e.g. inspect all tasks"
                onChange={(event) => setIntervalMessage(event.target.value)}
              />
            </div>
          )}
        </div>

        <div className="grid gap-1.5">
          <label className="flex items-center gap-2 text-sm">
            <Checkbox checked={onFinding} onCheckedChange={(value) => setOnFinding(!!value)} /> Trigger on finding
          </label>
          {onFinding && (
            <Textarea
              className="text-xs"
              rows={2}
              value={findingMessage}
              placeholder="Message sent to the agent when a finding is found (the system attaches task and finding details)"
              onChange={(event) => setFindingMessage(event.target.value)}
            />
          )}
        </div>

        <div className="grid gap-1.5">
          <label className="flex items-center gap-2 text-sm">
            <Checkbox checked={onGoalMet} onCheckedChange={(value) => setOnGoalMet(!!value)} /> Trigger on goal met
          </label>
          {onGoalMet && (
            <Textarea
              className="text-xs"
              rows={2}
              value={goalMessage}
              placeholder="Message sent to the agent when a goal is met (the system attaches the task and the met goal)"
              onChange={(event) => setGoalMessage(event.target.value)}
            />
          )}
        </div>

        <div className="grid gap-1.5">
          <label className="flex items-center gap-2 text-sm">
            <Checkbox checked={onTaskTimeout} onCheckedChange={(value) => setOnTaskTimeout(!!value)} /> Trigger on task
            timeout
          </label>
          {onTaskTimeout && (
            <Textarea
              className="text-xs"
              rows={2}
              value={taskTimeoutMessage}
              placeholder="Message sent to the agent on task timeout (the system attaches the task id and goals)"
              onChange={(event) => setTaskTimeoutMessage(event.target.value)}
            />
          )}
        </div>

        <div className="grid gap-1.5">
          <label className="flex items-center gap-2 text-sm">
            <Checkbox checked={onToolCall} onCheckedChange={(value) => setOnToolCall(!!value)} /> Trigger on tool call
          </label>
          {onToolCall && (
            <div className="grid gap-1.5">
              <div className="text-muted-foreground text-xs">
                Select the tools to watch (at least one); each time these tools finish a <b>call</b> during task
                execution, a trigger fires. {toolNames.length} selected.
              </div>
              <div className="max-h-40 overflow-y-auto rounded-md border p-2">
                {tools.length === 0 && <span className="text-muted-foreground text-xs">(tool list is empty)</span>}
                <div className="grid gap-1">
                  {tools.map((tool) => (
                    <label key={tool.key} className="flex items-start gap-2 text-xs">
                      <Checkbox
                        className="mt-0.5"
                        checked={toolNames.includes(tool.key)}
                        onCheckedChange={() => toggleTool(tool.key)}
                      />
                      <span className="min-w-0">
                        <span className="font-medium">{tool.key}</span>
                        {tool.description && (
                          <span className="text-muted-foreground line-clamp-1"> {tool.description}</span>
                        )}
                      </span>
                    </label>
                  ))}
                </div>
              </div>
              <Textarea
                className="text-xs"
                rows={2}
                value={toolCallMessage}
                placeholder="Message sent to the agent when a tool is called (the system attaches task info, tool input and output)"
                onChange={(event) => setToolCallMessage(event.target.value)}
              />
            </div>
          )}
        </div>

        <div className="grid gap-1.5">
          <label className="flex items-center gap-2 text-sm">
            <Checkbox checked={onTaskCreate} onCheckedChange={(value) => setOnTaskCreate(!!value)} /> Trigger on task
            created
          </label>
          {onTaskCreate && (
            <Textarea
              className="text-xs"
              rows={2}
              value={taskCreateMessage}
              placeholder="Message sent to the agent when a task is created (the system attaches the task id and goals)"
              onChange={(event) => setTaskCreateMessage(event.target.value)}
            />
          )}
        </div>

        <div className="flex items-center gap-2">
          <Button size="sm" onClick={submit} disabled={saving}>
            <SaveIcon /> {editingId != null ? "Save changes" : "Add trigger"}
          </Button>
          {editingId != null && (
            <Button size="sm" variant="ghost" onClick={resetForm} disabled={saving}>
              <XIcon /> Cancel edit
            </Button>
          )}
        </div>
      </div>

      <div className="grid gap-2">
        <Label className="text-muted-foreground text-xs">Existing triggers</Label>
        {triggers.length === 0 && <span className="text-muted-foreground text-xs">(none)</span>}
        {triggers.map((trigger) => (
          <div
            key={trigger.id}
            className={cn(
              "flex items-start gap-2 rounded-md border p-2 text-sm",
              editingId === trigger.id && "border-primary bg-primary/5",
            )}
          >
            <Switch checked={trigger.enabled} onCheckedChange={() => toggleEnabled(trigger)} className="mt-0.5" />
            <div className="min-w-0 flex-1">
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="font-medium">{condLabel(trigger)}</span>
                {!trigger.enabled && (
                  <Badge variant="outline" className="text-destructive px-1 py-0 text-[9px]">
                    Disabled
                  </Badge>
                )}
              </div>
              <div className="text-muted-foreground grid gap-0.5 text-xs">
                {trigger.interval_sec > 0 && trigger.interval_message && (
                  <div className="line-clamp-1">Schedule: {trigger.interval_message}</div>
                )}
                {trigger.on_finding && trigger.finding_message && (
                  <div className="line-clamp-1">Finding: {trigger.finding_message}</div>
                )}
                {trigger.on_goal_met && trigger.goal_message && (
                  <div className="line-clamp-1">Goal: {trigger.goal_message}</div>
                )}
                {trigger.on_task_timeout && trigger.task_timeout_message && (
                  <div className="line-clamp-1">Timeout: {trigger.task_timeout_message}</div>
                )}
                {trigger.on_task_create && trigger.task_create_message && (
                  <div className="line-clamp-1">Task created: {trigger.task_create_message}</div>
                )}
                {trigger.on_tool_call && (
                  <>
                    <div className="line-clamp-1">Tools: {trigger.tool_names.join(", ") || "(none selected)"}</div>
                    {trigger.tool_call_message && (
                      <div className="line-clamp-1">Message: {trigger.tool_call_message}</div>
                    )}
                  </>
                )}
              </div>
            </div>
            <Button
              variant="ghost"
              size="icon-sm"
              className="text-muted-foreground hover:text-foreground"
              onClick={() => startEdit(trigger)}
              title="Edit"
            >
              <PencilIcon className="size-3.5" />
            </Button>
            <Button
              variant="ghost"
              size="icon-sm"
              className="text-muted-foreground hover:text-destructive"
              onClick={() => remove(trigger.id)}
              title="Delete"
            >
              <Trash2Icon className="size-3.5" />
            </Button>
          </div>
        ))}
      </div>
    </div>
  );
}
