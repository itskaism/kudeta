"use client";

// SPDX-License-Identifier: AGPL-3.0-or-later

import * as React from "react";

import { LibraryIcon, PlusIcon, SaveIcon, Settings2Icon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { AssetInterceptRulesEditor } from "@/components/asset-intercept-rules-editor";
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
import { Button } from "@/components/ui/button";
import {
  Combobox,
  ComboboxContent,
  ComboboxEmpty,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
} from "@/components/ui/combobox";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Spinner } from "@/components/ui/spinner";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { AssetInterceptRuleInput, TaskCategory, TaskTemplate } from "@/lib/types";
import { cn } from "@/lib/utils";

interface TemplateDraft {
  name: string;
  description: string;
  goal: string;
  categoryID: number | null;
  interceptRules: AssetInterceptRuleInput[];
}

type TemplateSeed = Pick<TemplateDraft, "description" | "goal" | "categoryID" | "interceptRules">;

interface TaskTemplateManagerProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  templates: TaskTemplate[];
  seed: TemplateSeed | null;
  onCreated: (template: TaskTemplate) => void;
  onUpdated: (template: TaskTemplate) => void;
  onDeleted: (id: number) => void;
}

const emptyDraft = (): TemplateDraft => ({ name: "", description: "", goal: "", categoryID: null, interceptRules: [] });

const draftOf = (template: TaskTemplate): TemplateDraft => ({
  name: template.name,
  description: template.description,
  goal: template.goal,
  categoryID: template.category_id ?? null,
  interceptRules: template.intercept_rules ?? [],
});

