// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import * as React from "react";

import { KeyRoundIcon, PlusIcon, Trash2Icon, UsersIcon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Separator } from "@/components/ui/separator";
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { api } from "@/lib/api";
import type { APIToken, Operator, OperatorRole } from "@/lib/types";

function Field({ label, hint, children }: { label: string; hint?: string; children: React.ReactNode }) {
  return (
    <div className="space-y-1.5">
      <Label className="text-muted-foreground text-xs font-medium tracking-wide uppercase">{label}</Label>
      {children}
      {hint && <p className="text-muted-foreground text-[11px]">{hint}</p>}
    </div>
  );
}

function RoleBadge({ role }: { role: OperatorRole }) {
  return (
    <Badge
      variant="outline"
      className={role === "admin" ? "border-amber-400 text-amber-600" : "border-sky-400 text-sky-600"}
    >
      {role === "admin" ? "Admin" : "Operator"}
    </Badge>
  );
}

// Operators manage tasks, findings, assets and traffic; admins additionally own
// system configuration and these accounts.
export default function OperatorsPage() {
  const [operators, setOperators] = React.useState<Operator[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [createOpen, setCreateOpen] = React.useState(false);
  const [form, setForm] = React.useState<{ username: string; password: string; role: OperatorRole }>({
    username: "",
    password: "",
    role: "operator",
  });
  const [saving, setSaving] = React.useState(false);
  const [resetTarget, setResetTarget] = React.useState<Operator | null>(null);
  const [newPassword, setNewPassword] = React.useState("");
  const [tokenTarget, setTokenTarget] = React.useState<Operator | null>(null);
  const [tokens, setTokens] = React.useState<APIToken[]>([]);
  const [tokenName, setTokenName] = React.useState("");
  const [tokenRole, setTokenRole] = React.useState<OperatorRole>("operator");
  const [issuedToken, setIssuedToken] = React.useState("");

  const load = React.useCallback(async () => {
    try {
      setOperators(await api.operators());
    } catch (error) {
      toast.error((error as Error).message);
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  async function handleCreate() {
    if (!form.username.trim() || !form.password) {
      toast.error("Username and password are required");
      return;
    }
    setSaving(true);
    try {
      await api.createOperator({ username: form.username.trim(), password: form.password, role: form.role });
      toast.success("Operator created");
      setCreateOpen(false);
      setForm({ username: "", password: "", role: "operator" });
      await load();
    } catch (error) {
      toast.error((error as Error).message);
    } finally {
      setSaving(false);
    }
  }

  async function handleRole(operator: Operator, role: OperatorRole) {
    try {
      await api.updateOperator(operator.id, { role });
      toast.success("Role updated");
      await load();
    } catch (error) {
      toast.error((error as Error).message);
    }
  }

  async function handleDisabled(operator: Operator, disabled: boolean) {
    try {
      await api.updateOperator(operator.id, { disabled });
      await load();
    } catch (error) {
      toast.error((error as Error).message);
    }
  }

  async function handleDelete(operator: Operator) {
    if (!window.confirm(`Delete operator "${operator.username}"? Its API tokens stop working.`)) return;
    try {
      await api.deleteOperator(operator.id);
      toast.success("Operator deleted");
      await load();
    } catch (error) {
      toast.error((error as Error).message);
    }
  }

  async function handleReset() {
    if (!resetTarget) return;
    setSaving(true);
    try {
      await api.resetOperatorPassword(resetTarget.id, newPassword);
      toast.success("Password reset");
      setResetTarget(null);
      setNewPassword("");
    } catch (error) {
      toast.error((error as Error).message);
    } finally {
      setSaving(false);
    }
  }

  async function openTokens(operator: Operator) {
    setTokenTarget(operator);
    setTokenRole(operator.role);
    setIssuedToken("");
    setTokenName("");
    try {
      setTokens(await api.apiTokens(operator.id));
    } catch (error) {
      toast.error((error as Error).message);
    }
  }

  async function handleCreateToken() {
    if (!tokenTarget || !tokenName.trim()) {
      toast.error("Token name is required");
      return;
    }
    setSaving(true);
    try {
      const created = await api.createAPIToken({
        name: tokenName.trim(),
        role: tokenRole,
        operatorId: tokenTarget.id,
      });
      setIssuedToken(created.token);
      setTokenName("");
      setTokens(await api.apiTokens(tokenTarget.id));
      toast.success("Token created");
    } catch (error) {
      toast.error((error as Error).message);
    } finally {
      setSaving(false);
    }
  }

  async function handleRevokeToken(token: APIToken) {
    if (!window.confirm(`Revoke token "${token.name}"?`)) return;
    try {
      await api.revokeAPIToken(token.id);
      if (tokenTarget) setTokens(await api.apiTokens(tokenTarget.id));
      toast.success("Token revoked");
    } catch (error) {
      toast.error((error as Error).message);
    }
  }

  return (
    <div className="flex flex-1 flex-col gap-5 p-6">
      <div className="flex items-center gap-2.5">
        <UsersIcon className="h-5 w-5 shrink-0" />
        <div>
          <h1 className="text-lg font-semibold leading-tight">Operators</h1>
          <p className="text-muted-foreground mt-0.5 text-sm">
            Accounts that sign in to Kudeta. Operators run tasks and read findings, assets and traffic; admins also
            manage system configuration.
          </p>
        </div>
      </div>

      <div className="flex items-center justify-between gap-3">
        <p className="text-muted-foreground text-xs">
          Passwords are bcrypt-hashed. API tokens are shown once and stored only as SHA-256.
        </p>
        <Button
          onClick={() => {
            setForm({ username: "", password: "", role: "operator" });
            setCreateOpen(true);
          }}
          size="sm"
          className="shrink-0"
        >
          <PlusIcon className="h-4 w-4" />
          Create operator
        </Button>
      </div>

      <Card>
        <CardContent className="p-0">
          {loading ? (
            <p className="text-muted-foreground p-6 text-sm">Loading…</p>
          ) : operators.length === 0 ? (
            <div className="flex flex-col items-center justify-center gap-2 py-16 text-center">
              <UsersIcon className="text-muted-foreground/40 h-8 w-8" />
              <p className="text-muted-foreground text-sm">No operator accounts yet</p>
            </div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead>Username</TableHead>
                  <TableHead className="w-[150px]">Role</TableHead>
                  <TableHead className="w-[100px] text-center">Enabled</TableHead>
                  <TableHead className="w-[130px]" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {operators.map((operator) => (
                  <TableRow key={operator.id} className={operator.disabled ? "opacity-50" : ""}>
                    <TableCell className="font-medium">{operator.username}</TableCell>
                    <TableCell>
                      <Select
                        value={operator.role}
                        onValueChange={(value) => handleRole(operator, value as OperatorRole)}
                      >
                        <SelectTrigger className="h-8 w-[130px]">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value="admin">Admin</SelectItem>
                          <SelectItem value="operator">Operator</SelectItem>
                        </SelectContent>
                      </Select>
                    </TableCell>
                    <TableCell className="text-center">
                      <Switch checked={!operator.disabled} onCheckedChange={(on) => handleDisabled(operator, !on)} />
                    </TableCell>
                    <TableCell>
                      <div className="flex items-center justify-end gap-1">
                        <Button
                          size="icon"
                          variant="ghost"
                          className="h-7 w-7"
                          onClick={() => {
                            setResetTarget(operator);
                            setNewPassword("");
                          }}
                          aria-label="Reset password"
                        >
                          <KeyRoundIcon className="h-3.5 w-3.5" />
                        </Button>
                        <Button
                          size="sm"
                          variant="ghost"
                          className="h-7 px-2 text-xs"
                          onClick={() => openTokens(operator)}
                        >
                          Tokens
                        </Button>
                        <Button
                          size="icon"
                          variant="ghost"
                          className="text-destructive hover:text-destructive h-7 w-7"
                          onClick={() => handleDelete(operator)}
                          aria-label="Delete operator"
                        >
                          <Trash2Icon className="h-3.5 w-3.5" />
                        </Button>
                      </div>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      <Sheet open={createOpen} onOpenChange={setCreateOpen}>
        <SheetContent side="right" className="flex flex-col gap-0 p-0 sm:max-w-md">
          <SheetHeader className="border-b px-6 py-4">
            <SheetTitle>Create operator</SheetTitle>
            <SheetDescription className="text-xs">The password can be reset later.</SheetDescription>
          </SheetHeader>
          <div className="min-h-0 flex-1 space-y-5 overflow-y-auto px-6 py-5">
            <Field label="Username">
              <Input
                value={form.username}
                onChange={(event) => setForm((current) => ({ ...current, username: event.target.value }))}
                autoComplete="off"
                placeholder="alice"
              />
            </Field>
            <Field label="Password" hint="At least 8 characters and at most 72 bytes.">
              <Input
                type="password"
                value={form.password}
                onChange={(event) => setForm((current) => ({ ...current, password: event.target.value }))}
                autoComplete="new-password"
              />
            </Field>
            <Field label="Role">
              <Select
                value={form.role}
                onValueChange={(value) => setForm((current) => ({ ...current, role: value as OperatorRole }))}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="operator">Operator</SelectItem>
                  <SelectItem value="admin">Admin</SelectItem>
                </SelectContent>
              </Select>
            </Field>
          </div>
          <SheetFooter className="border-t px-6 py-4">
            <Button onClick={handleCreate} disabled={saving}>
              {saving ? "Creating…" : "Create"}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>

      <Sheet open={resetTarget !== null} onOpenChange={(open) => !open && setResetTarget(null)}>
        <SheetContent side="right" className="flex flex-col gap-0 p-0 sm:max-w-md">
          <SheetHeader className="border-b px-6 py-4">
            <SheetTitle>Reset password</SheetTitle>
            <SheetDescription className="text-xs">
              {resetTarget ? `${resetTarget.username}'s existing sessions stop working.` : ""}
            </SheetDescription>
          </SheetHeader>
          <div className="min-h-0 flex-1 space-y-5 overflow-y-auto px-6 py-5">
            <Field label="New password" hint="At least 8 characters and at most 72 bytes.">
              <Input
                type="password"
                value={newPassword}
                onChange={(event) => setNewPassword(event.target.value)}
                autoComplete="new-password"
              />
            </Field>
          </div>
          <SheetFooter className="border-t px-6 py-4">
            <Button onClick={handleReset} disabled={saving || !newPassword}>
              {saving ? "Saving…" : "Reset"}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>

      <Sheet open={tokenTarget !== null} onOpenChange={(open) => !open && setTokenTarget(null)}>
        <SheetContent side="right" className="flex flex-col gap-0 p-0 sm:max-w-lg">
          <SheetHeader className="border-b px-6 py-4">
            <SheetTitle>API tokens</SheetTitle>
            <SheetDescription className="text-xs">
              {tokenTarget ? `Tokens authenticate as ${tokenTarget.username}.` : ""}
            </SheetDescription>
          </SheetHeader>
          <div className="min-h-0 flex-1 space-y-5 overflow-y-auto px-6 py-5">
            <div className="grid grid-cols-[1fr_130px] gap-3">
              <Field label="Name">
                <Input value={tokenName} onChange={(event) => setTokenName(event.target.value)} placeholder="ci" />
              </Field>
              <Field label="Role">
                <Select value={tokenRole} onValueChange={(value) => setTokenRole(value as OperatorRole)}>
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="operator">Operator</SelectItem>
                    {tokenTarget?.role === "admin" && <SelectItem value="admin">Admin</SelectItem>}
                  </SelectContent>
                </Select>
              </Field>
            </div>
            <Button size="sm" onClick={handleCreateToken} disabled={saving || !tokenName.trim()}>
              <PlusIcon className="h-4 w-4" />
              Create token
            </Button>
            {issuedToken && (
              <div className="space-y-1.5">
                <Label className="text-muted-foreground text-xs font-medium tracking-wide uppercase">
                  New token (copy now)
                </Label>
                <code className="bg-muted block break-all rounded px-2 py-1.5 font-mono text-xs">{issuedToken}</code>
              </div>
            )}
            <Separator />
            {tokens.length === 0 ? (
              <p className="text-muted-foreground text-sm">No tokens for this operator.</p>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow className="hover:bg-transparent">
                    <TableHead>Name</TableHead>
                    <TableHead className="w-[90px]">Role</TableHead>
                    <TableHead className="w-[150px]">Last used</TableHead>
                    <TableHead className="w-[60px]" />
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {tokens.map((token) => (
                    <TableRow key={token.id}>
                      <TableCell className="font-mono text-xs">{token.name}</TableCell>
                      <TableCell>
                        <RoleBadge role={token.role} />
                      </TableCell>
                      <TableCell className="text-muted-foreground text-xs">
                        {token.last_used ? new Date(token.last_used).toLocaleString("en-US") : "never"}
                      </TableCell>
                      <TableCell>
                        <Button
                          size="icon"
                          variant="ghost"
                          className="text-destructive hover:text-destructive h-7 w-7"
                          onClick={() => handleRevokeToken(token)}
                          aria-label="Revoke token"
                        >
                          <Trash2Icon className="h-3.5 w-3.5" />
                        </Button>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </div>
        </SheetContent>
      </Sheet>
    </div>
  );
}
