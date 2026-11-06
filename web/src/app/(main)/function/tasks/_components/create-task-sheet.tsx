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

  async function createTask() {
    if (!description.trim() || !goal.trim()) {
      toast.error("Please fill in the description and goal");
      return;
    }
    if (sourceTaskIDs.length > MAX_SOURCE_TASKS) {
      toast.error(`Link up to ${MAX_SOURCE_TASKS} source tasks`);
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
        credentials: credentials
          .map((credential) => ({
            domain: credential.domain.trim(),
            username: credential.username.trim(),
            password: credential.password,
            note: credential.note?.trim() ?? "",
          }))
          .filter((credential) => credential.domain !== "" && credential.username !== ""),
      });
      toast.success("Task created");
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
      <SheetContent
        ref={sheetContentRef}
        side="right"
        className="w-full! max-w-none! gap-0 p-0 sm:w-[45vw]! sm:max-w-[45vw]!"
      >
        <SheetHeader className="border-b p-6">
          <SheetTitle>New task</SheetTitle>
          <SheetDescription>
            Fill in the test target and goal; advanced parameters can be expanded as needed.
          </SheetDescription>
        </SheetHeader>

        <div className="flex-1 overflow-y-auto p-6">
          <div className="grid gap-5">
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
              <FieldLabel htmlFor="task-credentials">Test accounts (optional)</FieldLabel>
              <div className="grid gap-2">
                {credentials.map((credential, index) => (
                  <div key={index} className="grid gap-2 sm:grid-cols-[1fr_1fr_1fr_auto]">
                    <Input
                      placeholder="domain (e.g. target.example.com)"
                      value={credential.domain}
                      onChange={(event) =>
                        setCredentials((previous) =>
                          previous.map((entry, entryIndex) =>
                            entryIndex === index ? { ...entry, domain: event.target.value } : entry,
                          ),
                        )
                      }
                    />
                    <Input
                      placeholder="email or username"
                      value={credential.username}
                      onChange={(event) =>
                        setCredentials((previous) =>
                          previous.map((entry, entryIndex) =>
                            entryIndex === index ? { ...entry, username: event.target.value } : entry,
                          ),
                        )
                      }
                    />
                    <Input
                      placeholder="password (empty = agent generates)"
                      value={credential.password}
                      onChange={(event) =>
                        setCredentials((previous) =>
                          previous.map((entry, entryIndex) =>
                            entryIndex === index ? { ...entry, password: event.target.value } : entry,
                          ),
                        )
                      }
                    />
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      aria-label="Remove account"
                      onClick={() =>
                        setCredentials((previous) => previous.filter((_, entryIndex) => entryIndex !== index))
                      }
                    >
                      <TrashIcon />
                    </Button>
                    <Input
                      className="sm:col-span-4"
                      placeholder="note (optional, e.g. program alias account)"
                      value={credential.note ?? ""}
                      onChange={(event) =>
                        setCredentials((previous) =>
                          previous.map((entry, entryIndex) =>
                            entryIndex === index ? { ...entry, note: event.target.value } : entry,
                          ),
                        )
                      }
                    />
                  </div>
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
                register that account itself and record the password it chose. Use dedicated test accounts only —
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
            <Button variant="outline">Cancel</Button>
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
