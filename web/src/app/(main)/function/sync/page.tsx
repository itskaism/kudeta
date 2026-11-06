// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { AlertCircleIcon, CheckCircle2Icon, DownloadIcon, PlugZapIcon, RefreshCwIcon, SearchIcon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { api } from "@/lib/api";
import type { SSProject, SSTask } from "@/lib/types";

type SourceStatus = {
  exists: boolean;
  configured: boolean;
  enabled: boolean;
  reachable: boolean;
  url?: string;
  tools: string[];
};

type Dimension = "project" | "task";

const ASSET_TYPES = [
  { key: "subdomain", label: "Subdomain" },
  { key: "service", label: "Service" },
  { key: "app", label: "App" },
];

const PAGE_SIZE = 50;

export default function AssetSyncPage() {
  return (
    <div className="p-4 md:p-6">
      <div className="mb-4">
        <h1 className="font-semibold text-xl">Asset sync</h1>
        <p className="text-muted-foreground text-sm">Sync assets into the store from external data sources</p>
      </div>
      <Tabs defaultValue="scopesentry">
        <TabsList>
          <TabsTrigger value="scopesentry">ScopeSentry</TabsTrigger>
        </TabsList>
        <TabsContent value="scopesentry" className="mt-4">
          <ScopeSentryPanel />
        </TabsContent>
      </Tabs>
    </div>
  );
}

function ScopeSentryPanel() {
  const [status, setStatus] = React.useState<SourceStatus | null>(null);
  const [loading, setLoading] = React.useState(true);

  const loadStatus = React.useCallback(() => {
    setLoading(true);
    api
      .ssStatus()
      .then(setStatus)
      .catch((cause) => toast.error(`Failed to read data source status: ${cause.message}`))
      .finally(() => setLoading(false));
  }, []);

  React.useEffect(() => {
    loadStatus();
  }, [loadStatus]);

  const ready = Boolean(status?.exists && status.configured && status.enabled);

  return (
    <div className="space-y-4">
      <DataSourceCard status={status} loading={loading} onChanged={loadStatus} />
      {ready ? (
        <SyncWorkbench />
      ) : (
        <Card>
          <CardContent className="py-8 text-center text-muted-foreground text-sm">
            Once the data source is ready, you can pick projects / tasks to sync.
          </CardContent>
        </Card>
      )}
    </div>
  );
}

