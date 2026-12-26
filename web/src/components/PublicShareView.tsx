import { Download, FileText, Folder, Lock, ShieldAlert } from "lucide-react";
import { useEffect, useState } from "react";

import { ToneAlert } from "@/components/ui/alert";
import { ToneBadge } from "@/components/ui/badge";
import { ToneButton } from "@/components/ui/button";
import { ToneCard } from "@/components/ui/card";
import { ToneEmptyState } from "@/components/ui/empty-state";
import { TONE_ICON_STROKE } from "@/components/ui/icon-constants";
import { ToneInput } from "@/components/ui/input";
import { ToneLabel } from "@/components/ui/label";
import { ToneSkeleton } from "@/components/ui/skeleton";
import { ApiError, isAbortError, requestJSON } from "@/lib/http";
import { formatHumanError } from "@/lib/human-error";
import { useI18n } from "@/lib/i18n";

export interface PublicShareWatermark {
  enabled: boolean;
  text?: string;
}

export interface PublicShareEntry {
  name: string;
  rel_path: string;
  size_bytes: number;
  mime_type: string;
  published_version_no?: number;
  updated_at: string;
}

export interface PublicShareMeta {
  target_type: "file" | "folder";
  title: string;
  label?: string;
  file_name?: string;
  mime_type?: string;
  size_bytes?: number;
  published_version_no?: number;
  has_password: boolean;
  unlocked: boolean;
  allow_download: boolean;
  watermark: PublicShareWatermark;
  expires_at?: string;
  max_views?: number;
  view_count: number;
  is_text?: boolean;
  content?: string;
  files?: PublicShareEntry[];
}

export interface PublicShareFilePreview {
  file_name: string;
  rel_path: string;
  mime_type: string;
  size_bytes: number;
  published_version_no?: number;
  allow_download: boolean;
  watermark: PublicShareWatermark;
  is_text: boolean;
  content: string;
}

export interface PublicShareVerifyResponse {
  unlocked: boolean;
  expires_at: string;
}

export interface PublicShareViewProps {
  token: string;
}

export function buildPublicShareApiUrl(token: string, relPath?: string): string {
  const base = `/api/v1/public/shares/${encodeURIComponent(token.trim())}`;
  if (!relPath) return base;
  return `${base}?path=${encodeURIComponent(relPath)}`;
}

export function buildPublicShareDownloadUrl(token: string, relPath?: string): string {
  const base = `/api/v1/public/shares/${encodeURIComponent(token.trim())}?download=1`;
  if (!relPath) return base;
  return `${base}&path=${encodeURIComponent(relPath)}`;
}

export function isShareGoneError(err: unknown): boolean {
  return err instanceof ApiError && err.status === 410;
}

