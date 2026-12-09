"use client";

import * as React from "react";

import { PlusIcon } from "lucide-react";
import { toast } from "sonner";

import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";
import { http } from "@/lib/api";
import { statusMeta } from "@/lib/status";
import type { EngagementWithStats } from "@/lib/types";

const BUG_STATES = [
  { value: "confirmed", label: "Confirmed" },
  { value: "validating", label: "Validating" },
  { value: "not_confirmed", label: "Not confirmed" },
  { value: "false_positive", label: "False positive" },
];
const SEVERITIES = ["critical", "high", "medium", "low"];
const ALL = "all";

interface BugRow {
  id: number;
  finding_id: number | null;
  title: string;
  asset: string;
  severity: string;
  state: string;
  details: string;
  hackerone_report_id: string;
  bounty: string;
  created_at: string;
  updated_at: string;
}

interface BugTemplate {
  id: number;
  name: string;
  title: string;
  asset: string;
  severity: string;
  state: string;
  details: string;
  hackerone_report_id: string;
  bounty: string;
  seed: boolean;
}

async function mutation<T = { ok: boolean }>(path: string, method: string, value?: unknown): Promise<T> {
  return http<T>(path, { method, body: value === undefined ? undefined : JSON.stringify(value) });
}

function fmtDate(value?: string): string {
  if (!value) return "—";
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? "—" : d.toLocaleString();
}

