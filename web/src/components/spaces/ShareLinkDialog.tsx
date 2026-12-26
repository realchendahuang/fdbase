import {
  Ban,
  ExternalLink,
  FileText,
  Folder,
  Lock,
  LockOpen,
  Plus,
  ShieldAlert,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";

import { ToneAlert } from "@/components/ui/alert";
import { ToneBadge } from "@/components/ui/badge";
import { ToneButton } from "@/components/ui/button";
import { ToneCard } from "@/components/ui/card";
import { ToneConfirmDialog } from "@/components/ui/confirm-dialog";
import { ToneCopyButton } from "@/components/ui/copy-button";
import { ToneDialog, ToneDialogAction } from "@/components/ui/dialog";
import { ToneEmptyState } from "@/components/ui/empty-state";
import { TONE_ICON_STROKE } from "@/components/ui/icon-constants";
import { ToneInput } from "@/components/ui/input";
import { ToneLabel } from "@/components/ui/label";
import { ToneSegmentedControl } from "@/components/ui/segmented-control";
import { ToneSkeleton } from "@/components/ui/skeleton";
import { toneToast } from "@/components/ui/toaster";
import { ApiError, isAbortError, requestJSON } from "@/lib/http";
import { formatHumanError } from "@/lib/human-error";
import { useI18n } from "@/lib/i18n";
import { isImeComposing } from "@/lib/tone-runtime";

export type ShareLinkTargetType = "file" | "folder";
export type ShareLinkStatus = "active" | "revoked" | "expired" | "exhausted";

export interface ShareLinkWatermark {
  enabled: boolean;
  text?: string;
}

export interface ShareLinkRecord {
  id: string;
  space_slug: string;
  target_type: ShareLinkTargetType;
  target_id: string;
  target_path: string;
  title?: string;
  label?: string;
  has_password: boolean;
  published_only: boolean;
  version_pin?: number;
  allow_download: boolean;
  watermark: ShareLinkWatermark;
  max_views?: number;
  view_count: number;
  status: ShareLinkStatus;
  expires_at?: string;
  revoked_at?: string;
  created_at: string;
  updated_at: string;
}

interface CreateShareLinkResponse {
  share: ShareLinkRecord;
  token: string;
}

interface ListShareLinksResponse {
  items: ShareLinkRecord[];
}

type ExpiryPreset = "7" | "30" | "never";
type DownloadMode = "allow" | "readonly";

export interface ShareLinkDialogProps {
  open: boolean;
  spaceSlug: string;
  targetType: ShareLinkTargetType;
  targetPath: string;
  targetName?: string;
  onClose: () => void;
}

function buildPublicShareLinkUrl(token: string): string {
  const safeToken = encodeURIComponent(token.trim());
  if (typeof window !== "undefined" && window.location?.origin) {
    return `${window.location.origin}/share/${safeToken}`;
  }
  return `/share/${safeToken}`;
}

const SHARE_DIALOG_COPY = {
  zh: {
    days7: "7 天",
    days30: "30 天",
    noExpiry: "长期有效",
    allowDownload: "允许下载",
    previewOnly: "仅在线预览",
    maxViewsError: "访问次数上限必须为正整数。",
    createdToast: "只读分享链接已生成",
    revokedToast: "分享链接已撤销",
    status: {
      active: "生效中",
      revoked: "已撤销",
      exhausted: "次数已满",
      expired: "已过期",
    },
    title: "创建受控只读分享链接",
    desc: "生成一次性访问令牌，支持密码校验、有效期、访问次数上限与只读水印。",
    folderPublishedOnly: "文件夹（仅已发布）",
    singleFile: "单文件",
    createdTitle: "分享链接已生成（仅展示一次）",
    createdHint: "系统仅保存令牌哈希，关闭弹窗后无法再次查看明文链接。",
    copyLink: "复制链接",
    copied: "已复制",
    openNewTab: "新标签页打开",
    expiryLabel: "有效期",
    downloadLabel: "下载权限",
    passwordLabel: "访问密码（可选）",
    passwordPlaceholder: "留空则免密访问（至少 4 位）",
    advancedSummary: "高级控制（次数上限、水印、版本锁定）",
    maxViewsLabel: "最大访问次数",
    maxViewsPlaceholder: "不限制",
    watermarkLabel: "水印文案",
    watermarkPlaceholder: "例如：仅供外部评审",
    noteLabel: "链接备注",
    notePlaceholder: "内部管理备注",
    pinPublished: "仅分享已发布正式快照",
    createBtn: "生成只读链接",
    existingTitle: "已有分享链接",
    emptyTitle: "暂无分享链接",
    emptyDesc: "点击上方按钮即可为当前文档或目录生成受控只读链接。",
    passwordBadge: "需密码",
    openBadge: "免密",
    noDownloadBadge: "禁下载",
    viewsLabel: "访问次数",
    watermarkMeta: "水印",
    revokeBtn: "撤销",
    revokeConfirmTitle: "确认撤销该分享链接？",
    revokeConfirmMsg: "撤销后，持有该链接的外部访问者将立即收到 410 失效提示，且无法恢复。",
    revokeConfirmLabel: "确认撤销",
  },
  en: {
    days7: "7 days",
    days30: "30 days",
    noExpiry: "No expiry",
    allowDownload: "Allow download",
    previewOnly: "Preview only",
    maxViewsError: "Max views must be a positive integer.",
    createdToast: "Read-only share link created",
    revokedToast: "Share link revoked",
    status: {
      active: "Active",
      revoked: "Revoked",
      exhausted: "Limit reached",
      expired: "Expired",
    },
    title: "Create read-only share link",
    desc: "Issue a one-time read-only link with optional password, expiry, view limit, and watermark.",
    folderPublishedOnly: "Folder (Published only)",
    singleFile: "File",
    createdTitle: "Share link created (shown once)",
    createdHint: "Only the SHA-256 hash is stored on the server. Copy this link before closing.",
    copyLink: "Copy link",
    copied: "Copied",
    openNewTab: "Open",
    expiryLabel: "Expiry",
    downloadLabel: "Download policy",
    passwordLabel: "Access password (optional)",
    passwordPlaceholder: "Leave blank for open access (min 4 chars)",
    advancedSummary: "Advanced options (view limit, watermark, snapshot)",
    maxViewsLabel: "Max views",
    maxViewsPlaceholder: "Unlimited",
    watermarkLabel: "Watermark text",
    watermarkPlaceholder: "e.g. Confidential - Review only",
    noteLabel: "Note / label",
    notePlaceholder: "Internal note",
    pinPublished: "Pin to published snapshot only",
    createBtn: "Create share link",
    existingTitle: "Existing share links",
    emptyTitle: "No share links yet",
    emptyDesc: "Create a controlled read-only link above to share safely.",
    passwordBadge: "Password",
    openBadge: "Open",
    noDownloadBadge: "No download",
    viewsLabel: "Views",
    watermarkMeta: "Watermark",
    revokeBtn: "Revoke",
    revokeConfirmTitle: "Revoke this share link?",
    revokeConfirmMsg:
      "Once revoked, visitors immediately receive a 410 Gone response and cannot access the link.",
    revokeConfirmLabel: "Revoke link",
  },
} as const;

export function ShareLinkDialog({
  open,
  spaceSlug,
  targetType,
  targetPath,
  targetName,
  onClose,
}: ShareLinkDialogProps) {
  const { locale, toneLocale, t } = useI18n();
  const copy = SHARE_DIALOG_COPY[locale.toLowerCase().startsWith("zh") ? "zh" : "en"];
  const cleanTargetPath = targetPath.replace(/^\/+|\/+$/g, "");
  const displayTargetName =
    targetName?.trim() || cleanTargetPath.split("/").pop() || cleanTargetPath;

  // L0 fields (strictly <= 4 fields: expiry, password, allow_download)
  const [expiryPreset, setExpiryPreset] = useState<ExpiryPreset>("7");
  const [password, setPassword] = useState("");
  const [downloadMode, setDownloadMode] = useState<DownloadMode>("allow");

  // L2 advanced fields (inside collapsible disclosure)
  const [maxViewsInput, setMaxViewsInput] = useState("");
  const [watermarkText, setWatermarkText] = useState("");
  const [label, setLabel] = useState("");
  const [publishedOnly, setPublishedOnly] = useState(true);

  const [creating, setCreating] = useState(false);
  const [createdUrl, setCreatedUrl] = useState<string | null>(null);
  const [formError, setFormError] = useState<string | null>(null);

  const [listState, setListState] = useState<{
    key: string;
    items: ShareLinkRecord[];
    error: string | null;
    policyDisabled: boolean;
  }>({ key: "", items: [], error: null, policyDisabled: false });
  const [reloadTick, setReloadTick] = useState(0);

  const [pendingRevoke, setPendingRevoke] = useState<ShareLinkRecord | null>(null);
  const [revoking, setRevoking] = useState(false);

  const listCtrlRef = useRef<AbortController | null>(null);

  const openKey = open ? `${spaceSlug}:${targetType}:${cleanTargetPath}` : "";
  const requestKey = open ? `${openKey}:${reloadTick}` : "";
  const [prevOpenKey, setPrevOpenKey] = useState("");
  if (openKey !== prevOpenKey) {
    setPrevOpenKey(openKey);
    if (openKey) {
      setExpiryPreset("7");
      setPassword("");
      setDownloadMode("allow");
      setMaxViewsInput("");
      setWatermarkText("");
      setLabel("");
      setPublishedOnly(true);
      setCreatedUrl(null);
      setFormError(null);
    }
  }

  useEffect(() => {
    if (!open || !requestKey) return;
    listCtrlRef.current?.abort();
    const ctrl = new AbortController();
    listCtrlRef.current = ctrl;
    const key = requestKey;

    requestJSON<ListShareLinksResponse>(`/api/v1/spaces/${encodeURIComponent(spaceSlug)}/shares`, {
      signal: ctrl.signal,
    })
      .then((res) => {
        if (ctrl.signal.aborted) return;
        const filtered = (res.items ?? []).filter(
          (item) => item.target_path === cleanTargetPath || !cleanTargetPath,
        );
        setListState({ key, items: filtered, error: null, policyDisabled: false });
      })
      .catch((err: unknown) => {
        if (ctrl.signal.aborted || isAbortError(err)) return;
        setListState({
          key,
          items: [],
          error: formatHumanError(err, t).message,
          policyDisabled: err instanceof ApiError && err.status === 403,
        });
      });

    return () => {
      ctrl.abort();
    };
  }, [cleanTargetPath, open, requestKey, spaceSlug, t]);

  const loadingList = open && listState.key !== requestKey;
  const items = listState.key.startsWith(`${openKey}:`) ? listState.items : [];
  const listError = listState.key === requestKey ? listState.error : null;

  const expiryOptions = useMemo(
    () => [
      { value: "7" as const, label: copy.days7 },
      { value: "30" as const, label: copy.days30 },
      { value: "never" as const, label: copy.noExpiry },
    ],
    [copy],
  );

  const downloadOptions = useMemo(
    () => [
      { value: "allow" as const, label: copy.allowDownload },
      { value: "readonly" as const, label: copy.previewOnly },
    ],
    [copy],
  );

  const handleCreate = async (e: React.FormEvent) => {
    e.preventDefault();
    if (creating) return;
    setCreating(true);
    setFormError(null);
    try {
      const parsedMaxViews = maxViewsInput.trim() ? Number.parseInt(maxViewsInput.trim(), 10) : 0;
      if (maxViewsInput.trim() && (!Number.isFinite(parsedMaxViews) || parsedMaxViews <= 0)) {
        setFormError(copy.maxViewsError);
        setCreating(false);
        return;
      }
      const days = expiryPreset === "never" ? undefined : Number.parseInt(expiryPreset, 10);
      const res = await requestJSON<CreateShareLinkResponse>(
        `/api/v1/spaces/${encodeURIComponent(spaceSlug)}/shares`,
        {
          method: "POST",
          body: JSON.stringify({
            target_type: targetType,
            target_path: cleanTargetPath,
            title: displayTargetName,
            allow_download: downloadMode === "allow",
            published_only: targetType === "folder" ? true : publishedOnly,
            ...(password.trim() ? { password: password.trim() } : {}),
            ...(days ? { expires_in_days: days } : {}),
            ...(parsedMaxViews > 0 ? { max_views: parsedMaxViews } : {}),
            ...(watermarkText.trim() ? { watermark_text: watermarkText.trim() } : {}),
            ...(label.trim() ? { label: label.trim() } : {}),
          }),
        },
      );
      setCreatedUrl(buildPublicShareLinkUrl(res.token));
      setPassword("");
      setListState((prev) => ({
        ...prev,
        key: requestKey,
        items: [res.share, ...prev.items.filter((item) => item.id !== res.share.id)],
      }));
      toneToast.success(copy.createdToast);
    } catch (err: unknown) {
      setFormError(formatHumanError(err, t).message);
    } finally {
      setCreating(false);
    }
  };

  const handleConfirmRevoke = async () => {
    if (!pendingRevoke || revoking) return;
    setRevoking(true);
    setFormError(null);
    try {
      await requestJSON<{ revoked: boolean; id: string }>(
        `/api/v1/spaces/${encodeURIComponent(spaceSlug)}/shares/${encodeURIComponent(pendingRevoke.id)}`,
        { method: "DELETE" },
      );
      setListState((prev) => ({
        ...prev,
        items: prev.items.map((item) =>
          item.id === pendingRevoke.id ? { ...item, status: "revoked" } : item,
        ),
      }));
      setPendingRevoke(null);
      toneToast.success(copy.revokedToast);
    } catch (err: unknown) {
      setFormError(formatHumanError(err, t).message);
    } finally {
      setRevoking(false);
    }
  };

  const statusTone = (status: ShareLinkStatus) => {
    if (status === "active") return "success" as const;
    if (status === "revoked") return "destructive" as const;
    return "warning" as const;
  };

  const statusLabel = (status: ShareLinkStatus) => copy.status[status];

  return (
    <>
      <ToneDialog
        open={open}
        onClose={() => {
          if (!creating && !revoking) onClose();
        }}
        closeDisabled={creating || revoking}
        title={copy.title}
        description={copy.desc}
        maxWidth="lg"
        locale={toneLocale}
        footer={
          <ToneDialogAction variant="secondary" onClick={onClose} disabled={creating}>
            {t("common.close")}
          </ToneDialogAction>
        }
      >
        <div className="space-y-5 pb-4" data-slot="share-link-dialog">
          <div className="flex items-center gap-2 rounded-[var(--tone-radius-sm)] border border-[var(--tone-border)] bg-[var(--tone-bg-subtle)] px-3 py-2 text-[length:var(--tone-text-sm)] text-[var(--tone-ink)]">
            {targetType === "folder" ? (
              <Folder
                className="h-4 w-4 shrink-0 text-[var(--tone-ink-secondary)]"
                strokeWidth={TONE_ICON_STROKE}
                absoluteStrokeWidth
              />
            ) : (
              <FileText
                className="h-4 w-4 shrink-0 text-[var(--tone-ink-secondary)]"
                strokeWidth={TONE_ICON_STROKE}
                absoluteStrokeWidth
              />
            )}
            <span className="truncate font-medium">{displayTargetName}</span>
            <ToneBadge tone="neutral" size="sm">
              {targetType === "folder" ? copy.folderPublishedOnly : copy.singleFile}
            </ToneBadge>
          </div>

          {formError && (
            <ToneAlert
              tone="destructive"
              locale={toneLocale}
              dismissible
              onDismiss={() => setFormError(null)}
            >
              {formError}
            </ToneAlert>
          )}

          {createdUrl && (
            <ToneCard
              radius="md"
              variant="subtle"
              className="space-y-2.5 border-[var(--tone-accent-border)] bg-[var(--tone-accent-soft)] p-3.5"
              data-slot="share-link-created-banner"
            >
              <div className="space-y-0.5">
                <div className="text-[length:var(--tone-text-sm)] font-semibold text-[var(--tone-ink)]">
                  {copy.createdTitle}
                </div>
                <p className="text-[length:var(--tone-text-caption)] text-[var(--tone-ink-secondary)]">
                  {copy.createdHint}
                </p>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <code className="min-w-0 flex-1 truncate rounded-[var(--tone-radius-sm)] border border-[var(--tone-border)] bg-[var(--tone-bg-surface)] px-2.5 py-1.5 font-mono text-[length:var(--tone-text-xs)] text-[var(--tone-ink)]">
                  {createdUrl}
                </code>
                <ToneCopyButton
                  value={createdUrl}
                  size="sm"
                  variant="primary"
                  label={copy.copyLink}
                  copiedLabel={copy.copied}
                  locale={toneLocale}
                />
                <a
                  href={createdUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="tone-focus inline-flex h-[var(--tone-control-h-sm)] items-center gap-1.5 rounded-[var(--tone-radius-sm)] border border-[var(--tone-border)] bg-[var(--tone-bg-surface)] px-3 text-[length:var(--tone-text-sm)] font-medium text-[var(--tone-ink)] transition-colors duration-[var(--tone-dur-micro)] ease-[var(--tone-ease-out)] hover:bg-[var(--tone-bg-hover)]"
                >
                  <ExternalLink
                    className="h-3.5 w-3.5"
                    strokeWidth={TONE_ICON_STROKE}
                    absoluteStrokeWidth
                  />
                  <span>{copy.openNewTab}</span>
                </a>
              </div>
            </ToneCard>
          )}

          <form
            autoComplete="off"
            onSubmit={(e) => void handleCreate(e)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && isImeComposing(e)) e.preventDefault();
            }}
            className="space-y-4 rounded-[var(--tone-radius-md)] border border-[var(--tone-border)] bg-[var(--tone-bg-surface)] p-4"
          >
            {/* L0 core fields: strictly 3 fields (<= 4 limit) */}
            <div className="grid gap-3.5 sm:grid-cols-2">
              <div className="space-y-1.5" data-l0-field="expiry">
                <ToneLabel>{copy.expiryLabel}</ToneLabel>
                <ToneSegmentedControl
                  options={expiryOptions}
                  value={expiryPreset}
                  onChange={setExpiryPreset}
                  variant="track"
                  size="sm"
                  disabled={creating}
                  ariaLabel={copy.expiryLabel}
                  locale={toneLocale}
                />
              </div>

              <div className="space-y-1.5" data-l0-field="download">
                <ToneLabel>{copy.downloadLabel}</ToneLabel>
                <ToneSegmentedControl
                  options={downloadOptions}
                  value={downloadMode}
                  onChange={setDownloadMode}
                  variant="track"
                  size="sm"
                  disabled={creating}
                  ariaLabel={copy.downloadLabel}
                  locale={toneLocale}
                />
              </div>

              <div className="space-y-1.5 sm:col-span-2" data-l0-field="password">
                <ToneLabel htmlFor="share-link-password">{copy.passwordLabel}</ToneLabel>
                <ToneInput
                  id="share-link-password"
                  name="share-link-access-password"
                  autoComplete="new-password"
                  data-lpignore="true"
                  data-1p-ignore="true"
                  size="sm"
                  type="password"
                  togglePassword
                  disabled={creating}
                  value={password}
                  placeholder={copy.passwordPlaceholder}
                  onChange={(e) => setPassword(e.target.value)}
                />
              </div>
            </div>

            {/* L2 progressive disclosure for advanced governance controls */}
            <details className="rounded-[var(--tone-radius-sm)] border border-[var(--tone-border-subtle)] bg-[var(--tone-bg-subtle)] px-3 py-2">
              <summary className="cursor-pointer select-none text-[length:var(--tone-text-xs)] font-medium text-[var(--tone-ink-secondary)]">
                {copy.advancedSummary}
              </summary>
              <div className="mt-3 grid gap-3 sm:grid-cols-2">
                <div className="space-y-1">
                  <ToneLabel htmlFor="share-link-max-views">{copy.maxViewsLabel}</ToneLabel>
                  <ToneInput
                    id="share-link-max-views"
                    size="sm"
                    type="number"
                    min={1}
                    disabled={creating}
                    value={maxViewsInput}
                    placeholder={copy.maxViewsPlaceholder}
                    onChange={(e) => setMaxViewsInput(e.target.value)}
                  />
                </div>
                <div className="space-y-1">
                  <ToneLabel htmlFor="share-link-watermark">{copy.watermarkLabel}</ToneLabel>
                  <ToneInput
                    id="share-link-watermark"
                    size="sm"
                    disabled={creating}
                    value={watermarkText}
                    placeholder={copy.watermarkPlaceholder}
                    onChange={(e) => setWatermarkText(e.target.value)}
                  />
                </div>
                <div className="space-y-1">
                  <ToneLabel htmlFor="share-link-label">{copy.noteLabel}</ToneLabel>
                  <ToneInput
                    id="share-link-label"
                    size="sm"
                    disabled={creating}
                    value={label}
                    placeholder={copy.notePlaceholder}
                    onChange={(e) => setLabel(e.target.value)}
                  />
                </div>
                {targetType === "file" && (
                  <div className="flex items-end pb-1">
                    <label className="inline-flex cursor-pointer items-center gap-2 text-[length:var(--tone-text-xs)] text-[var(--tone-ink)]">
                      <input
                        type="checkbox"
                        checked={publishedOnly}
                        disabled={creating}
                        onChange={(e) => setPublishedOnly(e.target.checked)}
                        className="h-4 w-4 rounded border-[var(--tone-border)]"
                      />
                      <span>{copy.pinPublished}</span>
                    </label>
                  </div>
                )}
              </div>
            </details>

            <div className="flex justify-end">
              <ToneButton
                type="submit"
                variant="primary"
                size="sm"
                loading={creating}
                disabled={creating}
              >
                <Plus className="h-3.5 w-3.5" strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                {copy.createBtn}
              </ToneButton>
            </div>
          </form>

          <div className="space-y-2.5">
            <div className="text-[length:var(--tone-text-sm)] font-semibold text-[var(--tone-ink)]">
              {copy.existingTitle}
            </div>

            {listError && (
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
                {listError}
              </ToneAlert>
            )}

            {loadingList ? (
              <div className="space-y-2">
                <ToneSkeleton className="h-14 w-full" rounded="md" />
                <ToneSkeleton className="h-14 w-full" rounded="md" />
              </div>
            ) : items.length === 0 ? (
              <ToneEmptyState
                compact
                illustration="empty"
                title={copy.emptyTitle}
                description={copy.emptyDesc}
              />
            ) : (
              <ul className="space-y-2" data-slot="share-links-list">
                {items.map((item) => (
                  <li
                    key={item.id}
                    className="flex flex-wrap items-center justify-between gap-2 rounded-[var(--tone-radius-md)] border border-[var(--tone-border)] bg-[var(--tone-bg-surface)] p-3"
                  >
                    <div className="min-w-0 space-y-1">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="truncate text-[length:var(--tone-text-sm)] font-medium text-[var(--tone-ink)]">
                          {item.label || item.title || item.target_path}
                        </span>
                        <ToneBadge tone={statusTone(item.status)} size="sm">
                          {statusLabel(item.status)}
                        </ToneBadge>
                        <ToneBadge tone="neutral" size="sm">
                          {item.has_password ? (
                            <Lock
                              className="h-3 w-3"
                              strokeWidth={TONE_ICON_STROKE}
                              absoluteStrokeWidth
                            />
                          ) : (
                            <LockOpen
                              className="h-3 w-3"
                              strokeWidth={TONE_ICON_STROKE}
                              absoluteStrokeWidth
                            />
                          )}
                          {item.has_password ? copy.passwordBadge : copy.openBadge}
                        </ToneBadge>
                        {!item.allow_download && (
                          <ToneBadge tone="warning" size="sm">
                            <ShieldAlert
                              className="h-3 w-3"
                              strokeWidth={TONE_ICON_STROKE}
                              absoluteStrokeWidth
                            />
                            {copy.noDownloadBadge}
                          </ToneBadge>
                        )}
                      </div>
                      <div className="flex flex-wrap items-center gap-3 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
                        <span>
                          {copy.viewsLabel}: {item.view_count}
                          {item.max_views ? ` / ${item.max_views}` : ""}
                        </span>
                        {item.watermark.enabled && (
                          <span>
                            {copy.watermarkMeta}: {item.watermark.text}
                          </span>
                        )}
                      </div>
                    </div>

                    {item.status === "active" && (
                      <ToneButton
                        type="button"
                        variant="ghost"
                        size="xs"
                        className="text-[var(--tone-danger-ink)] hover:text-[var(--tone-danger-ink)]"
                        onClick={() => setPendingRevoke(item)}
                      >
                        <Ban
                          className="h-3.5 w-3.5"
                          strokeWidth={TONE_ICON_STROKE}
                          absoluteStrokeWidth
                        />
                        {copy.revokeBtn}
                      </ToneButton>
                    )}
                  </li>
                ))}
              </ul>
            )}
          </div>
        </div>
      </ToneDialog>

      <ToneConfirmDialog
        open={Boolean(pendingRevoke)}
        onClose={() => setPendingRevoke(null)}
        onConfirm={() => void handleConfirmRevoke()}
        title={copy.revokeConfirmTitle}
        message={copy.revokeConfirmMsg}
        confirmLabel={copy.revokeConfirmLabel}
        destructive
        loading={revoking}
        locale={toneLocale}
      />
    </>
  );
}
