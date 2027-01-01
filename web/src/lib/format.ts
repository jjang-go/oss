export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return "0 B";
  if (bytes < 1024) return `${bytes} B`;
  const units = ["KiB", "MiB", "GiB", "TiB", "PiB"];
  let val = bytes / 1024;
  let i = 0;
  while (val >= 1024 && i < units.length - 1) {
    val /= 1024;
    i++;
  }
  return `${val.toFixed(1)} ${units[i]}`;
}

export function formatRelativeDate(iso: string): string {
  if (!iso) return "-";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "-";
  const diffSec = Math.floor((Date.now() - d.getTime()) / 1000);
  if (diffSec < 60) return "just now";
  if (diffSec < 3600) return `${Math.floor(diffSec / 60)}m ago`;
  if (diffSec < 86400) return `${Math.floor(diffSec / 3600)}h ago`;
  if (diffSec < 86400 * 30) return `${Math.floor(diffSec / 86400)}d ago`;
  return d.toISOString().slice(0, 10);
}

export function formatDateTime(iso: string): string {
  if (!iso) return "-";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "-";
  return d.toLocaleString();
}

export function getDriverLabel(driver: string): string {
  switch (driver) {
    case "s3":
      return "AWS S3";
    case "s3-compat":
      return "S3 Compat";
    case "azblob":
      return "Azure Blob";
    case "gcs":
      return "Google GCS";
    case "oci":
      return "Oracle OCI";
    case "ibmcos":
      return "IBM COS";
    case "memory":
      return "Memory";
    default:
      return driver.toUpperCase();
  }
}

export function getDriverBadgeVariant(driver: string): "default" | "success" | "warning" | "destructive" | "secondary" {
  switch (driver) {
    case "s3":
      return "warning";
    case "azblob":
      return "default";
    case "gcs":
      return "success";
    case "oci":
      return "destructive";
    case "ibmcos":
      return "default";
    default:
      return "secondary";
  }
}

export function splitCSV(raw: string): string[] | undefined {
  const items = raw
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean);
  return items.length > 0 ? items : undefined;
}
