"use client";

import * as React from "react";

import Link from "next/link";

import { ExternalLinkIcon, FolderOpenIcon, PencilIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { StatusBadge } from "@/components/status-badge";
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
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Textarea } from "@/components/ui/textarea";
import { useEngagementSelection, useEngagements } from "@/hooks/use-engagement";
import { intlLocale, t } from "@/i18n";
import { api, http } from "@/lib/api";
import { EngagementBounty } from "./engagement-bounty";
import type { EngagementWithStats } from "@/lib/types";
import { cn } from "@/lib/utils";

import { EngagementDetail } from "./engagement-detail";

type FormState = { name: string; description: string };
const emptyForm: FormState = { name: "", description: "" };

const SEVERITIES = ["critical", "high", "medium", "low"] as const;

// fmtDate renders the created_at ISO string as a short local date, or "—" when unset.
function fmtDate(value?: string): string {
  if (!value) return "—";
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? "—" : d.toLocaleDateString(intlLocale);
}

export default function EngagementsPage() {
  const { engagements, reload } = useEngagements();
  const [selectedId, setSelectedId] = useEngagementSelection();

  const [open, setOpen] = React.useState(false);
  const [editing, setEditing] = React.useState<EngagementWithStats | null>(null); // null = add mode
  const [form, setForm] = React.useState<FormState>(emptyForm);
  const [saving, setSaving] = React.useState(false);
  const [deleting, setDeleting] = React.useState<EngagementWithStats | null>(null);
  const [h1Handle, setH1Handle] = React.useState("");
  const [h1Preview, setH1Preview] = React.useState<{ handle: string; inCount: number; outCount: number; ids: string[] } | null>(null);
  const [h1Busy, setH1Busy] = React.useState(false);

  const selectedEngagement = engagements.find((e) => selectedId !== "0" && String(e.id) === selectedId) ?? null;

  function setF(patch: Partial<FormState>) {
    setForm((f) => ({ ...f, ...patch }));
  }

  function openAdd() {
    setEditing(null);
    setH1Handle("");
    setH1Preview(null);
    setForm(emptyForm);
    setOpen(true);
  }

  function openEdit(e: EngagementWithStats) {
    setEditing(e);
    setForm({ name: e.name, description: e.description ?? "" });
    setOpen(true);
  }

  async function loadH1Preview() {
    const handle = h1Handle.trim().toLowerCase();
    if (!handle) return;
    setH1Busy(true);
    try {
      const res = await http<{
        in_count: number;
        out_count: number;
        scope: { in_scope?: { identifier: string }[] };
      }>("/engagements/hackerone/preview", { method: "POST", body: JSON.stringify({ handle }) });
      setH1Preview({
        handle,
        inCount: res.in_count,
        outCount: res.out_count,
        ids: (res.scope.in_scope ?? []).slice(0, 10).map((e) => e.identifier),
      });
    } catch (e) {
      setH1Preview(null);
      toast.error(t("Save failed: {error}", { error: (e as Error).message }));
    } finally {
      setH1Busy(false);
    }
  }

  async function saveForm() {
    if (!form.name.trim()) {
      toast.error(t("Please fill in the name"));
      return;
    }
    setSaving(true);
    try {
      if (editing) {
        await api.engagements.update(editing.id, form.name.trim(), form.description.trim());
        toast.success(t("Saved"));
      } else {
        await api.engagements.create(
          form.name.trim(),
          form.description.trim(),
          h1Preview && h1Preview.handle === h1Handle.trim().toLowerCase() ? h1Handle.trim() : undefined,
        );
        toast.success(t("Engagement created"));
        setOpen(false);
      }
      await reload();
    } catch (e) {
      toast.error(t("Save failed: {error}", { error: (e as Error).message }));
    } finally {
      setSaving(false);
    }
  }

  async function removeEngagement() {
    if (!deleting) return;
    try {
      await api.engagements.remove(deleting.id);
      toast.success(t("Deleted: {name}", { name: deleting.name }));
      if (selectedId === String(deleting.id)) setSelectedId("0");
      setDeleting(null);
      await reload();
    } catch (e) {
      toast.error(t("Delete failed: {error}", { error: (e as Error).message }));
    }
  }

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div>
        <h1 className="font-semibold text-xl tracking-tight">{t("Engagements")}</h1>
        <p className="text-muted-foreground text-sm">
          {t("Group tasks and findings per engagement · click a card to scope the task list")}
        </p>
      </div>

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <button
          type="button"
          onClick={openAdd}
          className="flex min-h-[116px] flex-col items-center justify-center gap-2 rounded-xl border border-foreground/70 border-dashed text-foreground/70 transition hover:bg-muted/60 hover:shadow-sm"
        >
          <PlusIcon className="size-6" />
          <span className="text-sm">{t("New engagement")}</span>
        </button>

        {engagements.map((e) => {
          const selected = selectedId === String(e.id);
          return (
            <Card
              key={e.id}
              onClick={() => setSelectedId(String(e.id))}
              className={cn(
                "cursor-pointer gap-3 transition hover:border-primary/60 hover:shadow-sm",
                selected && "border-primary ring-2 ring-primary/30",
              )}
            >
              <CardHeader>
                <div className="flex items-center gap-2">
                  <FolderOpenIcon className="size-4 shrink-0 text-muted-foreground" />
                  <CardTitle className="truncate text-base">{e.name}</CardTitle>
                  {selected && <Badge className="ml-auto font-normal">{t("Active")}</Badge>}
                  <div className="ml-auto flex items-center gap-1" onClick={(ev) => ev.stopPropagation()}>
                    {!selected && (
                      <Button
                        size="icon"
                        variant="outline"
                        aria-label={t("Set as active engagement")}
                        title={t("Set as active engagement")}
                        onClick={() => setSelectedId(String(e.id))}
                      >
                        <FolderOpenIcon />
                      </Button>
                    )}
                    <Button size="icon" variant="outline" aria-label={t("Edit")} onClick={() => openEdit(e)}>
                      <PencilIcon />
                    </Button>
                    <Button size="icon" variant="outline" aria-label={t("Delete")} onClick={() => setDeleting(e)}>
                      <Trash2Icon className="text-destructive" />
                    </Button>
                  </div>
                </div>
              </CardHeader>
              <CardContent className="grid gap-3">
                <p className="line-clamp-2 min-h-[2lh] text-muted-foreground text-sm">
                  {e.description || t("No description")}
                </p>
                <div className="flex flex-wrap gap-1.5">
                  <Badge variant="secondary" className="font-normal">
                    {t("{count} tasks", { count: e.stats.tasks_total })}
                  </Badge>
                  {e.stats.tasks_running > 0 && (
                    <Badge variant="outline" className="font-normal text-blue-500">
                      {t("{count} running", { count: e.stats.tasks_running })}
                    </Badge>
                  )}
                  {e.stats.tasks_done > 0 && (
                    <Badge variant="outline" className="font-normal text-emerald-500">
                      {t("{count} done", { count: e.stats.tasks_done })}
                    </Badge>
                  )}
                  {e.stats.tasks_failed > 0 && (
                    <Badge variant="destructive" className="font-normal">
                      {t("{count} failed", { count: e.stats.tasks_failed })}
                    </Badge>
                  )}
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                  {SEVERITIES.map((level) => {
                    const count = e.stats.findings[level];
                    if (!count) return null;
                    return (
                      <span key={level} className="inline-flex items-center gap-1">
                        <StatusBadge domain="severity" value={level} dot />
                        <span className="text-muted-foreground text-xs tabular-nums">{count}</span>
                      </span>
                    );
                  })}
                  {SEVERITIES.every((level) => !e.stats.findings[level]) && (
                    <span className="text-muted-foreground text-xs">{t("No findings")}</span>
                  )}
                </div>
                <div className="flex items-center justify-between" onClick={(ev) => ev.stopPropagation()}>
                  <span className="text-muted-foreground text-xs">{fmtDate(e.created_at)}</span>
                  <Button asChild size="sm" variant="ghost">
                    <Link href="/function/tasks">
                      <ExternalLinkIcon /> {t("Open tasks")}
                    </Link>
                  </Button>
                </div>
              </CardContent>
            </Card>
          );
        })}
      </div>

      {engagements.length === 0 && (
        <div className="flex flex-col items-center gap-2 py-12 text-muted-foreground text-sm">
          <FolderOpenIcon className="size-8 opacity-50" />
          <p>{t("No engagements yet. Create one to group tasks and findings.")}</p>
        </div>
      )}

      {selectedEngagement && (
        <div className="grid gap-3">
          <div className="flex items-center gap-2">
            <FolderOpenIcon className="size-4 text-muted-foreground" />
            <h2 className="font-semibold text-lg tracking-tight">{selectedEngagement.name}</h2>
            <span className="text-muted-foreground text-sm">{t("timeline, review queue and handoff brief")}</span>
          </div>{" "}
          <EngagementDetail engagement={selectedEngagement} />
          <EngagementBounty engagement={selectedEngagement} onReload={reload} />
        </div>
      )}

      <Sheet open={open} onOpenChange={setOpen}>
        <SheetContent side="right" className="w-full data-[side=right]:sm:max-w-lg">
          <SheetHeader>
            <SheetTitle>{editing ? editing.name : t("New engagement")}</SheetTitle>
            <SheetDescription>{t("An engagement groups related tasks and their findings.")}</SheetDescription>
          </SheetHeader>
          <div className="flex min-h-0 flex-1 flex-col overflow-y-auto px-4">
            <div className="grid gap-4 py-4">
              <div className="grid gap-2">
                <Label htmlFor="e-name">{t("Name")}</Label>
                <Input
                  id="e-name"
                  placeholder="Acme Corp pentest"
                  value={form.name}
                  onChange={(ev) => setF({ name: ev.target.value })}
                />
              </div>
              <div className="grid gap-2">
                <Label htmlFor="e-desc">{t("Description")}</Label>
                <Textarea
                  id="e-desc"
                  placeholder={t("Scope, notes, contacts…")}
                  value={form.description}
                  onChange={(ev) => setF({ description: ev.target.value })}
                />
              </div>
              {!editing && (
                <div className="grid gap-2">
                  <Label htmlFor="e-h1">{t("HackerOne program handle (optional)")}</Label>
                  <div className="flex gap-2">
                    <Input
                      id="e-h1"
                      placeholder="program-handle"
                      value={h1Handle}
                      onChange={(ev) => {
                        setH1Handle(ev.target.value);
                        setH1Preview(null);
                      }}
                    />
                    <Button type="button" variant="outline" disabled={h1Busy || !h1Handle.trim()} onClick={() => void loadH1Preview()}>
                      {h1Busy ? t("Loading…") : t("Load scope")}
                    </Button>
                  </div>
                  {h1Preview && (
                    <p role="status" className="text-muted-foreground text-sm">
                      {h1Preview.inCount} in scope, {h1Preview.outCount} out of scope
                      {h1Preview.ids.length > 0 ? `: ${h1Preview.ids.join(", ")}` : ""}
                    </p>
                  )}
                </div>
              )}
            </div>
            <div className="pt-2 pb-6">
              <Button onClick={saveForm} disabled={saving}>
                {editing ? t("Save") : t("Create")}
              </Button>
            </div>
          </div>
        </SheetContent>
      </Sheet>

      <AlertDialog open={deleting !== null} onOpenChange={(o) => !o && setDeleting(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t('Delete engagement "{name}"?', { name: deleting?.name ?? "" })}</AlertDialogTitle>
            <AlertDialogDescription className="[overflow-wrap:anywhere]">
              {t(
                "Its {count} tasks will be detached and kept, but they will no longer belong to this engagement. This action cannot be undone.",
                { count: deleting?.stats.tasks_total ?? 0 },
              )}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t("Cancel")}</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              onClick={(ev) => {
                ev.preventDefault();
                void removeEngagement();
              }}
            >
              {t("Delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
