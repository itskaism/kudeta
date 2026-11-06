// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";
import { CpuIcon, FlaskConicalIcon, KeyboardIcon, RadioTowerIcon, SearchIcon, ShieldAlertIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";

import { OpsecCard } from "./_components/opsec-card";
import { TwoFactorCard } from "./_components/two-factor-card";
import { api } from "@/lib/api";
import { CHAT_SEND_MODE_OPTIONS, type ChatSendMode, setChatSendMode, useChatSendMode } from "@/lib/chat-send-mode";
import type { Settings } from "@/lib/types";

export default function SystemSettingsPage() {
  const [trafficCapture, setTrafficCapture] = React.useState(false);
  const [agentTrafficBinding, setAgentTrafficBinding] = React.useState(false);
  const [webSearch, setWebSearch] = React.useState(false);
  const [backend, setBackend] = React.useState("ddgs");
  const [braveKeySet, setBraveKeySet] = React.useState(false);
  const [braveKeyInput, setBraveKeyInput] = React.useState("");
  const [tavilyKeySet, setTavilyKeySet] = React.useState(false);
  const [tavilyKeyInput, setTavilyKeyInput] = React.useState("");
  const [savingTavilyKey, setSavingTavilyKey] = React.useState(false);
  const [proxyInput, setProxyInput] = React.useState("");
  const [savingProxy, setSavingProxy] = React.useState(false);
  const [globalProxyInput, setGlobalProxyInput] = React.useState("");
  const [savingGlobalProxy, setSavingGlobalProxy] = React.useState(false);
  const [testing, setTesting] = React.useState(false);
  const [loaded, setLoaded] = React.useState(false);
  const [saving, setSaving] = React.useState(false);
  const [savingKey, setSavingKey] = React.useState(false);
  const [pyInterp, setPyInterp] = React.useState("");
  const [workers, setWorkers] = React.useState("3");
  const [savingWorkers, setSavingWorkers] = React.useState(false);
  const [injectPlanner, setInjectPlanner] = React.useState(true);
  const [injectWorker, setInjectWorker] = React.useState(true);
  const [noaCompaction, setNoaCompaction] = React.useState(false);
  const [opsec, setOpsec] = React.useState(true);
  const [opsecPool, setOpsecPool] = React.useState("");
  const [opsecStrict, setOpsecStrict] = React.useState(true);
  const [opsecVpn, setOpsecVpn] = React.useState(true);
  const sendMode = useChatSendMode();

  const apply = React.useCallback((settings: Settings) => {
    setTrafficCapture(!!settings.traffic_capture);
    setAgentTrafficBinding(!!settings.agent_traffic_binding);
    setWebSearch(!!settings.web_search_enabled);
    setBackend(settings.web_search_backend || "ddgs");
    setBraveKeySet(!!settings.brave_key_set);
    setTavilyKeySet(!!settings.tavily_key_set);
    setProxyInput(settings.web_search_proxy ?? "");
    setGlobalProxyInput(settings.global_proxy ?? "");
    setPyInterp(settings.python_interpreter ?? "");
    setWorkers(String(settings.workers ?? 3));
    setInjectPlanner(settings.constraints_inject_planner !== false);
    setInjectWorker(settings.constraints_inject_worker !== false);
    setNoaCompaction(!!settings.noa_compaction);
    setOpsec(settings.opsec_mode !== false);
    setOpsecPool(settings.opsec_proxy_pool ?? "");
    setOpsecStrict(settings.opsec_strict !== false);
    setOpsecVpn(settings.opsec_vpn !== false);
  }, []);

  React.useEffect(() => {
    api
      .settings()
      .then(apply)
      .catch(() => undefined)
      .finally(() => setLoaded(true));
  }, [apply]);

  async function saveOpsec(value: boolean) {
    setOpsec(value);
    try {
      await api.setSettings({ opsec_mode: value });
    } catch (error) {
      setOpsec(!value);
      toast.error(error instanceof Error ? error.message : "Save failed");
    }
  }

  function saveWorkers() {
    const count = Number(workers);
    if (!Number.isInteger(count) || count <= 0) {
      toast.error("Concurrency must be an integer greater than 0");
      return;
    }
    setSavingWorkers(true);
    api
      .setSettings({ workers: count })
      .then((settings) => {
        apply(settings);
        toast.success("Saved the concurrent worker agent count (applies to tasks started afterwards)");
      })
      .catch((error) => toast.error(`Save failed: ${(error as Error).message}`))
      .finally(() => setSavingWorkers(false));
  }

  function savePython() {
    setSaving(true);
    api
      .setSettings({ python_interpreter: pyInterp.trim() })
      .then((settings) => {
        apply(settings);
        toast.success("Saved Python interpreter config");
      })
      .catch((error) => toast.error(`Save failed: ${(error as Error).message}`))
      .finally(() => setSaving(false));
  }

  function detectPython() {
    setSaving(true);
    api
      .detectPython()
      .then((result) => setPyInterp(result.python_interpreter))
      .catch(() => undefined)
      .finally(() => setSaving(false));
  }

  function toggleTraffic(value: boolean) {
    setTrafficCapture(value);
    setSaving(true);
    api
      .setSettings({ traffic_capture: value })
      .then(apply)
      .catch(() => setTrafficCapture(!value))
      .finally(() => setSaving(false));
  }

  function toggleAgentTrafficBinding(value: boolean) {
    setAgentTrafficBinding(value);
    setSaving(true);
    api
      .setSettings({ agent_traffic_binding: value })
      .then((settings) => {
        apply(settings);
        toast.success(value ? "Enabled automatic agent traffic binding" : "Disabled automatic agent traffic binding");
      })
      .catch((error) => {
        setAgentTrafficBinding(!value);
        toast.error(`Save failed: ${(error as Error).message}`);
      })
      .finally(() => setSaving(false));
  }

  function toggleInjectPlanner(value: boolean) {
    setInjectPlanner(value);
    api
      .setSettings({ constraints_inject_planner: value })
      .then(apply)
      .catch(() => setInjectPlanner(!value));
  }

  function toggleInjectWorker(value: boolean) {
    setInjectWorker(value);
    api
      .setSettings({ constraints_inject_worker: value })
      .then(apply)
      .catch(() => setInjectWorker(!value));
  }

  function toggleNoaCompaction(value: boolean) {
    setNoaCompaction(value);
    api
      .setSettings({ noa_compaction: value })
      .then((settings) => {
        apply(settings);
        toast.success(
          value
            ? "Enabled noa context compaction (applies to runs started afterwards)"
            : "Disabled noa context compaction (built-in compaction restored)",
        );
      })
      .catch((error) => {
        setNoaCompaction(!value);
        toast.error(`Save failed: ${(error as Error).message}`);
      });
  }

  function saveWebSearch(patch: Partial<Settings>) {
    setSaving(true);
    api
      .setSettings(patch)
      .then((settings) => {
        apply(settings);
        toast.success("Saved web search config");
      })
      .catch((error) => {
        toast.error(`Save failed: ${(error as Error).message}`);
        api
          .settings()
          .then(apply)
          .catch(() => undefined);
      })
      .finally(() => setSaving(false));
  }

  function saveBraveKey() {
    setSavingKey(true);
    api
      .setSettings({ brave_search_api_key: braveKeyInput })
      .then((settings) => {
        apply(settings);
        setBraveKeyInput("");
        toast.success("Saved Brave API Key");
      })
      .catch((error) => toast.error(`Save failed: ${(error as Error).message}`))
      .finally(() => setSavingKey(false));
  }

  function saveTavilyKey() {
    setSavingTavilyKey(true);
    api
      .setSettings({ tavily_search_api_key: tavilyKeyInput })
      .then((settings) => {
        apply(settings);
        setTavilyKeyInput("");
        toast.success("Saved Tavily API Key");
      })
      .catch((error) => toast.error(`Save failed: ${(error as Error).message}`))
      .finally(() => setSavingTavilyKey(false));
  }

  function saveProxy() {
    setSavingProxy(true);
    api
      .setSettings({ web_search_proxy: proxyInput.trim() })
      .then((settings) => {
        apply(settings);
        toast.success(proxyInput.trim() ? "Saved egress proxy" : "Cleared egress proxy (direct connection)");
      })
      .catch((error) => toast.error(`Save failed: ${(error as Error).message}`))
      .finally(() => setSavingProxy(false));
  }

  function saveGlobalProxy() {
    setSavingGlobalProxy(true);
    api
      .setSettings({ global_proxy: globalProxyInput.trim() })
      .then((settings) => {
        apply(settings);
        toast.success(globalProxyInput.trim() ? "Saved global proxy" : "Cleared global proxy (direct connection)");
      })
      .catch((error) => toast.error(`Save failed: ${(error as Error).message}`))
      .finally(() => setSavingGlobalProxy(false));
  }

  function runTest() {
    setTesting(true);
    api
      .testWebSearch({
        web_search_backend: backend,
        web_search_proxy: proxyInput.trim(),
        brave_search_api_key: braveKeyInput,
        tavily_search_api_key: tavilyKeyInput,
      })
      .then((result) => {
        if (result.ok) toast.success(`Search test succeeded · ${result.backend} returned ${result.count} results`);
        else toast.error(`Search test failed: ${result.error || "unknown error"}`);
      })
      .catch((error) => toast.error(`Search test failed: ${(error as Error).message}`))
      .finally(() => setTesting(false));
  }

  const braveNeedsKey = webSearch && backend === "brave-free" && !braveKeySet;

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div>
        <h1 className="text-xl font-semibold tracking-tight">System settings</h1>
        <p className="text-muted-foreground text-sm">Global runtime switches</p>
      </div>

      {/* Masonry columns balance card heights; the web-search card varies with
          the chosen backend. Row spacing comes from each card's mb. */}
      <OpsecCard
        enabled={opsec}
        pool={opsecPool}
        onEnabled={(value) => void saveOpsec(value)}
        onPool={setOpsecPool}
        strict={opsecStrict}
        vpn={opsecVpn}
        onVpn={(value) => {
          setOpsecVpn(value);
          void api.setSettings({ opsec_vpn: value }).catch(() => setOpsecVpn(!value));
        }}
        onStrict={(value) => {
          setOpsecStrict(value);
          void api.setSettings({ opsec_strict: value }).catch(() => setOpsecStrict(!value));
        }}
      />
      <TwoFactorCard />

      <div className="columns-1 gap-4 md:gap-6 lg:columns-2">
        <Card className="mb-4 break-inside-avoid md:mb-6">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <RadioTowerIcon className="size-4" />
              Traffic capture
            </CardTitle>
            <CardDescription>
              When enabled, every agent&apos;s HTTP traffic is stored in full through the recording proxy, and agents
              are injected with the traffic_search / traffic_get tools and proxy configuration (the prompt includes
              proxy notes).
              <br />
              When off (default) no traffic is recorded: the agent does <b>not</b> receive proxy configuration or
              traffic tools, and the prompt contains <b>no</b> proxy-related content. Agents are rebuilt immediately
              after switching.
            </CardDescription>
          </CardHeader>
          <CardContent className="flex items-center justify-between gap-4">
            <Label htmlFor="traffic-capture" className="text-muted-foreground text-sm font-normal">
              {trafficCapture ? "On · recording traffic and injecting proxy" : "Off · no recording, no proxy injection"}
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
              Automatic agent traffic binding
            </CardTitle>
            <CardDescription id="agent-traffic-binding-description">
              Off by default. When enabled, the report agent triggered on vulnerability creation reviews existing HTTP
              requests/responses and links the matching traffic before writing the report.
              <b>Reading packets and the extra tool calls increase token consumption.</b>
              <br />
              Reporting still works for TCP, uncaptured traffic, or when no traffic matches. This switch does not affect
              traffic capture, manual binding, or viewing saved evidence. It takes effect for the next round of agents;
              once disabled, new automatic bindings are rejected immediately.
            </CardDescription>
          </CardHeader>
          <CardContent className="flex items-center justify-between gap-4">
            <Label htmlFor="agent-traffic-binding" className="text-muted-foreground text-sm font-normal">
              {agentTrafficBinding ? "On · increases token consumption" : "Off · manual binding still available"}
            </Label>
            <Switch
              id="agent-traffic-binding"
              aria-describedby="agent-traffic-binding-description"
              checked={agentTrafficBinding}
              disabled={!loaded || saving}
              onCheckedChange={toggleAgentTrafficBinding}
            />
          </CardContent>
        </Card>

        <Card className="mb-4 break-inside-avoid md:mb-6">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <RadioTowerIcon className="size-4" />
              Global proxy
            </CardTitle>
            <CardDescription>
              All agents&apos; <b>target traffic</b> egresses through this proxy (hide the source IP / use a jump host).
              Supports <b>http / https / socks5</b>, optionally with <code>user:pass</code> authentication. Empty =
              direct connection.
              <br />
              With <b>traffic capture</b> on, it acts as the recording proxy&apos;s <b>upstream</b> (traffic is still
              stored in full, then egresses through this proxy); with capture off, it is injected directly into the
              agent&apos;s bash / WebFetch egress. Independent of the web search proxy and the LLM proxy.
              <br />
              <b>Note</b>: with <b>capture off</b>, socks5 relies on each CLI tool honoring <code>ALL_PROXY</code> (curl
              works; some tools may ignore it). If you mainly use socks5, enable traffic capture — on that path the MITM
              does the dialing itself, invisible to tools and reliably effective.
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
                placeholder="socks5://user:pass@host:1080 or http://host:port (empty = direct)"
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
                ? "Configured · all target traffic egresses through this proxy"
                : "Not configured · target traffic egresses directly"}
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
              When enabled, each task&apos;s <b>operation constraints</b> (the allow/deny entries maintained under
              &quot;Operation constraints&quot; in the task overview) are spliced into the corresponding agent&apos;s
              system prompt to bound the exploration scope (e.g. &quot;only test the current port&quot;, &quot;no brute
              forcing&quot;).
              <br />
              You can control injection into the <b>planner</b> and the <b>worker</b> separately; both are on by
              default. Switching takes effect immediately (read on the next turn) without rebuilding agents. When off,
              the agent no longer sees the constraints.
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            <div className="flex items-center justify-between gap-4">
              <Label htmlFor="inject-planner" className="text-muted-foreground text-sm font-normal">
                Inject into planner{injectPlanner ? " · On" : " · Off"}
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
                Inject into worker{injectWorker ? " · On" : " · Off"}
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
              <FlaskConicalIcon className="size-4" />
              Experimental features
            </CardTitle>
            <CardDescription>
              Mechanisms still being validated, off by default. They may change agent behavior or affect stability;
              enable only after understanding the impact.
              <br />
              <b>noa context compaction</b>: the model actively compacts long conversation history (norma v0.4.0). When
              enabled, the four agent types integrated into the platform ( <b>planner / worker / main agent / chat</b>)
              switch to noa-managed context in place of the built-in compaction, and the pre-compaction originals are
              archived under the task working directory for later review. Switching takes effect immediately (for runs
              started afterwards) without rebuilding agents; when disabled, the built-in compaction is restored
              immediately.
            </CardDescription>
          </CardHeader>
          <CardContent className="flex items-center justify-between gap-4">
            <Label htmlFor="noa-compaction" className="text-muted-foreground text-sm font-normal">
              noa context compaction{noaCompaction ? " · On" : " · Off"}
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
              This is the web search <b>master switch + source config</b>. Only when it is enabled can{" "}
              <b>each agent&apos;s config</b> separately choose whether to enable <b>web_search</b> (returns only
              titles/links/snippets without fetching bodies; fetching is handled by WebFetch). Web search does{" "}
              <b>not</b> go through the recording proxy and is independent of traffic capture.
              <br />
              Sources: <b>DuckDuckGo (ddgs)</b> (no key needed), <b>Brave (free tier)</b> (requires a Brave API Key),{" "}
              <b>Tavily</b> (requires a Tavily API Key) or <b>DeepSeek</b> (reuses the current LLM config). When the
              master switch is off, the per-agent web search switches are unavailable.
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            <div className="flex items-center justify-between gap-4">
              <Label htmlFor="web-search" className="text-muted-foreground text-sm font-normal">
                {webSearch
                  ? "Master switch on · can be enabled per agent config"
                  : "Off · agents cannot enable web search"}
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
                <Label className="text-muted-foreground text-sm font-normal">Search source</Label>
                <Select
                  value={backend}
                  disabled={!loaded || saving}
                  onValueChange={(value) => {
                    setBackend(value);
                    saveWebSearch({ web_search_backend: value });
                  }}
                >
                  <SelectTrigger className="w-48 shrink-0">
                    <SelectValue placeholder="Choose a source" />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="ddgs">DuckDuckGo (ddgs · free, no key)</SelectItem>
                    <SelectItem value="brave-free">Brave (free tier · requires key)</SelectItem>
                    <SelectItem value="tavily">Tavily (requires key)</SelectItem>
                    <SelectItem value="deepseek">DeepSeek (official)</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            )}

            {webSearch && backend === "deepseek" && (
              <div className="border-border/60 bg-muted/30 flex flex-col gap-2 rounded-md border p-3">
                <p className="text-sm font-medium">DeepSeek official web search</p>
                <p className="text-muted-foreground text-xs leading-relaxed">
                  This source directly reuses the <b>currently active LLM config</b>. It therefore supports{" "}
                  <b>official DeepSeek models only</b>, and that config <b>must use the anthropic protocol</b> —
                  DeepSeek&apos;s OpenAI-protocol endpoint does not support server-side search. This source may stop
                  working after switching LLM configs.
                </p>
                <p className="text-muted-foreground text-xs leading-relaxed">
                  Unlike other sources, the search runs <b>server-side on DeepSeek</b>: each search consumes an extra
                  model call (incurring token costs), search requests <b>do not go through the egress proxy above</b>{" "}
                  and are <b>not recorded as traffic</b>; results contain <b>titles and links only</b> (no snippets);
                  use WebFetch when you need the page body.
                </p>
                <p className="text-muted-foreground text-xs leading-relaxed">
                  Verify these conditions yourself; the system does not block on them. Use the &quot;Test search&quot;
                  button below to run a real search and check.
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
                    Brave is selected but no key is configured — the search tool stays disabled until you save one.
                  </p>
                )}
                <p className="text-muted-foreground text-xs">
                  The free tier allows about 2,000 queries/month. Get a key at https://brave.com/search/api/.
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
                    placeholder={tavilyKeySet ? "Configured (leave empty to keep)" : "Enter Tavily API Key (tvly-…)"}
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
                    Tavily is selected but no key is configured — the search tool stays disabled until you save one.
                  </p>
                )}
                <p className="text-muted-foreground text-xs">Register and get an API key at https://tavily.com.</p>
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
                  A dedicated egress proxy used only to reach search endpoints (VPN/SOCKS etc.). Unrelated to the
                  traffic-recording MITM proxy; use it to reach endpoints when the network is blocked.
                </p>
              </div>
            )}

            {webSearch && (
              <div className="flex items-center justify-between gap-4 border-t pt-4">
                <p className="text-muted-foreground text-xs">
                  Run a real &quot;test&quot; search with the current config (source + proxy + key) to verify it works.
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
              Custom scripts · Python interpreter
            </CardTitle>
            <CardDescription>
              Custom <b>script</b> tools run Python with it. Auto-detected at startup (python3 first); you can enter an
              absolute path to a venv / specific version here; leave empty to auto-detect at runtime.
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <div className="flex items-center gap-2">
              <Input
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
              Work concurrency · worker agent count
            </CardTitle>
            <CardDescription>
              The number of worker agents running concurrently per task (default 3). Higher values mean more parallel
              probing and higher consumption. Changes <b>apply to tasks started afterwards</b>; running tasks are
              unaffected.
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <div className="flex items-center gap-2">
              <Input
                type="number"
                min={1}
                className="w-32 font-mono text-sm"
                placeholder="3"
                value={workers}
                disabled={!loaded || savingWorkers}
                onChange={(event) => setWorkers(event.target.value)}
              />
              <Button onClick={saveWorkers} disabled={!loaded || savingWorkers}>
                Save
              </Button>
            </div>
          </CardContent>
        </Card>

        <Card className="mb-4 break-inside-avoid md:mb-6">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <KeyboardIcon className="size-4" />
              Chat input send key binding
            </CardTitle>
            <CardDescription>
              Shared by the main-agent chat inputs on the chat page and task details; takes effect immediately on
              selection, no saving needed.
              <br />
              This preference <b>lives only in this browser</b>, does not sync with the account, and must be set again
              after switching browsers or clearing site data.
            </CardDescription>
          </CardHeader>
          <CardContent className="flex items-center justify-between gap-4">
            <Label htmlFor="chat-send-mode" className="text-muted-foreground text-sm font-normal">
              Send mode
            </Label>
            <Select value={sendMode} onValueChange={(value) => setChatSendMode(value as ChatSendMode)}>
              <SelectTrigger id="chat-send-mode" className="w-72">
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
