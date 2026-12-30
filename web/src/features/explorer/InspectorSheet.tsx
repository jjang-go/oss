import { useState } from "react";
import { Check, Copy, Download, Eye, FileText, Tag, Trash2 } from "lucide-react";
import type { MetadataUpdateOptions, ObjectInfo, OssApiClient } from "@/api/client";
import { Button } from "@/components/ui/button";
import { Sheet } from "@/components/ui/sheet";
import { Tabs } from "@/components/ui/tabs";
import { MetadataEditor } from "@/features/explorer/MetadataEditor";
import { PreviewPane } from "@/features/explorer/PreviewPane";
import { formatBytes, formatDateTime } from "@/lib/format";
import { t } from "@/lib/i18n";

interface InspectorSheetProps {
  lang: string;
  client: OssApiClient;
  profile: string;
  object: ObjectInfo | null;
  onClose: () => void;
  onSaveMetadata: (opts: MetadataUpdateOptions) => Promise<void>;
  onDelete: (key: string) => void;
}

function CopyableRow({ label, value }: { label: string; value: string }) {
  const [copied, setCopied] = useState(false);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(value);
      setCopied(true);
      setTimeout(() => setCopied(false), 1200);
    } catch {
      // 클립보드 권한 미허용 시 무시한다.
    }
  };
  return (
    <div className="group flex items-start justify-between gap-2 py-1.5">
      <div className="min-w-0 flex-1">
        <dt className="text-[10px] font-medium uppercase tracking-wider text-[var(--fg-subtle)]">
          {label}
        </dt>
        <dd className="mt-0.5 break-all font-mono text-[11px] text-[var(--fg)]">{value}</dd>
      </div>
      <button
        type="button"
        onClick={() => void copy()}
        className="mt-3 shrink-0 rounded p-1 text-[var(--fg-subtle)] opacity-0 transition-opacity hover:bg-[var(--surface-hover)] hover:text-[var(--fg)] group-hover:opacity-100 cursor-pointer"
        aria-label="Copy"
      >
        {copied ? <Check className="h-3 w-3 text-[var(--success)]" /> : <Copy className="h-3 w-3" />}
      </button>
    </div>
  );
}

export function InspectorSheet({
  lang,
  client,
  profile,
  object,
  onClose,
  onSaveMetadata,
  onDelete,
}: InspectorSheetProps) {
  const [tab, setTab] = useState("preview");
  const downloadUrl = object ? client.downloadUrl?.(profile, object.key) : undefined;
  const filename = object ? object.key.split("/").pop() || object.key : "";

  return (
    <Sheet
      open={Boolean(object)}
      onClose={onClose}
      title={filename}
      subtitle={object ? `${formatBytes(object.size)} · ${formatDateTime(object.modTime)}` : undefined}
      headerExtra={
        object && (
          <>
            {downloadUrl && (
              <a href={downloadUrl} title={t(lang, "table.download")}>
                <Button size="icon-sm" variant="ghost">
                  <Download className="h-3.5 w-3.5" />
                </Button>
              </a>
            )}
            <Button
              size="icon-sm"
              variant="ghost"
              className="text-[var(--fg-subtle)] hover:text-[var(--danger)]"
              title={t(lang, "table.delete")}
              onClick={() => onDelete(object.key)}
            >
              <Trash2 className="h-3.5 w-3.5" />
            </Button>
          </>
        )
      }
    >
      {object && (
        <>
          <Tabs
            value={tab}
            onChange={setTab}
            items={[
              { id: "preview", label: t(lang, "inspector.tab_preview"), icon: <Eye className="h-3.5 w-3.5" /> },
              { id: "details", label: t(lang, "inspector.tab_details"), icon: <FileText className="h-3.5 w-3.5" /> },
              { id: "metadata", label: t(lang, "inspector.tab_metadata"), icon: <Tag className="h-3.5 w-3.5" /> },
            ]}
          />

          {tab === "preview" && (
            <PreviewPane lang={lang} client={client} profile={profile} object={object} />
          )}

          {tab === "details" && (
            <div className="flex-1 space-y-4 overflow-y-auto p-4">
              <dl className="divide-y divide-[var(--border)]">
                <CopyableRow label={t(lang, "inspector.key")} value={object.key} />
                <CopyableRow label={t(lang, "inspector.size")} value={`${formatBytes(object.size)} (${object.size} B)`} />
                <CopyableRow label={t(lang, "inspector.modified")} value={formatDateTime(object.modTime)} />
                {object.contentType && (
                  <CopyableRow label={t(lang, "inspector.content_type")} value={object.contentType} />
                )}
                {object.etag && <CopyableRow label={t(lang, "inspector.etag")} value={object.etag} />}
                {object.multipartPartCount && object.multipartPartCount > 1 && (
                  <CopyableRow label={t(lang, "inspector.parts")} value={String(object.multipartPartCount)} />
                )}
              </dl>

              {(object.checksums?.md5 || object.checksums?.sha256 || object.checksums?.crc32c) && (
                <section className="space-y-1 border-t border-[var(--border)] pt-3">
                  <h4 className="text-[11px] font-semibold uppercase tracking-wider text-[var(--fg-subtle)]">
                    {t(lang, "inspector.checksums")}
                  </h4>
                  <dl className="divide-y divide-[var(--border)]">
                    {object.checksums?.md5 && (
                      <CopyableRow label={t(lang, "inspector.md5")} value={object.checksums.md5} />
                    )}
                    {object.checksums?.sha256 && (
                      <CopyableRow label={t(lang, "inspector.sha256")} value={object.checksums.sha256} />
                    )}
                    {object.checksums?.crc32c && (
                      <CopyableRow label={t(lang, "inspector.crc32c")} value={object.checksums.crc32c} />
                    )}
                  </dl>
                </section>
              )}

              {(object.storageClass || object.versionId || object.encryption) && (
                <section className="space-y-1 border-t border-[var(--border)] pt-3">
                  <h4 className="text-[11px] font-semibold uppercase tracking-wider text-[var(--fg-subtle)]">
                    {t(lang, "inspector.operational")}
                  </h4>
                  <dl className="divide-y divide-[var(--border)]">
                    {object.storageClass && (
                      <CopyableRow label={t(lang, "inspector.storage_class")} value={object.storageClass} />
                    )}
                    {object.versionId && (
                      <CopyableRow label={t(lang, "inspector.version_id")} value={object.versionId} />
                    )}
                    {object.encryption && (
                      <CopyableRow label={t(lang, "inspector.encryption")} value={object.encryption} />
                    )}
                  </dl>
                </section>
              )}
            </div>
          )}

          {tab === "metadata" && (
            <MetadataEditor lang={lang} object={object} onSave={onSaveMetadata} />
          )}
        </>
      )}
    </Sheet>
  );
}
