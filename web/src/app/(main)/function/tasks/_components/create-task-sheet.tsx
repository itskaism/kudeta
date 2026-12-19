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

export function CreateTaskSheet({
  tasks,
  categories,
  onCreated,
  onCategoriesChanged,
}: {
  tasks: Task[];
  categories: TaskCategory[];
  onCreated: () => void;
  onCategoriesChanged: () => void;
}) {
  const [open, setOpen] = React.useState(false);
  const [name, setName] = React.useState("");
  const [categoryID, setCategoryID] = React.useState<number | undefined>(undefined);
  const [description, setDescription] = React.useState("");
  const [goal, setGoal] = React.useState("");
  const [selectedTemplateID, setSelectedTemplateID] = React.useState<number | null>(null);
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [companies, setCompanies] = React.useState<Company[]>([]);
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

  React.useEffect(() => {
    api
      .llmProfiles()
      .then(setProfiles)
      .catch(() => setProfiles([]));
    api
      .companies()
      .then(setCompanies)
      .catch(() => setCompanies([]));
  }, []);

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
    draftIdRef.current = "";
    setCredentials([]);
  }

  async function createTask() {
    if (creating || uploading) return;
    if (!description.trim() || !goal.trim()) {
      toast.error("Please fill in the description and goal");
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
      document.getElementById(`account-${incomplete}-${field}`)?.focus();
      toast.error(`Account ${incomplete + 1} needs a domain and a username. Complete or remove the account.`);
      return;
    }
    setCreating(true);
    try {
      const timeoutSec = Math.max(0, Math.floor(Number(timeoutMin) || 0)) * 60;
      const heartbeatSec = Math.max(10, Math.floor(Number(heartbeatMin) || 10)) * 60;
      await api.createTask({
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
      toast.success("Task created");
      resetDraft();
      setOpen(false);
      onCreated();
    } catch (error) {
      toast.error("Create failed: " + (error as Error).message);
    } finally {
      setCreating(false);
    }
  }

  return (
    <Sheet open={open} onOpenChange={setOpen}>
      <SheetTrigger asChild>
        <Button size="sm">
          <PlusIcon /> New task
        </Button>
      </SheetTrigger>
      <SheetContent ref={sheetContentRef} side="right" className="w-full! gap-0 p-0 sm:max-w-3xl!">
        <SheetHeader className="border-b p-6">
          <SheetTitle>New task</SheetTitle>
          <SheetDescription>
            Fill in the test target and goal; advanced parameters can be expanded as needed.
          </SheetDescription>
        </SheetHeader>

        <div className="min-h-0 flex-1 overflow-y-auto p-4 sm:p-6">
          <div className="grid grid-cols-1 gap-5" inert={creating}>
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
            <div className="grid gap-2">
              <Label htmlFor="name">Name (optional)</Label>
              <Input
                id="name"
                placeholder="A recognizable name for the task, e.g. Acme website penetration test"
                value={name}
                onChange={(event) => setName(event.target.value)}
              />
            </div>
            <Field>
              <FieldLabel htmlFor="task-category">Task category</FieldLabel>
              <CategoryPicker
                categories={categories}
                value={categoryID}
                onValueChange={setCategoryID}
                onCategoryCreated={onCategoriesChanged}
                portalContainer={sheetContentRef}
              />
              <FieldDescription>
                Optional, single category; used for task list filtering and archiving, never affecting agent execution.
              </FieldDescription>
            </Field>
            <div className="grid gap-2">
              <Label htmlFor="description">Description</Label>
              <Textarea
                id="description"
                className="min-h-32"
                placeholder="Test target and background, e.g. test the example.com site"
                value={description}
                onChange={(event) => setDescription(event.target.value)}
              />
              <div className="flex flex-wrap items-center gap-2">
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
                    ? `${uploadCount} files uploaded; their absolute paths were appended to the end of the description (editable)`
                    : "Multi-select; after upload, absolute file paths are appended to the description for the worker to open with Read/Bash"}
                </span>
              </div>
            </div>
            <div className="grid gap-2">
              <Label htmlFor="goal">Goal</Label>
              <Textarea
                id="goal"
                className="min-h-32"
                placeholder="What to achieve, e.g. gain admin panel access or server privileges"
                value={goal}
                onChange={(event) => setGoal(event.target.value)}
              />
            </div>
            <Field>
              <FieldLabel htmlFor="source-tasks">Linked tasks</FieldLabel>
              <SourceTaskPicker
                tasks={tasks}
                value={sourceTaskIDs}
                onValueChange={setSourceTaskIDs}
                portalContainer={sheetContentRef}
              />
              <FieldDescription>
                Link up to {MAX_SOURCE_TASKS} tasks. Live, read-only inheritance of the selected tasks' persistent
                blackboards, asset scope, and related traffic; the new task writes to its own blackboard.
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
                On task creation, the selected companies' current assets are added to "Test assets", and their domains,
                IPs, CIDRs, ICPs, and company keywords are provided to the agent as scope context; no intents are
                generated automatically and execution goals are not forced to change.
              </FieldDescription>
            </Field>
            <Field>
              <FieldLabel htmlFor="task-intercept-rules">
                Task-level asset intercept / allow rules (optional)
              </FieldLabel>
              <AssetInterceptRulesEditor value={interceptRules} onChange={setInterceptRules} />
              <FieldDescription>
                Applies to this task only and is not written to global rules. Evaluation order: "Block" rules (including
                global ones) match first, and a hit forbids testing; with no hit and "Allow" rules configured for this
                task, an asset must match an allow rule to be permitted, otherwise testing is likewise forbidden; with
                no allow rules configured, no whitelist is active.
              </FieldDescription>
            </Field>
            <Field>
              <FieldLabel htmlFor="llm-profiles">LLM config chain</FieldLabel>
              <TaskLLMProfileChain
                profiles={profiles}
                value={llmProfileIDs}
                onValueChange={setLLMProfileIDs}
                inputId="llm-profiles"
                portalContainer={sheetContentRef}
              />
              <FieldDescription>
                Failover follows the list order; the first entry is the current config, and the next one is used only
                when the quota is clearly insufficient.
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
                    setCredentials((previous) => [...previous, { domain: "", username: "", password: "", note: "" }])
                  }
                >
                  <PlusIcon className="size-4" /> Add account
                </Button>
              </div>
              <FieldDescription>
                Test accounts reused by the agent for authenticated testing. Leave the password empty to have the agent
                register that account itself and record the password it chose. Use dedicated test accounts only:
                anything declared here is sent to the configured LLM provider during the task.
              </FieldDescription>
            </Field>

            <Collapsible>
              <CollapsibleTrigger className="group flex w-full items-center gap-2 border-t pt-4 text-sm font-medium">
                <ChevronRightIcon className="text-muted-foreground size-4 transition-transform group-data-[state=open]:rotate-90" />
                Advanced settings
                <span className="text-muted-foreground ml-auto text-xs font-normal">
                  Timeout · Heartbeat · First intent
                </span>
              </CollapsibleTrigger>
              <CollapsibleContent className="grid gap-5 pt-5">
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
                    When the time is up, a graceful wind-down is triggered (each agent writes back + the planner makes
                    the final verdict) and the task enters the timeout terminal state.
                  </p>
                </div>
                <div className="grid gap-2">
                  <Label htmlFor="heartbeat-min">planner heartbeat (minutes)</Label>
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
                    When this much time has passed since the last planning round ended or the task started, with no
                    triggers in between, a planning round fires automatically (deadlock backstop + wakes supervision of
                    running workers). Minimum 10 minutes.
                  </p>
                </div>
                <div className="grid gap-2">
                  <label htmlFor="seed-first-intent" className="flex items-center gap-2 text-sm">
                    <Checkbox
                      id="seed-first-intent"
                      checked={seedFirstIntent}
                      onCheckedChange={(value) => setSeedFirstIntent(Boolean(value))}
                    />
                    Dispatch the first intent directly (description + goal)
                  </label>
                  <p className="text-muted-foreground text-xs">
                    When enabled, the "description + goal" is dispatched as one intent right at creation; the worker
                    starts without waiting for the first planning round and the planner takes over afterwards to
                    judge/follow up. Recommended for settings like CTF where one run usually solves it directly;
                    disabled follows the standard plan-then-execute flow.
                  </p>
                </div>
                <div className="grid gap-2">
                  <label htmlFor="coverage-enabled" className="flex items-center gap-2 text-sm">
                    <Checkbox
                      id="coverage-enabled"
                      checked={coverageEnabled}
                      onCheckedChange={(value) => setCoverageEnabled(Boolean(value))}
                    />
                    Asset coverage feature
                  </label>
                  <p className="text-muted-foreground text-xs">
                    On by default: computes and displays test coverage, shows testing progress on the situational graph,
                    and automatically accumulates the test scope. When off, coverage is no longer computed or displayed,
                    the situational graph shows assets without progress, and agents no longer receive scope-related
                    tools. Disabling does not affect "Linked company asset scope".
                  </p>
                </div>
              </CollapsibleContent>
            </Collapsible>
          </div>
        </div>

        <SheetFooter className="flex-row justify-end gap-2 border-t p-4">
          <SheetClose asChild>
            <Button variant="outline" disabled={creating || uploading} onClick={resetDraft}>
              Cancel
            </Button>
          </SheetClose>
          <Button onClick={createTask} disabled={creating || uploading}>
            {creating && <Spinner data-icon="inline-start" />}
            {creating ? "Creating" : "Create"}
          </Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