function DataSourceCard({
  status,
  loading,
  onChanged,
}: {
  status: SourceStatus | null;
  loading: boolean;
  onChanged: () => void;
}) {
  const [url, setUrl] = React.useState("");
  const [apiKey, setApiKey] = React.useState("");
  const [busy, setBusy] = React.useState(false);

  React.useEffect(() => {
    if (status?.url) setUrl(status.url);
  }, [status?.url]);

  const create = async () => {
    setBusy(true);
    try {
      await api.ssDatasource({});
      toast.success("ScopeSentry data source created; fill in the URL and key");
      onChanged();
    } catch (cause) {
      toast.error(`Create failed: ${(cause as Error).message}`);
    } finally {
      setBusy(false);
    }
  };

  const save = async () => {
    if (!url.trim()) {
      toast.error("Please enter the MCP URL");
      return;
    }
    setBusy(true);
    try {
      const result = await api.ssDatasource({ url: url.trim(), api_key: apiKey.trim() });
      toast.success(result.enabled ? "Data source saved and enabled" : "Saved (enable conditions not yet met)");
      setApiKey("");
      onChanged();
    } catch (cause) {
      toast.error(`Save failed: ${(cause as Error).message}`);
    } finally {
      setBusy(false);
    }
  };

  return (
    <Card>
      <CardHeader className="flex flex-row items-center justify-between">
        <CardTitle className="flex items-center gap-2 text-base">
          <PlugZapIcon className="size-4" /> Data source status
          <StatusBadge status={status} loading={loading} />
        </CardTitle>
        <Button variant="ghost" size="sm" onClick={onChanged} disabled={loading}>
          <RefreshCwIcon className={loading ? "size-4 animate-spin" : "size-4"} /> Refresh
        </Button>
      </CardHeader>
      <CardContent className="space-y-3">
        {!status?.exists ? (
          <div className="flex items-center justify-between gap-4">
            <p className="text-muted-foreground text-sm">
              No ScopeSentry data source yet. Creating one adds a placeholder MCP (empty URL/key, disabled).
            </p>
            <Button onClick={create} disabled={busy}>
              Create data source
            </Button>
          </div>
        ) : (
          <>
            {!status.configured ? (
              <p className="text-amber-600 text-sm dark:text-amber-500">
                The data source is created but not configured; fill in the MCP URL and API key, then enable it.
              </p>
            ) : null}
            {status.configured && !status.enabled ? (
              <p className="text-amber-600 text-sm dark:text-amber-500">
                The data source is configured but not enabled; it will be enabled automatically on save.
              </p>
            ) : null}
            <div className="grid gap-3 md:grid-cols-2">
              <div className="space-y-1.5">
                <Label>MCP URL</Label>
                <Input
                  placeholder="http://<host>:8082/mcp"
                  value={url}
                  onChange={(event) => setUrl(event.target.value)}
                />
              </div>
              <div className="space-y-1.5">
                <Label>API Key (X-API-Key; leave empty to keep the current value)</Label>
                <Input
                  type="password"
                  placeholder="ssk_..."
                  value={apiKey}
                  onChange={(event) => setApiKey(event.target.value)}
                />
              </div>
            </div>
            <div className="flex items-center gap-2">
              <Button onClick={save} disabled={busy}>
                Save & enable
              </Button>
              {status.enabled && status.tools.length > 0 ? (
                <span className="text-muted-foreground text-xs">{status.tools.length} tools discovered</span>
              ) : null}
            </div>
          </>
        )}
      </CardContent>
    </Card>
  );
}

function StatusBadge({ status, loading }: { status: SourceStatus | null; loading: boolean }) {
  if (loading || !status) return <Badge variant="secondary">Checking…</Badge>;
  if (!status.exists) return <Badge variant="destructive">Not created</Badge>;
  if (!status.configured) return <Badge variant="outline">Not configured</Badge>;
  if (!status.enabled) return <Badge variant="outline">Not enabled</Badge>;
  if (status.reachable) {
    return (
      <Badge className="bg-emerald-600 hover:bg-emerald-600">
        <CheckCircle2Icon className="mr-1 size-3" /> Connected
      </Badge>
    );
  }
  return (
    <Badge variant="destructive">
      <AlertCircleIcon className="mr-1 size-3" /> Unreachable
    </Badge>
  );
}

