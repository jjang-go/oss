// 웹(Echo v5 REST + SSE)과 데스크톱(Wails 바인딩 + 이벤트)을 단일 인터페이스로 추상화한다.
// App.tsx 등 UI 컴포넌트는 실행 환경을 직접 알지 않고 OssApiClient만 호출한다.

export interface ProfileSummary {
  name: string;
  driver: string;
  bucket: string;
  region?: string;
  endpoint?: string;
  authMode?: string;
  awsProfile?: string;
  secretRef?: string;
  secretKeyEnv?: string;
  isDefault: boolean;
}

export interface SystemMetadata {
  contentType?: string;
  cacheControl?: string;
  contentDisposition?: string;
  contentEncoding?: string;
  contentLanguage?: string;
  expires?: string;
}

export interface ObjectInfo {
  key: string;
  size: number;
  modTime: string;
  etag?: string;
  contentType?: string;
  cacheControl?: string;
  contentDisposition?: string;
  contentEncoding?: string;
  contentLanguage?: string;
  expires?: string;
  checksums?: {
    md5?: string;
    sha256?: string;
    crc32c?: string;
  };
  metadata?: Record<string, string>;
  storageClass?: string;
  versionId?: string;
  encryption?: string;
  multipartPartCount?: number;
}

export interface MetadataUpdateOptions {
  system?: SystemMetadata;
  replaceSystem?: boolean;
  metadata?: Record<string, string>;
  replaceMetadata?: boolean;
  deleteKeys?: string[];
}

export interface MultipartUploadInfo {
  key: string;
  uploadId: string;
  initiated?: string;
}

export interface MultipartCleanResult {
  aborted: number;
  failed: number;
  keys?: string[];
}

export interface ListPage {
  objects: ObjectInfo[];
  prefixes?: string[];
  nextCursor?: string;
  isTruncated: boolean;
}

export interface MigrateRequest {
  srcProfile: string;
  srcPrefix: string;
  dstProfile: string;
  dstPrefix: string;
  strategy: string;
  metadataMode?: "best-effort" | "strict" | "skip";
  dryRun: boolean;
  force: boolean;
  concurrency: number;
  partSizeMB: number;
  include?: string[];
  exclude?: string[];
  includePrefixes?: string[];
  excludePrefixes?: string[];
  includeSuffixes?: string[];
  excludeSuffixes?: string[];
}

export interface JobInfo {
  id: string;
  type: string;
  status: "running" | "completed" | "failed";
  strategy?: string;
  relaysThroughLocal: boolean;
  migrated: number;
  skipped: number;
  failed: number;
  bytesTransferred: number;
  bytesSaved: number;
  error?: string;
  startedAt: string;
  finishedAt?: string;
}

export interface JobEvent {
  type: "job_started" | "job_progress" | "job_completed" | "job_failed";
  job: JobInfo;
}

export interface OssApiClient {
  mode: "web" | "desktop";
  listProfiles(): Promise<ProfileSummary[]>;
  listObjects(profile: string, prefix: string): Promise<ListPage>;
  statObject(profile: string, key: string): Promise<ObjectInfo>;
  updateMetadata(profile: string, key: string, opts: MetadataUpdateOptions): Promise<ObjectInfo>;
  deleteObject(profile: string, key: string): Promise<void>;
  listMultiparts(profile: string, prefix: string): Promise<MultipartUploadInfo[]>;
  abortMultipart(profile: string, key: string, uploadId: string): Promise<void>;
  cleanMultiparts(profile: string, prefix: string, olderThanSeconds: number): Promise<MultipartCleanResult>;
  uploadFile?(profile: string, key: string, file: File): Promise<ObjectInfo>;
  downloadUrl?(profile: string, key: string): string;
  startMigration(req: MigrateRequest): Promise<JobInfo>;
  listJobs(): Promise<JobInfo[]>;
  subscribeEvents(onEvent: (ev: JobEvent) => void): () => void;
}

export class HttpApiClient implements OssApiClient {
  mode = "web" as const;
  private token: string;

  constructor(token: string) {
    this.token = token;
  }

  private headers(): HeadersInit {
    const h: Record<string, string> = {};
    if (this.token) {
      h.Authorization = `Bearer ${this.token}`;
    }
    return h;
  }

  private async json<T>(url: string, init?: RequestInit): Promise<T> {
    const res = await fetch(url, {
      ...init,
      headers: { ...this.headers(), ...(init?.headers ?? {}) },
    });
    if (!res.ok) {
      const body = await res.json().catch(() => ({ error: res.statusText }));
      throw new Error(body.error || `HTTP ${res.status}`);
    }
    return res.json() as Promise<T>;
  }

  listProfiles() {
    return this.json<ProfileSummary[]>("/api/profiles");
  }

  listObjects(profile: string, prefix: string) {
    const q = new URLSearchParams({ prefix });
    return this.json<ListPage>(`/api/profiles/${encodeURIComponent(profile)}/objects?${q.toString()}`);
  }

  statObject(profile: string, key: string) {
    const q = new URLSearchParams({ key });
    return this.json<ObjectInfo>(`/api/profiles/${encodeURIComponent(profile)}/stat?${q.toString()}`);
  }

