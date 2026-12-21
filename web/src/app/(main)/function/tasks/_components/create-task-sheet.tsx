// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { ChevronRightIcon, Loader2Icon, PaperclipIcon, PlusIcon, TrashIcon } from "lucide-react";
import { toast } from "sonner";

import { AssetInterceptRulesEditor } from "@/components/asset-intercept-rules-editor";
import { TaskLLMProfileChain } from "@/components/task-llm-profile-chain";
import { TaskTemplateControls } from "@/components/task-template-controls";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Sheet,
  SheetClose,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
} from "@/components/ui/sheet";
import { Spinner } from "@/components/ui/spinner";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import { suggestScopeRulesFromText } from "@/lib/scope-suggest";
import type {
  AssetInterceptRuleInput,
  ChatAttachment,
  Company,
  LLMProfile,
  Task,
  TaskCategory,
  TaskCredentialInput,
} from "@/lib/types";

import { CategoryPicker, CompanyPicker, MAX_SOURCE_TASKS, SourceTaskPicker } from "./task-pickers";

const UPLOAD_MARKER = "[Uploaded Files (Absolute Paths)]";

function fmtBytes(bytes: number): string {
  if (bytes >= 1 << 20) return `${(bytes / (1 << 20)).toFixed(1)} MB`;
  if (bytes >= 1 << 10) return `${(bytes / (1 << 10)).toFixed(1)} KB`;
  return `${bytes} B`;
}

function appendUploads(description: string, attachments: ChatAttachment[]): string {
  const bullets = attachments
    .map((attachment) => `- ${attachment.abs ?? attachment.path} (${fmtBytes(attachment.size)})`)
    .join("\n");
  if (description.includes(UPLOAD_MARKER)) return `${description.replace(/\s*$/, "")}\n${bullets}\n`;
  const head = description.trim() ? `${description.replace(/\s*$/, "")}\n\n` : "";
  return `${head}${UPLOAD_MARKER} worker can open them by path with Read/Bash:\n${bullets}\n`;
}

export interface CreateTaskSheetProps {
  tasks?: Task[];
  categories?: TaskCategory[];
  onCreated?: (taskId: string) => void;
  onCategoriesChanged?: () => void;
  trigger?: React.ReactNode;
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
}