function SyncWorkbench() {
  const [dimension, setDimension] = React.useState<Dimension>("project");
  const [assetTypes, setAssetTypes] = React.useState<Record<string, boolean>>({
    subdomain: true,
    service: true,
    app: true,
  });
  const [createCompany, setCreateCompany] = React.useState(true);

  const [projects, setProjects] = React.useState<SSProject[]>([]);
  const [tasks, setTasks] = React.useState<SSTask[]>([]);
  const [loading, setLoading] = React.useState(false);
  const [search, setSearch] = React.useState("");
  const [page, setPage] = React.useState(1);
  const [selected, setSelected] = React.useState<Set<string>>(new Set());

  const [syncing, setSyncing] = React.useState(false);
  const [result, setResult] = React.useState<Awaited<ReturnType<typeof api.ssSync>> | null>(null);

  const load = React.useCallback(() => {
    setLoading(true);
    setSelected(new Set());
    const request =
      dimension === "project"
        ? api.ssProjects(page, PAGE_SIZE, search).then((response) => setProjects(response.projects))
        : api.ssTasks(page, PAGE_SIZE, search).then(setTasks);
    request.catch((cause) => toast.error(`Failed to load the list: ${cause.message}`)).finally(() => setLoading(false));
  }, [dimension, page, search]);

  React.useEffect(() => {
    load();
  }, [load]);

  const rows = dimension === "project" ? projects : tasks;
  const idOf = (row: SSProject | SSTask) => (dimension === "project" ? (row as SSProject).id : (row as SSTask).name);

  const toggle = (id: string) => {
    setSelected((previous) => {
      const next = new Set(previous);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const toggleAll = () => {
    setSelected((previous) => (previous.size === rows.length ? new Set() : new Set(rows.map(idOf))));
  };

  const chosenTypes = ASSET_TYPES.filter((entry) => assetTypes[entry.key]).map((entry) => entry.key);

  const runSync = async () => {
    if (selected.size === 0) {
      toast.error(`Select at least one ${dimension === "project" ? "project" : "task"}`);
      return;
    }
    if (chosenTypes.length === 0) {
      toast.error("Select at least one asset type");
      return;
    }
    setSyncing(true);
    setResult(null);
    try {
      const response = await api.ssSync({
        dimension,
        targets: [...selected],
        asset_types: chosenTypes,
        create_company: dimension === "project" ? createCompany : false,
      });
      setResult(response);
      const total = Object.values(response.synced ?? {}).reduce((sum, count) => sum + count, 0);
      toast.success(`Sync finished; ${total} assets ingested in total`);
    } catch (cause) {
      toast.error(`Sync failed: ${(cause as Error).message}`);
    } finally {
      setSyncing(false);
    }
  };

  const renderRows = () => {
    if (loading) {
      return (
        <TableRow>
          <TableCell colSpan={4} className="py-8 text-center text-muted-foreground text-sm">
            Loading…
          </TableCell>
        </TableRow>
      );
    }
    if (rows.length === 0) {
      return (
        <TableRow>
          <TableCell colSpan={4} className="py-8 text-center text-muted-foreground text-sm">
            No data
          </TableCell>
        </TableRow>
      );
    }
    if (dimension === "project") {
      return projects.map((project) => (
        <TableRow key={project.id} className="cursor-pointer" onClick={() => toggle(project.id)}>
          <TableCell onClick={(event) => event.stopPropagation()}>
            <Checkbox checked={selected.has(project.id)} onCheckedChange={() => toggle(project.id)} />
          </TableCell>
          <TableCell className="font-medium">{project.name}</TableCell>
          <TableCell>{project.tag ? <Badge variant="secondary">{project.tag}</Badge> : "—"}</TableCell>
          <TableCell className="text-right">{project.AssetCount ?? 0}</TableCell>
        </TableRow>
      ));
    }
    return tasks.map((task) => (
      <TableRow key={task.id} className="cursor-pointer" onClick={() => toggle(task.name)}>
        <TableCell onClick={(event) => event.stopPropagation()}>
          <Checkbox checked={selected.has(task.name)} onCheckedChange={() => toggle(task.name)} />
        </TableCell>
        <TableCell className="font-medium">{task.name}</TableCell>
        <TableCell>
          <Badge variant={task.progress === 100 ? "secondary" : "outline"}>
            {task.progress != null ? `${task.progress}%` : "—"}
          </Badge>
        </TableCell>
        <TableCell className="text-muted-foreground text-xs">{task.endTime || task.creatTime || "—"}</TableCell>
      </TableRow>
    ));
  };

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base">Pick data to sync</CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        <Tabs
          value={dimension}
          onValueChange={(value) => {
            setDimension(value as Dimension);
            setPage(1);
          }}
        >
          <TabsList>
            <TabsTrigger value="project">By project</TabsTrigger>
            <TabsTrigger value="task">By task</TabsTrigger>
          </TabsList>
        </Tabs>

        <div className="flex flex-wrap items-center gap-4">
          <span className="font-medium text-sm">Assets to sync:</span>
          {ASSET_TYPES.map((entry) => (
            <label key={entry.key} htmlFor={`at-${entry.key}`} className="flex items-center gap-1.5 text-sm">
              <Checkbox
                id={`at-${entry.key}`}
                checked={Boolean(assetTypes[entry.key])}
                onCheckedChange={(checked) =>
                  setAssetTypes((previous) => ({ ...previous, [entry.key]: Boolean(checked) }))
                }
              />
              {entry.label}
            </label>
          ))}
          {dimension === "project" ? (
            <label htmlFor="create-company" className="flex items-center gap-1.5 text-sm">
              <Checkbox
                id="create-company"
                checked={createCompany}
                onCheckedChange={(checked) => setCreateCompany(Boolean(checked))}
              />
              Create a company per project and write its asset scope
            </label>
          ) : null}
        </div>

        <div className="flex items-center gap-2">
          <div className="relative max-w-xs flex-1">
            <SearchIcon className="absolute top-1/2 left-2 size-4 -translate-y-1/2 text-muted-foreground" />
            <Input
              className="pl-8"
              placeholder={dimension === "project" ? "Search project names" : "Search task names"}
              value={search}
              onChange={(event) => setSearch(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Enter") {
                  setPage(1);
                  load();
                }
              }}
            />
          </div>
          <Button variant="outline" size="sm" onClick={load} disabled={loading}>
            <RefreshCwIcon className={loading ? "size-4 animate-spin" : "size-4"} />
          </Button>
          <div className="flex-1" />
          <span className="text-muted-foreground text-xs">{selected.size} selected</span>
          <Button onClick={runSync} disabled={syncing || selected.size === 0}>
            <DownloadIcon className={syncing ? "size-4 animate-pulse" : "size-4"} /> Sync selected
          </Button>
        </div>

        <div className="rounded-md border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-10">
                  <Checkbox checked={rows.length > 0 && selected.size === rows.length} onCheckedChange={toggleAll} />
                </TableHead>
                <TableHead>{dimension === "project" ? "Project name" : "Task name"}</TableHead>
                {dimension === "project" ? (
                  <>
                    <TableHead>Tag</TableHead>
                    <TableHead className="text-right">Assets</TableHead>
                  </>
                ) : (
                  <>
                    <TableHead>Status</TableHead>
                    <TableHead>Time</TableHead>
                  </>
                )}
              </TableRow>
            </TableHeader>
            <TableBody>{renderRows()}</TableBody>
          </Table>
        </div>

        <div className="flex items-center justify-end gap-2">
          <Button
            variant="outline"
            size="sm"
            disabled={page <= 1 || loading}
            onClick={() => setPage((value) => value - 1)}
          >
            Previous
          </Button>
          <span className="text-muted-foreground text-xs">Page {page}</span>
          <Button
            variant="outline"
            size="sm"
            disabled={rows.length < PAGE_SIZE || loading}
            onClick={() => setPage((value) => value + 1)}
          >
            Next
          </Button>
        </div>

        {result ? <SyncResult result={result} /> : null}
      </CardContent>
    </Card>
  );
}

const RESULT_LABELS: Record<string, string> = { subdomain: "Subdomain", service: "Service", app: "App", ip: "IP" };

function SyncResult({ result }: { result: Awaited<ReturnType<typeof api.ssSync>> }) {
  const synced = result.synced ?? {};
  return (
    <div className="space-y-2 rounded-md border bg-muted/40 p-3 text-sm">
      <div className="flex flex-wrap gap-3">
        {Object.entries(synced).map(([kind, count]) => (
          <Badge key={kind} variant="secondary">
            {RESULT_LABELS[kind] ?? kind}: {count}
          </Badge>
        ))}
      </div>
      {result.companies && result.companies.length > 0 ? (
        <p className="text-muted-foreground">Companies created/updated: {result.companies.join(", ")}</p>
      ) : null}
      {result.warnings && result.warnings.length > 0 ? (
        <ul className="list-inside list-disc text-amber-600 dark:text-amber-500">
          {result.warnings.map((warning) => (
            <li key={warning}>{warning}</li>
          ))}
        </ul>
      ) : null}
      {result.errors && result.errors.length > 0 ? (
        <ul className="list-inside list-disc text-destructive">
          {result.errors.slice(0, 20).map((error) => (
            <li key={error}>{error}</li>
          ))}
          {result.errors.length > 20 ? <li>… {result.errors.length} errors in total</li> : null}
        </ul>
      ) : null}
    </div>
  );
}
