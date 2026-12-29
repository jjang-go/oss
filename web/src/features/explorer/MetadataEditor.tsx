import { useEffect, useState } from "react";
import { Plus, Trash2 } from "lucide-react";
import type { MetadataUpdateOptions, ObjectInfo } from "@/api/client";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { t } from "@/lib/i18n";

interface MetaRow {
  id: string;
  key: string;
  value: string;
}

interface MetadataEditorProps {
  lang: string;
  object: ObjectInfo;
  onSave: (opts: MetadataUpdateOptions) => Promise<void>;
}

function toRows(meta?: Record<string, string>): MetaRow[] {
  return Object.entries(meta ?? {})
    .filter(([k]) => k !== "oss-sha256" && !k.startsWith("oss-internal-"))
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, value], idx) => ({ id: `${idx}-${key}`, key, value }));
}

export function MetadataEditor({ lang, object, onSave }: MetadataEditorProps) {
  const [contentType, setContentType] = useState(object.contentType ?? "");
  const [cacheControl, setCacheControl] = useState(object.cacheControl ?? "");
  const [contentEncoding, setContentEncoding] = useState(object.contentEncoding ?? "");
  const [contentLanguage, setContentLanguage] = useState(object.contentLanguage ?? "");
  const [rows, setRows] = useState<MetaRow[]>(() => toRows(object.metadata));
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    setContentType(object.contentType ?? "");
    setCacheControl(object.cacheControl ?? "");
    setContentEncoding(object.contentEncoding ?? "");
    setContentLanguage(object.contentLanguage ?? "");
    setRows(toRows(object.metadata));
  }, [object]);

  const addRow = () => {
    setRows((prev) => [
      ...prev,
      { id: `new-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`, key: "", value: "" },
    ]);
  };

  const updateRow = (id: string, field: "key" | "value", val: string) => {
    setRows((prev) => prev.map((r) => (r.id === id ? { ...r, [field]: val } : r)));
  };

  const removeRow = (id: string) => {
    setRows((prev) => prev.filter((r) => r.id !== id));
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setSaving(true);
    try {
      const metadata: Record<string, string> = {};
      for (const r of rows) {
        const k = r.key.trim();
        if (k) metadata[k] = r.value;
      }
      await onSave({
        system: {
          contentType: contentType.trim(),
          cacheControl: cacheControl.trim(),
          contentEncoding: contentEncoding.trim(),
          contentLanguage: contentLanguage.trim(),
        },
        metadata,
        replaceMetadata: true,
      });
    } finally {
      setSaving(false);
    }
  };

  return (
    <form className="flex min-h-0 flex-1 flex-col" onSubmit={(e) => void handleSubmit(e)}>
      <div className="flex-1 space-y-5 overflow-y-auto p-4">
        {/* 1계층: 시스템 메타데이터 */}
        <section className="space-y-2.5">
          <h4 className="text-[11px] font-semibold uppercase tracking-wider text-[var(--fg-subtle)]">
            {t(lang, "meta.system")}
          </h4>
          <div className="space-y-2">
            <label className="block space-y-1">
              <span className="text-[11px] text-[var(--fg-muted)]">{t(lang, "meta.content_type")}</span>
              <Input value={contentType} onChange={(e) => setContentType(e.target.value)} />
            </label>
            <label className="block space-y-1">
              <span className="text-[11px] text-[var(--fg-muted)]">{t(lang, "meta.cache_control")}</span>
              <Input value={cacheControl} onChange={(e) => setCacheControl(e.target.value)} />
            </label>
            <div className="grid grid-cols-2 gap-2">
              <label className="block space-y-1">
                <span className="text-[11px] text-[var(--fg-muted)]">{t(lang, "meta.content_encoding")}</span>
                <Input value={contentEncoding} onChange={(e) => setContentEncoding(e.target.value)} />
              </label>
              <label className="block space-y-1">
                <span className="text-[11px] text-[var(--fg-muted)]">{t(lang, "meta.content_language")}</span>
                <Input value={contentLanguage} onChange={(e) => setContentLanguage(e.target.value)} />
              </label>
            </div>
          </div>
        </section>

        {/* 3계층: 사용자 메타데이터 키-값 행 에디터 */}
        <section className="space-y-2.5 border-t border-[var(--border)] pt-4">
          <div className="flex items-center justify-between">
            <h4 className="text-[11px] font-semibold uppercase tracking-wider text-[var(--fg-subtle)]">
              {t(lang, "meta.user")}
            </h4>
            <Button type="button" size="sm" variant="outline" onClick={addRow}>
              <Plus className="h-3 w-3" />
              {t(lang, "meta.add_row")}
            </Button>
          </div>

          {rows.length === 0 ? (
            <p className="rounded-md border border-dashed border-[var(--border)] px-3 py-4 text-center text-[11px] text-[var(--fg-subtle)]">
              {t(lang, "meta.empty_rows")}
            </p>
          ) : (
            <div className="space-y-2">
              {rows.map((row) => (
                <div key={row.id} className="flex items-center gap-1.5">
                  <Input
                    className="w-[42%] font-mono text-[11px]"
                    placeholder={t(lang, "meta.key_placeholder")}
                    value={row.key}
                    onChange={(e) => updateRow(row.id, "key", e.target.value)}
                  />
                  <Input
                    className="flex-1 font-mono text-[11px]"
                    placeholder={t(lang, "meta.value_placeholder")}
                    value={row.value}
                    onChange={(e) => updateRow(row.id, "value", e.target.value)}
                  />
                  <Button
                    type="button"
                    size="icon-sm"
                    variant="ghost"
                    className="text-[var(--fg-subtle)] hover:text-[var(--danger)]"
                    onClick={() => removeRow(row.id)}
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                  </Button>
                </div>
              ))}
            </div>
          )}
        </section>
      </div>

      <div className="flex justify-end border-t border-[var(--border)] px-4 py-3">
        <Button type="submit" disabled={saving}>
          {t(lang, "meta.save")}
        </Button>
      </div>
    </form>
  );
}
