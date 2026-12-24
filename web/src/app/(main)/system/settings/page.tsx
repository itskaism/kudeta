// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import {
  ClockIcon,
  CpuIcon,
  FlaskConicalIcon,
  KeyboardIcon,
  RadioTowerIcon,
  SearchIcon,
  ShieldAlertIcon,
  TextQuoteIcon,
} from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { api } from "@/lib/api";
import { CHAT_SEND_MODE_OPTIONS, type ChatSendMode, setChatSendMode, useChatSendMode } from "@/lib/chat-send-mode";
import type { Settings } from "@/lib/types";

import { AuditSnapshotCard } from "./_components/audit-snapshot-card";
import { OpsecCard } from "./_components/opsec-card";
import { TwoFactorCard } from "./_components/two-factor-card";
import { UpdateCard } from "./_components/update-card";

export default function SystemSettingsPage() {
  const [trafficCapture, setTrafficCapture] = React.useState(false);
  const [agentTrafficBinding, setAgentTrafficBinding] = React.useState(false);
  const [findingRetestAuto, setFindingRetestAuto] = React.useState(true);
  const [savingFindingRetestAuto, setSavingFindingRetestAuto] = React.useState(false);
  const [webSearch, setWebSearch] = React.useState(false);
  const [backend, setBackend] = React.useState("ddgs");
  const [braveKeySet, setBraveKeySet] = React.useState(false);
  const [braveKeyInput, setBraveKeyInput] = React.useState("");
  const [tavilyKeySet, setTavilyKeySet] = React.useState(false);
  const [tavilyKeyInput, setTavilyKeyInput] = React.useState("");
  const [savingTavilyKey, setSavingTavilyKey] = React.useState(false);
  const [searxngUrlInput, setSearxngUrlInput] = React.useState("");
  const [savingSearxngUrl, setSavingSearxngUrl] = React.useState(false);
  const [proxyInput, setProxyInput] = React.useState("");
  const [savingProxy, setSavingProxy] = React.useState(false);
  const [globalProxyInput, setGlobalProxyInput] = React.useState("");
  const [savingGlobalProxy, setSavingGlobalProxy] = React.useState(false);
  const [testing, setTesting] = React.useState(false);
  const [saving, setSaving] = React.useState(false);
  const [savingKey, setSavingKey] = React.useState(false);
  const [pyInterp, setPyInterp] = React.useState("");
  const [workers, setWorkers] = React.useState("3");
  const [savingWorkers, setSavingWorkers] = React.useState(false);
  const [targetRps, setTargetRps] = React.useState("0");
  const [targetBurst, setTargetBurst] = React.useState("0");
  const [savingRateLimit, setSavingRateLimit] = React.useState(false);
  const [retentionDays, setRetentionDays] = React.useState("0");
  const [savingRetentionDays, setSavingRetentionDays] = React.useState(false);
  const [retentionTasks, setRetentionTasks] = React.useState(false);
  const [savingRetentionTasks, setSavingRetentionTasks] = React.useState(false);
  const [injectPlanner, setInjectPlanner] = React.useState(true);
  const [injectWorker, setInjectWorker] = React.useState(true);
  const [antiSlopResponses, setAntiSlopResponses] = React.useState(true);
  const [savingAntiSlop, setSavingAntiSlop] = React.useState(false);
  const [noaCompaction, setNoaCompaction] = React.useState(false);
  const [opsec, setOpsec] = React.useState(true);
  const [opsecPool, setOpsecPool] = React.useState("");
  const [opsecStrict, setOpsecStrict] = React.useState(true);
  const [opsecVpn, setOpsecVpn] = React.useState(true);
  const sendMode = useChatSendMode();

  const apply = React.useCallback((settings: Settings) => {
    setTrafficCapture(!!settings.traffic_capture);
    setAgentTrafficBinding(!!settings.agent_traffic_binding);
    setFindingRetestAuto(settings.finding_retest_auto !== false);
    setWebSearch(!!settings.web_search_enabled);
    setBackend(settings.web_search_backend || "ddgs");
    setBraveKeySet(!!settings.brave_key_set);
    setTavilyKeySet(!!settings.tavily_key_set);
    setSearxngUrlInput(settings.web_search_searxng_url ?? "");
    setProxyInput(settings.web_search_proxy ?? "");
    setGlobalProxyInput(settings.global_proxy ?? "");
    setPyInterp(settings.python_interpreter ?? "");
    setWorkers(String(settings.workers ?? 3));
    setTargetRps(String(settings.target_rps ?? 0));
    setTargetBurst(String(settings.target_burst ?? 0));
    setRetentionDays(String(settings.retention_days ?? 0));
    setRetentionTasks(!!settings.retention_tasks);
    setInjectPlanner(settings.constraints_inject_planner !== false);
    setInjectWorker(settings.constraints_inject_worker !== false);
    setAntiSlopResponses(settings.antislop_responses !== false);
    setNoaCompaction(!!settings.noa_compaction);
    setOpsec(settings.opsec_mode !== false);
    setOpsecPool(settings.opsec_proxy_pool ?? "");
    setOpsecStrict(settings.opsec_strict !== false);
    setOpsecVpn(settings.opsec_vpn !== false);
  }, []);

  const [state, setState] = React.useState<"loading" | "ready" | "unavailable">("loading");
  const request = React.useRef(0);
  const load = React.useCallback(async () => {
    const id = ++request.current;
    setState("loading");
    try {
      const result = await api.settings();
      if (id !== request.current) return;
      apply(result);
      setState("ready");
    } catch {
      if (id === request.current) setState("unavailable");
    }
  }, [apply]);
  React.useEffect(() => {
    void load();
  }, [load]);
  const loaded = state === "ready";

  async function saveOpsec(value: boolean) {
    setOpsec(value);
    try {
      await api.setSettings({ opsec_mode: value });
    } catch (error) {
      setOpsec(!value);
      toast.error(error instanceof Error ? error.message : "Couldn't save");
    }
  }

  function saveWorkers() {
    const count = Number(workers);
    if (!Number.isInteger(count) || count <= 0) {
      toast.error("Enter a whole number above 0");
      return;
    }
    setSavingWorkers(true);
    api
      .setSettings({ workers: count })
      .then((settings) => {
        setWorkers(String(settings.workers ?? 3));
        toast.success("Worker count saved for later tasks");
      })
      .catch((error) => toast.error(`Couldn't save: ${(error as Error).message}`))
      .finally(() => setSavingWorkers(false));
  }

  function saveTargetRateLimit() {
    const rps = Number(targetRps);
    const burst = Number(targetBurst);
    if (!Number.isFinite(rps) || rps < 0 || !Number.isFinite(burst) || burst < 0) {
      toast.error("Enter non-negative numbers for rate limit and burst size");
      return;
    }
    setSavingRateLimit(true);
    api
      .setSettings({ target_rps: rps, target_burst: burst })
      .then((settings) => {
        setTargetRps(String(settings.target_rps ?? 0));
        setTargetBurst(String(settings.target_burst ?? 0));
        toast.success(rps > 0 && burst > 0 ? "Target rate limit saved" : "Target rate limiting disabled");
      })
      .catch((error) => toast.error(`Couldn't save: ${(error as Error).message}`))
      .finally(() => setSavingRateLimit(false));
  }

  function saveRetentionDays() {
    const days = Number(retentionDays);
    if (!Number.isInteger(days) || days < 0) {
      toast.error("Enter a whole number of days (0 or higher)");
      return;
    }
    setSavingRetentionDays(true);
    api
      .setSettings({ retention_days: days })
      .then((settings) => {
        setRetentionDays(String(settings.retention_days ?? 0));
        toast.success(days > 0 ? `Retention set to ${days} days` : "Workspace retention disabled");
      })
      .catch((error) => toast.error(`Couldn't save: ${(error as Error).message}`))
      .finally(() => setSavingRetentionDays(false));
  }

  function toggleRetentionTasks(value: boolean) {
    setRetentionTasks(value);
    setSavingRetentionTasks(true);
    api
      .setSettings({ retention_tasks: value })
      .then((settings) => {
        setRetentionTasks(!!settings.retention_tasks);
        toast.success(value ? "Expired task record deletion on" : "Expired task record deletion off");
      })
      .catch((error) => {
        setRetentionTasks(!value);
        toast.error(`Couldn't save: ${(error as Error).message}`);
      })
      .finally(() => setSavingRetentionTasks(false));
  }

  function toggleFindingRetestAuto(value: boolean) {
    setFindingRetestAuto(value);
    setSavingFindingRetestAuto(true);
    api
      .setSettings({ finding_retest_auto: value })
      .then((settings) => {
        setFindingRetestAuto(settings.finding_retest_auto !== false);
        toast.success(value ? "Auto-retest for reported findings on" : "Auto-retest for reported findings off");
      })
      .catch((error) => {
        setFindingRetestAuto(!value);
        toast.error(`Couldn't save: ${(error as Error).message}`);
      })
      .finally(() => setSavingFindingRetestAuto(false));
  }

  function savePython() {
    setSaving(true);
    api
      .setSettings({ python_interpreter: pyInterp.trim() })
      .then((settings) => {
        setPyInterp(settings.python_interpreter ?? "");
        toast.success("Python interpreter saved");
      })
      .catch((error) => toast.error(`Couldn't save: ${(error as Error).message}`))
      .finally(() => setSaving(false));
  }

  function detectPython() {
    setSaving(true);
    api
      .detectPython()
      .then((result) => setPyInterp(result.python_interpreter))
      .catch((error) => toast.error(`Could not detect Python: ${(error as Error).message}`))
      .finally(() => setSaving(false));
  }

  function toggleTraffic(value: boolean) {
    setTrafficCapture(value);
    setSaving(true);
    api
      .setSettings({ traffic_capture: value })
      .then((settings) => setTrafficCapture(!!settings.traffic_capture))
      .catch((error) => {
        setTrafficCapture(!value);
        toast.error(`Could not save: ${(error as Error).message}`);
      })
      .finally(() => setSaving(false));
  }

  function toggleAgentTrafficBinding(value: boolean) {
    setAgentTrafficBinding(value);
    setSaving(true);
    api
      .setSettings({ agent_traffic_binding: value })
      .then((settings) => {
        setAgentTrafficBinding(!!settings.agent_traffic_binding);
        toast.success(value ? "Automatic traffic binding on" : "Automatic traffic binding off");
      })
      .catch((error) => {
        setAgentTrafficBinding(!value);
        toast.error(`Couldn't save: ${(error as Error).message}`);
      })
      .finally(() => setSaving(false));
  }

  function toggleInjectPlanner(value: boolean) {
    setInjectPlanner(value);
    api
      .setSettings({ constraints_inject_planner: value })
      .then((settings) => setInjectPlanner(settings.constraints_inject_planner !== false))
      .catch((error) => {
        setInjectPlanner(!value);
        toast.error(`Could not save: ${(error as Error).message}`);
      });
  }

  function toggleInjectWorker(value: boolean) {
    setInjectWorker(value);
    api
      .setSettings({ constraints_inject_worker: value })
      .then((settings) => setInjectWorker(settings.constraints_inject_worker !== false))
      .catch((error) => {
        setInjectWorker(!value);
        toast.error(`Could not save: ${(error as Error).message}`);
      });
  }

  async function toggleAntiSlopResponses(value: boolean) {
    setAntiSlopResponses(value);
    setSavingAntiSlop(true);
    try {
      const settings = await api.setSettings({ antislop_responses: value });
      const enabled = settings.antislop_responses !== false;
      setAntiSlopResponses(enabled);
      toast.success(`Anti-slop responses ${enabled ? "on" : "off"} for future runs`);
    } catch {
      setAntiSlopResponses(antiSlopResponses);
      toast.error("Could not save anti-slop responses. Try again.");
    } finally {
      setSavingAntiSlop(false);
    }
  }

  function toggleNoaCompaction(value: boolean) {
    setNoaCompaction(value);
    api
      .setSettings({ noa_compaction: value })
      .then((settings) => {
        setNoaCompaction(!!settings.noa_compaction);
        toast.success(value ? "noa compaction on for later runs" : "noa compaction off; built-in compaction restored");
      })
      .catch((error) => {
        setNoaCompaction(!value);
        toast.error(`Couldn't save: ${(error as Error).message}`);
      });
  }

  function saveWebSearch(patch: Partial<Settings>) {
    setSaving(true);
    api
      .setSettings(patch)
      .then((settings) => {
        if (patch.web_search_enabled !== undefined) setWebSearch(!!settings.web_search_enabled);
        if (patch.web_search_backend !== undefined) setBackend(settings.web_search_backend || "ddgs");
        if (patch.web_search_searxng_url !== undefined) setSearxngUrlInput(settings.web_search_searxng_url ?? "");
        toast.success("Search settings saved");
      })
      .catch((error) => {
        toast.error(`Couldn't save: ${(error as Error).message}`);
        if (patch.web_search_enabled !== undefined) setWebSearch(webSearch);
        if (patch.web_search_backend !== undefined) setBackend(backend);
      })
      .finally(() => setSaving(false));
  }

  function saveSearxngUrl() {
    setSavingSearxngUrl(true);
    api
      .setSettings({ web_search_searxng_url: searxngUrlInput.trim() })
      .then((settings) => {
        setSearxngUrlInput(settings.web_search_searxng_url ?? "");
        toast.success(searxngUrlInput.trim() ? "SearXNG URL saved" : "SearXNG URL cleared");
      })
      .catch((error) => toast.error(`Couldn't save: ${(error as Error).message}`))
      .finally(() => setSavingSearxngUrl(false));
  }

  function saveBraveKey() {
    setSavingKey(true);
    api
      .setSettings({ brave_search_api_key: braveKeyInput })
      .then((settings) => {
        setBraveKeySet(!!settings.brave_key_set);
        setBraveKeyInput("");
        toast.success("Brave key saved");
      })
      .catch((error) => toast.error(`Couldn't save: ${(error as Error).message}`))
      .finally(() => setSavingKey(false));
  }

  function saveTavilyKey() {
    setSavingTavilyKey(true);
    api
      .setSettings({ tavily_search_api_key: tavilyKeyInput })
      .then((settings) => {
        setTavilyKeySet(!!settings.tavily_key_set);
        setTavilyKeyInput("");
        toast.success("Tavily key saved");
      })
      .catch((error) => toast.error(`Couldn't save: ${(error as Error).message}`))
      .finally(() => setSavingTavilyKey(false));
  }

  function saveProxy() {
    setSavingProxy(true);
    api
      .setSettings({ web_search_proxy: proxyInput.trim() })
      .then((settings) => {
        setProxyInput(settings.web_search_proxy ?? "");
        toast.success(proxyInput.trim() ? "Search proxy saved" : "Search proxy cleared");
      })
      .catch((error) => toast.error(`Couldn't save: ${(error as Error).message}`))
      .finally(() => setSavingProxy(false));
  }

  function saveGlobalProxy() {
    setSavingGlobalProxy(true);
    api
      .setSettings({ global_proxy: globalProxyInput.trim() })
      .then((settings) => {
        setGlobalProxyInput(settings.global_proxy ?? "");
        toast.success(
          globalProxyInput.trim() ? "Global proxy saved" : "Global proxy cleared (using deployment egress policy)",
        );
      })
      .catch((error) => toast.error(`Couldn't save: ${(error as Error).message}`))
      .finally(() => setSavingGlobalProxy(false));
  }

  function runTest() {
    setTesting(true);
    api
      .testWebSearch({
        web_search_backend: backend,
        web_search_proxy: proxyInput.trim(),
        web_search_searxng_url: searxngUrlInput.trim(),
        brave_search_api_key: braveKeyInput,
        tavily_search_api_key: tavilyKeyInput,
      })
      .then((result) => {
        if (result.ok) toast.success(`Search works: ${result.backend} returned ${result.count} results`);
        else toast.error(`Search test failed: ${result.error || "unknown error"}`);
      })
      .catch((error) => toast.error(`Search test failed: ${(error as Error).message}`))
      .finally(() => setTesting(false));
  }

  const braveNeedsKey = webSearch && backend === "brave-free" && !braveKeySet;

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div>
        <h1 className="text-2xl font-semibold tracking-tight">System settings</h1>
        <p className="text-muted-foreground text-sm">Global runtime switches</p>
      </div>

      {state === "loading" ? (
        <p className="p-4 text-sm">Loading system settings…</p>
      ) : state === "unavailable" ? (
        <div role="alert" className="flex flex-wrap items-center gap-2 p-3 text-sm">
          Could not load system settings.{" "}
          <Button type="button" variant="outline" size="sm" onClick={load}>
            Retry
          </Button>
        </div>
      ) : (
        <OpsecCard
          enabled={opsec}
          pool={opsecPool}
          onEnabled={(value) => void saveOpsec(value)}
          onPool={setOpsecPool}
          strict={opsecStrict}
          vpn={opsecVpn}
          onVpn={(value) => {
            setOpsecVpn(value);
            void api.setSettings({ opsec_vpn: value }).catch((error) => {
              setOpsecVpn(!value);
              toast.error(`Could not save: ${(error as Error).message}`);
            });
          }}
          onStrict={(value) => {
            setOpsecStrict(value);
            void api.setSettings({ opsec_strict: value }).catch((error) => {
              setOpsecStrict(!value);
              toast.error(`Could not save: ${(error as Error).message}`);
            });
          }}
        />
      )}
      <TwoFactorCard />
      <UpdateCard />

      <div className="columns-1 gap-4 md:gap-6 lg:columns-2">
        {loaded && (
          <>
            <Card className="mb-4 break-inside-avoid md:mb-6">
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <RadioTowerIcon className="size-4" />
                  Traffic capture
                </CardTitle>
                <CardDescription>
                  When on, the recording proxy stores every agent&apos;s HTTP traffic in full, and agents get the
                  traffic_search and traffic_get tools plus proxy settings. When off (default), nothing is recorded and
                  agents get neither tools nor proxy settings. Changing this rebuilds agents immediately.
                </CardDescription>
              </CardHeader>
              <CardContent className="flex items-center justify-between gap-4">
                <Label htmlFor="traffic-capture" className="text-muted-foreground text-sm font-normal">
                  {trafficCapture ? "On, recording and injecting proxy" : "Off, no recording or proxy"}
                </Label>
                <Switch
                  id="traffic-capture"
                  checked={trafficCapture}
                  disabled={!loaded || saving}
                  onCheckedChange={toggleTraffic}
                />
              </CardContent>
            </Card>

            <Card className="mb-4 break-inside-avoid md:mb-6">
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <RadioTowerIcon className="size-4" />
                  Finding automation
                </CardTitle>
                <CardDescription id="agent-traffic-binding-description">
                  Controls for automatic follow-up work when a finding is reported. Traffic binding links captured HTTP
                  evidence before report generation (adds token cost, off by default). Auto-retest runs a verification
                  pass on newly reported findings.
                </CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-4">
                <div className="flex items-center justify-between gap-4">
                  <Label htmlFor="agent-traffic-binding" className="text-muted-foreground text-sm font-normal">
                    Automatic agent traffic binding ({agentTrafficBinding ? "on, adds token cost" : "off"})
                  </Label>
                  <Switch
                    id="agent-traffic-binding"
                    aria-describedby="agent-traffic-binding-description"
                    checked={agentTrafficBinding}
                    disabled={!loaded || saving}
                    onCheckedChange={toggleAgentTrafficBinding}
                  />
                </div>
                <div className="flex items-center justify-between gap-4 border-t pt-4">
                  <Label htmlFor="finding-retest-auto" className="text-muted-foreground text-sm font-normal">
                    Auto-retest reported findings
                  </Label>
                  <Switch
                    id="finding-retest-auto"
                    checked={findingRetestAuto}
                    disabled={!loaded || savingFindingRetestAuto}
                    onCheckedChange={toggleFindingRetestAuto}
                  />
                </div>
              </CardContent>
            </Card>

            <Card className="mb-4 break-inside-avoid md:mb-6">
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <RadioTowerIcon className="size-4" />
                  Global proxy
                </CardTitle>
                <CardDescription>
                  All target traffic from agents leaves through this proxy, to hide the source IP or use a jump host.
                  Supports http, https, and socks5, with optional <code>user:pass</code>. Leave empty to follow the
                  deployment egress policy (fail-closed unless <code>KUDETA_EGRESS_ALLOW_DIRECT=1</code> is enabled).
                  <br />
                  With capture on, this is the recording proxy&apos;s upstream and traffic is still stored. With capture
                  off, it is injected into agent bash and WebFetch. It is separate from the search and LLM proxies.
                  <br />
                  With capture off, socks5 depends on each tool honoring <code>ALL_PROXY</code>. curl does; some tools
                  do not. Enable capture if you rely on socks5, because the MITM dials the proxy itself.
                </CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-2">
                <Label htmlFor="global-proxy" className="text-muted-foreground text-sm font-normal">
                  Proxy address
                </Label>
                <div className="flex items-center gap-2">
                  <Input
                    id="global-proxy"
                    autoComplete="off"
                    placeholder="socks5://user:pass@host:1080 or http://host:port"
                    value={globalProxyInput}
                    disabled={!loaded || savingGlobalProxy}
                    onChange={(event) => setGlobalProxyInput(event.target.value)}
                  />
                  <Button type="button" onClick={saveGlobalProxy} disabled={!loaded || savingGlobalProxy}>
                    Save
                  </Button>
                </div>
                <p className="text-muted-foreground text-xs">
                  {globalProxyInput.trim()
                    ? "Configured. All target traffic uses this proxy."
                    : "Leave empty to follow the deployment egress policy (fail-closed unless KUDETA_EGRESS_ALLOW_DIRECT=1 is enabled)."}
                </p>
              </CardContent>
            </Card>

            <Card className="mb-4 break-inside-avoid md:mb-6">
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <ShieldAlertIcon className="size-4" />
                  Operation constraint injection
                </CardTitle>
                <CardDescription>
                  When on, a task&apos;s operation constraints (the allow and deny entries in the task overview) are
                  added to the matching agent prompt to bound scope, for example &quot;only test this port&quot; or
                  &quot;no brute forcing&quot;.
                  <br />
                  Planner and worker are separate, and both default on. Changes apply on the next turn without
                  rebuilding agents. When off, the agent stops seeing the constraints.
                </CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-4">
                <div className="flex items-center justify-between gap-4">
                  <Label htmlFor="inject-planner" className="text-muted-foreground text-sm font-normal">
                    Inject into planner
                  </Label>
                  <Switch
                    id="inject-planner"
                    checked={injectPlanner}
                    disabled={!loaded}
                    onCheckedChange={toggleInjectPlanner}
                  />
                </div>
                <div className="flex items-center justify-between gap-4">
                  <Label htmlFor="inject-worker" className="text-muted-foreground text-sm font-normal">
                    Inject into worker
                  </Label>
                  <Switch
                    id="inject-worker"
                    checked={injectWorker}
                    disabled={!loaded}
                    onCheckedChange={toggleInjectWorker}
                  />
                </div>
              </CardContent>
            </Card>

            <Card className="mb-4 break-inside-avoid md:mb-6">
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <TextQuoteIcon className="size-4" />
                  Agent writing style
                </CardTitle>
                <CardDescription id="antislop-responses-description">
                  When on, agents use Anti Slop v4.1.6 prose rules to remove AI filler and formulaic phrasing from chat
                  replies, reports, findings, and answers to side questions. They leave commands, payloads, code, and
                  verbatim evidence unchanged.
                  <br />
                  Changes apply on the next run. Use the built-in <code>antislop</code> skill for a deeper review.
                </CardDescription>
              </CardHeader>
              <CardContent className="flex items-center justify-between gap-4">
                <Label
                  htmlFor="antislop-responses"
                  className="text-muted-foreground min-h-11 flex-1 text-sm font-normal"
                >
                  Anti-slop responses
                </Label>
                <Switch
                  id="antislop-responses"
                  aria-describedby="antislop-responses-description"
                  className="after:-inset-y-3.5"
                  checked={antiSlopResponses}
                  disabled={!loaded || savingAntiSlop}
                  onCheckedChange={toggleAntiSlopResponses}
                />
              </CardContent>
            </Card>

            <Card className="mb-4 break-inside-avoid md:mb-6">
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <FlaskConicalIcon className="size-4" />
                  Experimental features
                </CardTitle>
                <CardDescription>
                  Off by default; may change agent behavior or stability.
                  <br />
                  <b>noa context compaction</b>: the model compacts long history itself (norma v0.4.0). When on,
                  planner, worker, main agent, and chat use noa-managed context instead of built-in compaction, and
                  pre-compaction originals are archived in the task directory. Applies to later runs; off restores
                  built-in compaction immediately.
                </CardDescription>
              </CardHeader>
              <CardContent className="flex items-center justify-between gap-4">
                <Label htmlFor="noa-compaction" className="text-muted-foreground text-sm font-normal">
                  noa context compaction
                </Label>
                <Switch
                  id="noa-compaction"
                  checked={noaCompaction}
                  disabled={!loaded}
                  onCheckedChange={toggleNoaCompaction}
                />
              </CardContent>
            </Card>

            <Card className="mb-4 break-inside-avoid md:mb-6">
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <SearchIcon className="size-4" />
                  Web search
                </CardTitle>
                <CardDescription>
                  Master switch and source config. Agents can enable web_search only while this is on. Search returns
                  titles, links, and snippets; WebFetch fetches page bodies. Search does not use the recording proxy.
                  <br />
                  Sources: <b>DuckDuckGo (ddgs)</b> or <b>Public meta-search</b> (DuckDuckGo, Startpage, Mojeek, HN), no
                  key; <b>SearXNG</b>, self-hosted JSON API URL; <b>Brave free tier</b>, key required; <b>Tavily</b>,
                  key required; <b>DeepSeek</b>, reuses the active LLM config. Keyed sources fall back automatically to
                  public meta-search on rate limits. With the master switch off, per-agent search switches are
                  unavailable.
                </CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-4">
                <div className="flex items-center justify-between gap-4">
                  <Label htmlFor="web-search" className="text-muted-foreground text-sm font-normal">
                    {webSearch ? "On, agents may enable search" : "Off, agents cannot enable search"}
                  </Label>
                  <Switch
                    id="web-search"
                    checked={webSearch}
                    disabled={!loaded || saving}
                    onCheckedChange={(value) => {
                      setWebSearch(value);
                      saveWebSearch({ web_search_enabled: value });
                    }}
                  />
                </div>

                {webSearch && (
                  <div className="flex items-center justify-between gap-4">
                    <Label htmlFor="search-source" className="text-muted-foreground text-sm font-normal">
                      Search source
                    </Label>
                    <Select
                      value={backend}
                      disabled={!loaded || saving}
                      onValueChange={(value) => {
                        setBackend(value);
                        saveWebSearch({
                          web_search_backend: value,
                          ...(value === "searxng" ? { web_search_searxng_url: searxngUrlInput.trim() } : {}),
                        });
                      }}
                    >
                      <SelectTrigger id="search-source" aria-label="Search source" className="w-56 shrink-0">
                        <SelectValue placeholder="Choose a source" />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="ddgs">DuckDuckGo (ddgs · free, no key)</SelectItem>
                        <SelectItem value="public">Public meta-search (multi-engine · free)</SelectItem>
                        <SelectItem value="searxng">SearXNG (self-hosted JSON API)</SelectItem>
                        <SelectItem value="brave-free">Brave (free tier · requires key)</SelectItem>
                        <SelectItem value="tavily">Tavily (requires key)</SelectItem>
                        <SelectItem value="deepseek">DeepSeek (official)</SelectItem>
                      </SelectContent>
                    </Select>
                  </div>
                )}

                {webSearch && backend === "searxng" && (
                  <div className="flex flex-col gap-2">
                    <Label htmlFor="searxng-url" className="text-muted-foreground text-sm font-normal">
                      SearXNG URL
                    </Label>
                    <div className="flex items-center gap-2">
                      <Input
                        id="searxng-url"
                        autoComplete="off"
                        className="font-mono text-sm"
                        placeholder="http://127.0.0.1:8888"
                        value={searxngUrlInput}
                        disabled={!loaded || savingSearxngUrl}
                        onChange={(event) => setSearxngUrlInput(event.target.value)}
                      />
                      <Button type="button" onClick={saveSearxngUrl} disabled={!loaded || savingSearxngUrl}>
                        Save
                      </Button>
                    </div>
                    <p className="text-muted-foreground text-xs">
                      Base URL of your SearXNG instance with JSON output enabled in settings.yml.
                    </p>
                  </div>
                )}

                {webSearch && backend === "deepseek" && (
                  <div className="border-border/60 bg-muted/30 flex flex-col gap-2 rounded-md border p-3">
                    <p className="text-sm font-medium">DeepSeek official search</p>
                    <p className="text-muted-foreground text-xs leading-relaxed">
                      This source reuses the <b>active LLM config</b>, so it supports official DeepSeek models only and
                      that config must use the <b>anthropic protocol</b>; the OpenAI-protocol endpoint has no
                      server-side search. It can stop working after an LLM switch.
                    </p>
                    <p className="text-muted-foreground text-xs leading-relaxed">
                      Search runs on DeepSeek&apos;s side: each query is an extra model call with token cost. Requests
                      bypass the proxy above and are not recorded as traffic. Results contain titles and links, no
                      snippets; use WebFetch for page bodies.
                    </p>
                    <p className="text-muted-foreground text-xs leading-relaxed">
                      The system does not enforce these conditions. Use <b>Test search</b> to check a real query.
                    </p>
                  </div>
                )}

                {webSearch && backend === "brave-free" && (
                  <div className="flex flex-col gap-2">
                    <Label htmlFor="brave-key" className="text-muted-foreground text-sm font-normal">
                      Brave Search API Key
                      {braveKeySet && <span className="ml-2 text-xs text-emerald-500">Configured</span>}
                    </Label>
                    <div className="flex items-center gap-2">
                      <Input
                        id="brave-key"
                        type="password"
                        autoComplete="off"
                        placeholder={braveKeySet ? "Configured (leave empty to keep)" : "Enter Brave API Key"}
                        value={braveKeyInput}
                        disabled={!loaded || savingKey}
                        onChange={(event) => setBraveKeyInput(event.target.value)}
                      />
                      <Button
                        type="button"
                        onClick={saveBraveKey}
                        disabled={!loaded || savingKey || braveKeyInput.trim() === ""}
                      >
                        Save
                      </Button>
                    </div>
                    {braveNeedsKey && (
                      <p className="text-xs text-amber-500">
                        Brave is selected but has no key. Search stays off until you save one.
                      </p>
                    )}
                    <p className="text-muted-foreground text-xs">
                      The free tier allows about 2,000 queries a month. Get a key at https://brave.com/search/api/.
                    </p>
                  </div>
                )}

                {webSearch && backend === "tavily" && (
                  <div className="flex flex-col gap-2">
                    <Label htmlFor="tavily-key" className="text-muted-foreground text-sm font-normal">
                      Tavily Search API Key
                      {tavilyKeySet && <span className="ml-2 text-xs text-emerald-500">Configured</span>}
                    </Label>
                    <div className="flex items-center gap-2">
                      <Input
                        id="tavily-key"
                        type="password"
                        autoComplete="off"
                        placeholder={
                          tavilyKeySet ? "Configured (leave empty to keep)" : "Enter Tavily API Key (tvly-…)"
                        }
                        value={tavilyKeyInput}
                        disabled={!loaded || savingTavilyKey}
                        onChange={(event) => setTavilyKeyInput(event.target.value)}
                      />
                      <Button
                        type="button"
                        onClick={saveTavilyKey}
                        disabled={!loaded || savingTavilyKey || tavilyKeyInput.trim() === ""}
                      >
                        Save
                      </Button>
                    </div>
                    {!tavilyKeySet && (
                      <p className="text-xs text-amber-500">
                        Tavily is selected but has no key. Search stays off until you save one.
                      </p>
                    )}
                    <p className="text-muted-foreground text-xs">Register for a key at https://tavily.com.</p>
                  </div>
                )}

                {webSearch && (
                  <div className="flex flex-col gap-2">
                    <Label htmlFor="ws-proxy" className="text-muted-foreground text-sm font-normal">
                      Egress proxy (optional)
                    </Label>
                    <div className="flex items-center gap-2">
                      <Input
                        id="ws-proxy"
                        autoComplete="off"
                        placeholder="http://host:port or socks5://host:port (empty = direct)"
                        value={proxyInput}
                        disabled={!loaded || savingProxy}
                        onChange={(event) => setProxyInput(event.target.value)}
                      />
                      <Button type="button" onClick={saveProxy} disabled={!loaded || savingProxy}>
                        Save
                      </Button>
                    </div>
                    <p className="text-muted-foreground text-xs">
                      Used only to reach search endpoints, for example through a VPN or SOCKS proxy. Unrelated to the
                      recording proxy.
                    </p>
                  </div>
                )}

                {webSearch && (
                  <div className="flex items-center justify-between gap-4 border-t pt-4">
                    <p className="text-muted-foreground text-xs">
                      Run a real search with the current source, proxy, and key.
                    </p>
                    <Button
                      type="button"
                      variant="outline"
                      onClick={runTest}
                      disabled={!loaded || testing}
                      className="shrink-0"
                    >
                      {testing ? "Testing…" : "Test search"}
                    </Button>
                  </div>
                )}
              </CardContent>
            </Card>

            <Card className="mb-4 break-inside-avoid md:mb-6">
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <RadioTowerIcon className="size-4" />
                  Python interpreter
                </CardTitle>
                <CardDescription>
                  Custom script tools run Python with this interpreter. It is detected at startup (python3 first). Enter
                  an absolute venv or version path, or leave empty to detect at runtime.
                </CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-3">
                <div className="flex items-center gap-2">
                  <Input
                    aria-label="Python interpreter path"
                    className="font-mono text-sm"
                    placeholder="/usr/bin/python3 (empty = auto-detect)"
                    value={pyInterp}
                    disabled={!loaded || saving}
                    onChange={(event) => setPyInterp(event.target.value)}
                  />
                  <Button variant="outline" onClick={detectPython} disabled={!loaded || saving}>
                    Re-detect
                  </Button>
                  <Button onClick={savePython} disabled={!loaded || saving}>
                    Save
                  </Button>
                </div>
              </CardContent>
            </Card>

            <Card className="mb-4 break-inside-avoid md:mb-6">
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <CpuIcon className="size-4" />
                  Worker concurrency and target rate limits
                </CardTitle>
                <CardDescription>
                  Worker agents running at once per task (default 3) and optional per-host request throttling. Setting
                  either rate limit value to 0 disables throttling.
                </CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-4">
                <div className="grid gap-1.5">
                  <Label htmlFor="worker-concurrency" className="text-muted-foreground text-sm font-normal">
                    Worker agents per task
                  </Label>
                  <div className="flex items-center gap-2">
                    <Input
                      id="worker-concurrency"
                      type="number"
                      min={1}
                      aria-label="Worker agents per task"
                      className="w-32 font-mono text-sm"
                      placeholder="3"
                      value={workers}
                      disabled={!loaded || savingWorkers}
                      onChange={(event) => setWorkers(event.target.value)}
                    />
                    <Button type="button" onClick={saveWorkers} disabled={!loaded || savingWorkers}>
                      Save
                    </Button>
                  </div>
                </div>
                <div className="grid gap-3 border-t pt-4">
                  <p className="text-sm font-medium">Target rate limiting</p>
                  <div className="flex flex-wrap items-end gap-3">
                    <div className="grid gap-1.5">
                      <Label htmlFor="target-rps" className="text-muted-foreground text-xs font-normal">
                        Requests/sec per host (0 disables)
                      </Label>
                      <Input
                        id="target-rps"
                        type="number"
                        min={0}
                        step="any"
                        className="w-36 font-mono text-sm"
                        value={targetRps}
                        disabled={!loaded || savingRateLimit}
                        onChange={(event) => setTargetRps(event.target.value)}
                      />
                    </div>
                    <div className="grid gap-1.5">
                      <Label htmlFor="target-burst" className="text-muted-foreground text-xs font-normal">
                        Burst size (0 disables)
                      </Label>
                      <Input
                        id="target-burst"
                        type="number"
                        min={0}
                        step="any"
                        className="w-36 font-mono text-sm"
                        value={targetBurst}
                        disabled={!loaded || savingRateLimit}
                        onChange={(event) => setTargetBurst(event.target.value)}
                      />
                    </div>
                    <Button type="button" onClick={saveTargetRateLimit} disabled={!loaded || savingRateLimit}>
                      Save
                    </Button>
                  </div>
                </div>
              </CardContent>
            </Card>

            <Card className="mb-4 break-inside-avoid md:mb-6">
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <ClockIcon className="size-4" />
                  Retention
                </CardTitle>
                <CardDescription>
                  Clean up completed task workspaces after a retention window (0 disables automatic cleanup).
                </CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-4">
                <div className="grid gap-1.5">
                  <Label htmlFor="retention-days" className="text-muted-foreground text-sm font-normal">
                    Days (0 disables)
                  </Label>
                  <div className="flex items-center gap-2">
                    <Input
                      id="retention-days"
                      type="number"
                      min={0}
                      step={1}
                      className="w-32 font-mono text-sm"
                      value={retentionDays}
                      disabled={!loaded || savingRetentionDays}
                      onChange={(event) => setRetentionDays(event.target.value)}
                    />
                    <Button type="button" onClick={saveRetentionDays} disabled={!loaded || savingRetentionDays}>
                      Save
                    </Button>
                  </div>
                </div>
                <div className="flex items-center justify-between gap-4 border-t pt-4">
                  <Label htmlFor="retention-tasks" className="text-muted-foreground text-sm font-normal">
                    Delete expired task records
                  </Label>
                  <Switch
                    id="retention-tasks"
                    checked={retentionTasks}
                    disabled={!loaded || savingRetentionTasks}
                    onCheckedChange={toggleRetentionTasks}
                  />
                </div>
              </CardContent>
            </Card>

            <AuditSnapshotCard />
          </>
        )}

        <Card className="mb-4 break-inside-avoid md:mb-6">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <KeyboardIcon className="size-4" />
              Chat send key
            </CardTitle>
            <CardDescription>
              Shared by chat inputs on the chat page and task details. Saves immediately.
              <br />
              Stored in this browser only. Set it again after switching browsers or clearing site data.
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-wrap items-center justify-between gap-4">
            <Label htmlFor="chat-send-mode" className="text-muted-foreground text-sm font-normal">
              Send mode
            </Label>
            <Select value={sendMode} onValueChange={(value) => setChatSendMode(value as ChatSendMode)}>
              <SelectTrigger id="chat-send-mode" className="w-full sm:w-72">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {CHAT_SEND_MODE_OPTIONS.map((option) => (
                  <SelectItem key={option.value} value={option.value}>
                    {option.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </CardContent>
        </Card>
      </div>
    </div>
  );
}