  updateMetadata(profile: string, key: string, opts: MetadataUpdateOptions) {
    return this.json<ObjectInfo>(`/api/profiles/${encodeURIComponent(profile)}/metadata`, {
      method: "PATCH",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ key, ...opts }),
    });
  }

  async deleteObject(profile: string, key: string) {
    const q = new URLSearchParams({ key });
    await this.json(`/api/profiles/${encodeURIComponent(profile)}/objects?${q.toString()}`, {
      method: "DELETE",
    });
  }

  listMultiparts(profile: string, prefix: string) {
    const q = new URLSearchParams({ prefix });
    return this.json<MultipartUploadInfo[]>(`/api/profiles/${encodeURIComponent(profile)}/multiparts?${q.toString()}`);
  }

  async abortMultipart(profile: string, key: string, uploadId: string) {
    const q = new URLSearchParams({ key, uploadId });
    await this.json(`/api/profiles/${encodeURIComponent(profile)}/multiparts?${q.toString()}`, {
      method: "DELETE",
    });
  }

  cleanMultiparts(profile: string, prefix: string, olderThanSeconds: number) {
    return this.json<MultipartCleanResult>(`/api/profiles/${encodeURIComponent(profile)}/multiparts/clean`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ prefix, olderThanSeconds }),
    });
  }

  async uploadFile(profile: string, key: string, file: File) {
    const form = new FormData();
    form.append("key", key);
    form.append("file", file);
    const res = await fetch(`/api/profiles/${encodeURIComponent(profile)}/upload`, {
      method: "POST",
      headers: this.headers(),
      body: form,
    });
    if (!res.ok) {
      const body = await res.json().catch(() => ({ error: res.statusText }));
      throw new Error(body.error || `HTTP ${res.status}`);
    }
    return res.json() as Promise<ObjectInfo>;
  }

  downloadUrl(profile: string, key: string) {
    const q = new URLSearchParams({ key });
    if (this.token) {
      q.set("token", this.token);
    }
    return `/api/profiles/${encodeURIComponent(profile)}/download?${q.toString()}`;
  }

  startMigration(req: MigrateRequest) {
    return this.json<JobInfo>("/api/migrations", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(req),
    });
  }

  listJobs() {
    return this.json<JobInfo[]>("/api/jobs");
  }

  subscribeEvents(onEvent: (ev: JobEvent) => void) {
    const q = this.token ? `?token=${encodeURIComponent(this.token)}` : "";
    const es = new EventSource(`/api/events${q}`);
    es.onmessage = (msg) => {
      try {
        onEvent(JSON.parse(msg.data) as JobEvent);
      } catch {
        // 비정상 이벤트 프레임은 무시한다.
      }
    };
    return () => es.close();
  }
}

interface WailsWindow extends Window {
  go?: {
    main?: {
      App?: {
        ListProfiles: () => Promise<ProfileSummary[]>;
        ListObjects: (profile: string, prefix: string, recursive: boolean, limit: number) => Promise<ListPage>;
        StatObject: (profile: string, key: string) => Promise<ObjectInfo>;
        UpdateObjectMetadata: (profile: string, key: string, opts: MetadataUpdateOptions) => Promise<ObjectInfo>;
        DeleteObject: (profile: string, key: string) => Promise<void>;
        ListMultipartUploads: (profile: string, prefix: string) => Promise<MultipartUploadInfo[]>;
        AbortMultipartUpload: (profile: string, key: string, uploadId: string) => Promise<void>;
        CleanMultipartUploads: (profile: string, prefix: string, olderThanSeconds: number) => Promise<MultipartCleanResult>;
        StartMigration: (req: MigrateRequest) => Promise<JobInfo>;
        ListJobs: () => Promise<JobInfo[]>;
      };
    };
  };
  runtime?: {
    EventsOn: (name: string, cb: (data: JobEvent) => void) => () => void;
  };
}

export class WailsApiClient implements OssApiClient {
  mode = "desktop" as const;
  private get app() {
    const w = window as WailsWindow;
    if (!w.go?.main?.App) {
      throw new Error("Wails binding unavailable");
    }
    return w.go.main.App;
  }

  listProfiles() {
    return this.app.ListProfiles();
  }

  listObjects(profile: string, prefix: string) {
    return this.app.ListObjects(profile, prefix, false, 0);
  }

  statObject(profile: string, key: string) {
    return this.app.StatObject(profile, key);
  }

  updateMetadata(profile: string, key: string, opts: MetadataUpdateOptions) {
    return this.app.UpdateObjectMetadata(profile, key, opts);
  }

  deleteObject(profile: string, key: string) {
    return this.app.DeleteObject(profile, key);
  }

  listMultiparts(profile: string, prefix: string) {
    return this.app.ListMultipartUploads(profile, prefix);
  }

  abortMultipart(profile: string, key: string, uploadId: string) {
    return this.app.AbortMultipartUpload(profile, key, uploadId);
  }

  cleanMultiparts(profile: string, prefix: string, olderThanSeconds: number) {
    return this.app.CleanMultipartUploads(profile, prefix, olderThanSeconds);
  }

  startMigration(req: MigrateRequest) {
    return this.app.StartMigration(req);
  }

  listJobs() {
    return this.app.ListJobs();
  }

  subscribeEvents(onEvent: (ev: JobEvent) => void) {
    const w = window as WailsWindow;
    if (!w.runtime?.EventsOn) {
      return () => {};
    }
    return w.runtime.EventsOn("oss:job_event", onEvent);
  }
}

export function createApiClient(token: string): OssApiClient {
  const w = window as WailsWindow;
  if (w.go?.main?.App) {
    return new WailsApiClient();
  }
  return new HttpApiClient(token);
}
