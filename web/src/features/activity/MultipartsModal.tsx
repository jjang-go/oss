import { useCallback, useEffect, useState } from "react";
import { RefreshCw } from "lucide-react";
import type { MultipartUploadInfo, OssApiClient } from "@/api/client";
import { Button } from "@/components/ui/button";
import { Dialog } from "@/components/ui/dialog";
import { formatRelativeDate } from "@/lib/format";
import { t } from "@/lib/i18n";

interface MultipartsModalProps {
  open: boolean;
  lang: string;
  client: OssApiClient;
  profile: string;
  prefix: string;
  onClose: () => void;
  onNotify: (msg: string, variant?: "info" | "success" | "error") => void;
}

export function MultipartsModal({
  open,
  lang,
  client,
  profile,
  prefix,
  onClose,
  onNotify,
}: MultipartsModalProps) {
  const [items, setItems] = useState<MultipartUploadInfo[]>([]);
  const [loading, setLoading] = useState(false);

  const load = useCallback(async () => {
    if (!profile) return;
    setLoading(true);
    try {
      setItems(await client.listMultiparts(profile, prefix));
    } catch (e) {
      onNotify(e instanceof Error ? e.message : String(e), "error");
    } finally {
      setLoading(false);
    }
  }, [client, profile, prefix, onNotify]);

  useEffect(() => {
    if (open) void load();
  }, [open, load]);

  const handleAbort = async (key: string, uploadId: string) => {
    try {
      await client.abortMultipart(profile, key, uploadId);
      await load();
    } catch (e) {
      onNotify(e instanceof Error ? e.message : String(e), "error");
    }
  };

  const handleCleanAll = async () => {
    try {
      const res = await client.cleanMultiparts(profile, prefix, 0);
      onNotify(t(lang, "multiparts.cleaned", { count: res.aborted }), "success");
      await load();
    } catch (e) {
      onNotify(e instanceof Error ? e.message : String(e), "error");
    }
  };

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t(lang, "multiparts.title")}
      description={t(lang, "multiparts.description")}
      className="max-w-lg"
    >
      <div className="space-y-4">
        {loading ? (
          <p className="py-8 text-center text-xs text-[var(--fg-subtle)]">...</p>
        ) : items.length === 0 ? (
          <p className="rounded-md border border-dashed border-[var(--border)] py-8 text-center text-xs text-[var(--fg-subtle)]">
            {t(lang, "multiparts.empty")}
          </p>
        ) : (
          <div className="max-h-72 space-y-2 overflow-y-auto">
            {items.map((u) => (
              <div
                key={`${u.key}:${u.uploadId}`}
                className="flex items-center justify-between gap-3 rounded-lg border border-[var(--border)] bg-[var(--surface)] px-3 py-2"
              >
                <div className="min-w-0">
                  <div className="truncate font-mono text-xs text-[var(--fg)]">{u.key}</div>
                  <div className="truncate font-mono text-[10px] text-[var(--fg-subtle)]">
                    {u.uploadId}
                    {u.initiated ? ` · ${formatRelativeDate(u.initiated)}` : ""}
                  </div>
                </div>
                <Button
                  size="sm"
                  variant="destructive"
                  onClick={() => void handleAbort(u.key, u.uploadId)}
                >
                  {t(lang, "multiparts.abort")}
                </Button>
              </div>
            ))}
          </div>
        )}

        <div className="flex items-center justify-end gap-2">
          <Button variant="outline" size="sm" onClick={() => void load()}>
            <RefreshCw className="h-3.5 w-3.5" />
            {t(lang, "toolbar.refresh")}
          </Button>
          {items.length > 0 && (
            <Button variant="destructive" size="sm" onClick={() => void handleCleanAll()}>
              {t(lang, "multiparts.clean_all")}
            </Button>
          )}
          <Button variant="secondary" size="sm" onClick={onClose}>
            {t(lang, "common.close")}
          </Button>
        </div>
      </div>
    </Dialog>
  );
}