export function EngagementBounty({
  engagement,
  onReload,
}: {
  engagement: EngagementWithStats;
  onReload: () => Promise<void> | void;
}) {
  const id = engagement.id;
  const [search, setSearch] = React.useState("");
  const [stateFilter, setStateFilter] = React.useState(ALL);
  const [bugs, setBugs] = React.useState<BugRow[]>([]);
  const [templates, setTemplates] = React.useState<BugTemplate[]>([]);
  const [selected, setSelected] = React.useState<BugRow | null>(null);
  const [creating, setCreating] = React.useState(false);
  const [templatesOpen, setTemplatesOpen] = React.useState(false);
  const [loadHandle, setLoadHandle] = React.useState("");
  const [loadBusy, setLoadBusy] = React.useState(false);
  const [loadError, setLoadError] = React.useState("");
  const [error, setError] = React.useState("");

  const loadBugs = React.useCallback(async () => {
    try {
      const qs = stateFilter === ALL ? "" : `?state=${stateFilter}`;
      const res = await http<{ items: BugRow[]; total: number }>(`/engagements/${id}/bugs?limit=200${qs}`);
      setBugs(res.items ?? []);
      setError("");
    } catch (e) {
      setError((e as Error).message);
    }
  }, [id, stateFilter]);

  const loadTemplates = React.useCallback(async () => {
    try {
      setTemplates(await http<BugTemplate[]>("/bug-templates"));
    } catch {
      setTemplates([]);
    }
  }, []);

  React.useEffect(() => {
    void loadBugs();
    void loadTemplates();
  }, [loadBugs, loadTemplates]);

  const visible = bugs.filter(
    (b) =>
      !search ||
      b.title.toLowerCase().includes(search.toLowerCase()) ||
      b.asset.toLowerCase().includes(search.toLowerCase()) ||
      b.details.toLowerCase().includes(search.toLowerCase()),
  );

  async function loadFromHackerOne() {
    setLoadBusy(true);
    setLoadError("");
    try {
      await mutation(`/engagements/${id}/hackerone/load`, "POST", { handle: loadHandle.trim() });
      await onReload();
    } catch (cause) {
      setLoadError((cause as Error).message);
    } finally {
      setLoadBusy(false);
    }
  }

  async function patchState(bug: BugRow, next: string) {
    try {
      await mutation(`/engagements/${id}/bugs/${bug.id}`, "PATCH", { state: next });
      void loadBugs();
    } catch (cause) {
      toast.error((cause as Error).message);
    }
  }

  const scope = engagement.scope;

  return (
    <div className="grid gap-3">
      <Card className="gap-0 py-0">
        <CardHeader className="py-3">
          <CardTitle className="flex flex-wrap items-center gap-2 text-base">
            HackerOne scope
            {engagement.hackerone_handle && <Badge variant="secondary">{engagement.hackerone_handle}</Badge>}
          </CardTitle>
          <CardDescription>
            {engagement.hackerone_handle
              ? `${(scope?.in_scope ?? []).length} in scope, ${(scope?.out_scope ?? []).length} out of scope${scope?.fetched_at ? ` (loaded ${scope.fetched_at})` : ""}. Agents are blocked from targets outside this scope.`
              : "No HackerOne scope loaded for this engagement."}
          </CardDescription>
        </CardHeader>
        <CardContent className="space-y-2 pb-4">
          <div className="flex flex-wrap gap-2">
            <Input
              aria-label="HackerOne program handle"
              placeholder="program-handle"
              value={loadHandle}
              onChange={(e) => setLoadHandle(e.target.value)}
              className="max-w-xs"
            />
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={loadBusy}
              onClick={() => void loadFromHackerOne()}
            >
              {loadBusy ? "Loading…" : "Load from HackerOne"}
            </Button>
          </div>
          {loadError && (
            <p role="alert" className="text-destructive text-sm">
              {loadError}
            </p>
          )}
        </CardContent>
      </Card>

      <Card className="gap-0 py-0">
        <div className="flex flex-wrap items-center gap-2 border-b p-3">
          <div className="relative min-w-48 flex-1 sm:max-w-xs">
            <Input
              type="search"
              aria-label="Search bugs"
              placeholder="Search bugs"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              className="h-8"
            />
          </div>
          <Select value={stateFilter} onValueChange={setStateFilter}>
            <SelectTrigger size="sm" className="w-44" aria-label="State">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={ALL}>State: all</SelectItem>
              {BUG_STATES.map((s) => (
                <SelectItem key={s.value} value={s.value}>
                  {s.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <span className="ml-auto text-muted-foreground text-xs tabular-nums">{bugs.length} bugs</span>
          <Button variant="outline" size="sm" onClick={() => setTemplatesOpen(true)}>
            Templates
          </Button>
          <Button size="sm" onClick={() => setCreating(true)}>
            <PlusIcon /> New bug
          </Button>
        </div>
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead className="w-16">ID</TableHead>
              <TableHead>Title</TableHead>
              <TableHead className="hidden w-44 md:table-cell">Asset</TableHead>
              <TableHead className="w-28">Severity</TableHead>
              <TableHead className="w-44">State</TableHead>
              <TableHead className="hidden w-28 lg:table-cell">Bounty</TableHead>
              <TableHead className="hidden w-40 lg:table-cell">Updated</TableHead>
              <TableHead className="w-24 text-right">Details</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {visible.length === 0 && (
              <TableRow>
                <TableCell colSpan={8} className="py-10 text-center text-sm text-muted-foreground">
                  {error || (search || stateFilter !== ALL ? "No bugs match these filters." : "No bugs recorded yet.")}
                </TableCell>
              </TableRow>
            )}
            {visible.map((bug) => (
              <TableRow key={bug.id}>
                <TableCell className="text-muted-foreground tabular-nums">#{bug.id}</TableCell>
                <TableCell className="max-w-0 whitespace-normal">
                  <div className="truncate font-medium">{bug.title}</div>
                  {bug.details && <div className="line-clamp-1 text-muted-foreground text-xs">{bug.details}</div>}
                </TableCell>
                <TableCell className="hidden max-w-0 truncate md:table-cell">{bug.asset || "—"}</TableCell>
                <TableCell>
                  <StatusBadge domain="severity" value={bug.severity} />
                </TableCell>
                <TableCell>
                  <Select value={bug.state} onValueChange={(v) => void patchState(bug, v)}>
                    <SelectTrigger size="sm" className="w-40" aria-label={`State of bug ${bug.id}`}>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {BUG_STATES.map((s) => (
                        <SelectItem key={s.value} value={s.value}>
                          {s.label}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </TableCell>
                <TableCell className="hidden lg:table-cell">{bug.bounty || "—"}</TableCell>
                <TableCell className="hidden text-muted-foreground text-xs lg:table-cell">
                  {fmtDate(bug.updated_at)}
                </TableCell>
                <TableCell className="text-right">
                  <Button variant="outline" size="sm" onClick={() => setSelected(bug)}>
                    Details
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </Card>

      {(creating || selected) && (
        <BugDialog
          key={selected?.id ?? "new"}
          engagementId={id}
          bug={selected}
          templates={templates}
          onTemplatesChanged={() => void loadTemplates()}
          onClose={() => {
            setCreating(false);
            setSelected(null);
          }}
          onSaved={() => {
            setCreating(false);
            setSelected(null);
            void loadBugs();
          }}
        />
      )}
      {templatesOpen && (
        <BugTemplatesDialog
          templates={templates}
          onClose={() => setTemplatesOpen(false)}
          onChanged={() => void loadTemplates()}
        />
      )}
    </div>
  );
}

function field(label: string, node: React.ReactNode) {
  return (
    <div className="space-y-1.5">
      <Label>{label}</Label>
      {node}
    </div>
  );
}

function BugDialog({
  engagementId,
  bug,
  templates,
  onTemplatesChanged,
  onClose,
  onSaved,
}: {
  engagementId: number;
  bug: BugRow | null;
  templates: BugTemplate[];
  onTemplatesChanged: () => void;
  onClose: () => void;
  onSaved: () => void;
}) {
  const cur: BugRow = bug ?? {
    id: 0,
    finding_id: null,
    title: "",
    asset: "",
    severity: "low",
    state: "validating",
    details: "",
    hackerone_report_id: "",
    bounty: "",
    created_at: "",
    updated_at: "",
  };
  const [title, setTitle] = React.useState(cur.title);
  const [asset, setAsset] = React.useState(cur.asset);
  const [severity, setSeverity] = React.useState(cur.severity);
  const [state, setState] = React.useState(cur.state);
  const [details, setDetails] = React.useState(cur.details);
  const [reportId, setReportId] = React.useState(cur.hackerone_report_id);
  const [bounty, setBounty] = React.useState(cur.bounty);
  const [findingId, setFindingId] = React.useState(cur.finding_id ? String(cur.finding_id) : "");
  const [busy, setBusy] = React.useState(false);
  const [error, setError] = React.useState("");
  const [templateName, setTemplateName] = React.useState("");

  function applyTemplate(id: string) {
    const t = templates.find((x) => String(x.id) === id);
    if (!t) return;
    setTitle(t.title);
    setAsset(t.asset);
    setSeverity(t.severity);
    setState(t.state);
    setDetails(t.details);
    setReportId(t.hackerone_report_id);
    setBounty(t.bounty);
  }

  async function saveAsTemplate() {
    const name = templateName.trim();
    if (!name) return;
    setBusy(true);
    setError("");
    try {
      await mutation("/bug-templates", "POST", {
        name,
        title: title.trim(),
        asset: asset.trim(),
        severity,
        state,
        details,
        hackerone_report_id: reportId.trim(),
        bounty: bounty.trim(),
      });
      setTemplateName("");
      toast.success("Template saved");
      onTemplatesChanged();
    } catch (cause) {
      setError((cause as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function save() {
    setBusy(true);
    setError("");
    const payload = {
      title: title.trim(),
      asset: asset.trim(),
      severity,
      state,
      details,
      hackerone_report_id: reportId.trim(),
      bounty: bounty.trim(),
      finding_id: findingId.trim() ? Number(findingId) : null,
    };
    try {
      if (bug) await mutation(`/engagements/${engagementId}/bugs/${bug.id}`, "PATCH", payload);
      else await mutation(`/engagements/${engagementId}/bugs`, "POST", payload);
      toast.success(bug ? "Bug updated" : "Bug created");
      onSaved();
    } catch (cause) {
      setError((cause as Error).message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog open onOpenChange={(next) => !next && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{bug ? `Bug #${bug.id}` : "New bug"}</DialogTitle>
          <DialogDescription>{bug ? bug.title : "Record a bug for this engagement."}</DialogDescription>
        </DialogHeader>
        <div className="space-y-3">
          {templates.length > 0 &&
            field(
              "Start from template",
              <Select onValueChange={applyTemplate}>
                <SelectTrigger aria-label="Start from template" className="w-full">
                  <SelectValue placeholder="Choose a template…" />
                </SelectTrigger>
                <SelectContent>
                  {templates.map((t) => (
                    <SelectItem key={t.id} value={String(t.id)}>
                      {t.name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>,
            )}
          {field("Title", <Input value={title} onChange={(e) => setTitle(e.target.value)} />)}
          {field("Asset", <Input value={asset} onChange={(e) => setAsset(e.target.value)} placeholder="host or URL" />)}
          <div className="grid grid-cols-2 gap-3">
            {field(
              "Severity",
              <Select value={severity} onValueChange={setSeverity}>
                <SelectTrigger aria-label="Severity" className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {SEVERITIES.map((s) => (
                    <SelectItem key={s} value={s}>
                      {statusMeta("severity", s).label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>,
            )}
            {field(
              "State",
              <Select value={state} onValueChange={setState}>
                <SelectTrigger aria-label="State" className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {BUG_STATES.map((s) => (
                    <SelectItem key={s.value} value={s.value}>
                      {s.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>,
            )}
          </div>
          {field("Details", <Textarea value={details} onChange={(e) => setDetails(e.target.value)} rows={6} />)}
          <div className="grid grid-cols-2 gap-3">
            {field("HackerOne report ID", <Input value={reportId} onChange={(e) => setReportId(e.target.value)} />)}
            {field("Bounty", <Input value={bounty} onChange={(e) => setBounty(e.target.value)} />)}
          </div>
          {field(
            "Finding ID (optional)",
            <Input value={findingId} onChange={(e) => setFindingId(e.target.value)} inputMode="numeric" />,
          )}
          <div className="flex gap-2">
            <Input
              aria-label="Template name"
              placeholder="Save current fields as template…"
              value={templateName}
              onChange={(e) => setTemplateName(e.target.value)}
            />
            <Button
              type="button"
              variant="outline"
              disabled={busy || !templateName.trim()}
              onClick={() => void saveAsTemplate()}
            >
              Save as template
            </Button>
          </div>
          {bug && (
            <p className="text-muted-foreground text-xs">
              Created {fmtDate(bug.created_at)} · Updated {fmtDate(bug.updated_at)}
            </p>
          )}
          {error && (
            <p role="alert" className="text-destructive text-sm">
              {error}
            </p>
          )}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            Close
          </Button>
          <Button disabled={busy || !title.trim()} onClick={() => void save()}>
            {busy ? "Saving…" : "Save"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function BugTemplatesDialog({
  templates,
  onClose,
  onChanged,
}: {
  templates: BugTemplate[];
  onClose: () => void;
  onChanged: () => void;
}) {
  const [editing, setEditing] = React.useState<BugTemplate | null>(null);
  const [confirmDelete, setConfirmDelete] = React.useState<number | null>(null);
  const [name, setName] = React.useState("");
  const [title, setTitle] = React.useState("");
  const [asset, setAsset] = React.useState("");
  const [severity, setSeverity] = React.useState("low");
  const [state, setState] = React.useState("validating");
  const [details, setDetails] = React.useState("");
  const [reportId, setReportId] = React.useState("");
  const [bounty, setBounty] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const [error, setError] = React.useState("");
  let saveLabel = "Create template";
  if (editing) saveLabel = "Save changes";

  function load(t: BugTemplate | null) {
    setEditing(t);
    const cur: BugTemplate = t ?? {
      id: 0,
      name: "",
      title: "",
      asset: "",
      severity: "low",
      state: "validating",
      details: "",
      hackerone_report_id: "",
      bounty: "",
      seed: false,
    };
    setName(cur.name);
    setTitle(cur.title);
    setAsset(cur.asset);
    setSeverity(cur.severity);
    setState(cur.state);
    setDetails(cur.details);
    setReportId(cur.hackerone_report_id);
    setBounty(cur.bounty);
    setError("");
  }

  async function save() {
    setBusy(true);
    setError("");
    const payload = {
      name: name.trim(),
      title: title.trim(),
      asset: asset.trim(),
      severity,
      state,
      details,
      hackerone_report_id: reportId.trim(),
      bounty: bounty.trim(),
    };
    try {
      if (editing) await mutation(`/bug-templates/${editing.id}`, "PATCH", payload);
      else await mutation("/bug-templates", "POST", payload);
      toast.success(editing ? "Template updated" : "Template created");
      load(null);
      onChanged();
    } catch (cause) {
      setError((cause as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function remove(t: BugTemplate) {
    try {
      await mutation(`/bug-templates/${t.id}`, "DELETE");
      toast.success("Template deleted");
      if (editing?.id === t.id) load(null);
      setConfirmDelete(null);
      onChanged();
    } catch (cause) {
      toast.error((cause as Error).message);
    }
  }

  return (
    <Dialog open onOpenChange={(next) => !next && onClose()}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>Bug templates</DialogTitle>
          <DialogDescription>
            Reusable bug presets available in every engagement. Applying a template fills the new-bug form; it does not
            create a bug.
          </DialogDescription>
        </DialogHeader>
        <div className="space-y-2">
          {templates.length === 0 && <p className="text-muted-foreground text-sm">No templates yet.</p>}
          {templates.map((t) => (
            <div key={t.id} className="flex flex-wrap items-center gap-2 rounded-md border px-3 py-2">
              <span className="font-medium">{t.name}</span>
              {t.seed && <Badge variant="secondary">starter</Badge>}
              <span className="text-muted-foreground text-xs">
                {statusMeta("severity", t.severity).label} ·{" "}
                {BUG_STATES.find((b) => b.value === t.state)?.label ?? t.state}
              </span>
              <span className="ml-auto flex gap-2">
                <Button variant="outline" size="sm" onClick={() => load(t)}>
                  Edit
                </Button>
                {confirmDelete === t.id ? (
                  <Button variant="destructive" size="sm" onClick={() => void remove(t)}>
                    Confirm delete
                  </Button>
                ) : (
                  <Button variant="outline" size="sm" onClick={() => setConfirmDelete(t.id)}>
                    Delete
                  </Button>
                )}
              </span>
            </div>
          ))}
        </div>
        <div className="space-y-3 border-t pt-3">
          <p className="font-medium text-sm">{editing ? `Edit “${editing.name}”` : "New template"}</p>
          {field("Template name", <Input value={name} onChange={(e) => setName(e.target.value)} />)}
          {field("Title", <Input value={title} onChange={(e) => setTitle(e.target.value)} />)}
          {field("Asset", <Input value={asset} onChange={(e) => setAsset(e.target.value)} placeholder="host or URL" />)}
          <div className="grid grid-cols-2 gap-3">
            {field(
              "Severity",
              <Select value={severity} onValueChange={setSeverity}>
                <SelectTrigger aria-label="Template severity" className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {SEVERITIES.map((s) => (
                    <SelectItem key={s} value={s}>
                      {statusMeta("severity", s).label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>,
            )}
            {field(
              "State",
              <Select value={state} onValueChange={setState}>
                <SelectTrigger aria-label="Template state" className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {BUG_STATES.map((s) => (
                    <SelectItem key={s.value} value={s.value}>
                      {s.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>,
            )}
          </div>
          {field("Details", <Textarea value={details} onChange={(e) => setDetails(e.target.value)} rows={6} />)}
          <div className="grid grid-cols-2 gap-3">
            {field("HackerOne report ID", <Input value={reportId} onChange={(e) => setReportId(e.target.value)} />)}
            {field("Bounty", <Input value={bounty} onChange={(e) => setBounty(e.target.value)} />)}
          </div>
          {error && (
            <p role="alert" className="text-destructive text-sm">
              {error}
            </p>
          )}
        </div>
        <DialogFooter>
          {editing && (
            <Button variant="outline" onClick={() => load(null)}>
              Cancel edit
            </Button>
          )}
          <Button variant="outline" onClick={onClose}>
            Close
          </Button>
          <Button disabled={busy || !name.trim()} onClick={() => void save()}>
            {busy ? "Saving…" : saveLabel}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
