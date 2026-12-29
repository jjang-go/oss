import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  ArrowLeft,
  ArrowRightLeft,
  Download,
  Folder,
  Globe,
  HardDrive,
  RefreshCw,
  Trash2,
  Upload,
} from "lucide-react";
import {
  createApiClient,
  type JobInfo,
  type ListPage,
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
  const [migDryRun, setMigDryRun] = useState<boolean>(true);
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
        dryRun: migDryRun,
        force: false,
        concurrency: 4,
        partSizeMB: 8,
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
                      onClick={() => setSelectedObj(o)}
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
                  <option value="stream">stream</option>
                </select>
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
    </div>
  );
}
