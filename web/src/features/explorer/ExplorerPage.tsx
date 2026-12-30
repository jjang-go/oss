import { useMemo, useState } from "react";
import {
  ArrowDown,
  ArrowUp,
  ArrowUpDown,
  Download,
  Eye,
  File,
  FileCode2,
  FileImage,
  Folder,
  RefreshCw,
  Search,
  Trash2,
  Upload,
} from "lucide-react";
import type { ListPage, ObjectInfo, OssApiClient } from "@/api/client";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { BulkActionBar } from "@/features/explorer/BulkActionBar";
import { formatBytes, formatRelativeDate } from "@/lib/format";
import { t } from "@/lib/i18n";
import { cn } from "@/lib/utils";

type SortField = "name" | "size" | "modTime";
type SortDir = "asc" | "desc";

interface ExplorerPageProps {
  lang: string;
  client: OssApiClient;
  profile: string;
  prefix: string;
  page: ListPage;
  selectedObjKey: string | null;
  selectedKeys: Set<string>;
  onToggleSelectKey: (key: string) => void;
  onToggleSelectAll: (keys: string[]) => void;
  onClearSelection: () => void;
  onOpenBulkCopy: () => void;
  onOpenBulkDelete: () => void;
  onOpenPrefix: (prefix: string) => void;
  onSelectObject: (obj: ObjectInfo) => void;
  onDeleteObject: (key: string) => void;
  onRefresh: () => void;
  onDropFiles: (files: FileList) => void;
  error: string;
}

function fileIcon(key: string) {
  const lower = key.toLowerCase();
  if (/\.(png|jpg|jpeg|gif|webp|svg|bmp|ico)$/.test(lower)) {
    return <FileImage className="h-4 w-4 shrink-0 text-[var(--brand)]" />;
  }
  if (/\.(json|yaml|yml|toml|xml|go|ts|tsx|js|jsx|css|html|sql|sh|py|rs|md)$/.test(lower)) {
    return <FileCode2 className="h-4 w-4 shrink-0 text-[var(--success)]" />;
  }
  return <File className="h-4 w-4 shrink-0 text-[var(--fg-subtle)]" />;
}