export function CreateTaskSheet({
  tasks,
  categories,
  onCreated,
  onCategoriesChanged,
  trigger,
  open: controlledOpen,
  onOpenChange,
}: CreateTaskSheetProps) {
  const [internalOpen, setInternalOpen] = React.useState(false);
  const open = controlledOpen ?? internalOpen;
  const setOpen = React.useCallback(
    (next: boolean) => {
      if (controlledOpen === undefined) setInternalOpen(next);
      onOpenChange?.(next);
    },
    [controlledOpen, onOpenChange],
  );
  const [advancedOpen, setAdvancedOpen] = React.useState(false);
  const [name, setName] = React.useState("");
  const [categoryID, setCategoryID] = React.useState<number | undefined>(undefined);
  const [description, setDescription] = React.useState("");
  const [goal, setGoal] = React.useState("");
  const [authorizedScope, setAuthorizedScope] = React.useState("");
  const [selectedTemplateID, setSelectedTemplateID] = React.useState<number | null>(null);
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [companies, setCompanies] = React.useState<Company[]>([]);
  const [loadedTasks, setLoadedTasks] = React.useState<Task[]>([]);
  const [loadedCategories, setLoadedCategories] = React.useState<TaskCategory[]>([]);
  const [sourceTaskIDs, setSourceTaskIDs] = React.useState<string[]>([]);
  const [companyIDs, setCompanyIDs] = React.useState<number[]>([]);
  const [llmProfileIDs, setLLMProfileIDs] = React.useState<string[]>([]);
  const [creating, setCreating] = React.useState(false);
  const [timeoutMin, setTimeoutMin] = React.useState("");
  const [heartbeatMin, setHeartbeatMin] = React.useState("10");
  const [seedFirstIntent, setSeedFirstIntent] = React.useState(false);
  const [coverageEnabled, setCoverageEnabled] = React.useState(true);
  const [interceptRules, setInterceptRules] = React.useState<AssetInterceptRuleInput[]>([]);
  const [credentials, setCredentials] = React.useState<TaskCredentialInput[]>([]);
  const [uploading, setUploading] = React.useState(false);
  const [uploadCount, setUploadCount] = React.useState(0);
  const draftIdRef = React.useRef("");
  const fileInputRef = React.useRef<HTMLInputElement>(null);
  const sheetContentRef = React.useRef<HTMLDivElement>(null);

  const effectiveTasks = tasks ?? loadedTasks;
  const effectiveCategories = categories ?? loadedCategories;
  const detectedScope = React.useMemo(
    () => (authorizedScope.trim() === "" ? suggestScopeRulesFromText(`${description}\n${goal}`) : null),
    [authorizedScope, description, goal],
  );

  React.useEffect(() => {
    if (!open) return;
    let live = true;
    if (typeof api.llmProfiles === "function") {
      api
        .llmProfiles()
        .then((list) => {
          if (live) setProfiles(list);
        })
        .catch(() => {
          if (live) setProfiles([]);
        });
    }
    if (typeof api.companies === "function") {
      api
        .companies()
        .then((list) => {
          if (live) setCompanies(list);
        })
        .catch(() => {
          if (live) setCompanies([]);
        });
    }
    if (tasks === undefined && typeof api.tasks === "function") {
      api
        .tasks()
        .then((result) => {
          if (live) setLoadedTasks(result.tasks ?? []);
        })
        .catch(() => {
          if (live) setLoadedTasks([]);
        });
    }
    if (categories === undefined && typeof api.taskCategories === "function") {
      api
        .taskCategories()
        .then((list) => {
          if (live) setLoadedCategories(list);
        })
        .catch(() => {
          if (live) setLoadedCategories([]);
        });
    }
    return () => {
      live = false;
    };
  }, [open, tasks, categories]);

  const handleCategoriesChanged = React.useCallback(() => {
    onCategoriesChanged?.();
    if (categories === undefined && typeof api.taskCategories === "function") {
      api
        .taskCategories()
        .then(setLoadedCategories)
        .catch(() => setLoadedCategories([]));
    }
  }, [categories, onCategoriesChanged]);

  const advancedConfiguredCount = React.useMemo(() => {
    let count = 0;
    if (categoryID !== undefined) count += 1;
    if (sourceTaskIDs.length > 0) count += 1;
    if (companyIDs.length > 0) count += 1;
    if (interceptRules.some((rule) => rule.pattern.trim() !== "")) count += 1;
    if (llmProfileIDs.length > 0) count += 1;
    if (credentials.length > 0) count += 1;
    if (timeoutMin.trim() !== "" && Number(timeoutMin) > 0) count += 1;
    if (heartbeatMin.trim() !== "" && heartbeatMin.trim() !== "10") count += 1;
    if (seedFirstIntent) count += 1;
    if (!coverageEnabled) count += 1;
    return count;
  }, [
    categoryID,
    sourceTaskIDs.length,
    companyIDs.length,
    interceptRules,
    llmProfileIDs.length,
    credentials.length,
    timeoutMin,
    heartbeatMin,
    seedFirstIntent,
    coverageEnabled,
  ]);

  function updateAccount(index: number, key: keyof TaskCredentialInput, value: string) {
    setCredentials((rows) => rows.map((row, i) => (i === index ? { ...row, [key]: value } : row)));
  }

  async function pickFiles(files: FileList | null) {
    if (!files || files.length === 0) return;
    if (!draftIdRef.current) {
      draftIdRef.current =
        globalThis.crypto?.randomUUID?.() ?? `d${Date.now().toString(36)}${Math.random().toString(36).slice(2, 10)}`;
    }
    setUploading(true);
    try {
      const result = await api.chatUpload("staging", draftIdRef.current, Array.from(files));
      setDescription((previous) => appendUploads(previous, result.attachments));
      setUploadCount((count) => count + result.attachments.length);
    } catch (error) {
      toast.error("Upload failed: " + (error as Error).message);
    } finally {
      setUploading(false);
      if (fileInputRef.current) fileInputRef.current.value = "";
    }
  }

  function resetDraft() {
    setName("");
    setCategoryID(undefined);
    setDescription("");
    setGoal("");
    setAuthorizedScope("");
    setSelectedTemplateID(null);
    setSourceTaskIDs([]);
    setCompanyIDs([]);
    setLLMProfileIDs([]);
    setTimeoutMin("");
    setHeartbeatMin("10");
    setSeedFirstIntent(false);
    setCoverageEnabled(true);
    setInterceptRules([]);
    setUploadCount(0);
    setAdvancedOpen(false);
    draftIdRef.current = "";
    setCredentials([]);
  }

  async function createTask() {
    if (creating || uploading) return;
    if (!description.trim() || !goal.trim()) {
      toast.error("Please fill in the target scope and goal");
      return;
    }
    if (sourceTaskIDs.length > MAX_SOURCE_TASKS) {
      toast.error(`Link up to ${MAX_SOURCE_TASKS} source tasks`);
      return;
    }
    const accounts = credentials.map(({ domain, username, password, note }) => ({
      domain: domain.trim(),
      username: username.trim(),
      password,
      note: note?.trim() ?? "",
    }));
    const incomplete = accounts.findIndex((account) => !account.domain || !account.username);
    if (incomplete !== -1) {
      const field = accounts[incomplete].domain ? "username" : "domain";
      setAdvancedOpen(true);
      const focusMissingField = () => document.getElementById(`account-${incomplete}-${field}`)?.focus();
      focusMissingField();
      if (typeof window !== "undefined") window.requestAnimationFrame(focusMissingField);
      toast.error(`Account ${incomplete + 1} needs a domain and a username. Complete or remove the account.`);
      return;
    }
    setCreating(true);
    try {
      const timeoutSec = Math.max(0, Math.floor(Number(timeoutMin) || 0)) * 60;
      const heartbeatSec = Math.max(10, Math.floor(Number(heartbeatMin) || 10)) * 60;
      const created = await api.createTask({
        name: name.trim(),
        categoryId: categoryID,
        description: description.trim(),
        goal: goal.trim(),
        llmProfileIds: llmProfileIDs.map(Number),
        sourceTaskIds: sourceTaskIDs,
        companyIds: companyIDs,
        timeoutSeconds: timeoutSec,
        seedFirstIntent,
        planHeartbeatSeconds: heartbeatSec,
        coverageEnabled,
        interceptRules: interceptRules
          .map((rule) => ({ ...rule, pattern: rule.pattern.trim() }))
          .filter((rule) => rule.pattern !== ""),
        credentials: accounts,
      });
      const createdId = created?.id ?? "";
      const scopeText = authorizedScope.trim();
      let scopeWarning = "";
      if (createdId && scopeText) {
        try {
          const current = await api.taskAuthorizedScope(createdId);
          await api.putTaskAuthorizedScope(createdId, scopeText, current.digest);
        } catch (scopeError) {
          scopeWarning =
            scopeError instanceof Error && scopeError.message ? scopeError.message : "Could not save authorized scope";
        }
      }
      if (scopeWarning) {
        toast.warning(`Task created, but authorized scope was not saved: ${scopeWarning}`);
      } else {
        toast.success("Task created");
      }
      resetDraft();
      setOpen(false);
      onCreated?.(createdId);
    } catch (error) {
      toast.error("Create failed: " + (error as Error).message);
    } finally {
      setCreating(false);
    }
  }

  return (
    <Sheet open={open} onOpenChange={setOpen}>
      {trigger ? (
        <SheetTrigger asChild>{trigger}</SheetTrigger>
      ) : controlledOpen === undefined ? (
        <SheetTrigger asChild>
          <Button size="sm" className="min-h-11 sm:min-h-9">
            <PlusIcon /> New task
          </Button>
        </SheetTrigger>
      ) : null}
      <SheetContent ref={sheetContentRef} side="right" className="w-full! gap-0 p-0 sm:max-w-3xl!">
        <SheetHeader className="border-b p-6">
          <SheetTitle>New task</SheetTitle>
          <SheetDescription>
            Describe the target and what the agent team should accomplish. Advanced options can be expanded below if
            needed.
          </SheetDescription>
        </SheetHeader>

        <div className="min-h-0 flex-1 overflow-y-auto p-4 sm:p-6">
          <div className="grid grid-cols-1 gap-5" inert={creating}>
            <div className="grid gap-2">
              <Label htmlFor="name">Task name (optional)</Label>
              <Input
                id="name"
                placeholder="e.g. Acme API authentication review"
                value={name}
                onChange={(event) => setName(event.target.value)}
              />
              <p className="text-muted-foreground text-xs">
                A short label to identify this task in your session rail and task list.
              </p>
            </div>

            <div className="grid gap-2">
              <Label htmlFor="description">Target and scope</Label>
              <Textarea
                id="description"
                className="min-h-28"
                placeholder="List domains, URLs, IPs, or context in scope, e.g. staging.example.com and its /api/v1 endpoints"
                value={description}
                onChange={(event) => setDescription(event.target.value)}
              />
              <p className="text-muted-foreground text-xs">
                State what systems are authorized for inspection and any helpful background. You can also attach files
                for agents to read.
              </p>
              <div className="flex flex-wrap items-center gap-2 pt-0.5">
                <input
                  ref={fileInputRef}
                  type="file"
                  multiple
                  className="hidden"
                  onChange={(event) => void pickFiles(event.target.files)}
                />
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={() => fileInputRef.current?.click()}
                  disabled={uploading}
                >
                  {uploading ? <Loader2Icon className="animate-spin" /> : <PaperclipIcon />}
                  Upload files
                </Button>
                <span className="text-muted-foreground text-xs">
                  {uploadCount > 0
                    ? `${uploadCount} ${uploadCount === 1 ? "file" : "files"} uploaded; paths appended to the target field`
                    : "Optional. Uploaded file paths are appended to the target field for agents to read."}
                </span>
              </div>
            </div>

            <div className="grid gap-2">
              <Label htmlFor="goal">Goal</Label>
              <Textarea
                id="goal"
                className="min-h-28"
                placeholder="What should the agents work toward? e.g. Verify access controls and identify exposed endpoints"
                value={goal}
                onChange={(event) => setGoal(event.target.value)}
              />
              <p className="text-muted-foreground text-xs">
                Agents use this goal to plan sub-tasks, prioritize evidence, and decide when the run is complete.
              </p>
            </div>

            <div className="grid gap-2">
              <Label htmlFor="authorized-scope">Authorized scope (allow rules)</Label>
              <Textarea
                id="authorized-scope"
                className="min-h-20 font-mono text-xs"
                placeholder={"allow staging.example.com\nallow 10.0.0.0/24"}
                value={authorizedScope}
                onChange={(event) => setAuthorizedScope(event.target.value)}
                spellCheck={false}
              />
              {detectedScope && detectedScope.rules.length > 0 && (
                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="min-h-11 max-w-full font-mono text-xs sm:min-h-8"
                    onClick={() => setAuthorizedScope(detectedScope.source)}
                  >
                    <span className="truncate">Use detected target: allow {detectedScope.primaryLabel}</span>
                  </Button>
                  {detectedScope.wildcardSource && (
                    <Button
                      type="button"
                      variant="secondary"
                      size="sm"
                      className="min-h-11 shrink-0 font-mono text-xs sm:min-h-8"
                      title={`Fill authorized scope with ${detectedScope.wildcardRules.join(", ")}`}
                      onClick={() => setAuthorizedScope(detectedScope.wildcardSource)}
                    >
                      + subdomains
                    </Button>
                  )}
                </div>
              )}
              <p className="text-muted-foreground text-xs">
                Optional now. Network tools require at least one allow rule before running; you can also configure rules
                later in Inspector.
              </p>
            </div>

            <Collapsible open={advancedOpen} onOpenChange={setAdvancedOpen}>
              <CollapsibleTrigger asChild>
                <button
                  type="button"
                  className="group flex min-h-11 w-full items-center gap-2 rounded-md border bg-muted/20 px-3 py-2 text-left text-sm font-medium transition-colors hover:bg-accent/50 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none sm:min-h-10"
                >
                  <ChevronRightIcon className="text-muted-foreground size-4 shrink-0 transition-transform group-data-[state=open]:rotate-90" />
                  <span>Advanced options</span>
                  {advancedConfiguredCount > 0 ? (
                    <span className="ml-auto inline-flex items-center rounded bg-foreground px-1.5 py-0.5 font-mono text-xs font-medium tabular-nums text-background">
                      {advancedConfiguredCount} configured
                    </span>
                  ) : (
                    <span className="text-muted-foreground ml-auto text-xs font-normal">
                      Scope rules, accounts, models, timing
                    </span>
                  )}
                </button>
              </CollapsibleTrigger>
              <CollapsibleContent className="grid gap-5 pt-5">
                <TaskTemplateControls
                  description={description}
                  goal={goal}
                  categoryID={categoryID}
                  interceptRules={interceptRules}
                  selectedTemplateID={selectedTemplateID}
                  onSelectedTemplateIDChange={setSelectedTemplateID}
                  onApply={(template) => {
                    setDescription(template.description);
                    setGoal(template.goal);
                    setCategoryID(template.category_id ?? undefined);
                    setInterceptRules(template.intercept_rules ?? []);
                    setUploadCount(0);
                  }}
                  portalContainer={sheetContentRef}
                />

                <Field>
                  <FieldLabel htmlFor="task-category">Task category</FieldLabel>
                  <CategoryPicker
                    categories={effectiveCategories}
                    value={categoryID}
                    onValueChange={setCategoryID}
                    onCategoryCreated={handleCategoriesChanged}
                    portalContainer={sheetContentRef}
                  />
                  <FieldDescription>
                    Optional category for filtering and archiving tasks. Does not affect agent execution.
                  </FieldDescription>
                </Field>

                <Field>
                  <FieldLabel htmlFor="source-tasks">Linked tasks</FieldLabel>
                  <SourceTaskPicker
                    tasks={effectiveTasks}
                    value={sourceTaskIDs}
                    onValueChange={setSourceTaskIDs}
                    portalContainer={sheetContentRef}
                  />
                  <FieldDescription>
                    Link up to {MAX_SOURCE_TASKS} tasks for read-only inheritance of their findings, asset scope, and
                    recorded traffic. The new task writes to its own workspace.
                  </FieldDescription>
                </Field>

                <Field>
                  <FieldLabel htmlFor="task-companies">Linked company asset scope</FieldLabel>
                  <CompanyPicker
                    companies={companies}
                    value={companyIDs}
                    onValueChange={setCompanyIDs}
                    portalContainer={sheetContentRef}
                  />
                  <FieldDescription>
                    Copies the selected companies' current domains, IPs, CIDRs, and keywords into this task's scope
                    context without changing your goal.
                  </FieldDescription>
                </Field>

                <Field>
                  <FieldLabel htmlFor="task-intercept-rules">
                    Task-level asset intercept / allow rules (optional)
                  </FieldLabel>
                  <AssetInterceptRulesEditor value={interceptRules} onChange={setInterceptRules} />
                  <FieldDescription>
                    Applies only to this task. Block rules (including global rules) always match first. If allow rules
                    are set, only matching assets are permitted.
                  </FieldDescription>
                </Field>

                <Field>
                  <FieldLabel htmlFor="llm-profiles">AI model failover chain</FieldLabel>
                  <TaskLLMProfileChain
                    profiles={profiles}
                    value={llmProfileIDs}
                    onValueChange={setLLMProfileIDs}
                    inputId="llm-profiles"
                    portalContainer={sheetContentRef}
                  />
                  <FieldDescription>
                    Failover follows this order. The first entry is active; later entries are used if quota runs out.
                  </FieldDescription>
                </Field>

                <Field>
                  <span className="font-medium text-sm">Test accounts (optional)</span>
                  <div className="grid grid-cols-1 gap-2">
                    {credentials.map((credential, index) => (
                      <fieldset key={index} className="grid min-w-0 gap-2 border-t py-2 sm:grid-cols-2">
                        <legend className="text-sm">Account {index + 1}</legend>
                        <div className="grid min-w-0 gap-1">
                          <Label htmlFor={`account-${index}-domain`}>Domain</Label>
                          <Input
                            id={`account-${index}-domain`}
                            required
                            autoComplete="off"
                            value={credential.domain}
                            onChange={(event) => updateAccount(index, "domain", event.target.value)}
                          />
                        </div>
                        <div className="grid min-w-0 gap-1">
                          <Label htmlFor={`account-${index}-username`}>Email or username</Label>
                          <Input
                            id={`account-${index}-username`}
                            required
                            autoComplete="off"
                            value={credential.username}
                            onChange={(event) => updateAccount(index, "username", event.target.value)}
                          />
                        </div>
                        <div className="grid min-w-0 gap-1">
                          <Label htmlFor={`account-${index}-password`}>Password (optional)</Label>
                          <Input
                            id={`account-${index}-password`}
                            type="password"
                            autoComplete="new-password"
                            value={credential.password}
                            onChange={(event) => updateAccount(index, "password", event.target.value)}
                          />
                        </div>
                        <div className="grid min-w-0 gap-1">
                          <Label htmlFor={`account-${index}-note`}>Note (optional)</Label>
                          <Input
                            id={`account-${index}-note`}
                            value={credential.note ?? ""}
                            onChange={(event) => updateAccount(index, "note", event.target.value)}
                          />
                        </div>
                        <Button
                          type="button"
                          variant="ghost"
                          size="sm"
                          className="justify-self-start"
                          aria-label={`Remove account ${index + 1}`}
                          onClick={() =>
                            setCredentials((previous) => previous.filter((_, entryIndex) => entryIndex !== index))
                          }
                        >
                          <TrashIcon /> Remove account
                        </Button>
                      </fieldset>
                    ))}
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className="w-fit"
                      onClick={() =>
                        setCredentials((previous) => [
                          ...previous,
                          { domain: "", username: "", password: "", note: "" },
                        ])
                      }
                    >
                      <PlusIcon className="size-4" /> Add account
                    </Button>
                  </div>
                  <FieldDescription>
                    Dedicated test accounts reused for authenticated checks. Leave password empty if agents should
                    register the account themselves. Only provide test accounts.
                  </FieldDescription>
                </Field>

                <div className="grid gap-5 border-t pt-4">
                  <div className="grid gap-2">
                    <Label htmlFor="timeout-min">Task timeout (minutes, optional)</Label>
                    <Input
                      id="timeout-min"
                      type="number"
                      min={0}
                      className="w-40"
                      placeholder="Empty = no limit"
                      value={timeoutMin}
                      onChange={(event) => setTimeoutMin(event.target.value)}
                    />
                    <p className="text-muted-foreground text-xs">
                      Triggers a graceful wrap-up when time expires so agents save findings and finalize the verdict.
                    </p>
                  </div>
                  <div className="grid gap-2">
                    <Label htmlFor="heartbeat-min">Coordinator heartbeat (minutes)</Label>
                    <Input
                      id="heartbeat-min"
                      type="number"
                      min={10}
                      className="w-40"
                      placeholder="Default 10"
                      value={heartbeatMin}
                      onChange={(event) => setHeartbeatMin(event.target.value)}
                    />
                    <p className="text-muted-foreground text-xs">
                      Minimum 10 minutes. Automatically wakes a planning check if no triggers fired within this window.
                    </p>
                  </div>
                  <div className="grid gap-2">
                    <label htmlFor="seed-first-intent" className="flex items-center gap-2 text-sm">
                      <Checkbox
                        id="seed-first-intent"
                        checked={seedFirstIntent}
                        onCheckedChange={(value) => setSeedFirstIntent(Boolean(value))}
                      />
                      Dispatch the first intent directly (target + goal)
                    </label>
                    <p className="text-muted-foreground text-xs">
                      Starts a worker immediately with your target and goal instead of waiting for an initial planning
                      round.
                    </p>
                  </div>
                  <div className="grid gap-2">
                    <label htmlFor="coverage-enabled" className="flex items-center gap-2 text-sm">
                      <Checkbox
                        id="coverage-enabled"
                        checked={coverageEnabled}
                        onCheckedChange={(value) => setCoverageEnabled(Boolean(value))}
                      />
                      Track asset coverage
                    </label>
                    <p className="text-muted-foreground text-xs">
                      On by default. Tracks discovered scope and testing progress on the coverage graph.
                    </p>
                  </div>
                </div>
              </CollapsibleContent>
            </Collapsible>
          </div>
        </div>

        <SheetFooter className="flex-row justify-end gap-2 border-t p-4">
          <SheetClose asChild>
            <Button
              variant="outline"
              className="min-h-11 sm:min-h-9"
              disabled={creating || uploading}
              onClick={resetDraft}
            >
              Cancel
            </Button>
          </SheetClose>
          <Button className="min-h-11 sm:min-h-9" onClick={createTask} disabled={creating || uploading}>
            {creating && <Spinner data-icon="inline-start" />}
            {creating ? "Creating" : "Create"}
          </Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
