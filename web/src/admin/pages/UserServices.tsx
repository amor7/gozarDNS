import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { RotateCcw, Search } from "lucide-react";
import { api } from "@shared/api";
import { useI18n } from "@shared/i18n";
import { num } from "@shared/format";
import { Badge, Button, Card, Input, PageLoader, ServiceDot, Switch, cn } from "@shared/ui";
import { useToast } from "@shared/overlay";
import type { Catalog, Plan, User } from "../types";

type Row = { key: string; name: string; sub?: string; color?: string; dot: string; heavy: boolean; find: string };

/** Services for this customer alone, on top of what their plan carries. Only
 *  the differences are kept, so the rest keeps following the plan. */
export function UserServices({ u, onSaved }: { u: User; onSaved: () => void }) {
  const { t, lang } = useI18n();
  const toast = useToast();
  const cat = useQuery({ queryKey: ["catalog"], queryFn: () => api<Catalog>("/catalog") });
  const plans = useQuery({ queryKey: ["plans"], queryFn: () => api<Plan[]>("/plans") });
  const [own, setOwn] = useState<Record<string, boolean>>(u.services);
  const [filter, setFilter] = useState("");
  const [busy, setBusy] = useState(false);
  const base = useMemo(() => new Set(plans.data?.find((p) => p.id === u.plan_id)?.groups), [plans.data, u.plan_id]);

  const sections = useMemo(() => {
    if (!cat.data) return [];
    const out = cat.data.categories.map((c) => ({
      id: c.id,
      name: c.name[lang],
      rows: cat.data!.services.filter((s) => s.category === c.id).flatMap((s) => s.groups.map((g): Row => ({
        key: `${s.id}/${g.id}`, name: s.name[lang], sub: s.groups.length > 1 ? g.name[lang] : undefined, color: s.color, dot: s.name.en,
        heavy: g.heavy, find: [s.name.en, s.name.fa, ...g.domains].join(" ").toLowerCase(),
      }))),
    }));
    const custom = t("plans.f.custom");
    out.push({ id: "custom", name: "", rows: [{ key: cat.data.custom_key, name: custom, dot: "+", heavy: false, find: custom.toLowerCase() }] });
    return out;
  }, [cat.data, lang, t]);

  if (!cat.data || !plans.data) return <PageLoader />;

  const isOn = (k: string) => own[k] ?? base.has(k);
  const differs = (k: string) => k in own && own[k] !== base.has(k);
  const set = (keys: string[], on: boolean) => {
    const next = { ...own };
    for (const k of keys) {
      if (base.has(k) === on) delete next[k];
      else next[k] = on;
    }
    setOwn(next);
  };
  const keys = sections.flatMap((s) => s.rows.map((r) => r.key));
  const count = keys.filter(differs).length;
  const dirty = keys.some((k) => own[k] !== u.services[k]);
  const q = filter.trim().toLowerCase();
  const shown = sections.map((s) => ({ ...s, rows: s.rows.filter((r) => !q || r.find.includes(q)) })).filter((s) => s.rows.length);

  const save = async () => {
    setBusy(true);
    try {
      await api(`/users/${u.id}`, { method: "PATCH", body: { services: own } });
      toast.success(t("ui.saved"));
      onSaved();
    } catch (e) {
      toast.error(e);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="space-y-4">
      <Card className="p-4 space-y-3">
        <div>
          <div className="text-sm font-bold">{t("user.svc.title")}</div>
          <div className="text-xs text-muted mt-1 leading-relaxed">{t(u.plan_id ? "user.svc.sub" : "user.svc.noplan")}</div>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button size="sm" variant="soft" onClick={() => set(keys, true)}>{t("user.svc.all")}</Button>
          <Button size="sm" variant="secondary" icon={<RotateCcw className="size-4" />} disabled={count === 0} onClick={() => setOwn({})}>{t("user.svc.reset")}</Button>
          {count > 0 && <Badge tone="primary">{t("user.svc.count", { n: num(count, lang) })}</Badge>}
        </div>
        <div className="relative">
          <Search className="size-4 absolute top-1/2 -translate-y-1/2 start-3.5 text-faint" />
          <Input value={filter} onChange={(e) => setFilter(e.target.value)} placeholder={t("ui.search")} className="ps-10 h-10" />
        </div>
      </Card>

      {shown.map((s) => (
        <div key={s.id}>
          {s.name && <div className="text-xs font-bold text-muted mb-2 px-1">{s.name}</div>}
          <Card className="divide-y divide-line overflow-hidden">
            {s.rows.map((r) => (
              <div key={r.key} className={cn("flex items-center gap-3 px-4 py-2.5", differs(r.key) && "border-s-[3px] border-s-primary")}>
                <ServiceDot name={r.dot} color={r.color} size={30} />
                <div className="flex-1 min-w-0">
                  <div className="text-sm font-semibold truncate">{r.name}</div>
                  <div className="text-xs text-muted flex flex-wrap items-center gap-x-1.5">
                    {r.sub && <span>{r.sub}</span>}
                    {r.heavy && <span className="text-warning font-semibold">{t("plans.f.heavy")}</span>}
                    {differs(r.key) && <span className="text-primary font-semibold">{t(isOn(r.key) ? "user.svc.on" : "user.svc.off")}</span>}
                  </div>
                </div>
                <Switch checked={isOn(r.key)} onChange={(v) => set([r.key], v)} name={[r.name, r.sub].filter(Boolean).join(" · ")} />
              </div>
            ))}
          </Card>
        </div>
      ))}

      {dirty && (
        <div className="sticky bottom-4 z-10 card shadow-pop p-3 flex items-center gap-2 animate-in">
          <span className="text-sm font-semibold flex-1 ps-1">{t("user.svc.dirty")}</span>
          <Button variant="secondary" onClick={() => setOwn(u.services)}>{t("ui.cancel")}</Button>
          <Button onClick={save} loading={busy}>{t("ui.save")}</Button>
        </div>
      )}
    </div>
  );
}
