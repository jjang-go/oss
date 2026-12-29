import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  createApiClient,
  UnauthorizedError,
  type JobInfo,
  type ListPage,
  type MetadataUpdateOptions,
  type MigrateRequest,
  type ObjectInfo,
  type ProfileSummary,
} from "@/api/client";
import { Sidebar, type ViewName } from "@/components/layout/Sidebar";
import { TokenModal } from "@/components/layout/TokenModal";
import { TopBar } from "@/components/layout/TopBar";
import { Button } from "@/components/ui/button";
import { Dialog } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { ToastStack, type ToastItem } from "@/components/ui/toast";
import { ActivityContent, ActivityDrawer } from "@/features/activity/ActivityDrawer";
import { MigrateModal } from "@/features/activity/MigrateModal";
import { MultipartsModal } from "@/features/activity/MultipartsModal";
import { ExplorerPage } from "@/features/explorer/ExplorerPage";
import { InspectorSheet } from "@/features/explorer/InspectorSheet";
import { OverviewPage } from "@/features/overview/OverviewPage";
import { useTheme } from "@/hooks/useTheme";
import { useTransfers } from "@/hooks/useTransfers";
import { supportedLanguages, t } from "@/lib/i18n";

export function App() {
  const { theme, toggleTheme } = useTheme();
  const { uploads, activeUploadCount, enqueueUploads, clearCompleted } = useTransfers();

  const [lang, setLang] = useState<string>("en");
  const [token, setToken] = useState<string>(() => localStorage.getItem("oss_api_token") ?? "");
  const [connected, setConnected] = useState<boolean>(true);
  const [showTokenModal, setShowTokenModal] = useState<boolean>(false);
  const [sidebarCollapsed, setSidebarCollapsed] = useState<boolean>(false);
  const [activeView, setActiveView] = useState<ViewName>("overview");

  const client = useMemo(() => createApiClient(token), [token]);

  const [profiles, setProfiles] = useState<ProfileSummary[]>([]);
  const [selectedProfile, setSelectedProfile] = useState<string>("");
  const [prefix, setPrefix] = useState<string>("");
  const [page, setPage] = useState<ListPage>({ objects: [], prefixes: [], isTruncated: false });
  const [selectedObj, setSelectedObj] = useState<ObjectInfo | null>(null);
  const [selectedKeys, setSelectedKeys] = useState<Set<string>>(new Set());
  const [jobs, setJobs] = useState<JobInfo[]>([]);
  const [error, setError] = useState<string>("");

  const [deleteTarget, setDeleteTarget] = useState<string | null>(null);
  const [showBulkDelete, setShowBulkDelete] = useState<boolean>(false);
  const [showBulkCopy, setShowBulkCopy] = useState<boolean>(false);
  const [bulkCopyPrefix, setBulkCopyPrefix] = useState<string>("");
  const [showMigrate, setShowMigrate] = useState<boolean>(false);
  const [migrateSrcProfile, setMigrateSrcProfile] = useState<string>("");
  const [migrateSrcPrefix, setMigrateSrcPrefix] = useState<string>("");
  const [showMultiparts, setShowMultiparts] = useState<boolean>(false);
  const [multipartsProfile, setMultipartsProfile] = useState<string>("");
  const [showActivityDrawer, setShowActivityDrawer] = useState<boolean>(false);
  const [toasts, setToasts] = useState<ToastItem[]>([]);

  const fileInputRef = useRef<HTMLInputElement | null>(null);

  const notify = useCallback((message: string, variant: ToastItem["variant"] = "info") => {
    const id = `t-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`;
    setToasts((prev) => [...prev.slice(-3), { id, message, variant }]);
    setTimeout(() => {
      setToasts((prev) => prev.filter((item) => item.id !== id));
    }, 3500);
  }, []);

  const handleApiError = useCallback(
    (err: unknown) => {
      if (err instanceof UnauthorizedError && client.mode === "web") {
        setConnected(false);
        setShowTokenModal(true);
        return;
      }
      const msg = err instanceof Error ? err.message : String(err);
      setError(msg);
      notify(msg, "error");
    },
    [client.mode, notify],
  );

  const loadProfilesAndJobs = useCallback(async () => {
    try {
      setError("");
      const list = await client.listProfiles();
      setConnected(true);
      setProfiles(list);
      if (list.length > 0) {
        setSelectedProfile((prev) => {
          if (prev && list.some((p) => p.name === prev)) return prev;
          return (list.find((p) => p.isDefault) ?? list[0]).name;
        });
      }
      setJobs(await client.listJobs());
    } catch (err) {
      handleApiError(err);
    }
  }, [client, handleApiError]);

  const loadObjects = useCallback(async () => {
    if (!selectedProfile) return;
    try {
      setError("");
      const res = await client.listObjects(selectedProfile, prefix);
      setPage(res);
      setSelectedKeys(new Set());
    } catch (err) {
      handleApiError(err);
    }
  }, [client, selectedProfile, prefix, handleApiError]);

  useEffect(() => {
    void loadProfilesAndJobs();
  }, [loadProfilesAndJobs]);

  useEffect(() => {
    if (activeView === "explorer" && selectedProfile) {
      void loadObjects();
    }
  }, [activeView, selectedProfile, prefix, loadObjects]);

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

  const currentProfile = profiles.find((p) => p.name === selectedProfile);
  const activeJobsCount = jobs.filter((j) => j.status === "running").length + activeUploadCount;

  const toggleLanguage = () => {
    const idx = supportedLanguages.indexOf(lang);
    setLang(supportedLanguages[(idx + 1) % supportedLanguages.length]);
  };

  const handleBrowseProfile = (name: string) => {
    setSelectedProfile(name);
    setPrefix("");
    setSelectedObj(null);
    setSelectedKeys(new Set());
    setActiveView("explorer");
  };

  const handleSelectObject = async (obj: ObjectInfo) => {
    setSelectedObj(obj);
    setShowActivityDrawer(false);
    if (!selectedProfile) return;
    try {
      const full = await client.statObject(selectedProfile, obj.key);
      setSelectedObj(full);
    } catch {
      // 목록 데이터로 기본 정보를 유지한다.
    }
  };

  const handleSaveMetadata = async (opts: MetadataUpdateOptions) => {
    if (!selectedProfile || !selectedObj) return;
    try {
      const updated = await client.updateMetadata(selectedProfile, selectedObj.key, opts);
      setSelectedObj(updated);
      notify(t(lang, "meta.saved"), "success");
    } catch (err) {
      handleApiError(err);
    }
  };

  const handleUploadFiles = (files: FileList | null) => {
    if (!files || !selectedProfile || !client.uploadFile) return;
    void enqueueUploads(client, selectedProfile, prefix, files, {
      onDone: (count) => {
        notify(t(lang, "upload.done", { count }), "success");
        void loadObjects();
      },
      onError: handleApiError,
    });
    setSelectedObj(null);
    setShowActivityDrawer(true);
  };

  const handleConfirmDelete = async () => {
    if (!deleteTarget || !selectedProfile) return;
    try {
      await client.deleteObject(selectedProfile, deleteTarget);
      if (selectedObj?.key === deleteTarget) setSelectedObj(null);
      setDeleteTarget(null);
      await loadObjects();
    } catch (err) {
      handleApiError(err);
    }
  };

  const handleBulkDelete = async () => {
    if (!selectedProfile || selectedKeys.size === 0) return;
    const keys = Array.from(selectedKeys);
    try {
      const res = await client.deleteObjects(selectedProfile, keys);
      if (selectedObj && selectedKeys.has(selectedObj.key)) {
        setSelectedObj(null);
      }
      setShowBulkDelete(false);
      notify(t(lang, "bulk.delete_done", { count: res.deleted }), res.failed > 0 ? "error" : "success");
      await loadObjects();
    } catch (err) {
      handleApiError(err);
    }
  };

  const handleBulkCopy = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!selectedProfile || selectedKeys.size === 0) return;
    const dstBase = bulkCopyPrefix.trim().replace(/^\/+/, "");
    const targetPrefix = dstBase && !dstBase.endsWith("/") ? `${dstBase}/` : dstBase;
    try {
      let copied = 0;
      for (const srcKey of Array.from(selectedKeys)) {
        const filename = srcKey.split("/").pop() ?? srcKey;
        await client.copyObject(selectedProfile, srcKey, `${targetPrefix}${filename}`);
        copied++;
      }
      setShowBulkCopy(false);
      notify(t(lang, "bulk.copy_done", { count: copied }), "success");
      await loadObjects();
    } catch (err) {
      handleApiError(err);
    }
  };

  const handleStartMigration = async (req: MigrateRequest) => {
    try {
      const job = await client.startMigration(req);
      notify(t(lang, "migrate.started", { strategy: job.strategy || req.strategy }), "success");
      setSelectedObj(null);
      setShowActivityDrawer(true);
    } catch (err) {
      handleApiError(err);
    }
  };

  const handleCopyPath = async () => {
    if (!currentProfile) return;
    try {
      await navigator.clipboard.writeText(`${currentProfile.bucket}/${prefix}`);
      notify(t(lang, "toolbar.path_copied"), "info");
    } catch {
      // 클립보드 권한 미허용 시 무시한다.
    }
  };

  const toggleSelectKey = (key: string) => {
    setSelectedKeys((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  const toggleSelectAll = (keys: string[]) => {
    setSelectedKeys((prev) => {
      const allSelected = keys.length > 0 && keys.every((k) => prev.has(k));
      return allSelected ? new Set() : new Set(keys);
    });
  };

  const saveToken = (next: string) => {
    localStorage.setItem("oss_api_token", next);
    setToken(next);
    setShowTokenModal(false);
  };

  return (
    <div className="flex h-screen w-screen overflow-hidden bg-[var(--bg)] text-[var(--fg)]">
      {/* 숨김 파일 입력 */}
      {client.uploadFile && (
        <input
          ref={fileInputRef}
          type="file"
          multiple
          className="hidden"
          onChange={(e) => {
            handleUploadFiles(e.target.files);
            e.target.value = "";
          }}
        />
      )}

      {/* 좌측 사이드바 */}
      <Sidebar
        lang={lang}
        mode={client.mode}
        theme={theme}
        collapsed={sidebarCollapsed}
        onToggleCollapse={() => setSidebarCollapsed((v) => !v)}
        activeView={activeView}
        onSelectView={setActiveView}
        profiles={profiles}
        selectedProfile={selectedProfile}
        onSelectProfile={handleBrowseProfile}
        activeJobsCount={activeJobsCount}
        connected={connected}
        onOpenTokenModal={() => setShowTokenModal(true)}
        onToggleLang={toggleLanguage}
        onToggleTheme={toggleTheme}
      />

      {/* 메인 워크스페이스 */}
      <div className="flex min-w-0 flex-1 flex-col overflow-hidden">
        <TopBar
          lang={lang}
          activeView={activeView}
          profile={currentProfile}
          prefix={prefix}
          onNavigatePrefix={(p) => {
            setPrefix(p);
            setSelectedObj(null);
          }}
          onCopyPath={() => void handleCopyPath()}
          canUpload={Boolean(client.uploadFile)}
          onTriggerUpload={() => fileInputRef.current?.click()}
          onOpenMigrate={() => {
            setMigrateSrcProfile(selectedProfile);
            setMigrateSrcPrefix(prefix);
            setShowMigrate(true);
          }}
          onOpenMultiparts={() => {
            setMultipartsProfile(selectedProfile);
            setShowMultiparts(true);
          }}
          onToggleActivity={() => {
            setSelectedObj(null);
            setShowActivityDrawer((v) => !v);
          }}
          activeJobsCount={activeJobsCount}
        />

        <div className="flex min-h-0 flex-1 overflow-hidden">
          <main className="flex min-w-0 flex-1 flex-col overflow-auto">
            {activeView === "overview" && (
              <OverviewPage
                lang={lang}
                profiles={profiles}
                jobs={jobs}
                onBrowseProfile={handleBrowseProfile}
                onMigrateFromProfile={(name) => {
                  setMigrateSrcProfile(name);
                  setMigrateSrcPrefix("");
                  setShowMigrate(true);
                }}
                onMultipartsForProfile={(name) => {
                  setMultipartsProfile(name);
                  setShowMultiparts(true);
                }}
                onOpenActivity={() => setActiveView("activity")}
              />
            )}

            {activeView === "explorer" && (
              <ExplorerPage
                lang={lang}
                client={client}
                profile={selectedProfile}
                prefix={prefix}
                page={page}
                selectedObjKey={selectedObj?.key ?? null}
                selectedKeys={selectedKeys}
                onToggleSelectKey={toggleSelectKey}
                onToggleSelectAll={toggleSelectAll}
                onClearSelection={() => setSelectedKeys(new Set())}
                onOpenBulkCopy={() => {
                  setBulkCopyPrefix(prefix);
                  setShowBulkCopy(true);
                }}
                onOpenBulkDelete={() => setShowBulkDelete(true)}
                onOpenPrefix={(p) => {
                  setPrefix(p);
                  setSelectedObj(null);
                }}
                onSelectObject={(o) => void handleSelectObject(o)}
                onDeleteObject={(k) => setDeleteTarget(k)}
                onRefresh={() => void loadObjects()}
                onDropFiles={(files) => handleUploadFiles(files)}
                error={error}
              />
            )}

            {activeView === "activity" && (
              <div className="mx-auto flex h-full w-full max-w-4xl flex-col overflow-hidden">
                <ActivityContent
                  lang={lang}
                  uploads={uploads}
                  jobs={jobs}
                  onClearUploads={clearCompleted}
                />
              </div>
            )}
          </main>

          {/* 우측 슬라이드 인스펙터 시트 */}
          {activeView === "explorer" && selectedObj && !showActivityDrawer && (
            <InspectorSheet
              lang={lang}
              client={client}
              profile={selectedProfile}
              object={selectedObj}
              onClose={() => setSelectedObj(null)}
              onSaveMetadata={handleSaveMetadata}
              onDelete={(k) => setDeleteTarget(k)}
            />
          )}

          {/* 우측 슬라이드 작업 센터 드로어 */}
          {showActivityDrawer && (
            <ActivityDrawer
              open={showActivityDrawer}
              onClose={() => setShowActivityDrawer(false)}
              lang={lang}
              uploads={uploads}
              jobs={jobs}
              onClearUploads={clearCompleted}
            />
          )}
        </div>
      </div>

      {/* 모달 */}
      <TokenModal
        open={showTokenModal}
        lang={lang}
        currentToken={token}
        onClose={() => setShowTokenModal(false)}
        onSave={saveToken}
      />

      <MigrateModal
        open={showMigrate}
        lang={lang}
        profiles={profiles}
        srcProfile={migrateSrcProfile || selectedProfile}
        srcPrefix={migrateSrcPrefix}
        onClose={() => setShowMigrate(false)}
        onSubmit={handleStartMigration}
      />

      <MultipartsModal
        open={showMultiparts}
        lang={lang}
        client={client}
        profile={multipartsProfile || selectedProfile}
        prefix={prefix}
        onClose={() => setShowMultiparts(false)}
        onNotify={notify}
      />

      <Dialog
        open={Boolean(deleteTarget)}
        onClose={() => setDeleteTarget(null)}
        title={t(lang, "delete.title")}
        description={deleteTarget ? t(lang, "delete.confirm", { key: deleteTarget }) : undefined}
      >
        <div className="flex justify-end gap-2">
          <Button variant="outline" onClick={() => setDeleteTarget(null)}>
            {t(lang, "common.cancel")}
          </Button>
          <Button variant="destructive" onClick={() => void handleConfirmDelete()}>
            {t(lang, "common.confirm")}
          </Button>
        </div>
      </Dialog>

      <Dialog
        open={showBulkDelete}
        onClose={() => setShowBulkDelete(false)}
        title={t(lang, "bulk.delete_title")}
        description={t(lang, "bulk.delete_desc", { count: selectedKeys.size })}
      >
        <div className="flex justify-end gap-2">
          <Button variant="outline" onClick={() => setShowBulkDelete(false)}>
            {t(lang, "common.cancel")}
          </Button>
          <Button variant="destructive" onClick={() => void handleBulkDelete()}>
            {t(lang, "common.confirm")}
          </Button>
        </div>
      </Dialog>

      <Dialog
        open={showBulkCopy}
        onClose={() => setShowBulkCopy(false)}
        title={t(lang, "bulk.copy_title")}
        description={t(lang, "bulk.copy_desc", {
          count: selectedKeys.size,
          profile: selectedProfile,
        })}
      >
        <form className="space-y-4" onSubmit={(e) => void handleBulkCopy(e)}>
          <label className="block space-y-1">
            <span className="text-[11px] font-medium text-[var(--fg-muted)]">
              {t(lang, "bulk.copy_prefix_label")}
            </span>
            <Input
              className="font-mono"
              placeholder="archive/2026/"
              value={bulkCopyPrefix}
              onChange={(e) => setBulkCopyPrefix(e.target.value)}
            />
          </label>
          <div className="flex justify-end gap-2">
            <Button type="button" variant="outline" onClick={() => setShowBulkCopy(false)}>
              {t(lang, "common.cancel")}
            </Button>
            <Button type="submit">{t(lang, "bulk.copy_confirm")}</Button>
          </div>
        </form>
      </Dialog>

      <ToastStack
        items={toasts}
        onDismiss={(id) => setToasts((prev) => prev.filter((item) => item.id !== id))}
      />
    </div>
  );
}
