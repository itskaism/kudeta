// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import {
  BuildingIcon,
  ChevronLeftIcon,
  ChevronRightIcon,
  GlobeIcon,
  KeyRoundIcon,
  LayoutTemplateIcon,
  LinkIcon,
  type LucideIcon,
  NetworkIcon,
  RefreshCwIcon,
  SmartphoneIcon,
  Trash2Icon,
} from "lucide-react";
import { toast } from "sonner";

import { AssetDslSearch } from "@/components/asset-dsl-search";
import { ScopeTextEditor } from "@/components/scope-text-editor";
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
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
} from "@/components/ui/sheet";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { api } from "@/lib/api";
import { parseCompanyScopeText } from "@/lib/company-scope";
import type { Asset, Company, CompanyScopeRule } from "@/lib/types";
import { cn } from "@/lib/utils";

import { ReadStatus, useResource } from "../tasks/detail/resource";

const METHOD_CLASS: Record<string, string> = {
  GET: "bg-emerald-100 text-emerald-700",
  POST: "bg-blue-100 text-blue-700",
  PUT: "bg-amber-100 text-amber-700",
  PATCH: "bg-orange-100 text-orange-700",
  DELETE: "bg-red-100 text-red-700",
  HEAD: "bg-purple-100 text-purple-700",
  OPTIONS: "bg-slate-100 text-slate-600",
};

function MethodBadge({ method }: { method: string }) {
  const upper = method.toUpperCase();
  return (
    <span
      className={cn(
        "inline-block rounded px-1.5 py-0.5 font-mono text-[10px] font-semibold leading-none",
        METHOD_CLASS[upper] ?? "bg-muted text-muted-foreground",
      )}
    >
      {upper || "-"}
    </span>
  );
}

function statusTone(code: number) {
  if (code >= 500) return "text-red-500";
  if (code >= 400) return "text-amber-500";
  if (code >= 300) return "text-blue-500";
  if (code >= 200) return "text-emerald-500";
  return "text-muted-foreground";
}

const PAGE_SIZES = [25, 50, 100, 200];

const TABS: { key: string; label: string; icon: LucideIcon }[] = [
  { key: "company", label: "Companies", icon: BuildingIcon },
  { key: "root_domain", label: "Root domains", icon: GlobeIcon },
  { key: "ip", label: "IP", icon: NetworkIcon },
  { key: "subdomain", label: "Subdomains", icon: GlobeIcon },
  { key: "app", label: "Apps", icon: SmartphoneIcon },
  { key: "service", label: "Services", icon: LayoutTemplateIcon },
  { key: "endpoint", label: "Endpoints", icon: LinkIcon },
];