export function formatShareFileSize(bytes?: number): string {
  if (!bytes || bytes <= 0) return "0 B";
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

export async function fetchPublicShareMeta(
  token: string,
  signal?: AbortSignal,
): Promise<PublicShareMeta> {
  return requestJSON<PublicShareMeta>(buildPublicShareApiUrl(token), { signal });
}

export async function fetchPublicShareFilePreview(
  token: string,
  relPath: string,
  signal?: AbortSignal,
): Promise<PublicShareFilePreview> {
  return requestJSON<PublicShareFilePreview>(buildPublicShareApiUrl(token, relPath), { signal });
}

export async function verifyPublicSharePassword(
  token: string,
  password: string,
): Promise<PublicShareVerifyResponse> {
  return requestJSON<PublicShareVerifyResponse>(
    `/api/v1/public/shares/${encodeURIComponent(token.trim())}/verify`,
    {
      method: "POST",
      body: JSON.stringify({ password }),
    },
  );
}

const PUBLIC_SHARE_COPY = {
  zh: {
    rateLimited: "密码尝试次数过多，请稍后再试。",
    wrongPassword: "访问密码不正确，请重新输入。",
    goneTitle: "此分享链接已失效",
    goneDesc: "该链接可能已被撤销、超过有效期或已达到最大访问次数。",
    notFoundTitle: "未找到分享内容",
    notFoundDesc: "请检查链接是否完整有效。",
    protectedTitle: "受保护的只读分享",
    protectedDesc: "请输入访问密码以查看内容",
    passwordLabel: "访问密码",
    passwordPlaceholder: "输入分享密码",
    verifySubmit: "验证并查看",
    controlledView: "受控只读预览",
    downloadDisabled: "禁止下载原件",
    views: "已访问",
    downloadFile: "下载文件",
    noTextPreviewTitle: "当前文件不支持纯文本在线预览",
    noTextPreviewCanDownload: "请点击右上角「下载文件」在本地安全打开。",
    noTextPreviewNoDownload: "此分享链接已禁止下载原文件。",
    noPublishedFilesTitle: "暂无公开已发布文档",
    noPublishedFilesDesc: "受限目录与未发布草稿已自动隐藏。",
    download: "下载",
  },
  en: {
    rateLimited: "Too many password attempts. Please try again later.",
    wrongPassword: "Incorrect password. Please try again.",
    goneTitle: "This share link is no longer available",
    goneDesc: "The link has been revoked, expired, or reached its maximum view limit.",
    notFoundTitle: "Share link not found",
    notFoundDesc: "Please check that the share URL is complete and valid.",
    protectedTitle: "Protected read-only share",
    protectedDesc: "Enter the access password to view this share",
    passwordLabel: "Access password",
    passwordPlaceholder: "Enter password",
    verifySubmit: "Verify & open",
    controlledView: "Controlled read-only view",
    downloadDisabled: "Download disabled",
    views: "Views",
    downloadFile: "Download",
    noTextPreviewTitle: "Inline text preview is unavailable for this file type",
    noTextPreviewCanDownload: "Use the Download button above to open this file locally.",
    noTextPreviewNoDownload: "Raw file download has been disabled by the link owner.",
    noPublishedFilesTitle: "No published files available",
    noPublishedFilesDesc: "Restricted paths and unpublished drafts are automatically excluded.",
    download: "Download",
  },
} as const;

export function PublicShareView({ token }: PublicShareViewProps) {
  const { locale, toneLocale, t } = useI18n();
  const copy = PUBLIC_SHARE_COPY[locale.toLowerCase().startsWith("zh") ? "zh" : "en"];

  const trimmedToken = token.trim();
  const [reloadTick, setReloadTick] = useState(0);
  const requestKey = trimmedToken ? `${trimmedToken}:${reloadTick}` : "";

  const [loadState, setLoadState] = useState<{
    key: string;
    meta: PublicShareMeta | null;
    gone: boolean;
    notFound: boolean;
    errorMessage: string | null;
  }>({ key: "", meta: null, gone: false, notFound: false, errorMessage: null });

  const [password, setPassword] = useState("");
  const [verifying, setVerifying] = useState(false);
  const [verifyError, setVerifyError] = useState<string | null>(null);

  const [selectedFile, setSelectedFile] = useState<PublicShareFilePreview | null>(null);
  const [loadingFile, setLoadingFile] = useState(false);
  const [fileError, setFileError] = useState<string | null>(null);

  useEffect(() => {
    if (!requestKey) return;
    const ctrl = new AbortController();
    const key = requestKey;

    fetchPublicShareMeta(trimmedToken, ctrl.signal)
      .then((res) => {
        if (ctrl.signal.aborted) return;
        setLoadState({ key, meta: res, gone: false, notFound: false, errorMessage: null });
      })
      .catch((err: unknown) => {
        if (ctrl.signal.aborted || isAbortError(err)) return;
        if (isShareGoneError(err)) {
          setLoadState({ key, meta: null, gone: true, notFound: false, errorMessage: null });
        } else if (err instanceof ApiError && err.status === 404) {
          setLoadState({ key, meta: null, gone: false, notFound: true, errorMessage: null });
        } else {
          setLoadState({
            key,
            meta: null,
            gone: false,
            notFound: false,
            errorMessage: formatHumanError(err, t).message,
          });
        }
      });

    return () => {
      ctrl.abort();
    };
  }, [requestKey, t, trimmedToken]);

  const loading = Boolean(requestKey) && loadState.key !== requestKey;
  const meta = loadState.key === requestKey ? loadState.meta : null;
  const gone = loadState.key === requestKey && loadState.gone;
  const notFound = !trimmedToken || (loadState.key === requestKey && loadState.notFound);
  const errorMessage = loadState.key === requestKey ? loadState.errorMessage : null;

  const setGone = (val: boolean) => {
    setLoadState((prev) => ({ ...prev, key: requestKey, gone: val }));
  };

  const handleVerify = async (e: React.FormEvent) => {
    e.preventDefault();
    if (verifying || !password.trim()) return;
    setVerifying(true);
    setVerifyError(null);
    try {
      await verifyPublicSharePassword(token, password);
      setPassword("");
      setReloadTick((n) => n + 1);
    } catch (err: unknown) {
      if (isShareGoneError(err)) {
        setGone(true);
      } else if (err instanceof ApiError && err.status === 429) {
        setVerifyError(copy.rateLimited);
      } else if (err instanceof ApiError && err.status === 401) {
        setVerifyError(copy.wrongPassword);
      } else {
        setVerifyError(formatHumanError(err, t).message);
      }
    } finally {
      setVerifying(false);
    }
  };

  const handleOpenFolderFile = async (entry: PublicShareEntry) => {
    setLoadingFile(true);
    setFileError(null);
    try {
      const preview = await fetchPublicShareFilePreview(token, entry.rel_path);
      setSelectedFile(preview);
    } catch (err: unknown) {
      if (isShareGoneError(err)) {
        setGone(true);
      } else {
        setFileError(formatHumanError(err, t).message);
      }
    } finally {
      setLoadingFile(false);
    }
  };

  return (
    <main
      className="min-h-screen bg-[var(--tone-bg)] px-4 py-8 text-[var(--tone-ink)] sm:px-6"
      data-slot="public-share-view"
    >
      <div className="mx-auto max-w-4xl space-y-5">
        {loading ? (
          <ToneCard radius="lg" className="space-y-3 p-6">
            <ToneSkeleton className="h-7 w-1/2" rounded="md" />
            <ToneSkeleton className="h-4 w-1/3" rounded="sm" />
            <ToneSkeleton className="h-48 w-full" rounded="md" />
          </ToneCard>
        ) : gone ? (
          <ToneCard radius="lg" className="p-8" data-slot="public-share-gone">
            <ToneEmptyState
              illustration="empty"
              title={copy.goneTitle}
              description={copy.goneDesc}
            />
          </ToneCard>
        ) : notFound ? (
          <ToneCard radius="lg" className="p-8" data-slot="public-share-not-found">
            <ToneEmptyState
              illustration="empty"
              title={copy.notFoundTitle}
              description={copy.notFoundDesc}
            />
          </ToneCard>
        ) : errorMessage ? (
          <ToneAlert
            tone="destructive"
            locale={toneLocale}
            action={
              <ToneButton
                type="button"
                variant="secondary"
                size="xs"
                onClick={() => setReloadTick((n) => n + 1)}
              >
                {t("common.retry")}
              </ToneButton>
            }
          >
            {errorMessage}
          </ToneAlert>
        ) : meta && meta.has_password && !meta.unlocked ? (
          <ToneCard
            radius="lg"
            className="mx-auto max-w-md space-y-4 p-6"
            data-slot="public-share-password-gate"
          >
            <div className="flex items-center gap-2.5">
              <div className="flex h-9 w-9 items-center justify-center rounded-[var(--tone-radius-md)] bg-[var(--tone-bg-subtle)] text-[var(--tone-ink-secondary)]">
                <Lock className="h-4 w-4" strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
              </div>
              <div className="min-w-0">
                <h1 className="truncate text-[length:var(--tone-text-base)] font-semibold text-[var(--tone-ink)]">
                  {meta.title || copy.protectedTitle}
                </h1>
                <p className="text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
                  {copy.protectedDesc}
                </p>
              </div>
            </div>

            {verifyError && (
              <ToneAlert tone="destructive" locale={toneLocale}>
                {verifyError}
              </ToneAlert>
            )}

            <form onSubmit={(e) => void handleVerify(e)} className="space-y-3">
              <div className="space-y-1.5">
                <ToneLabel htmlFor="public-share-password">{copy.passwordLabel}</ToneLabel>
                <ToneInput
                  id="public-share-password"
                  type="password"
                  togglePassword
                  autoComplete="off"
                  value={password}
                  disabled={verifying}
                  placeholder={copy.passwordPlaceholder}
                  onChange={(e) => setPassword(e.target.value)}
                />
              </div>
              <ToneButton
                type="submit"
                variant="primary"
                size="sm"
                className="w-full"
                loading={verifying}
                disabled={verifying || !password.trim()}
              >
                {copy.verifySubmit}
              </ToneButton>
            </form>
          </ToneCard>
        ) : meta ? (
          <div className="space-y-4">
            {meta.watermark.enabled && meta.watermark.text && (
              <div
                className="flex items-center justify-between rounded-[var(--tone-radius-md)] border border-[var(--tone-border)] bg-[var(--tone-bg-subtle)] px-4 py-2 text-[length:var(--tone-text-xs)] font-medium text-[var(--tone-ink-secondary)]"
                data-slot="public-share-watermark"
              >
                <span>{meta.watermark.text}</span>
                <span>{copy.controlledView}</span>
              </div>
            )}

            <ToneCard radius="lg" className="space-y-4 p-6">
              <header className="flex flex-wrap items-start justify-between gap-3 border-b border-[var(--tone-border-subtle)] pb-4">
                <div className="min-w-0 space-y-1">
                  <div className="flex flex-wrap items-center gap-2">
                    {meta.target_type === "folder" ? (
                      <Folder
                        className="h-5 w-5 text-[var(--tone-ink-secondary)]"
                        strokeWidth={TONE_ICON_STROKE}
                        absoluteStrokeWidth
                      />
                    ) : (
                      <FileText
                        className="h-5 w-5 text-[var(--tone-ink-secondary)]"
                        strokeWidth={TONE_ICON_STROKE}
                        absoluteStrokeWidth
                      />
                    )}
                    <h1 className="truncate text-[length:var(--tone-text-lg)] font-semibold text-[var(--tone-ink)]">
                      {meta.title || meta.file_name}
                    </h1>
                    {meta.published_version_no ? (
                      <ToneBadge tone="neutral" size="sm">
                        v{meta.published_version_no}
                      </ToneBadge>
                    ) : null}
                    {!meta.allow_download && (
                      <ToneBadge tone="warning" size="sm">
                        <ShieldAlert
                          className="h-3 w-3"
                          strokeWidth={TONE_ICON_STROKE}
                          absoluteStrokeWidth
                        />
                        {copy.downloadDisabled}
                      </ToneBadge>
                    )}
                  </div>
                  <div className="flex flex-wrap items-center gap-3 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
                    {meta.size_bytes ? <span>{formatShareFileSize(meta.size_bytes)}</span> : null}
                    <span>
                      {copy.views}: {meta.view_count}
                      {meta.max_views ? ` / ${meta.max_views}` : ""}
                    </span>
                  </div>
                </div>

                {meta.target_type === "file" && meta.allow_download && (
                  <a
                    href={buildPublicShareDownloadUrl(token)}
                    className="tone-focus inline-flex h-[var(--tone-control-h-sm)] items-center gap-1.5 rounded-[var(--tone-radius-sm)] border border-[var(--tone-border)] bg-[var(--tone-bg-surface)] px-3 text-[length:var(--tone-text-sm)] font-medium text-[var(--tone-ink)] transition-colors duration-[var(--tone-dur-micro)] ease-[var(--tone-ease-out)] hover:bg-[var(--tone-bg-hover)]"
                  >
                    <Download
                      className="h-3.5 w-3.5"
                      strokeWidth={TONE_ICON_STROKE}
                      absoluteStrokeWidth
                    />
                    <span>{copy.downloadFile}</span>
                  </a>
                )}
              </header>

              {meta.target_type === "file" ? (
                meta.is_text && meta.content !== undefined ? (
                  <pre className="max-h-[70vh] overflow-auto whitespace-pre-wrap break-words rounded-[var(--tone-radius-md)] border border-[var(--tone-border-subtle)] bg-[var(--tone-bg-subtle)] p-4 font-mono text-[length:var(--tone-text-sm)] text-[var(--tone-ink)]">
                    {meta.content}
                  </pre>
                ) : (
                  <ToneEmptyState
                    compact
                    illustration="empty"
                    title={copy.noTextPreviewTitle}
                    description={
                      meta.allow_download
                        ? copy.noTextPreviewCanDownload
                        : copy.noTextPreviewNoDownload
                    }
                  />
                )
              ) : (
                <div className="space-y-4">
                  {fileError && (
                    <ToneAlert tone="destructive" locale={toneLocale}>
                      {fileError}
                    </ToneAlert>
                  )}

                  {!meta.files || meta.files.length === 0 ? (
                    <ToneEmptyState
                      compact
                      illustration="empty"
                      title={copy.noPublishedFilesTitle}
                      description={copy.noPublishedFilesDesc}
                    />
                  ) : (
                    <ul className="divide-y divide-[var(--tone-border-subtle)] rounded-[var(--tone-radius-md)] border border-[var(--tone-border)]">
                      {meta.files.map((entry) => (
                        <li
                          key={entry.rel_path}
                          className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5"
                        >
                          <button
                            type="button"
                            onClick={() => void handleOpenFolderFile(entry)}
                            className="tone-focus flex min-w-0 flex-1 items-center gap-2 text-left text-[length:var(--tone-text-sm)] font-medium text-[var(--tone-ink)] hover:text-[var(--tone-accent)]"
                          >
                            <FileText
                              className="h-4 w-4 shrink-0 text-[var(--tone-ink-secondary)]"
                              strokeWidth={TONE_ICON_STROKE}
                              absoluteStrokeWidth
                            />
                            <span className="truncate">{entry.rel_path}</span>
                          </button>
                          <div className="flex items-center gap-2.5 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
                            <span>{formatShareFileSize(entry.size_bytes)}</span>
                            {meta.allow_download && (
                              <a
                                href={buildPublicShareDownloadUrl(token, entry.rel_path)}
                                className="tone-focus inline-flex items-center gap-1 rounded-[var(--tone-radius-sm)] border border-[var(--tone-border)] px-2 py-1 text-[length:var(--tone-text-xs)] font-medium text-[var(--tone-ink)] hover:bg-[var(--tone-bg-hover)]"
                              >
                                <Download
                                  className="h-3 w-3"
                                  strokeWidth={TONE_ICON_STROKE}
                                  absoluteStrokeWidth
                                />
                                <span>{copy.download}</span>
                              </a>
                            )}
                          </div>
                        </li>
                      ))}
                    </ul>
                  )}

                  {loadingFile ? (
                    <ToneSkeleton className="h-32 w-full" rounded="md" />
                  ) : selectedFile ? (
                    <div className="space-y-2 rounded-[var(--tone-radius-md)] border border-[var(--tone-border)] bg-[var(--tone-bg-subtle)] p-4">
                      <div className="flex items-center justify-between gap-2 text-[length:var(--tone-text-sm)] font-medium text-[var(--tone-ink)]">
                        <span className="truncate">{selectedFile.rel_path}</span>
                        {selectedFile.published_version_no ? (
                          <ToneBadge tone="neutral" size="sm">
                            v{selectedFile.published_version_no}
                          </ToneBadge>
                        ) : null}
                      </div>
                      <pre className="max-h-[50vh] overflow-auto whitespace-pre-wrap break-words font-mono text-[length:var(--tone-text-sm)] text-[var(--tone-ink)]">
                        {selectedFile.content}
                      </pre>
                    </div>
                  ) : null}
                </div>
              )}
            </ToneCard>
          </div>
        ) : null}
      </div>
    </main>
  );
}
