// SPDX-License-Identifier: AGPL-3.0-or-later
import { useCallback, useEffect, useMemo, useState } from "react";

import { useTranslations } from "next-intl";

import { api } from "@/lib/api";
import type { Agent } from "@/lib/types";

// Built-in agent names, descriptions and prompt-variable labels arrive from DB seeds
// in Chinese only. Seeds are ON CONFLICT DO NOTHING, so installed instances never see
// changes either. Screens therefore translate by agent key through the message files
// (builtinAgents namespace) and fall back to the DB value; user agents always use DB.

// retester is seeded with builtin=false but is a fixed system key, so it still gets
// translated. true-builtin agents (goals/planner/mainagent/worker/auto/pentest) are
// already caught by agent.builtin and need no entry here.
const SYSTEM_SEEDED_AGENT_KEYS = new Set(["retester"]);

function isSystemSeeded(agent: { key: string; builtin?: boolean }): boolean {
  return !!agent.builtin || SYSTEM_SEEDED_AGENT_KEYS.has(agent.key);
}

// useAgentLabels returns localized labels for seeded agents; every display site goes
// through this bundle.
export function useAgentLabels() {
  const t = useTranslations("builtinAgents");

  // 호출 쪽이 이 함수들을 useMemo·useCallback 의존성으로 쓰므로(대화 그룹·필터 계산),
  // 언어(t)가 바뀔 때만 새 묶음을 만든다. 매 렌더 새 객체면 그 계산이 매번 다시 돈다.
  return useMemo(() => {
    // name prefers the translated label for seeded agents, else the DB name.
    const name = (agent: { key: string; name: string; builtin?: boolean }): string => {
      if (isSystemSeeded(agent) && t.has(`${agent.key}.name`)) return t(`${agent.key}.name`);
      return agent.name;
    };

    // description likewise, with an empty string when no DB description exists.
    const description = (agent: { key: string; description?: string; builtin?: boolean }): string => {
      if (isSystemSeeded(agent) && t.has(`${agent.key}.description`)) return t(`${agent.key}.description`);
      return agent.description ?? "";
    };

    // nameByKey is the key-only variant: it resolves through the lookup, else the key.
    const nameByKey = (
      key: string,
      lookup: (key: string) => { key: string; name: string; builtin?: boolean } | undefined,
    ): string => {
      const agent = lookup(key);
      // biome-ignore lint/nursery/useNullishCoalescing: empty names must also show the key, so || is intended.
      return (agent && name(agent)) || key;
    };

    // varLabel translates a seeded prompt-variable label, else keeps the DB fallback.
    const varLabel = (agentKey: string, builtin: boolean, varName: string, fallback: string): string => {
      if ((builtin || SYSTEM_SEEDED_AGENT_KEYS.has(agentKey)) && t.has(`${agentKey}.vars.${varName}`)) {
        return t(`${agentKey}.vars.${varName}`);
      }
      return fallback;
    };

    return { name, description, nameByKey, varLabel };
  }, [t]);
}

// Several screens only need key → name, so the list is fetched once and shared; a
// failure clears the promise for the next call.
let agentListPromise: Promise<Agent[]> | null = null;
function loadAgentList(): Promise<Agent[]> {
  if (!agentListPromise) {
    agentListPromise = api.agents().catch((err) => {
      agentListPromise = null;
      throw err;
    });
  }
  return agentListPromise;
}

// useAgentNameByKey serves screens that only carry a key (approval/intercept records):
// seeded agents translate, user agents use the DB name, unknown or unloaded keys stay.
export function useAgentNameByKey(): (key: string) => string {
  const labels = useAgentLabels();
  const [agents, setAgents] = useState<Map<string, Agent>>(() => new Map());
  useEffect(() => {
    let alive = true;
    loadAgentList()
      .then((list) => {
        if (alive) setAgents(new Map(list.map((a) => [a.key, a])));
      })
      .catch(() => {
        // Without a list the raw key is shown; the next mount retries.
      });
    return () => {
      alive = false;
    };
  }, []);
  return useCallback((key: string) => labels.nameByKey(key, (k) => agents.get(k)), [labels, agents]);
}
