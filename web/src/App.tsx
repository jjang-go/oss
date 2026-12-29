import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  ArrowLeft,
  ArrowRightLeft,
  Download,
  Folder,
  Globe,
  HardDrive,
  Layers,
  RefreshCw,
  Trash2,
  Upload,
} from "lucide-react";
import {
  createApiClient,
  type JobInfo,
  type ListPage,
  type MultipartUploadInfo,
  type ObjectInfo,
  type ProfileSummary,
} from "@/api/client";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { supportedLanguages, t } from "@/lib/i18n";

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  const units = ["KiB", "MiB", "GiB", "TiB"];
  let val = bytes / 1024;
  let i = 0;
  while (val >= 1024 && i < units.length - 1) {
    val /= 1024;
    i++;
  }
  return `${val.toFixed(1)} ${units[i]}`;
}

export function App() {
  const [lang, setLang] = useState<string>("en");
  const [token, setToken] = useState<string>(() => localStorage.getItem("oss_api_token") ?? "");
  const [activeToken, setActiveToken] = useState<string>(() => localStorage.getItem("oss_api_token") ?? "");
  const client = useMemo(() => createApiClient(activeToken), [activeToken]);

  const [profiles, setProfiles] = useState<ProfileSummary[]>([]);
  const [selectedProfile, setSelectedProfile] = useState<string>("");
  const [prefix, setPrefix] = useState<string>("");
  const [page, setPage] = useState<ListPage>({ objects: [], prefixes: [], isTruncated: false });
  const [selectedObj, setSelectedObj] = useState<ObjectInfo | null>(null);
  const [filter, setFilter] = useState<string>("");
  const [jobs, setJobs] = useState<JobInfo[]>([]);
  const [error, setError] = useState<string>("");
  const [deleteTarget, setDeleteTarget] = useState<string | null>(null);
  const [showMigrate, setShowMigrate] = useState<boolean>(false);
  const [migDst, setMigDst] = useState<string>("");
  const [migStrategy, setMigStrategy] = useState<string>("auto");
  const [migMetaMode, setMigMetaMode] = useState<"best-effort" | "strict" | "skip">("best-effort");
  const [migIncludePrefixes, setMigIncludePrefixes] = useState<string>("");
  const [migIncludeSuffixes, setMigIncludeSuffixes] = useState<string>("");
  const [migIncludeGlobs, setMigIncludeGlobs] = useState<string>("");
  const [migDryRun, setMigDryRun] = useState<boolean>(true);
  const [metaContentType, setMetaContentType] = useState<string>("");
  const [metaCacheControl, setMetaCacheControl] = useState<string>("");
  const [metaEncoding, setMetaEncoding] = useState<string>("");
  const [metaLanguage, setMetaLanguage] = useState<string>("");
  const [metaUserText, setMetaUserText] = useState<string>("");
  const [metaNotice, setMetaNotice] = useState<string>("");
  const [showMultiparts, setShowMultiparts] = useState<boolean>(false);
  const [multiparts, setMultiparts] = useState<MultipartUploadInfo[]>([]);
  const [multipartNotice, setMultipartNotice] = useState<string>("");
  const [dragging, setDragging] = useState<boolean>(false);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  const loadProfiles = useCallback(async () => {
    try {
      setError("");
      const list = await client.listProfiles();
      setProfiles(list);
      if (list.length > 0 && !selectedProfile) {
        const def = list.find((p) => p.isDefault) ?? list[0];
        setSelectedProfile(def.name);
        setMigDst(list[list.length - 1].name);
      }
      setJobs(await client.listJobs());
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [client, selectedProfile]);

  const loadObjects = useCallback(async () => {
    if (!selectedProfile) return;
    try {
      setError("");
      const res = await client.listObjects(selectedProfile, prefix);
      setPage(res);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, [client, selectedProfile, prefix]);

  useEffect(() => {
    void loadProfiles();
  }, [loadProfiles]);

  useEffect(() => {
    void loadObjects();
  }, [loadObjects]);

  useEffect(() => {
    const unsub = client.subscribeEvents((ev) => {
      setJobs((prev) => {
        const idx = prev.findIndex((j) => j.id === ev.job.id);
        if (idx >= 0) {
          const next = [...prev];
          next[idx] = ev.job;
          return next;
        }
        return [ev.job, ...prev];
      });
    });
    return unsub;
  }, [client]);

  const toggleLanguage = () => {
    const idx = supportedLanguages.indexOf(lang);
    setLang(supportedLanguages[(idx + 1) % supportedLanguages.length]);
  };

  const handleUploadFiles = async (files: FileList | null) => {
    if (!files || !selectedProfile || !client.uploadFile) return;
    try {
      setError("");
      for (const file of Array.from(files)) {
        const key = `${prefix}${file.name}`;
        await client.uploadFile(selectedProfile, key, file);
      }
      await loadObjects();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  };

  const handleConfirmDelete = async () => {
    if (!deleteTarget || !selectedProfile) return;
    try {
      await client.deleteObject(selectedProfile, deleteTarget);
      if (selectedObj?.key === deleteTarget) setSelectedObj(null);
      setDeleteTarget(null);
      await loadObjects();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  };

  const syncMetaForm = (info: ObjectInfo | null) => {
    setMetaContentType(info?.contentType ?? "");
    setMetaCacheControl(info?.cacheControl ?? "");
    setMetaEncoding(info?.contentEncoding ?? "");
    setMetaLanguage(info?.contentLanguage ?? "");
    const entries = Object.entries(info?.metadata ?? {})
      .filter(([k]) => k !== "oss-sha256" && !k.startsWith("oss-internal-"))
      .sort(([a], [b]) => a.localeCompare(b));
    setMetaUserText(entries.map(([k, v]) => `${k}=${v}`).join("\n"));
    setMetaNotice("");
  };

  const handleSelectObject = async (obj: ObjectInfo) => {
    setSelectedObj(obj);
    syncMetaForm(obj);
    if (!selectedProfile) return;
    try {
      const full = await client.statObject(selectedProfile, obj.key);
      setSelectedObj(full);
      syncMetaForm(full);
    } catch {
      // 목록 응답으로 기본 정보를 유지한다.
    }
  };

  const handleSaveMetadata = async () => {
    if (!selectedProfile || !selectedObj) return;
    try {
      setError("");
      setMetaNotice("");
      const metadata: Record<string, string> = {};
      for (const rawLine of metaUserText.split("\n")) {
        const line = rawLine.trim();
        if (!line) continue;
        const eq = line.indexOf("=");
        if (eq <= 0) continue;
        const k = line.slice(0, eq).trim();
        const v = line.slice(eq + 1);
        if (k) metadata[k] = v;
      }
      const updated = await client.updateMetadata(selectedProfile, selectedObj.key, {
        system: {
          contentType: metaContentType.trim(),
          cacheControl: metaCacheControl.trim(),
          contentEncoding: metaEncoding.trim(),
          contentLanguage: metaLanguage.trim(),
        },
        metadata,
        replaceMetadata: true,
      });
      setSelectedObj(updated);
      syncMetaForm(updated);
      setMetaNotice(t(lang, "meta.saved"));
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  };

  const loadMultiparts = async () => {
    if (!selectedProfile) return;
    try {
      setError("");
      setMultipartNotice("");
      const items = await client.listMultiparts(selectedProfile, prefix);
      setMultiparts(items);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  };

  const handleAbortMultipart = async (key: string, uploadId: string) => {
    if (!selectedProfile) return;
    try {
      setError("");
      await client.abortMultipart(selectedProfile, key, uploadId);
      await loadMultiparts();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  };

  const handleCleanMultiparts = async () => {
    if (!selectedProfile) return;
    try {
      setError("");
      const res = await client.cleanMultiparts(selectedProfile, prefix, 0);
      setMultipartNotice(t(lang, "multiparts.cleaned", { count: String(res.aborted) }));
      await loadMultiparts();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  };

  const splitCSV = (raw: string): string[] | undefined => {
    const items = raw
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
    return items.length > 0 ? items : undefined;
  };

  const handleStartMigration = async () => {
    if (!selectedProfile || !migDst) return;
    try {
      setError("");
      await client.startMigration({
        srcProfile: selectedProfile,
        srcPrefix: prefix,
        dstProfile: migDst,
        dstPrefix: prefix,
        strategy: migStrategy,
        metadataMode: migMetaMode,
        dryRun: migDryRun,
        force: false,
        concurrency: 4,
        partSizeMB: 8,
        includePrefixes: splitCSV(migIncludePrefixes),
        includeSuffixes: splitCSV(migIncludeSuffixes),
        include: splitCSV(migIncludeGlobs),
      });
      setShowMigrate(false);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  };

  const goUp = () => {
    const trimmed = prefix.replace(/\/$/, "");
    const idx = trimmed.lastIndexOf("/");
    setPrefix(idx >= 0 ? trimmed.slice(0, idx + 1) : "");
  };

  const q = filter.trim().toLowerCase();
  const visiblePrefixes = (page.prefixes ?? []).filter((p) => !q || p.toLowerCase().includes(q));
  const visibleObjects = (page.objects ?? []).filter((o) => !q || o.key.toLowerCase().includes(q));

  return (
    <div className="min-h-screen bg-slate-950 text-slate-100">
      <header className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-800 bg-slate-900/80 px-6 py-3">
        <div className="flex items-center gap-3">
          <HardDrive className="h-5 w-5 text-sky-400" />
          <h1 className="text-base font-semibold">{t(lang, "app.title")}</h1>
          <Badge>{t(lang, client.mode === "desktop" ? "app.mode.desktop" : "app.mode.web")}</Badge>
        </div>

        <div className="flex items-center gap-2">
          {client.mode === "web" && (
            <form
              className="flex items-center gap-2"
              onSubmit={(e) => {
                e.preventDefault();
                localStorage.setItem("oss_api_token", token);
                setActiveToken(token);
              }}
            >
              <Input
                className="h-8 w-44"
                type="password"
                placeholder={t(lang, "auth.token_placeholder")}
                value={token}
                onChange={(e) => setToken(e.target.value)}
              />
              <Button size="sm" variant="secondary" type="submit">
                {t(lang, "auth.connect")}
              </Button>
            </form>
          )}
          <Button size="sm" variant="outline" onClick={toggleLanguage}>
            <Globe className="h-4 w-4" />
            {lang.toUpperCase()}
          </Button>
        </div>
      </header>

      <main className="mx-auto grid max-w-7xl grid-cols-1 gap-4 p-6 lg:grid-cols-12">
        {/* 좌측 프로파일 목록 */}
        <Card className="lg:col-span-3">
          <CardHeader>
            <CardTitle>{t(lang, "profiles.title")}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-2">
            {profiles.length === 0 ? (
              <p className="text-xs text-slate-400">{t(lang, "profiles.empty")}</p>
            ) : (
              profiles.map((p) => (
                <button
                  key={p.name}
                  className={`w-full rounded-md border px-3 py-2 text-left text-sm transition ${
                    p.name === selectedProfile
                      ? "border-sky-500 bg-sky-500/10 text-sky-200"
                      : "border-slate-800 bg-slate-950/50 hover:bg-slate-800/70"
                  }`}
                  onClick={() => {
                    setSelectedProfile(p.name);
                    setPrefix("");
                    setSelectedObj(null);
                  }}
                >
                  <div className="flex items-center justify-between font-medium">
                    <span>{p.name}</span>
                    <Badge variant="secondary">{p.driver}</Badge>
                  </div>
                  <div className="mt-1 truncate text-xs text-slate-400">{p.bucket}</div>
                </button>
              ))
            )}
          </CardContent>
        </Card>

        {/* 중앙 탐색기 */}
        <Card
          className={`lg:col-span-6 ${dragging ? "ring-2 ring-sky-400" : ""}`}
          onDragOver={(e) => {
            e.preventDefault();
            setDragging(true);
          }}
          onDragLeave={() => setDragging(false)}
          onDrop={(e) => {
            e.preventDefault();
            setDragging(false);
            void handleUploadFiles(e.dataTransfer.files);
          }}
        >
          <CardHeader className="gap-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2 text-sm text-slate-300">
                <Button size="icon" variant="ghost" disabled={!prefix} onClick={goUp}>
                  <ArrowLeft className="h-4 w-4" />
                </Button>
                <span className="font-mono text-xs">/{prefix}</span>
              </div>
              <div className="flex items-center gap-2">
                {client.uploadFile && (
                  <>
                    <input
                      ref={fileInputRef}
                      type="file"
                      multiple
                      className="hidden"
                      onChange={(e) => void handleUploadFiles(e.target.files)}
                    />
                    <Button size="sm" onClick={() => fileInputRef.current?.click()}>
                      <Upload className="h-3.5 w-3.5" />
                      {t(lang, "toolbar.upload")}
                    </Button>
                  </>
                )}
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => {
                    setShowMultiparts(true);
                    void loadMultiparts();
                  }}
                >
                  <Layers className="h-3.5 w-3.5" />
                  {t(lang, "toolbar.multiparts")}
                </Button>
                <Button size="sm" variant="secondary" onClick={() => setShowMigrate(true)}>
                  <ArrowRightLeft className="h-3.5 w-3.5" />
                  {t(lang, "toolbar.migrate")}
                </Button>
                <Button size="icon" variant="outline" onClick={() => void loadObjects()}>
                  <RefreshCw className="h-3.5 w-3.5" />
                </Button>
              </div>
            </div>
            <Input
              placeholder={t(lang, "toolbar.filter")}
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
            />
          </CardHeader>
          <CardContent className="space-y-2">
            {error && (
              <div className="rounded-md border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">
                {error}
              </div>
            )}
            <div className="overflow-x-auto rounded-md border border-slate-800">
              <table className="w-full text-left text-xs">
                <thead className="border-b border-slate-800 bg-slate-900 text-slate-400">
                  <tr>
                    <th className="px-3 py-2">{t(lang, "table.name")}</th>
                    <th className="px-3 py-2">{t(lang, "table.size")}</th>
                    <th className="px-3 py-2 text-right">{t(lang, "table.actions")}</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-800/70">
                  {visiblePrefixes.map((p) => (
                    <tr
                      key={p}
                      className="cursor-pointer hover:bg-slate-800/60"
                      onClick={() => setPrefix(p)}
                    >
                      <td className="flex items-center gap-2 px-3 py-2 font-medium text-sky-300">
                        <Folder className="h-3.5 w-3.5" />
                        {p.slice(prefix.length)}
                      </td>
                      <td className="px-3 py-2 text-slate-500">-</td>
                      <td className="px-3 py-2" />
                    </tr>
                  ))}
                  {visibleObjects.map((o) => (
                    <tr
                      key={o.key}
                      className={`cursor-pointer hover:bg-slate-800/60 ${
                        selectedObj?.key === o.key ? "bg-sky-500/10" : ""
                      }`}
                      onClick={() => void handleSelectObject(o)}
                    >
                      <td className="px-3 py-2 font-mono">{o.key.slice(prefix.length)}</td>
                      <td className="px-3 py-2 text-slate-400">{formatBytes(o.size)}</td>
                      <td className="px-3 py-2 text-right">
                        <div className="inline-flex items-center gap-1">
                          {client.downloadUrl && (
                            <a
                              href={client.downloadUrl(selectedProfile, o.key)}
                              className="inline-flex h-7 w-7 items-center justify-center rounded hover:bg-slate-700"
                              onClick={(e) => e.stopPropagation()}
                            >
                              <Download className="h-3.5 w-3.5" />
                            </a>
                          )}
                          <button
                            className="inline-flex h-7 w-7 items-center justify-center rounded text-rose-400 hover:bg-rose-500/20"
                            onClick={(e) => {
                              e.stopPropagation();
                              setDeleteTarget(o.key);
                            }}
                          >
                            <Trash2 className="h-3.5 w-3.5" />
                          </button>
                        </div>
                      </td>
                    </tr>
                  ))}
                  {visiblePrefixes.length === 0 && visibleObjects.length === 0 && (
                    <tr>
                      <td colSpan={3} className="px-3 py-8 text-center text-slate-500">
                        {t(lang, "table.empty")}
                      </td>
                    </tr>
                  )}
                </tbody>
              </table>
            </div>
            {client.uploadFile && (
              <p className="text-center text-[11px] text-slate-500">{t(lang, "table.drop_hint")}</p>
            )}
          </CardContent>
        </Card>

        {/* 우측 상세 패널 & 작업 현황 */}
        <div className="space-y-4 lg:col-span-3">
          <Card>
            <CardHeader>
              <CardTitle>{t(lang, "detail.title")}</CardTitle>
            </CardHeader>
            <CardContent className="space-y-2 text-xs">
              {!selectedObj ? (
                <p className="text-slate-500">{t(lang, "detail.empty")}</p>
              ) : (
                <div className="space-y-3">
                  <dl className="space-y-1.5 font-mono">
                    <div>
                      <dt className="text-slate-500">Key</dt>
                      <dd className="break-all text-slate-200">{selectedObj.key}</dd>
                    </div>
                    <div>
                      <dt className="text-slate-500">Size</dt>
                      <dd>{formatBytes(selectedObj.size)}</dd>
                    </div>
                    {selectedObj.etag && (
                      <div>
                        <dt className="text-slate-500">ETag</dt>
                        <dd className="break-all">{selectedObj.etag}</dd>
                      </div>
                    )}
                    {selectedObj.checksums?.sha256 && (
                      <div>
                        <dt className="text-slate-500">SHA-256</dt>
                        <dd className="break-all">{selectedObj.checksums.sha256}</dd>
                      </div>
                    )}
                  </dl>

                  {/* 1계층: 시스템 메타데이터 */}
                  <div className="space-y-1.5 border-t border-slate-800 pt-2">
                    <p className="font-semibold text-slate-300">{t(lang, "meta.system")}</p>
                    <Input
                      className="h-7 text-xs"
                      placeholder={t(lang, "meta.content_type")}
                      value={metaContentType}
                      onChange={(e) => setMetaContentType(e.target.value)}
                    />
                    <Input
                      className="h-7 text-xs"
                      placeholder={t(lang, "meta.cache_control")}
                      value={metaCacheControl}
                      onChange={(e) => setMetaCacheControl(e.target.value)}
                    />
                    <Input
                      className="h-7 text-xs"
                      placeholder={t(lang, "meta.content_encoding")}
                      value={metaEncoding}
                      onChange={(e) => setMetaEncoding(e.target.value)}
                    />
                    <Input
                      className="h-7 text-xs"
                      placeholder={t(lang, "meta.content_language")}
                      value={metaLanguage}
                      onChange={(e) => setMetaLanguage(e.target.value)}
                    />
                  </div>

                  {/* 2계층: 읽기 전용 운영 메타데이터 */}
                  {(selectedObj.storageClass || selectedObj.versionId || selectedObj.encryption) && (
                    <div className="space-y-1 border-t border-slate-800 pt-2 font-mono">
                      <p className="font-sans font-semibold text-slate-300">{t(lang, "meta.operational")}</p>
                      {selectedObj.storageClass && <div>class: {selectedObj.storageClass}</div>}
                      {selectedObj.versionId && <div className="break-all">version: {selectedObj.versionId}</div>}
                      {selectedObj.encryption && <div>encryption: {selectedObj.encryption}</div>}
                    </div>
                  )}

                  {/* 3계층: 사용자 지정 메타데이터 */}
                  <div className="space-y-1.5 border-t border-slate-800 pt-2">
                    <p className="font-semibold text-slate-300">{t(lang, "meta.user")}</p>
                    <textarea
                      className="min-h-16 w-full rounded-md border border-slate-700 bg-slate-950 p-2 font-mono text-[11px] text-slate-200"
                      placeholder={t(lang, "meta.user_placeholder")}
                      value={metaUserText}
                      onChange={(e) => setMetaUserText(e.target.value)}
                    />
                    <div className="flex items-center justify-between gap-2">
                      {metaNotice ? (
                        <span className="text-[11px] text-emerald-400">{metaNotice}</span>
                      ) : (
                        <span />
                      )}
                      <Button size="sm" onClick={() => void handleSaveMetadata()}>
                        {t(lang, "meta.save")}
                      </Button>
                    </div>
                  </div>
                </div>
              )}
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle>{t(lang, "jobs.title")}</CardTitle>
            </CardHeader>
            <CardContent className="space-y-2 text-xs">
              {jobs.length === 0 ? (
                <p className="text-slate-500">{t(lang, "jobs.empty")}</p>
              ) : (
                jobs.map((j) => (
                  <div key={j.id} className="rounded-md border border-slate-800 bg-slate-950/60 p-2.5">
                    <div className="flex items-center justify-between">
                      <span className="font-mono text-[11px]">{j.strategy || j.type}</span>
                      <Badge
                        variant={
                          j.status === "completed"
                            ? "success"
                            : j.status === "failed"
                              ? "destructive"
                              : "default"
                        }
                      >
                        {j.status}
                      </Badge>
                    </div>
                    <div className="mt-1 text-[11px] text-slate-400">
                      {j.migrated} migrated · {j.skipped} skipped · {formatBytes(j.bytesSaved)} saved
                    </div>
                  </div>
                ))
              )}
            </CardContent>
          </Card>
        </div>
      </main>

      {/* 삭제 확인 모달 */}
      {deleteTarget && (
        <div className="fixed inset-0 flex items-center justify-center bg-black/60 p-4">
          <Card className="w-full max-w-md">
            <CardHeader>
              <CardTitle>{t(lang, "delete.confirm", { key: deleteTarget })}</CardTitle>
            </CardHeader>
            <CardContent className="flex justify-end gap-2">
              <Button variant="outline" onClick={() => setDeleteTarget(null)}>
                {t(lang, "common.cancel")}
              </Button>
              <Button variant="destructive" onClick={() => void handleConfirmDelete()}>
                {t(lang, "common.confirm")}
              </Button>
            </CardContent>
          </Card>
        </div>
      )}

      {/* 마이그레이션 모달 */}
      {showMigrate && (
        <div className="fixed inset-0 flex items-center justify-center bg-black/60 p-4">
          <Card className="w-full max-w-md">
            <CardHeader>
              <CardTitle>{t(lang, "migrate.title")}</CardTitle>
            </CardHeader>
            <CardContent className="space-y-3 text-xs">
              <div>
                <label className="mb-1 block text-slate-400">{t(lang, "migrate.src_profile")}</label>
                <Input value={`${selectedProfile}:${prefix}`} disabled />
              </div>
              <div>
                <label className="mb-1 block text-slate-400">{t(lang, "migrate.dst_profile")}</label>
                <select
                  className="h-9 w-full rounded-md border border-slate-700 bg-slate-950 px-3 text-sm"
                  value={migDst}
                  onChange={(e) => setMigDst(e.target.value)}
                >
                  {profiles.map((p) => (
                    <option key={p.name} value={p.name}>
                      {p.name} ({p.driver})
                    </option>
                  ))}
                </select>
              </div>
              <div>
                <label className="mb-1 block text-slate-400">{t(lang, "migrate.strategy")}</label>
                <select
                  className="h-9 w-full rounded-md border border-slate-700 bg-slate-950 px-3 text-sm"
                  value={migStrategy}
                  onChange={(e) => setMigStrategy(e.target.value)}
                >
                  <option value="auto">auto</option>
                  <option value="server-side">server-side</option>
                  <option value="url-pull">url-pull</option>
                  <option value="stream">stream</option>
                </select>
              </div>
              <div>
                <label className="mb-1 block text-slate-400">{t(lang, "migrate.metadata_mode")}</label>
                <select
                  className="h-9 w-full rounded-md border border-slate-700 bg-slate-950 px-3 text-sm"
                  value={migMetaMode}
                  onChange={(e) => setMigMetaMode(e.target.value as "best-effort" | "strict" | "skip")}
                >
                  <option value="best-effort">best-effort</option>
                  <option value="strict">strict</option>
                  <option value="skip">skip</option>
                </select>
              </div>
              <div>
                <label className="mb-1 block text-slate-400">{t(lang, "migrate.include_prefixes")}</label>
                <Input
                  placeholder="logs/, backup/"
                  value={migIncludePrefixes}
                  onChange={(e) => setMigIncludePrefixes(e.target.value)}
                />
              </div>
              <div>
                <label className="mb-1 block text-slate-400">{t(lang, "migrate.include_suffixes")}</label>
                <Input
                  placeholder=".parquet, .json"
                  value={migIncludeSuffixes}
                  onChange={(e) => setMigIncludeSuffixes(e.target.value)}
                />
              </div>
              <div>
                <label className="mb-1 block text-slate-400">{t(lang, "migrate.include_globs")}</label>
                <Input
                  placeholder="**/*.csv"
                  value={migIncludeGlobs}
                  onChange={(e) => setMigIncludeGlobs(e.target.value)}
                />
              </div>
              <label className="flex items-center gap-2 text-slate-300">
                <input
                  type="checkbox"
                  checked={migDryRun}
                  onChange={(e) => setMigDryRun(e.target.checked)}
                />
                {t(lang, "migrate.dry_run")}
              </label>
              <div className="flex justify-end gap-2 pt-2">
                <Button variant="outline" onClick={() => setShowMigrate(false)}>
                  {t(lang, "common.cancel")}
                </Button>
                <Button onClick={() => void handleStartMigration()}>
                  {t(lang, "migrate.start")}
                </Button>
              </div>
            </CardContent>
          </Card>
        </div>
      )}

      {/* 미완료 멀티파트 업로드 모달 */}
      {showMultiparts && (
        <div className="fixed inset-0 flex items-center justify-center bg-black/60 p-4">
          <Card className="w-full max-w-lg">
            <CardHeader>
              <CardTitle>{t(lang, "multiparts.title")}</CardTitle>
            </CardHeader>
            <CardContent className="space-y-3 text-xs">
              {multipartNotice && (
                <div className="rounded-md border border-emerald-500/40 bg-emerald-500/10 px-3 py-2 text-emerald-300">
                  {multipartNotice}
                </div>
              )}
              {multiparts.length === 0 ? (
                <p className="py-4 text-center text-slate-500">{t(lang, "multiparts.empty")}</p>
              ) : (
                <div className="max-h-64 space-y-2 overflow-y-auto">
                  {multiparts.map((u) => (
                    <div
                      key={`${u.key}:${u.uploadId}`}
                      className="flex items-center justify-between gap-2 rounded-md border border-slate-800 bg-slate-950/60 p-2"
                    >
                      <div className="min-w-0">
                        <div className="truncate font-mono text-slate-200">{u.key}</div>
                        <div className="truncate font-mono text-[10px] text-slate-500">{u.uploadId}</div>
                      </div>
                      <Button
                        size="sm"
                        variant="destructive"
                        onClick={() => void handleAbortMultipart(u.key, u.uploadId)}
                      >
                        {t(lang, "multiparts.abort")}
                      </Button>
                    </div>
                  ))}
                </div>
              )}
              <div className="flex justify-end gap-2 pt-2">
                <Button variant="outline" onClick={() => void loadMultiparts()}>
                  {t(lang, "toolbar.refresh")}
                </Button>
                {multiparts.length > 0 && (
                  <Button variant="destructive" onClick={() => void handleCleanMultiparts()}>
                    {t(lang, "multiparts.clean_all")}
                  </Button>
                )}
                <Button variant="secondary" onClick={() => setShowMultiparts(false)}>
                  {t(lang, "common.close")}
                </Button>
              </div>
            </CardContent>
          </Card>
        </div>
      )}
    </div>
  );
}