export function ExplorerPage({
  lang,
  client,
  profile,
  prefix,
  page,
  selectedObjKey,
  selectedKeys,
  onToggleSelectKey,
  onToggleSelectAll,
  onClearSelection,
  onOpenBulkCopy,
  onOpenBulkDelete,
  onOpenPrefix,
  onSelectObject,
  onDeleteObject,
  onRefresh,
  onDropFiles,
  error,
}: ExplorerPageProps) {
  const [filter, setFilter] = useState("");
  const [sortField, setSortField] = useState<SortField>("name");
  const [sortDir, setSortDir] = useState<SortDir>("asc");
  const [dragging, setDragging] = useState(false);

  const toggleSort = (field: SortField) => {
    if (sortField === field) {
      setSortDir((d) => (d === "asc" ? "desc" : "asc"));
    } else {
      setSortField(field);
      setSortDir("asc");
    }
  };

  const sortIcon = (field: SortField) => {
    if (sortField !== field) return <ArrowUpDown className="h-3 w-3 opacity-40" />;
    return sortDir === "asc" ? <ArrowUp className="h-3 w-3" /> : <ArrowDown className="h-3 w-3" />;
  };

  const { visiblePrefixes, visibleObjects } = useMemo(() => {
    const q = filter.trim().toLowerCase();
    const prefixes = (page.prefixes ?? [])
      .filter((p) => !q || p.toLowerCase().includes(q))
      .sort((a, b) => (sortDir === "asc" ? a.localeCompare(b) : b.localeCompare(a)));

    const objects = (page.objects ?? [])
      .filter((o) => !q || o.key.toLowerCase().includes(q))
      .sort((a, b) => {
        let cmp = 0;
        if (sortField === "name") cmp = a.key.localeCompare(b.key);
        else if (sortField === "size") cmp = a.size - b.size;
        else cmp = new Date(a.modTime).getTime() - new Date(b.modTime).getTime();
        return sortDir === "asc" ? cmp : -cmp;
      });
    return { visiblePrefixes: prefixes, visibleObjects: objects };
  }, [page, filter, sortField, sortDir]);

  const allObjectKeys = visibleObjects.map((o) => o.key);
  const allChecked = allObjectKeys.length > 0 && allObjectKeys.every((k) => selectedKeys.has(k));

  return (
    <div
      className="relative flex min-h-0 flex-1 flex-col"
      onDragOver={(e) => {
        if (!client.uploadFile) return;
        e.preventDefault();
        setDragging(true);
      }}
      onDragLeave={(e) => {
        if (e.currentTarget === e.target) setDragging(false);
      }}
      onDrop={(e) => {
        if (!client.uploadFile) return;
        e.preventDefault();
        setDragging(false);
        if (e.dataTransfer.files.length > 0) {
          onDropFiles(e.dataTransfer.files);
        }
      }}
    >
      {/* 드래그 앤 드롭 오버레이 */}
      {dragging && (
        <div
          className="pointer-events-none absolute inset-3 z-30 flex flex-col items-center justify-center gap-2 rounded-xl border-2 border-dashed border-[var(--brand)]"
          style={{ backgroundColor: "var(--brand-soft)" }}
        >
          <Upload className="h-8 w-8 text-[var(--brand)]" />
          <p className="text-sm font-semibold text-[var(--fg)]">{t(lang, "table.drop_title")}</p>
          <p className="font-mono text-xs text-[var(--fg-muted)]">
            {t(lang, "table.drop_desc", { prefix })}
          </p>
        </div>
      )}

      {/* 툴바 */}
      <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-[var(--border)] bg-[var(--bg)] px-4 py-2.5">
        <div className="relative w-full max-w-xs">
          <Search className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-[var(--fg-subtle)]" />
          <Input
            className="pl-8"
            placeholder={t(lang, "toolbar.filter")}
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
          />
        </div>
        <div className="flex items-center gap-2">
          <span className="text-[11px] text-[var(--fg-subtle)]">
            {visiblePrefixes.length + visibleObjects.length}
          </span>
          <Button size="icon-sm" variant="outline" onClick={onRefresh} title={t(lang, "toolbar.refresh")}>
            <RefreshCw className="h-3.5 w-3.5" />
          </Button>
        </div>
      </div>

      {/* 일괄 선택 바 & 오류 알림 */}
      {(selectedKeys.size > 0 || error) && (
        <div className="shrink-0 space-y-2 px-4 pt-3">
          {error && (
            <div className="rounded-md border border-[var(--danger)]/40 bg-[var(--danger-soft)] px-3 py-2 text-xs text-[var(--danger)]">
              {error}
            </div>
          )}
          <BulkActionBar
            lang={lang}
            count={selectedKeys.size}
            onCopy={onOpenBulkCopy}
            onDelete={onOpenBulkDelete}
            onClear={onClearSelection}
          />
        </div>
      )}

      {/* 풀폭 테이블 */}
      <div className="min-h-0 flex-1 overflow-auto">
        <table className="w-full border-collapse text-left text-xs">
          <thead className="sticky top-0 z-10 border-b border-[var(--border)] bg-[var(--surface)] text-[11px] font-medium text-[var(--fg-muted)]">
            <tr>
              <th className="w-10 whitespace-nowrap px-4 py-2.5">
                <input
                  type="checkbox"
                  checked={allChecked}
                  onChange={() => onToggleSelectAll(allObjectKeys)}
                  className="h-3.5 w-3.5 rounded border-[var(--border-strong)] accent-[var(--brand)] cursor-pointer"
                  aria-label="Select all"
                />
              </th>
              <th className="whitespace-nowrap px-2 py-2.5">
                <button
                  type="button"
                  onClick={() => toggleSort("name")}
                  className="inline-flex items-center gap-1 hover:text-[var(--fg)] cursor-pointer"
                >
                  {t(lang, "table.name")}
                  {sortIcon("name")}
                </button>
              </th>
              <th className="w-28 whitespace-nowrap px-3 py-2.5 text-right">
                <button
                  type="button"
                  onClick={() => toggleSort("size")}
                  className="inline-flex items-center gap-1 hover:text-[var(--fg)] cursor-pointer"
                >
                  {t(lang, "table.size")}
                  {sortIcon("size")}
                </button>
              </th>
              <th className="hidden w-36 whitespace-nowrap px-3 py-2.5 text-right sm:table-cell">
                <button
                  type="button"
                  onClick={() => toggleSort("modTime")}
                  className="inline-flex items-center gap-1 hover:text-[var(--fg)] cursor-pointer"
                >
                  {t(lang, "table.modified")}
                  {sortIcon("modTime")}
                </button>
              </th>
              <th className="w-28 whitespace-nowrap px-4 py-2.5 text-right">{t(lang, "table.actions")}</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-[var(--border)]">
            {visiblePrefixes.map((p) => (
              <tr
                key={p}
                onClick={() => onOpenPrefix(p)}
                className="group cursor-pointer transition-colors hover:bg-[var(--surface-hover)]"
              >
                <td className="px-4 py-2.5" />
                <td className="px-2 py-2.5">
                  <div className="flex items-center gap-2.5 font-medium text-[var(--fg)]">
                    <Folder className="h-4 w-4 shrink-0 text-[var(--brand)]" />
                    <span className="truncate font-mono">{p.slice(prefix.length)}</span>
                  </div>
                </td>
                <td className="px-3 py-2.5 text-right text-[var(--fg-subtle)]">-</td>
                <td className="hidden px-3 py-2.5 text-right text-[var(--fg-subtle)] sm:table-cell">-</td>
                <td className="px-4 py-2.5" />
              </tr>
            ))}

            {visibleObjects.map((o) => {
              const selected = selectedObjKey === o.key;
              const checked = selectedKeys.has(o.key);
              const downloadUrl = client.downloadUrl?.(profile, o.key);
              return (
                <tr
                  key={o.key}
                  onClick={() => onSelectObject(o)}
                  className={cn(
                    "group cursor-pointer transition-colors",
                    selected
                      ? "bg-[var(--brand-soft)]"
                      : checked
                        ? "bg-[var(--surface-hover)]"
                        : "hover:bg-[var(--surface-hover)]/70",
                  )}
                >
                  <td
                    className="px-4 py-2.5"
                    onClick={(e) => {
                      e.stopPropagation();
                      onToggleSelectKey(o.key);
                    }}
                  >
                    <input
                      type="checkbox"
                      checked={checked}
                      onChange={() => {}}
                      className="h-3.5 w-3.5 rounded border-[var(--border-strong)] accent-[var(--brand)] cursor-pointer"
                      aria-label={o.key}
                    />
                  </td>
                  <td className="px-2 py-2.5">
                    <div className="flex items-center gap-2.5">
                      {fileIcon(o.key)}
                      <span className="truncate font-mono text-[var(--fg)]">
                        {o.key.slice(prefix.length)}
                      </span>
                    </div>
                  </td>
                  <td className="whitespace-nowrap px-3 py-2.5 text-right font-mono text-[11px] text-[var(--fg-muted)]">
                    {formatBytes(o.size)}
                  </td>
                  <td className="hidden whitespace-nowrap px-3 py-2.5 text-right text-[11px] text-[var(--fg-subtle)] sm:table-cell">
                    {formatRelativeDate(o.modTime)}
                  </td>
                  <td className="px-4 py-2.5 text-right" onClick={(e) => e.stopPropagation()}>
                    <div className="inline-flex items-center gap-0.5 opacity-0 transition-opacity group-hover:opacity-100">
                      <button
                        type="button"
                        onClick={() => onSelectObject(o)}
                        title={t(lang, "table.preview")}
                        className="flex h-7 w-7 items-center justify-center rounded-md text-[var(--fg-muted)] hover:bg-[var(--surface-elevated)] hover:text-[var(--fg)] cursor-pointer"
                      >
                        <Eye className="h-3.5 w-3.5" />
                      </button>
                      {downloadUrl && (
                        <a
                          href={downloadUrl}
                          title={t(lang, "table.download")}
                          className="flex h-7 w-7 items-center justify-center rounded-md text-[var(--fg-muted)] hover:bg-[var(--surface-elevated)] hover:text-[var(--fg)]"
                        >
                          <Download className="h-3.5 w-3.5" />
                        </a>
                      )}
                      <button
                        type="button"
                        onClick={() => onDeleteObject(o.key)}
                        title={t(lang, "table.delete")}
                        className="flex h-7 w-7 items-center justify-center rounded-md text-[var(--fg-muted)] hover:bg-[var(--danger-soft)] hover:text-[var(--danger)] cursor-pointer"
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                      </button>
                    </div>
                  </td>
                </tr>
              );
            })}

            {visiblePrefixes.length === 0 && visibleObjects.length === 0 && (
              <tr>
                <td colSpan={5} className="px-4 py-20 text-center">
                  <div className="mx-auto flex max-w-xs flex-col items-center gap-2">
                    <div className="flex h-10 w-10 items-center justify-center rounded-full border border-[var(--border)] bg-[var(--surface)]">
                      <Folder className="h-5 w-5 text-[var(--fg-subtle)]" />
                    </div>
                    <p className="text-xs font-medium text-[var(--fg)]">
                      {t(lang, "table.empty_title")}
                    </p>
                    <p className="text-[11px] text-[var(--fg-subtle)]">
                      {t(lang, "table.empty_desc")}
                    </p>
                  </div>
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>
    </div>
  );
}
