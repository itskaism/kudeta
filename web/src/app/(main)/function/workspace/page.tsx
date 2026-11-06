// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import {
  DownloadIcon,
  FileIcon,
  FolderIcon,
  FolderPlusIcon,
  HardDriveIcon,
  RefreshCwIcon,
  SaveIcon,
  Trash2Icon,
  UploadIcon,
} from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Sheet, SheetContent, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { WorkspaceEntry, WorkspaceFile } from "@/lib/types";
import { cn } from "@/lib/utils";

function fmtSize(bytes: number) {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / 1024 / 1024).toFixed(1)} MB`;
  return `${(bytes / 1024 / 1024 / 1024).toFixed(1)} GB`;
}

function fmtTime(ms: number) {
  return new Date(ms).toLocaleString("zh-CN", {
    year: "2-digit",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
  });
}

type EditState = { file: WorkspaceFile; content: string; dirty: boolean; saving: boolean };

export default function WorkspacePage() {
  const [path, setPath] = React.useState("");
  const [entries, setEntries] = React.useState<WorkspaceEntry[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [edit, setEdit] = React.useState<EditState | null>(null);
  const [mkdirOpen, setMkdirOpen] = React.useState(false);
  const [mkdirName, setMkdirName] = React.useState("");
  const uploadRef = React.useRef<HTMLInputElement>(null);

  const load = React.useCallback((nextPath: string) => {
    setLoading(true);
    api
      .workspaceList(nextPath)
      .then((result) => {
        setEntries(result.entries);
        setPath(result.path);
      })
      .catch((cause) => toast.error(`Failed to read directory: ${(cause as Error).message}`))
      .finally(() => setLoading(false));
  }, []);

  React.useEffect(() => {
    load("");
  }, [load]);

  const crumbs = React.useMemo(() => {
    const parts = path ? path.split("/") : [];
    const trail: { name: string; path: string }[] = [{ name: "Workspace", path: "" }];
    let current = "";
    for (const part of parts) {
      current = current ? `${current}/${part}` : part;
      trail.push({ name: part, path: current });
    }
    return trail;
  }, [path]);

  const openFile = (entry: WorkspaceEntry) => {
    api
      .workspaceRead(entry.path)
      .then((file) => setEdit({ file, content: file.content ?? "", dirty: false, saving: false }))
      .catch((cause) => toast.error(`Failed to open file: ${(cause as Error).message}`));
  };

  const saveFile = () => {
    if (!edit) return;
    setEdit({ ...edit, saving: true });
    api
      .workspaceWrite(edit.file.path, edit.content)
      .then(() => {
        toast.success("Saved");
        setEdit((current) => (current ? { ...current, dirty: false, saving: false } : current));
        load(path);
      })
      .catch((cause) => {
        toast.error(`Save failed: ${(cause as Error).message}`);
        setEdit((current) => (current ? { ...current, saving: false } : current));
      });
  };

  const remove = (entry: WorkspaceEntry) => {
    const suffix = entry.dir ? " (including everything inside)" : "";
    if (!window.confirm(`Confirm deleting ${entry.dir ? "directory" : "file"} "${entry.name}"?${suffix}`)) return;
    api
      .workspaceDelete(entry.path)
      .then(() => {
        toast.success("Deleted");
        load(path);
      })
      .catch((cause) => toast.error(`Delete failed: ${(cause as Error).message}`));
  };

  const upload = (files: FileList | null) => {
    if (!files || files.length === 0) return;
    api
      .workspaceUpload(path, Array.from(files))
      .then((result) => {
        toast.success(`Uploaded ${result.uploaded} files`);
        load(path);
      })
      .catch((cause) => toast.error(`Upload failed: ${(cause as Error).message}`))
      .finally(() => {
        if (uploadRef.current) uploadRef.current.value = "";
      });
  };

  const makeDirectory = () => {
    const name = mkdirName.trim();
    if (!name) return;
    api
      .workspaceMkdir(path ? `${path}/${name}` : name)
      .then(() => {
        toast.success("Directory created");
        setMkdirOpen(false);
        setMkdirName("");
        load(path);
      })
      .catch((cause) => toast.error(`Create failed: ${(cause as Error).message}`));
  };

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex min-w-0 items-center gap-1 text-sm">
          <HardDriveIcon className="text-muted-foreground mr-1 size-4 shrink-0" />
          {crumbs.map((crumb, index) => (
            <React.Fragment key={crumb.path}>
              {index > 0 ? <span className="text-muted-foreground">/</span> : null}
              <button
                type="button"
                onClick={() => load(crumb.path)}
                className={cn(
                  "max-w-[160px] truncate rounded px-1.5 py-0.5 hover:bg-accent",
                  index === crumbs.length - 1 ? "text-foreground font-medium" : "text-muted-foreground",
                )}
              >
                {crumb.name}
              </button>
            </React.Fragment>
          ))}
        </div>
        <div className="flex items-center gap-2">
          <Button variant="outline" size="sm" onClick={() => setMkdirOpen(true)}>
            <FolderPlusIcon /> New folder
          </Button>
          <Button variant="outline" size="sm" onClick={() => uploadRef.current?.click()}>
            <UploadIcon /> Upload
          </Button>
          <Button variant="ghost" size="icon" className="size-8" onClick={() => load(path)} title="Refresh">
            <RefreshCwIcon className={cn("size-4", loading && "animate-spin")} />
          </Button>
          <input
            ref={uploadRef}
            type="file"
            multiple
            className="hidden"
            onChange={(event) => upload(event.target.files)}
          />
        </div>
      </div>

      <Card>
        <CardContent className="p-0">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Name</TableHead>
                <TableHead className="w-28 text-right">Size</TableHead>
                <TableHead className="w-40">Modified</TableHead>
                <TableHead className="w-24 text-right">Actions</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {entries.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={4} className="text-muted-foreground py-10 text-center text-sm">
                    {loading ? "Loading…" : "Empty directory"}
                  </TableCell>
                </TableRow>
              ) : null}
              {entries.map((entry) => (
                <TableRow key={entry.path}>
                  <TableCell>
                    <button
                      type="button"
                      onClick={() => (entry.dir ? load(entry.path) : openFile(entry))}
                      className="flex items-center gap-2 text-left hover:underline"
                    >
                      {entry.dir ? (
                        <FolderIcon className="size-4 shrink-0 text-blue-500" />
                      ) : (
                        <FileIcon className="text-muted-foreground size-4 shrink-0" />
                      )}
                      <span className="truncate font-mono text-sm">{entry.name}</span>
                    </button>
                  </TableCell>
                  <TableCell className="text-muted-foreground text-right font-mono text-xs">
                    {entry.dir ? "—" : fmtSize(entry.size)}
                  </TableCell>
                  <TableCell className="text-muted-foreground text-xs">{fmtTime(entry.mtime)}</TableCell>
                  <TableCell>
                    <div className="flex items-center justify-end gap-1">
                      {entry.dir ? null : (
                        <Button
                          variant="ghost"
                          size="icon"
                          className="size-7"
                          title="Download"
                          onClick={() =>
                            api
                              .workspaceDownload(entry.path)
                              .catch((cause) => toast.error(`Download failed: ${(cause as Error).message}`))
                          }
                        >
                          <DownloadIcon className="size-3.5" />
                        </Button>
                      )}
                      <Button
                        variant="ghost"
                        size="icon"
                        className="text-destructive size-7"
                        title="Delete"
                        onClick={() => remove(entry)}
                      >
                        <Trash2Icon className="size-3.5" />
                      </Button>
                    </div>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </CardContent>
      </Card>

      <Sheet open={edit !== null} onOpenChange={(open) => !open && setEdit(null)}>
        <SheetContent side="right" className="flex w-full flex-col gap-0 p-0 sm:max-w-2xl">
          {edit ? (
            <>
              <SheetHeader className="border-b p-4">
                <SheetTitle className="flex items-center gap-2 truncate font-mono text-sm">
                  <FileIcon className="size-4 shrink-0" />
                  <span className="truncate" title={edit.file.path}>
                    {edit.file.path}
                  </span>
                </SheetTitle>
                <span className="text-muted-foreground text-xs">{fmtSize(edit.file.size)}</span>
              </SheetHeader>

              {edit.file.binary || edit.file.too_large ? (
                <div className="flex flex-1 flex-col items-center justify-center gap-3 p-8 text-center">
                  <p className="text-muted-foreground text-sm">
                    {edit.file.too_large
                      ? "File too large for online preview/editing."
                      : "Binary file; online preview/editing is not supported."}
                  </p>
                  <Button variant="outline" onClick={() => api.workspaceDownload(edit.file.path)}>
                    <DownloadIcon /> Download file
                  </Button>
                </div>
              ) : (
                <>
                  <div className="min-h-0 flex-1 p-3">
                    <Textarea
                      value={edit.content}
                      onChange={(event) => setEdit({ ...edit, content: event.target.value, dirty: true })}
                      spellCheck={false}
                      className="h-full min-h-[50vh] resize-none font-mono text-xs leading-relaxed"
                    />
                  </div>
                  <SheetFooter className="flex-row items-center justify-between border-t p-3">
                    <span className="text-muted-foreground text-xs">{edit.dirty ? "Unsaved changes" : "In sync"}</span>
                    <div className="flex gap-2">
                      <Button variant="outline" onClick={() => api.workspaceDownload(edit.file.path)}>
                        <DownloadIcon /> Download
                      </Button>
                      <Button onClick={saveFile} disabled={!edit.dirty || edit.saving}>
                        <SaveIcon /> {edit.saving ? "Saving…" : "Save"}
                      </Button>
                    </div>
                  </SheetFooter>
                </>
              )}
            </>
          ) : null}
        </SheetContent>
      </Sheet>

      <Dialog open={mkdirOpen} onOpenChange={setMkdirOpen}>
        <DialogContent className="sm:max-w-sm">
          <DialogHeader>
            <DialogTitle>New folder</DialogTitle>
          </DialogHeader>
          <Input
            autoFocus
            value={mkdirName}
            onChange={(event) => setMkdirName(event.target.value)}
            onKeyDown={(event) => event.key === "Enter" && makeDirectory()}
            placeholder="Folder name"
          />
          <DialogFooter>
            <Button variant="outline" onClick={() => setMkdirOpen(false)}>
              Cancel
            </Button>
            <Button onClick={makeDirectory} disabled={!mkdirName.trim()}>
              Create
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}
