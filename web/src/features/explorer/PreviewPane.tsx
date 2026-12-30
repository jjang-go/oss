import { useEffect, useState } from "react";
import { Check, Copy, Download, FileQuestion } from "lucide-react";
import type { ObjectInfo, OssApiClient } from "@/api/client";
import { Button } from "@/components/ui/button";
import { t } from "@/lib/i18n";

const MAX_PREVIEW_BYTES = 2 * 1024 * 1024;

const IMAGE_EXTS = new Set(["png", "jpg", "jpeg", "gif", "webp", "svg", "bmp", "ico"]);
const TEXT_EXTS = new Set([
  "txt", "md", "json", "yaml", "yml", "toml", "xml", "csv", "tsv", "log",
  "go", "ts", "tsx", "js", "jsx", "css", "html", "sql", "sh", "py", "rs",
  "java", "kt", "c", "h", "cpp", "ini", "conf", "env", "dockerfile", "makefile",
]);

function getExt(key: string): string {
  const base = key.split("/").pop() ?? "";
  const idx = base.lastIndexOf(".");
  if (idx < 0) return base.toLowerCase();
  return base.slice(idx + 1).toLowerCase();
}

function detectKind(obj: ObjectInfo): "image" | "json" | "text" | "binary" {
  const ct = (obj.contentType ?? "").toLowerCase();
  const ext = getExt(obj.key);
  if (ct.startsWith("image/") || IMAGE_EXTS.has(ext)) {
    return "image";
  }
  if (ct.includes("json") || ext === "json") {
    return "json";
  }
  if (
    ct.startsWith("text/") ||
    ct.includes("xml") ||
    ct.includes("javascript") ||
    ct.includes("yaml") ||
    TEXT_EXTS.has(ext)
  ) {
    return "text";
  }
  return "binary";
}

interface PreviewPaneProps {
  lang: string;
  client: OssApiClient;
  profile: string;
  object: ObjectInfo;
}

export function PreviewPane({ lang, client, profile, object }: PreviewPaneProps) {
  const kind = detectKind(object);
  const tooLarge = object.size > MAX_PREVIEW_BYTES;
  const [content, setContent] = useState<string>("");
  const [loading, setLoading] = useState<boolean>(false);
  const [error, setError] = useState<string>("");
  const [copied, setCopied] = useState<boolean>(false);

  const previewUrl = client.previewUrl?.(profile, object.key);
  const downloadUrl = client.downloadUrl?.(profile, object.key);

  useEffect(() => {
    let active = true;
    setError("");
    setContent("");

    if ((kind !== "text" && kind !== "json") || tooLarge || !client.fetchTextPreview) {
      return;
    }

    setLoading(true);
    client
      .fetchTextPreview(profile, object.key, MAX_PREVIEW_BYTES)
      .then((text) => {
        if (!active) return;
        if (kind === "json") {
          try {
            setContent(JSON.stringify(JSON.parse(text), null, 2));
          } catch {
            setContent(text);
          }
        } else {
          setContent(text);
        }
      })
      .catch((err) => {
        if (!active) return;
        setError(err instanceof Error ? err.message : String(err));
      })
      .finally(() => {
        if (active) setLoading(false);
      });

    return () => {
      active = false;
    };
  }, [client, profile, object.key, kind, tooLarge]);

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(content);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      // 클립보드 권한 미허용 환경에서는 무시한다.
    }
  };

  if (kind === "image" && previewUrl && !tooLarge) {
    return (
      <div className="flex flex-1 items-center justify-center overflow-auto p-4">
        <img
          src={previewUrl}
          alt={object.key}
          className="max-h-full max-w-full rounded-lg border border-[var(--border)] bg-[var(--surface-elevated)] object-contain"
        />
      </div>
    );
  }

  if ((kind === "text" || kind === "json") && !tooLarge && client.fetchTextPreview) {
    if (loading) {
      return (
        <div className="flex flex-1 items-center justify-center p-6 text-xs text-[var(--fg-subtle)]">
          {t(lang, "preview.loading")}
        </div>
      );
    }
    if (error) {
      return (
        <div className="flex flex-1 flex-col items-center justify-center gap-2 p-6 text-center text-xs text-[var(--danger)]">
          <span>{t(lang, "preview.error")}</span>
          <span className="font-mono text-[11px] opacity-80">{error}</span>
        </div>
      );
    }
    return (
      <div className="flex min-h-0 flex-1 flex-col">
        <div className="flex items-center justify-end border-b border-[var(--border)] px-3 py-1.5">
          <Button size="sm" variant="ghost" onClick={() => void handleCopy()}>
            {copied ? <Check className="h-3 w-3 text-[var(--success)]" /> : <Copy className="h-3 w-3" />}
            {t(lang, copied ? "inspector.copied" : "inspector.copy")}
          </Button>
        </div>
        <pre className="flex-1 overflow-auto bg-[var(--bg)] p-3 font-mono text-[11px] leading-relaxed text-[var(--fg)]">
          {content}
        </pre>
      </div>
    );
  }

  return (
    <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
      <div className="flex h-10 w-10 items-center justify-center rounded-full border border-[var(--border)] bg-[var(--surface-elevated)]">
        <FileQuestion className="h-5 w-5 text-[var(--fg-subtle)]" />
      </div>
      <div className="space-y-1">
        <p className="text-xs font-medium text-[var(--fg)]">{t(lang, "preview.unavailable_title")}</p>
        <p className="max-w-[240px] text-[11px] text-[var(--fg-subtle)]">
          {t(lang, "preview.unavailable_desc")}
        </p>
      </div>
      {downloadUrl && (
        <a href={downloadUrl}>
          <Button size="sm" variant="outline">
            <Download className="h-3.5 w-3.5" />
            {t(lang, "preview.download")}
          </Button>
        </a>
      )}
    </div>
  );
}
