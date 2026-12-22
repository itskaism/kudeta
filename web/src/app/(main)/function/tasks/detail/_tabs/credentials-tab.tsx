// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { CopyIcon, EyeIcon, EyeOffIcon, KeyRoundIcon, PlusIcon, TrashIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty";
import { Input } from "@/components/ui/input";
import { api } from "@/lib/api";
import type { TaskCredential } from "@/lib/types";

import { ReadStatus, useResource } from "../resource";

const POLL_MS = 15_000;

function CredentialRow({
  credential,
  revealed,
  onToggle,
  onRemove,
}: {
  credential: TaskCredential;
  revealed: boolean;
  onToggle: () => void;
  onRemove: () => void;
}) {
  const hiddenPassword = "•".repeat(Math.min(credential.password.length, 12));
  const placeholderToken = `{{KUDETA_CRED:${credential.domain}/${credential.username}}}`;
  return (
    <div className="flex flex-wrap items-center gap-2 py-2.5">
      <code className="text-sm font-medium">{credential.domain}</code>
      <span className="text-muted-foreground text-sm">{credential.username}</span>
      <Badge variant={credential.source === "agent" ? "secondary" : "outline"}>
        {credential.source === "agent" ? "agent-recorded" : "declared"}
      </Badge>
      <div className="ml-auto flex items-center gap-1">
        <code className="max-w-40 truncate rounded bg-muted px-2 py-0.5 text-sm">
          {credential.password === "" ? "generated on use" : revealed ? credential.password : hiddenPassword}
        </code>
        {credential.password !== "" ? (
          <>
            <Button
              size="icon"
              variant="ghost"
              className="size-7"
              aria-label={revealed ? "Hide password" : "Reveal password"}
              onClick={onToggle}
            >
              {revealed ? <EyeOffIcon /> : <EyeIcon />}
            </Button>
            <Button
              size="icon"
              variant="ghost"
              className="size-7"
              aria-label="Copy egress placeholder"
              title={`Copy egress placeholder ${placeholderToken}`}
              onClick={() =>
                navigator.clipboard?.writeText(placeholderToken).catch(() => {
                  /* Clipboard access may be denied. */
                })
              }
            >
              <KeyRoundIcon />
            </Button>
            <Button
              size="icon"
              variant="ghost"
              className="size-7"
              aria-label="Copy password"
              onClick={() =>
                navigator.clipboard?.writeText(credential.password).catch(() => {
                  /* Clipboard access may be denied. */
                })
              }
            >
              <CopyIcon />
            </Button>
          </>
        ) : null}
        <Button size="icon" variant="ghost" className="size-7" aria-label="Delete credential" onClick={onRemove}>
          <TrashIcon />
        </Button>
      </div>
      {credential.note ? <p className="text-muted-foreground w-full text-xs">{credential.note}</p> : null}
    </div>
  );
}

export function CredentialsTab({ taskId }: { taskId: string }) {
  const credentials = useResource(taskId, () => api.taskCredentials(taskId), POLL_MS);
  const { data: items, retry: load } = credentials;
  const [error, setError] = React.useState("");
  const [revealed, setRevealed] = React.useState<Set<number>>(() => new Set());
  const [domain, setDomain] = React.useState("");
  const [username, setUsername] = React.useState("");
  const [password, setPassword] = React.useState("");
  const [note, setNote] = React.useState("");
  const [adding, setAdding] = React.useState(false);

  async function add() {
    if (!domain.trim() || !username.trim()) return;
    setAdding(true);
    setError("");
    try {
      await api.addTaskCredential(taskId, {
        domain: domain.trim(),
        username: username.trim(),
        password,
        note: note.trim(),
      });
      setDomain("");
      setUsername("");
      setPassword("");
      setNote("");
      load();
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setAdding(false);
    }
  }

  async function remove(id: number) {
    setError("");
    try {
      await api.deleteTaskCredential(taskId, id);
      load();
    } catch (reason) {
      setError((reason as Error).message);
    }
  }

  function toggle(id: number) {
    setRevealed((current) => {
      const next = new Set(current);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }

  let list: React.ReactNode;
  if (!items) {
    list = null;
  } else if (items.length === 0) {
    list = (
      <Empty>
        <EmptyHeader>
          <EmptyTitle>No test accounts</EmptyTitle>
          <EmptyDescription>
            Add one below, or declare them when creating the task. The agent reuses them for authenticated testing.
          </EmptyDescription>
        </EmptyHeader>
      </Empty>
    );
  } else {
    list = (
      <div className="flex flex-col divide-y">
        {items.map((credential) => (
          <CredentialRow
            key={credential.id}
            credential={credential}
            revealed={revealed.has(credential.id)}
            onToggle={() => toggle(credential.id)}
            onRemove={() => void remove(credential.id)}
          />
        ))}
      </div>
    );
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>Test accounts</CardTitle>
        <CardDescription>
          Test accounts for this task. Entries with an empty password mean the agent registers that account and records
          it. Use <code className="text-xs">{`{{KUDETA_CRED:domain/username}}`}</code> in HTTP headers to inject
          passwords only at the egress boundary without recording secrets in transcripts or traffic logs.
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <ReadStatus resource={credentials} label="test accounts" />
        {error ? <p className="text-destructive text-sm">{error}</p> : null}
        {list}
        <div className="grid gap-2 sm:grid-cols-[1fr_1fr_1fr_auto]">
          <Input
            aria-label="Account domain"
            placeholder="domain (e.g. target.example.com)"
            value={domain}
            onChange={(event) => setDomain(event.target.value)}
          />
          <Input
            aria-label="Email or username"
            placeholder="email or username"
            value={username}
            onChange={(event) => setUsername(event.target.value)}
          />
          <Input
            aria-label="Account password (leave empty to generate)"
            placeholder="password (empty = agent generates)"
            type="password"
            autoComplete="new-password"
            value={password}
            onChange={(event) => setPassword(event.target.value)}
          />
          <Button variant="outline" disabled={adding || !domain.trim() || !username.trim()} onClick={() => void add()}>
            <PlusIcon /> Add
          </Button>
          <Input
            className="sm:col-span-4"
            aria-label="Account note"
            placeholder="note (optional, e.g. program alias account)"
            value={note}
            onChange={(event) => setNote(event.target.value)}
          />
        </div>
      </CardContent>
    </Card>
  );
}
