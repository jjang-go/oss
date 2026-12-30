import { useEffect, useState } from "react";
import type { MigrateRequest, ProfileSummary } from "@/api/client";
import { Button } from "@/components/ui/button";
import { Dialog } from "@/components/ui/dialog";
import { Input, Select } from "@/components/ui/input";
import { splitCSV } from "@/lib/format";
import { t } from "@/lib/i18n";

interface MigrateModalProps {
  open: boolean;
  lang: string;
  profiles: ProfileSummary[];
  srcProfile: string;
  srcPrefix: string;
  onClose: () => void;
  onSubmit: (req: MigrateRequest) => Promise<void>;
}

export function MigrateModal({
  open,
  lang,
  profiles,
  srcProfile,
  srcPrefix,
  onClose,
  onSubmit,
}: MigrateModalProps) {
  const [dstProfile, setDstProfile] = useState("");
  const [strategy, setStrategy] = useState("auto");
  const [metadataMode, setMetadataMode] = useState<"best-effort" | "strict" | "skip">("best-effort");
  const [includePrefixes, setIncludePrefixes] = useState("");
  const [includeSuffixes, setIncludeSuffixes] = useState("");
  const [includeGlobs, setIncludeGlobs] = useState("");
  const [dryRun, setDryRun] = useState(true);
  const [submitting, setSubmitting] = useState(false);

  useEffect(() => {
    if (!open) return;
    const alt = profiles.find((p) => p.name !== srcProfile) ?? profiles[0];
    if (alt) setDstProfile(alt.name);
  }, [open, profiles, srcProfile]);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!srcProfile || !dstProfile) return;
    setSubmitting(true);
    try {
      await onSubmit({
        srcProfile,
        srcPrefix,
        dstProfile,
        dstPrefix: srcPrefix,
        strategy,
        metadataMode,
        dryRun,
        force: false,
        concurrency: 4,
        partSizeMB: 8,
        includePrefixes: splitCSV(includePrefixes),
        includeSuffixes: splitCSV(includeSuffixes),
        include: splitCSV(includeGlobs),
      });
      onClose();
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t(lang, "migrate.title")}
      description={t(lang, "migrate.description")}
      className="max-w-lg"
    >
      <form className="space-y-3" onSubmit={(e) => void handleSubmit(e)}>
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <label className="block space-y-1">
            <span className="text-[11px] font-medium text-[var(--fg-muted)]">
              {t(lang, "migrate.src_profile")}
            </span>
            <Input value={`${srcProfile}:/${srcPrefix}`} disabled className="font-mono" />
          </label>
          <label className="block space-y-1">
            <span className="text-[11px] font-medium text-[var(--fg-muted)]">
              {t(lang, "migrate.dst_profile")}
            </span>
            <Select value={dstProfile} onChange={(e) => setDstProfile(e.target.value)}>
              {profiles.map((p) => (
                <option key={p.name} value={p.name}>
                  {p.name} ({p.driver})
                </option>
              ))}
            </Select>
          </label>
        </div>

        <div className="grid grid-cols-2 gap-3">
          <label className="block space-y-1">
            <span className="text-[11px] font-medium text-[var(--fg-muted)]">
              {t(lang, "migrate.strategy")}
            </span>
            <Select value={strategy} onChange={(e) => setStrategy(e.target.value)}>
              <option value="auto">auto</option>
              <option value="server-side">server-side</option>
              <option value="url-pull">url-pull</option>
              <option value="managed">managed</option>
              <option value="stream">stream</option>
            </Select>
          </label>
          <label className="block space-y-1">
            <span className="text-[11px] font-medium text-[var(--fg-muted)]">
              {t(lang, "migrate.metadata_mode")}
            </span>
            <Select
              value={metadataMode}
              onChange={(e) => setMetadataMode(e.target.value as "best-effort" | "strict" | "skip")}
            >
              <option value="best-effort">best-effort</option>
              <option value="strict">strict</option>
              <option value="skip">skip</option>
            </Select>
          </label>
        </div>

        <label className="block space-y-1">
          <span className="text-[11px] font-medium text-[var(--fg-muted)]">
            {t(lang, "migrate.include_prefixes")}
          </span>
          <Input
            placeholder="logs/, backup/"
            value={includePrefixes}
            onChange={(e) => setIncludePrefixes(e.target.value)}
          />
        </label>
        <label className="block space-y-1">
          <span className="text-[11px] font-medium text-[var(--fg-muted)]">
            {t(lang, "migrate.include_suffixes")}
          </span>
          <Input
            placeholder=".parquet, .json"
            value={includeSuffixes}
            onChange={(e) => setIncludeSuffixes(e.target.value)}
          />
        </label>
        <label className="block space-y-1">
          <span className="text-[11px] font-medium text-[var(--fg-muted)]">
            {t(lang, "migrate.include_globs")}
          </span>
          <Input
            placeholder="**/*.csv"
            value={includeGlobs}
            onChange={(e) => setIncludeGlobs(e.target.value)}
          />
        </label>

        <label className="flex items-center gap-2 pt-1 text-xs text-[var(--fg-muted)] cursor-pointer">
          <input
            type="checkbox"
            checked={dryRun}
            onChange={(e) => setDryRun(e.target.checked)}
            className="h-3.5 w-3.5 rounded border-[var(--border-strong)] accent-[var(--brand)]"
          />
          {t(lang, "migrate.dry_run")}
        </label>

        <div className="flex justify-end gap-2 pt-2">
          <Button type="button" variant="outline" onClick={onClose}>
            {t(lang, "common.cancel")}
          </Button>
          <Button type="submit" disabled={submitting}>
            {t(lang, "migrate.start")}
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
