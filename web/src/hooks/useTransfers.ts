import { useCallback, useState } from "react";
import type { OssApiClient } from "@/api/client";

export interface UploadTransfer {
  id: string;
  profile: string;
  key: string;
  loaded: number;
  total: number;
  status: "uploading" | "completed" | "failed";
  error?: string;
  startedAt: string;
}

export function useTransfers() {
  const [uploads, setUploads] = useState<UploadTransfer[]>([]);

  const enqueueUploads = useCallback(
    async (
      client: OssApiClient,
      profile: string,
      prefix: string,
      files: FileList | File[],
      callbacks?: {
        onDone?: (count: number) => void;
        onError?: (err: unknown) => void;
      },
    ) => {
      if (!client.uploadFile) return;
      const list = Array.from(files);
      if (list.length === 0) return;

      let completed = 0;
      for (const file of list) {
        const key = `${prefix}${file.name}`;
        const id = `up-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
        const entry: UploadTransfer = {
          id,
          profile,
          key,
          loaded: 0,
          total: file.size,
          status: "uploading",
          startedAt: new Date().toISOString(),
        };
        setUploads((prev) => [entry, ...prev]);

        try {
          await client.uploadFile(profile, key, file, (loaded, total) => {
            setUploads((prev) =>
              prev.map((u) => (u.id === id ? { ...u, loaded, total: total || u.total } : u)),
            );
          });
          setUploads((prev) =>
            prev.map((u) =>
              u.id === id ? { ...u, loaded: u.total, status: "completed" } : u,
            ),
          );
          completed++;
        } catch (err) {
          const message = err instanceof Error ? err.message : String(err);
          setUploads((prev) =>
            prev.map((u) => (u.id === id ? { ...u, status: "failed", error: message } : u)),
          );
          callbacks?.onError?.(err);
        }
      }
      if (completed > 0) {
        callbacks?.onDone?.(completed);
      }
    },
    [],
  );

  const clearCompleted = useCallback(() => {
    setUploads((prev) => prev.filter((u) => u.status === "uploading"));
  }, []);

  const activeUploadCount = uploads.filter((u) => u.status === "uploading").length;

  return { uploads, activeUploadCount, enqueueUploads, clearCompleted };
}