function TaskTemplateManager({
  open,
  onOpenChange,
  templates,
  seed,
  onCreated,
  onUpdated,
  onDeleted,
}: TaskTemplateManagerProps) {
  const [selectedID, setSelectedID] = React.useState<number | null>(null);
  const [draft, setDraft] = React.useState<TemplateDraft>(emptyDraft);
  const [saving, setSaving] = React.useState(false);
  const [deleteOpen, setDeleteOpen] = React.useState(false);
  const [deleting, setDeleting] = React.useState(false);
  const [categories, setCategories] = React.useState<TaskCategory[]>([]);
  const wasOpen = React.useRef(false);

  const [categoryState, setCategoryState] = React.useState<"loading" | "ready" | "unavailable">("loading");
  const retryGeneration = React.useRef(0);
  const retry = React.useCallback(() => {
    if (!open) return;
    const generation = ++retryGeneration.current;
    setCategoryState("loading");
    api
      .taskCategories()
      .then((rows) => {
        if (generation !== retryGeneration.current) return;
        setCategories(rows);
        setCategoryState("ready");
      })
      .catch(() => {
        if (generation === retryGeneration.current) setCategoryState("unavailable");
      });
  }, [open]);
  React.useEffect(() => {
    retry();
    return () => {
      retryGeneration.current++;
    };
  }, [retry]);

  React.useEffect(() => {
    if (open && !wasOpen.current) {
      if (seed) {
        setSelectedID(null);
        setDraft({
          name: "",
          description: seed.description,
          goal: seed.goal,
          categoryID: seed.categoryID,
          interceptRules: seed.interceptRules,
        });
      } else if (templates[0]) {
        setSelectedID(templates[0].id);
        setDraft(draftOf(templates[0]));
      } else {
        setSelectedID(null);
        setDraft(emptyDraft());
      }
    }
    wasOpen.current = open;
  }, [open, seed, templates]);

  function selectTemplate(template: TaskTemplate) {
    setSelectedID(template.id);
    setDraft(draftOf(template));
  }

  function startNew() {
    setSelectedID(null);
    setDraft(emptyDraft());
  }

  function updateDraft(field: "name" | "description" | "goal", value: string) {
    setDraft((current) => ({ ...current, [field]: value }));
  }

  function patchDraft(patch: Partial<TemplateDraft>) {
    setDraft((current) => ({ ...current, ...patch }));
  }

  async function save() {
    const input = {
      name: draft.name.trim(),
      description: draft.description.trim(),
      goal: draft.goal.trim(),
      category_id: draft.categoryID,
      intercept_rules: draft.interceptRules
        .map((rule) => ({ ...rule, pattern: rule.pattern.trim() }))
        .filter((rule) => rule.pattern !== ""),
    };
    if (!input.name || !input.description || !input.goal) {
      toast.error("Fill in the template name, description, and goal");
      return;
    }
    setSaving(true);
    try {
      if (selectedID == null) {
        const created = await api.createTaskTemplate(input);
        onCreated(created);
        setSelectedID(created.id);
        setDraft(draftOf(created));
        toast.success("Template created");
      } else {
        const updated = await api.updateTaskTemplate(selectedID, input);
        onUpdated(updated);
        setDraft(draftOf(updated));
        toast.success("Template updated");
      }
    } catch (error) {
      toast.error(`Save failed: ${(error as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  async function remove() {
    if (selectedID == null) return;
    const deletedID = selectedID;
    setDeleting(true);
    try {
      await api.deleteTaskTemplate(deletedID);
      onDeleted(deletedID);
      const next = templates.find((template) => template.id !== deletedID);
      if (next) {
        setSelectedID(next.id);
        setDraft(draftOf(next));
      } else {
        startNew();
      }
      setDeleteOpen(false);
      toast.success("Template deleted");
    } catch (error) {
      toast.error(`Delete failed: ${(error as Error).message}`);
    } finally {
      setDeleting(false);
    }
  }

  return (
    <>
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent className="grid h-full w-full! grid-rows-[auto_minmax(0,1fr)_auto] gap-0 overflow-hidden p-0 sm:max-w-3xl!">
          <SheetHeader className="border-b px-6 py-5">
            <SheetTitle>Task template management</SheetTitle>
            <SheetDescription>
              Templates store the description, goal, category, and task-level intercept/allow rules; edits do not affect
              already-created tasks.
            </SheetDescription>
          </SheetHeader>
          <div className="grid min-h-0 overflow-y-auto lg:grid-cols-[15rem_minmax(0,1fr)] lg:overflow-hidden">
            <div className="flex min-h-0 flex-col border-b p-3 lg:border-r lg:border-b-0">
              <Button type="button" variant="outline" className="w-full" onClick={startNew}>
                <PlusIcon data-icon="inline-start" />
                Create template
              </Button>
              <ScrollArea className="mt-2 max-h-44 lg:max-h-none lg:flex-1">
                <div className="flex flex-col gap-1 pr-2">
                  {templates.length === 0 && (
                    <p className="px-2 py-6 text-center text-muted-foreground text-sm">No templates yet</p>
                  )}
                  {templates.map((template) => (
                    <button
                      key={template.id}
                      type="button"
                      className={cn(
                        "min-w-0 rounded-md px-2.5 py-2 text-left transition-colors",
                        selectedID === template.id ? "bg-accent text-accent-foreground" : "hover:bg-accent/50",
                      )}
                      onClick={() => selectTemplate(template)}
                    >
                      <span className="block truncate font-medium text-sm">{template.name}</span>
                      <span className="block truncate text-muted-foreground text-xs">{template.description}</span>
                    </button>
                  ))}
                </div>
              </ScrollArea>
            </div>
            <ScrollArea className="min-h-0">
              <FieldGroup className="p-6">
                <Field>
                  <FieldLabel htmlFor="task-template-name">Template name</FieldLabel>
                  <Input
                    id="task-template-name"
                    value={draft.name}
                    maxLength={120}
                    placeholder="e.g. External web penetration testing"
                    onChange={(event) => updateDraft("name", event.target.value)}
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="task-template-description">Description</FieldLabel>
                  <Textarea
                    id="task-template-description"
                    className="min-h-28"
                    value={draft.description}
                    placeholder="Test target and background"
                    onChange={(event) => updateDraft("description", event.target.value)}
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="task-template-goal">Goal</FieldLabel>
                  <Textarea
                    id="task-template-goal"
                    className="min-h-28"
                    value={draft.goal}
                    placeholder="Goals the task needs to achieve"
                    onChange={(event) => updateDraft("goal", event.target.value)}
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="task-template-category">Task category</FieldLabel>
                  {categoryState === "unavailable" ? (
                    <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
                      Could not load categories.{" "}
                      <Button type="button" variant="outline" size="sm" onClick={retry}>
                        Retry
                      </Button>
                    </div>
                  ) : categoryState === "loading" ? (
                    <p>Loading categories…</p>
                  ) : (
                    <NativeSelect
                      id="task-template-category"
                      className="w-full"
                      value={draft.categoryID == null ? "" : String(draft.categoryID)}
                      onChange={(event) =>
                        patchDraft({ categoryID: event.target.value === "" ? null : Number(event.target.value) })
                      }
                    >
                      <NativeSelectOption value="">Uncategorized</NativeSelectOption>
                      {categories.map((category) => (
                        <NativeSelectOption key={category.id} value={String(category.id)}>
                          {category.name}
                        </NativeSelectOption>
                      ))}
                    </NativeSelect>
                  )}
                  <FieldDescription>
                    This category is prefilled when the template is applied (still editable).
                  </FieldDescription>
                </Field>
                <Field>
                  <FieldLabel>Task-level intercept / allow rules</FieldLabel>
                  <AssetInterceptRulesEditor
                    value={draft.interceptRules}
                    onChange={(rules) => patchDraft({ interceptRules: rules })}
                  />
                  <FieldDescription>
                    These task-level rules are prefilled when the template is applied (intercept/allow, effective only
                    for new tasks, never global).
                  </FieldDescription>
                </Field>
              </FieldGroup>
            </ScrollArea>
          </div>
          <SheetFooter className="border-t px-6 py-4 sm:flex-row sm:items-center">
            {selectedID != null && (
              <Button type="button" variant="destructive" className="sm:mr-auto" onClick={() => setDeleteOpen(true)}>
                <Trash2Icon data-icon="inline-start" />
                Delete template
              </Button>
            )}
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
              Close
            </Button>
            <Button type="button" disabled={saving || categoryState !== "ready"} onClick={() => void save()}>
              {saving ? <Spinner data-icon="inline-start" /> : <SaveIcon data-icon="inline-start" />}
              {saving ? "Saving" : selectedID == null ? "Create template" : "Save changes"}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>
      <AlertDialog open={deleteOpen} onOpenChange={setDeleteOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete template "{draft.name || "Untitled template"}"?</AlertDialogTitle>
            <AlertDialogDescription>Tasks already created from this template are not affected.</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>Cancel</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              disabled={deleting}
              onClick={(event) => {
                event.preventDefault();
                void remove();
              }}
            >
              {deleting && <Spinner data-icon="inline-start" />}
              {deleting ? "Deleting" : "Delete"}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  );
}

interface TaskTemplateControlsProps {
  description: string;
  goal: string;
  categoryID?: number;
  interceptRules?: AssetInterceptRuleInput[];
  selectedTemplateID: number | null;
  onSelectedTemplateIDChange: (id: number | null) => void;
  onApply: (template: TaskTemplate) => void;
  portalContainer?: React.RefObject<HTMLElement | null>;
}

export function TaskTemplateControls({
  description,
  goal,
  categoryID,
  interceptRules,
  selectedTemplateID,
  onSelectedTemplateIDChange,
  onApply,
  portalContainer,
}: TaskTemplateControlsProps) {
  const [templates, setTemplates] = React.useState<TaskTemplate[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [failed, setFailed] = React.useState(false);
  const [inputValue, setInputValue] = React.useState("");
  const [pendingTemplate, setPendingTemplate] = React.useState<TaskTemplate | null>(null);
  const [managerOpen, setManagerOpen] = React.useState(false);
  const [managerSeed, setManagerSeed] = React.useState<TemplateSeed | null>(null);

  const loadTemplates = React.useCallback(async () => {
    setLoading(true);
    setFailed(false);
    try {
      setTemplates(await api.taskTemplates());
    } catch {
      setFailed(true);
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void loadTemplates();
  }, [loadTemplates]);

  const selectedTemplate = React.useMemo(
    () => templates.find((template) => template.id === selectedTemplateID) ?? null,
    [selectedTemplateID, templates],
  );

  React.useEffect(() => {
    setInputValue(selectedTemplate?.name ?? "");
  }, [selectedTemplate]);

  function applyTemplate(template: TaskTemplate) {
    onApply(template);
    onSelectedTemplateIDChange(template.id);
    setPendingTemplate(null);
  }

  function chooseTemplate(template: TaskTemplate | null) {
    if (!template) {
      setInputValue("");
      onSelectedTemplateIDChange(null);
      return;
    }
    setInputValue(template.name);
    const hasContent = description.trim() !== "" || goal.trim() !== "";
    const changesContent = description !== template.description || goal !== template.goal;
    if (hasContent && changesContent) {
      setPendingTemplate(template);
      return;
    }
    applyTemplate(template);
  }

  function openManager(seed: TemplateSeed | null) {
    setManagerSeed(seed);
    setManagerOpen(true);
  }

  function upsertTemplate(template: TaskTemplate) {
    setTemplates((current) => [template, ...current.filter((item) => item.id !== template.id)]);
  }

  function deleteTemplate(id: number) {
    setTemplates((current) => current.filter((template) => template.id !== id));
    if (selectedTemplateID === id) onSelectedTemplateIDChange(null);
  }

  let placeholder = loading ? "Loading templates" : "No task templates yet";
  if (!loading && templates.length > 0) placeholder = "Search and select a task template";

  return (
    <>
      <Field>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <FieldLabel htmlFor="task-template-picker">Task template</FieldLabel>
          <div className="flex flex-wrap gap-2">
            <Button
              type="button"
              disabled={loading || failed}
              variant="ghost"
              size="sm"
              onClick={() => openManager(null)}
            >
              <Settings2Icon data-icon="inline-start" />
              Manage templates
            </Button>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={loading || failed || !description.trim() || !goal.trim()}
              onClick={() =>
                openManager({
                  description,
                  goal,
                  categoryID: categoryID ?? null,
                  interceptRules: interceptRules ?? [],
                })
              }
            >
              <SaveIcon data-icon="inline-start" />
              Save as template
            </Button>
          </div>
        </div>
        {failed ? (
          <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
            Could not load task templates.{" "}
            <Button type="button" variant="outline" size="sm" onClick={loadTemplates}>
              Retry
            </Button>
          </div>
        ) : (
          <Combobox
            items={templates}
            itemToStringLabel={(template) => template.name}
            itemToStringValue={(template) => String(template.id)}
            inputValue={inputValue}
            onInputValueChange={setInputValue}
            value={selectedTemplate}
            onValueChange={chooseTemplate}
          >
            <ComboboxInput
              id="task-template-picker"
              className="w-full"
              placeholder={placeholder}
              disabled={loading || templates.length === 0}
              showClear
            />
            <ComboboxContent portalContainer={portalContainer}>
              <ComboboxEmpty>No matching templates</ComboboxEmpty>
              <ComboboxList>
                {(template) => (
                  <ComboboxItem key={template.id} value={template}>
                    <LibraryIcon />
                    <div className="min-w-0 flex-1">
                      <p className="truncate font-medium text-sm">{template.name}</p>
                      {template.description && (
                        <p className="truncate text-muted-foreground text-xs">{template.description}</p>
                      )}
                    </div>
                  </ComboboxItem>
                )}
              </ComboboxList>
            </ComboboxContent>
          </Combobox>
        )}
        <FieldDescription>
          Selecting copies the template's description, goal, category, and task-level rules; no link to the template is
          kept.
        </FieldDescription>
      </Field>

      <AlertDialog
        open={pendingTemplate != null}
        onOpenChange={(next) => {
          if (next) return;
          setPendingTemplate(null);
          setInputValue(selectedTemplate?.name ?? "");
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Use template "{pendingTemplate?.name}"?</AlertDialogTitle>
            <AlertDialogDescription>
              The description and goal already filled in will be overwritten by the template.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={() => pendingTemplate && applyTemplate(pendingTemplate)}>
              Overwrite and use
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <TaskTemplateManager
        open={managerOpen}
        onOpenChange={setManagerOpen}
        templates={templates}
        seed={managerSeed}
        onCreated={upsertTemplate}
        onUpdated={upsertTemplate}
        onDeleted={deleteTemplate}
      />
    </>
  );
}