export default function AssetsPage() {
  const [tab, setTab] = React.useState("company");
  const [query, setQuery] = React.useState("");
  const [page, setPage] = React.useState(0);
  const [size, setSize] = React.useState(50);

  const [selected, setSelected] = React.useState<Set<number>>(new Set());
  const [deleteIds, setDeleteIds] = React.useState<number[]>([]);
  const [deleteOpen, setDeleteOpen] = React.useState(false);
  const [deleting, setDeleting] = React.useState(false);

  const [companyTarget, setCompanyTarget] = React.useState<Company | null>(null);
  const [companyDeleteAssets, setCompanyDeleteAssets] = React.useState(false);
  const [companyDeleting, setCompanyDeleting] = React.useState(false);

  const companyResult = useResource("companies", () => api.companies());
  const countResult = useResource("asset-counts", () => api.assetCounts());
  const companies = companyResult.data ?? [];
  const counts = countResult.data ?? {};
  const dsl = query.trim();
  const list = useResource(
    tab === "company" ? null : JSON.stringify([tab, page, size, dsl]),
    () => (dsl ? api.searchAssets(dsl, tab, size, page * size) : api.assets(tab, size, page * size)),
    0,
    dsl ? 400 : 0,
  );
  const currentRows = list.data?.assets ?? [];
  const total = list.data?.total ?? 0;
  const loaded = Boolean(list.data);
  const loading = tab === "company" ? companyResult.loading : list.loading;
  function refresh() {
    companyResult.retry();
    countResult.retry();
    list.retry();
    setSelected(new Set());
  }

  const toggleSelect = (id: number) => {
    setSelected((previous) => {
      const next = new Set(previous);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const toggleSelectAll = (ids: number[]) => {
    setSelected((previous) => {
      const all = ids.every((id) => previous.has(id));
      const next = new Set(previous);
      for (const id of ids) {
        if (all) next.delete(id);
        else next.add(id);
      }
      return next;
    });
  };

  const openDelete = (ids: number[]) => {
    setDeleteIds(ids);
    setDeleteOpen(true);
  };

  const confirmDelete = async () => {
    setDeleting(true);
    try {
      const result = await api.deleteAssets(deleteIds);
      toast.success(`Deleted ${result.deleted} assets`);
      setSelected(new Set());
      refresh();
    } catch (cause) {
      toast.error("Delete failed: " + String((cause as Error)?.message ?? cause));
    } finally {
      setDeleting(false);
      setDeleteOpen(false);
    }
  };

  const confirmDeleteCompany = async () => {
    if (!companyTarget) return;
    setCompanyDeleting(true);
    try {
      const result = await api.deleteCompany(companyTarget.id, companyDeleteAssets);
      toast.success(
        companyDeleteAssets && result.assets_deleted > 0
          ? `Company deleted, along with ${result.assets_deleted} assets`
          : "Company deleted",
      );
      refresh();
    } catch (cause) {
      toast.error("Delete failed: " + String((cause as Error)?.message ?? cause));
    } finally {
      setCompanyDeleting(false);
      setCompanyTarget(null);
      setCompanyDeleteAssets(false);
    }
  };

  React.useEffect(() => {
    if (!loaded) return;
    const lastPage = Math.max(0, Math.ceil(total / size) - 1);
    if (page > lastPage) setPage(lastPage);
  }, [page, size, loaded, total]);

  const companyById = React.useMemo(() => {
    const map = new Map<number, string>();
    for (const company of companies) map.set(company.id, company.name);
    return map;
  }, [companies]);

  const companyName = (id?: number) => (id ? (companyById.get(id) ?? "") : "");

  const tabCounts: Record<string, number | undefined> = { ...counts, company: companyResult.data?.length };
  const totalAssets = Object.values(counts).reduce((sum, value) => sum + value, 0);

  const searchBox = (
    <AssetDslSearch
      query={query}
      onChange={(value) => {
        setPage(0);
        setQuery(value);
        setSelected(new Set());
      }}
      loading={loading}
      error={dsl ? (list.error?.message ?? "") : ""}
      count={dsl && loaded ? total : undefined}
    />
  );

  return (
    <div className="flex h-[calc(100vh-6rem)] min-h-0 flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight">Assets</h1>
        </div>
        <div className="flex max-w-full flex-wrap items-center gap-2">
          {countResult.data && (
            <span className="text-sm text-muted-foreground">
              <span className="tabular-nums">{totalAssets}</span> assets in total
            </span>
          )}
          {selected.size > 0 ? (
            <Button variant="destructive" size="sm" onClick={() => openDelete(Array.from(selected))}>
              <Trash2Icon className="size-3.5" /> Delete selected ({selected.size})
            </Button>
          ) : null}
          <Button variant="outline" size="sm" onClick={refresh} disabled={loading}>
            <RefreshCwIcon className={cn("size-4", loading && "animate-spin")} /> Refresh
          </Button>
          <CompanyDialog onSaved={refresh} />
        </div>
      </div>

      <ReadStatus resource={companyResult} label="companies" />
      <ReadStatus resource={countResult} label="asset totals" />
      <Tabs
        value={tab}
        onValueChange={(value) => {
          setTab(value);
          setPage(0);
          setQuery("");
          setSelected(new Set());
        }}
        className="flex min-h-0 flex-1 flex-col gap-4"
      >
        <div className="overflow-x-auto overflow-y-hidden">
          <TabsList variant="default">
            {TABS.map((entry) => (
              <TabsTrigger key={entry.key} value={entry.key}>
                <entry.icon className="size-3.5" />
                {entry.label}
                <span className="ml-1 tabular-nums text-muted-foreground">{tabCounts[entry.key] ?? "-"}</span>
              </TabsTrigger>
            ))}
          </TabsList>
        </div>

        <TabsContent value="company" className="mt-0 flex min-h-0 flex-1 flex-col">
          <Card className="flex min-h-0 flex-1 flex-col overflow-hidden py-0">
            <div className="min-h-0 flex-1 overflow-auto">
              <Table aria-label="Companies">
                <TableHeader className="sticky top-0 z-10 bg-card">
                  <TableRow>
                    <TableHead>Company</TableHead>
                    <TableHead className="w-24 text-right">Assets</TableHead>
                    <TableHead>Asset scope</TableHead>
                    <TableHead className="w-36 text-right">Actions</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {companies.map((company) => (
                    <TableRow key={company.id}>
                      <TableCell>
                        <div className="flex items-center gap-2">
                          <CompanyAvatar name={company.name} logo={company.logo} />
                          <span className="font-medium">{company.name}</span>
                        </div>
                      </TableCell>
                      <TableCell className="text-right text-sm tabular-nums">{company.asset_count}</TableCell>
                      <TableCell>
                        {company.scope?.length ? (
                          <div className="flex flex-wrap gap-1">
                            {company.scope.map((scope, index) => (
                              <Badge key={index} variant="secondary" className="font-mono text-[11px]">
                                {scope.raw}
                              </Badge>
                            ))}
                          </div>
                        ) : (
                          <span className="text-xs text-muted-foreground">No scope set</span>
                        )}
                      </TableCell>
                      <TableCell className="text-right">
                        <div className="flex items-center justify-end gap-1.5">
                          <EditScopeDialog company={company} onSaved={refresh} />
                          <AppendScopeDialog company={company} onSaved={refresh} />
                          <Button
                            variant="ghost"
                            size="icon"
                            className="size-7 text-muted-foreground hover:text-destructive"
                            onClick={() => {
                              setCompanyTarget(company);
                              setCompanyDeleteAssets(false);
                            }}
                            aria-label={`Delete company ${company.name}`}
                          >
                            <Trash2Icon className="size-3.5" />
                          </Button>
                        </div>
                      </TableCell>
                    </TableRow>
                  ))}
                  {companyResult.data && companies.length === 0 ? (
                    <TableRow>
                      <TableCell colSpan={4} className="py-10 text-center text-sm text-muted-foreground">
                        No companies yet. Click "Add company" in the top-right corner and fill in the asset scope; the
                        system will automatically claim matching assets.
                      </TableCell>
                    </TableRow>
                  ) : null}
                </TableBody>
              </Table>
            </div>
          </Card>
        </TabsContent>

        {list.error && <ReadStatus resource={list} label="assets" />}
        <TabsContent value="root_domain" className="mt-0 flex min-h-0 flex-1 flex-col gap-2">
          {searchBox}
          <AssetCard
            cols={["", "Domain", "ICP filing", "Company", ""]}
            loaded={loaded}
            unavailable={Boolean(list.error)}
            total={total}
            page={page}
            size={size}
            onSize={setSize}
            onPage={setPage}
            rows={currentRows}
            selected={selected}
            onToggleAll={toggleSelectAll}
          >
            {currentRows.map((asset) => (
              <TableRow key={asset.id} className={selected.has(asset.id) ? "bg-muted/40" : undefined}>
                <TableCell className="w-8 pr-0">
                  <Checkbox
                    aria-label={`Select asset ${asset.domain || asset.id}`}
                    checked={selected.has(asset.id)}
                    onCheckedChange={() => toggleSelect(asset.id)}
                  />
                </TableCell>
                <TableCell className="font-mono text-xs font-medium">{asset.domain}</TableCell>
                <TableCell className="text-xs">{asset.icp || "-"}</TableCell>
                <TableCell className="text-xs">
                  {companyName(asset.company_id) || <span className="text-muted-foreground">Unassigned</span>}
                </TableCell>
                <TableCell className="w-8 pl-0">
                  <Button
                    variant="ghost"
                    size="icon"
                    className="size-7 text-muted-foreground hover:text-destructive"
                    onClick={() => openDelete([asset.id])}
                    aria-label={`Delete asset ${asset.domain || asset.id}`}
                  >
                    <Trash2Icon className="size-3.5" />
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </AssetCard>
        </TabsContent>

        <TabsContent value="ip" className="mt-0 flex min-h-0 flex-1 flex-col gap-2">
          {searchBox}
          <AssetCard
            cols={["", "IP", "C-segment", "Bound domains", "Open ports", ""]}
            loaded={loaded}
            unavailable={Boolean(list.error)}
            total={total}
            page={page}
            size={size}
            onSize={setSize}
            onPage={setPage}
            rows={currentRows}
            selected={selected}
            onToggleAll={toggleSelectAll}
          >
            {currentRows.map((asset) => (
              <TableRow key={asset.id} className={selected.has(asset.id) ? "bg-muted/40" : undefined}>
                <TableCell className="w-8 pr-0">
                  <Checkbox
                    aria-label={`Select asset ${asset.ip || asset.id}`}
                    checked={selected.has(asset.id)}
                    onCheckedChange={() => toggleSelect(asset.id)}
                  />
                </TableCell>
                <TableCell className="font-mono text-xs font-medium">{asset.ip}</TableCell>
                <TableCell className="font-mono text-xs">{asset.c_segment || "-"}</TableCell>
                <TableCell>
                  <Chips items={asset.bound_domains ?? []} mono />
                </TableCell>
                <TableCell>
                  <Chips
                    items={(asset.open_ports ?? []).map((entry) =>
                      entry.service ? `${entry.port}/${entry.service}` : String(entry.port),
                    )}
                    mono
                  />
                </TableCell>
                <TableCell className="w-8 pl-0">
                  <Button
                    variant="ghost"
                    size="icon"
                    className="size-7 text-muted-foreground hover:text-destructive"
                    onClick={() => openDelete([asset.id])}
                    aria-label={`Delete asset ${asset.ip || asset.id}`}
                  >
                    <Trash2Icon className="size-3.5" />
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </AssetCard>
        </TabsContent>

        <TabsContent value="subdomain" className="mt-0 flex min-h-0 flex-1 flex-col gap-2">
          {searchBox}
          <AssetCard
            cols={["", "Domain", "Root domain", "Record type", "Record value", ""]}
            loaded={loaded}
            unavailable={Boolean(list.error)}
            total={total}
            page={page}
            size={size}
            onSize={setSize}
            onPage={setPage}
            rows={currentRows}
            selected={selected}
            onToggleAll={toggleSelectAll}
          >
            {currentRows.map((asset) => (
              <TableRow key={asset.id} className={selected.has(asset.id) ? "bg-muted/40" : undefined}>
                <TableCell className="w-8 pr-0">
                  <Checkbox
                    aria-label={`Select asset ${asset.domain || asset.id}`}
                    checked={selected.has(asset.id)}
                    onCheckedChange={() => toggleSelect(asset.id)}
                  />
                </TableCell>
                <TableCell className="font-mono text-xs font-medium">{asset.domain}</TableCell>
                <TableCell className="font-mono text-xs">{asset.root_domain || "-"}</TableCell>
                <TableCell className="text-xs">{asset.record_type || "-"}</TableCell>
                <TableCell className="max-w-xs truncate font-mono text-xs">
                  {(Array.isArray(asset.record_value) ? asset.record_value.join(", ") : asset.record_value) || "-"}
                </TableCell>
                <TableCell className="w-8 pl-0">
                  <Button
                    variant="ghost"
                    size="icon"
                    className="size-7 text-muted-foreground hover:text-destructive"
                    onClick={() => openDelete([asset.id])}
                    aria-label={`Delete asset ${asset.domain || asset.id}`}
                  >
                    <Trash2Icon className="size-3.5" />
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </AssetCard>
        </TabsContent>

        <TabsContent value="app" className="mt-0 flex min-h-0 flex-1 flex-col gap-2">
          {searchBox}
          <AssetCard
            cols={["", "App name", "Bundle ID", "Category", "ICP filing", ""]}
            loaded={loaded}
            unavailable={Boolean(list.error)}
            total={total}
            page={page}
            size={size}
            onSize={setSize}
            onPage={setPage}
            rows={currentRows}
            selected={selected}
            onToggleAll={toggleSelectAll}
          >
            {currentRows.map((asset) => (
              <TableRow key={asset.id} className={selected.has(asset.id) ? "bg-muted/40" : undefined}>
                <TableCell className="w-8 pr-0">
                  <Checkbox
                    aria-label={`Select asset ${asset.app_name || asset.id}`}
                    checked={selected.has(asset.id)}
                    onCheckedChange={() => toggleSelect(asset.id)}
                  />
                </TableCell>
                <TableCell className="text-xs font-medium">{asset.app_name || "-"}</TableCell>
                <TableCell className="font-mono text-xs">{asset.bundle_id || "-"}</TableCell>
                <TableCell className="text-xs">{asset.category || "-"}</TableCell>
                <TableCell className="text-xs">{asset.app_icp || "-"}</TableCell>
                <TableCell className="w-8 pl-0">
                  <Button
                    variant="ghost"
                    size="icon"
                    className="size-7 text-muted-foreground hover:text-destructive"
                    onClick={() => openDelete([asset.id])}
                    aria-label={`Delete asset ${asset.app_name || asset.id}`}
                  >
                    <Trash2Icon className="size-3.5" />
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </AssetCard>
        </TabsContent>

        <TabsContent value="service" className="mt-0 flex min-h-0 flex-1 flex-col gap-2">
          {searchBox}
          <AssetCard
            cols={["", "Service", "Domain", "IP", "Port", "Status", "Title", "Fingerprint", "Auth", ""]}
            loaded={loaded}
            unavailable={Boolean(list.error)}
            total={total}
            page={page}
            size={size}
            onSize={setSize}
            onPage={setPage}
            rows={currentRows}
            selected={selected}
            onToggleAll={toggleSelectAll}
          >
            {currentRows.map((asset) => {
              const isHttp = asset.service_type === "http";
              const service = asset.service_name || (isHttp ? "http" : "") || asset.service_type || "";
              let domainCell: React.ReactNode = "-";
              if (isHttp && asset.url) {
                domainCell = (
                  <a
                    href={asset.url}
                    target="_blank"
                    rel="noreferrer"
                    className="text-blue-600 hover:underline dark:text-blue-400"
                  >
                    {asset.domain || asset.url}
                  </a>
                );
              } else if (asset.domain) {
                domainCell = asset.domain;
              }
              return (
                <TableRow key={asset.id} className={selected.has(asset.id) ? "bg-muted/40" : undefined}>
                  <TableCell className="w-8 pr-0">
                    <Checkbox
                      aria-label={`Select asset ${asset.url || asset.id}`}
                      checked={selected.has(asset.id)}
                      onCheckedChange={() => toggleSelect(asset.id)}
                    />
                  </TableCell>
                  <TableCell className="text-xs">
                    <Badge variant={isHttp ? "default" : "secondary"} className="font-mono text-[10px]">
                      {service || "-"}
                    </Badge>
                  </TableCell>
                  <TableCell className="max-w-[14rem] truncate font-mono text-xs" title={asset.domain || asset.url}>
                    {domainCell}
                  </TableCell>
                  <TableCell className="font-mono text-xs">{asset.ip || "-"}</TableCell>
                  <TableCell className="font-mono text-xs tabular-nums">{asset.port || "-"}</TableCell>
                  <TableCell>
                    {asset.status_code != null ? (
                      <span
                        className={cn("font-mono text-xs font-semibold tabular-nums", statusTone(asset.status_code))}
                      >
                        {asset.status_code}
                      </span>
                    ) : (
                      "-"
                    )}
                  </TableCell>
                  <TableCell className="max-w-[12rem] truncate text-xs" title={asset.page_title}>
                    {asset.page_title || "-"}
                  </TableCell>
                  <TableCell>
                    <Chips items={asset.technologies ?? []} />
                  </TableCell>
                  <TableCell>
                    {(asset.auth ?? []).length === 0 ? (
                      <span className="text-xs text-muted-foreground">-</span>
                    ) : (
                      (asset.auth ?? []).map((authItem, index) => {
                        const item = authItem as Record<string, string>;
                        return (
                          <span key={index} className="inline-flex items-center gap-1 text-[11px]">
                            <KeyRoundIcon className="size-3 text-muted-foreground" />
                            <span className="font-mono">{item.type || item.username || "Auth"}</span>
                          </span>
                        );
                      })
                    )}
                  </TableCell>
                  <TableCell className="w-8 pl-0">
                    <Button
                      variant="ghost"
                      size="icon"
                      className="size-7 text-muted-foreground hover:text-destructive"
                      onClick={() => openDelete([asset.id])}
                      aria-label={`Delete asset ${asset.url || asset.id}`}
                    >
                      <Trash2Icon className="size-3.5" />
                    </Button>
                  </TableCell>
                </TableRow>
              );
            })}
          </AssetCard>
        </TabsContent>

        <TabsContent value="endpoint" className="mt-0 flex min-h-0 flex-1 flex-col gap-2">
          {searchBox}
          <AssetCard
            cols={["", "Method", "Full URL", "Params", ""]}
            loaded={loaded}
            unavailable={Boolean(list.error)}
            total={total}
            page={page}
            size={size}
            onSize={setSize}
            onPage={setPage}
            rows={currentRows}
            selected={selected}
            onToggleAll={toggleSelectAll}
          >
            {currentRows.map((asset) => (
              <TableRow key={asset.id} className={selected.has(asset.id) ? "bg-muted/40" : undefined}>
                <TableCell className="w-8 pr-0">
                  <Checkbox
                    aria-label={`Select asset ${asset.url || asset.id}`}
                    checked={selected.has(asset.id)}
                    onCheckedChange={() => toggleSelect(asset.id)}
                  />
                </TableCell>
                <TableCell className="w-16">
                  <MethodBadge method={asset.method || ""} />
                </TableCell>
                <TableCell className="max-w-sm truncate font-mono text-xs" title={asset.url}>
                  {asset.url || "-"}
                </TableCell>
                <TableCell>
                  <Chips
                    items={(asset.params ?? []).map((param) => {
                      const item = param as Record<string, string>;
                      return item.name ? `${item.name}(${item.location || "?"})` : "?";
                    })}
                    mono
                  />
                </TableCell>
                <TableCell className="w-8 pl-0">
                  <Button
                    variant="ghost"
                    size="icon"
                    className="size-7 text-muted-foreground hover:text-destructive"
                    onClick={() => openDelete([asset.id])}
                    aria-label={`Delete asset ${asset.url || asset.id}`}
                  >
                    <Trash2Icon className="size-3.5" />
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </AssetCard>
        </TabsContent>
      </Tabs>

      <AlertDialog open={deleteOpen} onOpenChange={setDeleteOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Confirm delete</AlertDialogTitle>
            <AlertDialogDescription>
              This will permanently delete <span className="font-semibold tabular-nums">{deleteIds.length}</span> asset
              records. This action cannot be undone.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={(event) => {
                event.preventDefault();
                void confirmDelete();
              }}
              disabled={deleting}
              className="bg-destructive text-destructive-foreground hover:bg-destructive/90"
            >
              {deleting ? "Deleting…" : "Confirm delete"}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog
        open={Boolean(companyTarget)}
        onOpenChange={(open) => {
          if (open) return;
          setCompanyTarget(null);
          setCompanyDeleteAssets(false);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Delete company · {companyTarget?.name}</AlertDialogTitle>
            <AlertDialogDescription asChild>
              <div className="space-y-3">
                <p>
                  This will permanently delete the company and its asset scope configuration. This action cannot be
                  undone.
                </p>
                <label
                  htmlFor="delete-assets-opt"
                  className="flex cursor-pointer items-center gap-2.5 rounded-md border p-3 hover:bg-muted/50"
                >
                  <Checkbox
                    id="delete-assets-opt"
                    checked={companyDeleteAssets}
                    onCheckedChange={(value) => setCompanyDeleteAssets(Boolean(value))}
                  />
                  <span className="text-sm leading-snug">
                    Also delete all assets under this company
                    <span className="block text-xs text-muted-foreground">
                      Leave unchecked to keep the assets and only remove the ownership
                    </span>
                  </span>
                </label>
              </div>
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={companyDeleting}>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={(event) => {
                event.preventDefault();
                void confirmDeleteCompany();
              }}
              disabled={companyDeleting}
              className="bg-destructive text-destructive-foreground hover:bg-destructive/90"
            >
              {companyDeleting ? "Deleting…" : "Confirm delete"}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

function AssetCard({
  cols,
  loaded,
  unavailable,
  total,
  page,
  size,
  onSize,
  onPage,
  rows: dataRows,
  selected,
  onToggleAll,
  children,
}: {
  cols: string[];
  loaded: boolean;
  unavailable: boolean;
  total: number;
  page: number;
  size: number;
  onSize: React.Dispatch<React.SetStateAction<number>>;
  onPage: React.Dispatch<React.SetStateAction<number>>;
  rows?: Asset[];
  selected?: Set<number>;
  onToggleAll?: (ids: number[]) => void;
  children: React.ReactNode;
}) {
  const childRows = React.Children.toArray(children);
  const pageCount = Math.max(1, Math.ceil(total / size));
  const start = total === 0 ? 0 : page * size + 1;
  const end = page * size + childRows.length;
  const pageIds = dataRows?.map((row) => row.id) ?? [];
  const allSelected = pageIds.length > 0 && selected != null && pageIds.every((id) => selected.has(id));
  const someSelected = selected != null && pageIds.some((id) => selected.has(id));

  return (
    <Card className="flex min-h-0 flex-1 flex-col overflow-hidden py-0">
      <div className="min-h-0 flex-1 overflow-auto scrollbar-thin scrollbar-track-transparent">
        <Table aria-label={`Assets by ${cols[1]}`}>
          <TableHeader className="sticky top-0 z-10 bg-card">
            <TableRow>
              {cols.map((column, index) =>
                column === "" && index === 0 && onToggleAll ? (
                  <TableHead key={index} className="w-8 pr-0">
                    <Checkbox
                      aria-label="Select all assets on this page"
                      checked={allSelected ? true : someSelected ? "indeterminate" : false}
                      onCheckedChange={() => onToggleAll(pageIds)}
                    />
                  </TableHead>
                ) : (
                  <TableHead key={column + index}>{column}</TableHead>
                ),
              )}
            </TableRow>
          </TableHeader>
          <TableBody>
            {childRows.length > 0 ? (
              childRows
            ) : (
              <TableRow>
                <TableCell colSpan={cols.length} className="py-12 text-center text-sm text-muted-foreground">
                  {loaded ? "No data." : unavailable ? "Assets unavailable." : "Loading…"}
                </TableCell>
              </TableRow>
            )}
          </TableBody>
        </Table>
      </div>
      {total > 0 ? (
        <div className="flex shrink-0 items-center gap-2 border-t px-3 py-1.5 text-xs text-muted-foreground">
          <Select
            value={String(size)}
            onValueChange={(value) => {
              onPage(0);
              onSize(Number(value));
            }}
          >
            <SelectTrigger size="sm" className="h-7 w-24">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectGroup>
                {PAGE_SIZES.map((value) => (
                  <SelectItem key={value} value={String(value)}>
                    {value} / page
                  </SelectItem>
                ))}
              </SelectGroup>
            </SelectContent>
          </Select>
          <span className="tabular-nums">
            {start}-{end} / {total}
          </span>
          {pageCount > 1 ? (
            <div className="flex items-center gap-2">
              <Button
                aria-label="Previous assets page"
                variant="outline"
                size="icon"
                className="size-7"
                disabled={page <= 0}
                onClick={() => onPage((value) => Math.max(0, value - 1))}
              >
                <ChevronLeftIcon />
              </Button>
              <span className="tabular-nums">
                {page + 1} / {pageCount}
              </span>
              <Button
                aria-label="Next assets page"
                variant="outline"
                size="icon"
                className="size-7"
                disabled={page + 1 >= pageCount}
                onClick={() => onPage((value) => Math.min(pageCount - 1, value + 1))}
              >
                <ChevronRightIcon />
              </Button>
            </div>
          ) : null}
        </div>
      ) : null}
    </Card>
  );
}

function Chips({ items, mono }: { items: string[]; mono?: boolean }) {
  const clean = items.filter(Boolean);
  if (clean.length === 0) return <span className="text-xs text-muted-foreground">-</span>;
  return (
    <div className="flex flex-wrap gap-1">
      {clean.map((item, index) => (
        <Badge key={index} variant="outline" className={cn("text-[10px]", mono && "font-mono")}>
          {item}
        </Badge>
      ))}
    </div>
  );
}

function CompanyAvatar({ name, logo }: { name: string; logo?: string }) {
  const initial = (name.trim()[0] ?? "?").toUpperCase();
  return (
    <Avatar className="size-7 shrink-0">
      {logo ? <AvatarImage src={logo} alt={name} /> : null}
      <AvatarFallback className="text-xs">{initial}</AvatarFallback>
    </Avatar>
  );
}

// Backend warnings describe pre-existing data damage, not a failed save; they
// stay up long enough to repair the named assets.
function showScopeWarnings(warnings?: string[]) {
  for (const warning of warnings ?? []) toast.warning(warning, { duration: 15000 });
}

function savedScopeRules(company: Company): CompanyScopeRule[] {
  return (company.scope ?? [])
    .map((scope) => ({ kind: scope.kind, value: scope.raw.trim() }))
    .filter((scope) => scope.value);
}

function savedScopeText(company: Company) {
  return savedScopeRules(company)
    .map((scope) => scope.value)
    .join("\n");
}

function CompanyDialog({ onSaved }: { onSaved: () => void }) {
  const [open, setOpen] = React.useState(false);
  const [name, setName] = React.useState("");
  const [scopeText, setScopeText] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const parsedScope = React.useMemo(() => parseCompanyScopeText(scopeText), [scopeText]);

  React.useEffect(() => {
    if (!open) return;
    setName("");
    setScopeText("");
  }, [open]);

  const submit = async () => {
    if (!name.trim()) {
      toast.error("Please enter a company name");
      return;
    }
    if (parsedScope.errors.length > 0) {
      toast.error("Please fix the invalid asset scope");
      return;
    }
    setBusy(true);
    try {
      const result = await api.createCompany(name.trim(), parsedScope.rules);
      const added = result.scope_added ?? 0;
      const invalid = result.scope_invalid ?? 0;
      if (invalid > 0) toast.warning(`Company created, ${added} scopes added; ${invalid} invalid lines`);
      else toast.success(`Company created, ${added} scopes added`);
      setOpen(false);
      onSaved();
    } catch (cause) {
      const message = String((cause as Error)?.message ?? cause);
      if (/:\s*409$/.test(message)) toast.error("Company already exists; try a different name");
      else toast.error(`Save failed: ${message}`);
    } finally {
      setBusy(false);
    }
  };

  return (
    <Sheet open={open} onOpenChange={setOpen}>
      <SheetTrigger asChild>
        <Button size="sm">
          <BuildingIcon data-icon="inline-start" /> Add company
        </Button>
      </SheetTrigger>
      <SheetContent className="w-full! max-w-none! gap-0 p-0 sm:w-[520px]! sm:max-w-[520px]!">
        <SheetHeader className="border-b p-6">
          <SheetTitle>Add company</SheetTitle>
          <SheetDescription>
            Configure the company and its asset scope. Keywords only serve as agent hints and do not automatically
            assign assets.
          </SheetDescription>
        </SheetHeader>
        <div className="flex-1 overflow-y-auto p-6">
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor="cn-name">Company name</FieldLabel>
              <Input
                id="cn-name"
                placeholder="e.g. Acme Corp (name must be unique)"
                value={name}
                onChange={(event) => setName(event.target.value)}
              />
            </Field>
            <ScopeTextEditor id="cn-scope" value={scopeText} onValueChange={setScopeText} parsed={parsedScope} />
          </FieldGroup>
        </div>
        <SheetFooter className="flex-row justify-end gap-2 border-t p-4">
          <Button variant="outline" onClick={() => setOpen(false)} disabled={busy}>
            Cancel
          </Button>
          <Button onClick={submit} disabled={busy || !name.trim() || parsedScope.errors.length > 0}>
            {busy ? "Saving…" : "Save"}
          </Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}

function EditScopeDialog({ company, onSaved }: { company: Company; onSaved: () => void }) {
  const [open, setOpen] = React.useState(false);
  const [scopeText, setScopeText] = React.useState("");
  const [reason, setReason] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const preservedRules = React.useMemo(() => savedScopeRules(company), [company]);
  const parsedScope = React.useMemo(
    () => parseCompanyScopeText(scopeText, { preservedRules }),
    [preservedRules, scopeText],
  );

  React.useEffect(() => {
    if (!open) return;
    setScopeText(savedScopeText(company));
    setReason("");
  }, [open, company]);

  const submit = async () => {
    if (parsedScope.errors.length > 0) {
      toast.error("Please fix the invalid asset scope");
      return;
    }
    setBusy(true);
    try {
      const result = await api.updateCompanyScope(company.id, parsedScope.rules, reason);
      const invalid = result.invalid ?? 0;
      if (invalid > 0) toast.warning(`Saved; ${invalid} invalid lines`);
      else toast.success(`Scope updated, ${result.added} entries in total`);
      showScopeWarnings(result.warnings);
      setOpen(false);
      onSaved();
    } catch (cause) {
      toast.error(`Save failed: ${String((cause as Error)?.message ?? cause)}`);
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        <Button variant="outline" size="sm" className="h-7">
          Edit
        </Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Edit asset scope · {company.name}</DialogTitle>
          <DialogDescription>
            Saving replaces all existing scopes. ICP matches assets exactly; company keywords only serve as agent hints.
          </DialogDescription>
        </DialogHeader>
        <FieldGroup className="py-2">
          <ScopeTextEditor
            id={`edit-company-scope-${company.id}`}
            value={scopeText}
            onValueChange={setScopeText}
            parsed={parsedScope}
          />
          <Field>
            <FieldLabel htmlFor="es-reason">Attribution basis (optional)</FieldLabel>
            <Input
              id="es-reason"
              placeholder="e.g. certificate / whois / ASN evidence"
              value={reason}
              onChange={(event) => setReason(event.target.value)}
            />
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" onClick={() => setOpen(false)} disabled={busy}>
            Cancel
          </Button>
          <Button onClick={submit} disabled={busy || parsedScope.errors.length > 0}>
            {busy ? "Saving…" : "Overwrite save"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function AppendScopeDialog({ company, onSaved }: { company: Company; onSaved: () => void }) {
  const [open, setOpen] = React.useState(false);
  const [scopeText, setScopeText] = React.useState("");
  const [reason, setReason] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const parsedScope = React.useMemo(() => parseCompanyScopeText(scopeText), [scopeText]);

  React.useEffect(() => {
    if (!open) return;
    setScopeText("");
    setReason("");
  }, [open]);

  const submit = async () => {
    if (parsedScope.rules.length === 0) {
      toast.error("Please enter the scopes to append");
      return;
    }
    if (parsedScope.errors.length > 0) {
      toast.error("Please fix the invalid asset scope");
      return;
    }
    setBusy(true);
    try {
      const result = await api.addCompanyScope(company.id, parsedScope.rules, reason);
      const invalid = result.invalid ?? 0;
      if (invalid > 0) toast.warning(`Saved; ${invalid} invalid lines`);
      else toast.success(`Appended ${result.added} scopes`);
      showScopeWarnings(result.warnings);
      setOpen(false);
      onSaved();
    } catch (cause) {
      toast.error(`Save failed: ${String((cause as Error)?.message ?? cause)}`);
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        <Button variant="outline" size="sm" className="h-7">
          Append
        </Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Append asset scope · {company.name}</DialogTitle>
          <DialogDescription>
            New scopes are appended to the existing ones. ICP matches assets exactly; company keywords only serve as
            agent hints.
          </DialogDescription>
        </DialogHeader>
        <FieldGroup className="py-2">
          <ScopeTextEditor
            id={`append-company-scope-${company.id}`}
            value={scopeText}
            onValueChange={setScopeText}
            parsed={parsedScope}
          />
          <Field>
            <FieldLabel htmlFor="as-reason">Attribution basis (optional)</FieldLabel>
            <Input
              id="as-reason"
              placeholder="e.g. certificate / whois / ASN evidence"
              value={reason}
              onChange={(event) => setReason(event.target.value)}
            />
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" onClick={() => setOpen(false)} disabled={busy}>
            Cancel
          </Button>
          <Button onClick={submit} disabled={busy || parsedScope.rules.length === 0 || parsedScope.errors.length > 0}>
            {busy ? "Saving…" : "Append"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
