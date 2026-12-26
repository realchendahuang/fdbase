"use client";
/* @tone-ui-primitive */

import {
  Archive,
  BookOpen,
  Bot,
  Cpu,
  Database,
  FileText,
  Layers,
  Paperclip,
  Plug,
  Rows3,
  Square,
  Terminal,
  Volume2,
  X,
} from "lucide-react";
import { AnimatePresence, m as motion } from "motion/react";
import * as React from "react";
import { toneCn } from "@/lib/tone-cn";
import type { ToneLocale } from "@/lib/tone-format";
import { TONE_ICON_STROKE, ToneFileIcon, ToneIconSend } from "@/components/ui/icons";
import {
  resolveToneTransition,
  TONE_DURATIONS,
  TONE_EASE_OUT,
  TONE_SPRING_SNAPPY,
} from "@/lib/tone-motion";
import { useModalStack } from "@/lib/tone-portal";
import {
  isImeComposing,
  ToneGlassSurfaceProvider,
  useIsomorphicLayoutEffect,
  useToneLocale,
  useToneMotionMode,
} from "@/lib/tone-runtime";
import { MENTION_DEBOUNCE_MS } from "@/lib/tone-ux-timings";
import { useToneVisualViewport } from "@/lib/tone-visual-viewport";
import { ToneBadge } from "@/components/ui/badge";
import { ToneButton } from "@/components/ui/button";
import {
  allocateDraftRefAlias,
  findComposerTokenSegments,
  loadComposerStash,
  materializeComposerDraft,
  popComposerStash,
  popRemovedAttachmentUndo,
  pushComposerStash,
  pushRemovedAttachmentUndo,
  resolveAtomicDeleteRange,
  scanComposerTriggerAtCaret,
  sortSlashCommandsBySource,
  type ComposerStashItem,
  type DraftRefToken,
  type RemovedAttachmentUndoEntry,
  type ToneMentionKind,
  type ToneSlashCommandSource,
} from "@/components/ui/composer-tokens";
import {
  ToneModelSwitcher,
  type ToneModelOption,
  type ToneModelParams,
} from "@/components/ui/model-switcher";
import { ToneCollapse } from "@/components/ui/presence";
import { ToneProgressRing } from "@/components/ui/progress-ring";
import { useImeGuard } from "@/components/ui/use-ime-guard";
import { useStopSendCoyoteGuard } from "@/components/ui/use-stop-send-coyote-guard";

export type { DraftRefToken, ToneMentionKind, ToneSlashCommandSource };

export interface ToneMentionChip {
  id: string;
  label: string;
  kind: ToneMentionKind;
  uri?: string;
  entityId?: string;
  snippet?: string;
}

export interface TonePromptAttachment {
  id: string;
  name: string;
  kind?: "image" | "file" | "audio";
  previewUrl?: string;
  size?: string;
}

export interface ToneSlashCommand {
  id: string;
  command: string;
  label: string;
  description?: string;
  group?: string;
  source?: ToneSlashCommandSource;
  icon?: React.ReactNode;
}

export interface ToneComposerSubmitPayload {
  rawText: string;
  materializedText: string;
  contextRefs: DraftRefToken[];
  mode: "send" | "steer" | "queue";
}

export interface ToneComposerFollowUpPayload {
  rawText: string;
  materializedText: string;
  contextRefs: DraftRefToken[];
}

export type ToneMentionSearchResult =
  | ReadonlyArray<ToneMentionChip>
  | {
      items: ReadonlyArray<ToneMentionChip>;
      visibilityScope?: "space_public" | "caller_private";
      visibilityNotice?: string;
    };

function getSlashSourceLabel(source: ToneSlashCommandSource, isZh: boolean): string {
  switch (source) {
    case "builtin":
      return isZh ? "内置" : "Built-in";
    case "skill":
      return isZh ? "技能" : "Skills";
    case "prompt":
      return isZh ? "提示词" : "Prompts";
    case "agent":
      return isZh ? "智能体" : "Agents";
    case "plugin":
      return isZh ? "插件" : "Plugins";
  }
}

function isEditableOrDialogElement(el: Element | null, ownTextarea: HTMLTextAreaElement | null) {
  if (!el) return false;
  if (el === ownTextarea) return true;
  const tag = el.tagName;
  if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return true;
  if ((el as HTMLElement).isContentEditable) return true;
  if (el.closest('[role="dialog"], [aria-modal="true"], dialog[open]')) return true;
  return false;
}

function hasOpenExternalDialog(ownTextarea: HTMLTextAreaElement | null): boolean {
  if (typeof document === "undefined") return false;
  const dialogs = document.querySelectorAll('[role="dialog"][aria-modal="true"], dialog[open]');
  for (const dialog of dialogs) {
    if (!ownTextarea || !dialog.contains(ownTextarea)) {
      return true;
    }
  }
  return false;
}

function hasNonEmptySelection(): boolean {
  if (typeof window === "undefined") return false;
  const sel = window.getSelection();
  return Boolean(sel && sel.toString().length > 0);
}

export function TonePromptComposer({
  value,
  onChange,
  onSubmit,
  onSubmitPayload,
  onSteer,
  onQueue,
  onStop,
  streaming = false,
  placeholder,
  mentions = [],
  onRemoveMention,
  refTokens,
  onRefTokensChange,
  attachments = [],
  onAddAttachment,
  onFilesAdded,
  onPasteFiles,
  accept,
  onRemoveAttachment,
  onRestoreAttachment,
  slashCommands = [],
  mentionCandidates = [],
  onSearchMentions,
  channelVisibility,
  onSelectSlashCommand,
  onSelectMention,
  onEditLastMessage,
  enableTypeToFocus = false,
  stashScopeKey,
  ghostSuggestion,
  isEditing = false,
  models,
  model,
  onModelChange,
  modelParams,
  onModelParamsChange,
  contextPercent,
  contextLabel,
  showContext = true,
  toolbarLeading,
  toolbarTrailing,
  statusSlot,
  stickyKeyboard = true,
  threadId,
  onTypingActivity,
  now,
  locale: localeProp,
  className = "",
}: {
  value: string;
  onChange: (val: string) => void;
  onSubmit: () => void;
  onSubmitPayload?: (payload: ToneComposerSubmitPayload) => void;
  onSteer?: (payload: ToneComposerFollowUpPayload) => void;
  onQueue?: (payload: ToneComposerFollowUpPayload) => void;
  onStop?: () => void;
  streaming?: boolean;
  placeholder?: string;
  mentions?: ReadonlyArray<ToneMentionChip>;
  onRemoveMention?: (id: string) => void;
  refTokens?: ReadonlyArray<DraftRefToken>;
  onRefTokensChange?: (next: DraftRefToken[]) => void;
  attachments?: ReadonlyArray<TonePromptAttachment>;
  onAddAttachment?: () => void;
  /** Optional handler invoked for dropped, pasted, or file-picker selected files. */
  onFilesAdded?: (files: File[]) => void;
  /** Backwards-compatible alias for pasted files. */
  onPasteFiles?: (files: File[]) => void;
  /** Optional `accept` attribute for the built-in hidden `<input type="file">`. */
  accept?: string;
  onRemoveAttachment?: (id: string) => void;
  onRestoreAttachment?: (attachment: TonePromptAttachment, index: number) => void;
  slashCommands?: ReadonlyArray<ToneSlashCommand>;
  mentionCandidates?: ReadonlyArray<ToneMentionChip>;
  onSearchMentions?: (
    query: string,
    opts: {
      kind?: ToneMentionKind;
      signal: AbortSignal;
      channelVisibility?: "public" | "private";
    },
  ) => Promise<ToneMentionSearchResult>;
  channelVisibility?: "public" | "private";
  onSelectSlashCommand?: (command: ToneSlashCommand) => void;
  onSelectMention?: (mention: ToneMentionChip) => void;
  /** Called when pressing ArrowUp in an empty composer to recall the last sent user prompt. */
  onEditLastMessage?: () => void;
  enableTypeToFocus?: boolean;
  stashScopeKey?: string;
  ghostSuggestion?: string;
  isEditing?: boolean;
  models?: ReadonlyArray<ToneModelOption>;
  model?: string;
  onModelChange?: (m: string) => void;
  modelParams?: ToneModelParams;
  onModelParamsChange?: (next: ToneModelParams) => void;
  /** Optional context window usage percentage (0–100). Hidden when omitted. */
  contextPercent?: number;
  contextLabel?: string;
  showContext?: boolean;
  /** Optional compact controls placed after the attachment button and before the model switcher. */
  toolbarLeading?: React.ReactNode;
  /** Optional compact controls placed after the model switcher inside the composer toolbar. */
  toolbarTrailing?: React.ReactNode;
  /** Optional subtle status indicator placed next to the submit button. */
  statusSlot?: React.ReactNode;
  stickyKeyboard?: boolean;
  /** Optional active thread identifier for isolating Stop->Send coyote windows across threads. */
  threadId?: string;
  /** Optional callback fired on composer typing activity to arm approval typing guards. */
  onTypingActivity?: () => void;
  /** Optional clock override for deterministic timing tests. */
  now?: () => number;
  locale?: ToneLocale;
  className?: string;
}) {
  const locale = useToneLocale(localeProp);
  const isZh = locale === "zh" || locale === "zh-tw";
  const motionMode = useToneMotionMode();
  const reduced = motionMode !== "normal";
  const { keyboardInset } = useToneVisualViewport({ enabled: stickyKeyboard });
  const imeGuard = useImeGuard({ now });
  const coyoteGuard = useStopSendCoyoteGuard({ streaming, threadId, now });
  const composerId = React.useId();
  const listboxId = `${composerId}-menu`;
  const stashListboxId = `${composerId}-stash-menu`;
  const textareaRef = React.useRef<HTMLTextAreaElement | null>(null);
  const mirrorRef = React.useRef<HTMLDivElement | null>(null);
  const fileInputRef = React.useRef<HTMLInputElement | null>(null);

  const [caretPos, setCaretPos] = React.useState(value.length);
  const [menuDismissedAt, setMenuDismissedAt] = React.useState<string | null>(null);
  const [activeMenuIdx, setActiveMenuIdx] = React.useState(0);
  const [isDragOver, setIsDragOver] = React.useState(false);

  // Uncontrolled fallback for refTokens
  const [internalRefTokens, setInternalRefTokens] = React.useState<DraftRefToken[]>([]);
  const activeRefTokens = refTokens ?? internalRefTokens;
  const updateRefTokens = React.useCallback(
    (next: DraftRefToken[]) => {
      if (refTokens === undefined) {
        setInternalRefTokens(next);
      }
      onRefTokensChange?.(next);
    },
    [refTokens, onRefTokensChange],
  );

  // Remote @ mention search state
  const [compositionTick, setCompositionTick] = React.useState(0);
  const [remoteMentions, setRemoteMentions] = React.useState<ReadonlyArray<ToneMentionChip>>([]);
  const [remoteVisibilityScope, setRemoteVisibilityScope] = React.useState<
    "space_public" | "caller_private" | undefined
  >(undefined);
  const [remoteVisibilityNotice, setRemoteVisibilityNotice] = React.useState<string | undefined>(
    undefined,
  );
  const [remoteSearchLoading, setRemoteSearchLoading] = React.useState(false);
  const remoteAbortRef = React.useRef<AbortController | null>(null);

  // 20-level attachment undo stack
  const [attachmentUndoStack, setAttachmentUndoStack] = React.useState<
    RemovedAttachmentUndoEntry<TonePromptAttachment>[]
  >([]);

  // Scoped draft stash
  const resolvedStashScope = stashScopeKey ?? threadId ?? "default";
  const [stashItems, setStashItems] = React.useState<ComposerStashItem[]>([]);
  const [stashPickerOpen, setStashPickerOpen] = React.useState(false);
  const [activeStashIdx, setActiveStashIdx] = React.useState(0);

  React.useEffect(() => {
    setStashItems(loadComposerStash(resolvedStashScope));
    setStashPickerOpen(false);
    setActiveStashIdx(0);
  }, [resolvedStashScope]);

  const clampedCtx =
    contextPercent !== undefined && Number.isFinite(contextPercent)
      ? Math.min(100, Math.max(0, contextPercent))
      : null;

  const canUseGhostSuggestion = Boolean(
    ghostSuggestion?.trim() &&
    !value &&
    !streaming &&
    attachments.length === 0 &&
    mentions.length === 0 &&
    activeRefTokens.length === 0 &&
    !isEditing,
  );

  const basePlaceholder =
    placeholder ??
    (isZh ? "输入任务、/ 命令或 @ 引用文件..." : "Ask, type / command, or @mention...");
  const resolvedPlaceholder = canUseGhostSuggestion
    ? `${ghostSuggestion}   Tab ⇥`
    : basePlaceholder;

  useIsomorphicLayoutEffect(() => {
    const el = textareaRef.current;
    if (!el) return;
    el.style.height = "auto";
    el.style.height = `${Math.min(Math.max(el.scrollHeight, 44), 200)}px`;
    if (mirrorRef.current) {
      mirrorRef.current.scrollTop = el.scrollTop;
      mirrorRef.current.scrollLeft = el.scrollLeft;
    }
  }, [value]);

  const tokenSegments = React.useMemo(
    () => findComposerTokenSegments(value, activeRefTokens),
    [value, activeRefTokens],
  );

  // Strictly O(tail) trigger scan at caret
  const scannedTrigger = React.useMemo(() => {
    const clampedCaret = Math.min(caretPos, value.length);
    const scanned = scanComposerTriggerAtCaret(value, clampedCaret);
    if (!scanned) return null;
    const key = `${scanned.tokenStart}:${scanned.triggerChar}${scanned.rawQuery}`;
    if (menuDismissedAt === key) return null;
    return { ...scanned, key };
  }, [caretPos, value, menuDismissedAt]);

  // 120ms debounced remote @ mention search with AbortController & IME pause
  const mentionScanKey =
    scannedTrigger?.kind === "mention"
      ? `${scannedTrigger.prefixKind ?? ""}:${scannedTrigger.query}:${channelVisibility ?? ""}`
      : null;
  const mentionQuery = scannedTrigger?.kind === "mention" ? scannedTrigger.query : "";
  const mentionPrefixKind =
    scannedTrigger?.kind === "mention" ? scannedTrigger.prefixKind : undefined;

  const isImeComposingNow = imeGuard.isComposingNow;

  React.useEffect(() => {
    if (!onSearchMentions || mentionScanKey === null) {
      remoteAbortRef.current?.abort();
      remoteAbortRef.current = null;
      setRemoteMentions((prev) => (prev.length === 0 ? prev : []));
      setRemoteVisibilityScope((prev) => (prev === undefined ? prev : undefined));
      setRemoteVisibilityNotice((prev) => (prev === undefined ? prev : undefined));
      setRemoteSearchLoading((prev) => (prev ? false : prev));
      return;
    }

    if (isImeComposingNow()) {
      return;
    }

    let cancelled = false;
    setRemoteSearchLoading(true);
    const timer = window.setTimeout(() => {
      if (cancelled || isImeComposingNow()) return;
      remoteAbortRef.current?.abort();
      const controller = new AbortController();
      remoteAbortRef.current = controller;

      void Promise.resolve(
        onSearchMentions(mentionQuery, {
          kind: mentionPrefixKind,
          signal: controller.signal,
          channelVisibility,
        }),
      )
        .then((res) => {
          if (cancelled || controller.signal.aborted) return;
          if (Array.isArray(res)) {
            setRemoteMentions(res);
            setRemoteVisibilityScope(undefined);
            setRemoteVisibilityNotice(undefined);
          } else {
            const obj = res as {
              items: ReadonlyArray<ToneMentionChip>;
              visibilityScope?: "space_public" | "caller_private";
              visibilityNotice?: string;
            };
            setRemoteMentions(obj.items ?? []);
            setRemoteVisibilityScope(obj.visibilityScope);
            setRemoteVisibilityNotice(obj.visibilityNotice);
          }
        })
        .catch(() => {
          if (cancelled || controller.signal.aborted) return;
          setRemoteMentions([]);
        })
        .finally(() => {
          if (!cancelled && !controller.signal.aborted) {
            setRemoteSearchLoading(false);
          }
        });
    }, MENTION_DEBOUNCE_MS);

    return () => {
      cancelled = true;
      window.clearTimeout(timer);
      remoteAbortRef.current?.abort();
      remoteAbortRef.current = null;
    };
  }, [
    onSearchMentions,
    mentionScanKey,
    mentionQuery,
    mentionPrefixKind,
    channelVisibility,
    compositionTick,
    isImeComposingNow,
  ]);

  const activeTrigger = React.useMemo(() => {
    if (!scannedTrigger) return null;

    if (scannedTrigger.kind === "slash" && slashCommands.length > 0) {
      const q = scannedTrigger.query.toLowerCase();
      const filtered = slashCommands.filter(
        (cmd) =>
          cmd.command.toLowerCase().includes(q) ||
          cmd.label.toLowerCase().includes(q) ||
          (cmd.description ?? "").toLowerCase().includes(q),
      );
      if (filtered.length === 0) return null;
      const items = sortSlashCommandsBySource(filtered);
      return {
        kind: "slash" as const,
        tokenStart: scannedTrigger.tokenStart,
        tokenEnd: scannedTrigger.tokenEnd,
        key: scannedTrigger.key,
        items,
      };
    }

    if (scannedTrigger.kind === "mention") {
      const q = scannedTrigger.query.toLowerCase();
      const kindFilter = scannedTrigger.prefixKind;
      const localMatches = mentionCandidates.filter((m) => {
        if (kindFilter && m.kind !== kindFilter) return false;
        if (!q) return true;
        return (
          m.label.toLowerCase().includes(q) ||
          m.kind.toLowerCase().includes(q) ||
          (m.snippet ?? "").toLowerCase().includes(q)
        );
      });

      const merged: ToneMentionChip[] = [];
      const seen = new Set<string>();
      for (const item of [...remoteMentions, ...localMatches]) {
        if (kindFilter && item.kind !== kindFilter) continue;
        const key = item.uri || `${item.kind}:${item.id}`;
        if (seen.has(key)) continue;
        seen.add(key);
        merged.push(item);
      }

      const showPublicBanner =
        channelVisibility === "public" || remoteVisibilityScope === "space_public";
      if (merged.length === 0 && !remoteSearchLoading && !showPublicBanner) {
        return null;
      }
      return {
        kind: "mention" as const,
        tokenStart: scannedTrigger.tokenStart,
        tokenEnd: scannedTrigger.tokenEnd,
        key: scannedTrigger.key,
        items: merged,
        showPublicBanner,
        visibilityNotice: remoteVisibilityNotice,
      };
    }

    return null;
  }, [
    scannedTrigger,
    slashCommands,
    mentionCandidates,
    remoteMentions,
    channelVisibility,
    remoteVisibilityScope,
    remoteVisibilityNotice,
    remoteSearchLoading,
  ]);

  React.useEffect(() => {
    setActiveMenuIdx(0);
  }, [activeTrigger?.key]);

  const dispatchSubmit = React.useCallback(
    (mode: "send" | "steer" | "queue") => {
      const { materializedText, contextRefs } = materializeComposerDraft(value, activeRefTokens);
      if (mode === "steer") {
        onSteer?.({ rawText: value, materializedText, contextRefs });
        onSubmitPayload?.({ rawText: value, materializedText, contextRefs, mode: "steer" });
        return;
      }
      if (mode === "queue") {
        onQueue?.({ rawText: value, materializedText, contextRefs });
        onSubmitPayload?.({ rawText: value, materializedText, contextRefs, mode: "queue" });
        return;
      }
      onSubmitPayload?.({ rawText: value, materializedText, contextRefs, mode: "send" });
      onSubmit();
    },
    [value, activeRefTokens, onSteer, onQueue, onSubmitPayload, onSubmit],
  );

  const commitTriggerSelection = (index: number) => {
    if (!activeTrigger) return;
    const before = value.slice(0, activeTrigger.tokenStart);
    const after = value.slice(activeTrigger.tokenEnd);
    if (activeTrigger.kind === "slash") {
      const cmd = activeTrigger.items[index];
      if (!cmd) return;
      const inserted = onSelectSlashCommand ? "" : `/${cmd.command} `;
      const nextVal = `${before}${inserted}${after}`;
      onChange(nextVal);
      const nextCaret = before.length + inserted.length;
      setCaretPos(nextCaret);
      onSelectSlashCommand?.(cmd);
    } else {
      const mention = activeTrigger.items[index];
      if (!mention) return;
      if (mention.uri) {
        const { alias, reused } = allocateDraftRefAlias(
          mention.label,
          mention.uri,
          activeRefTokens,
        );
        if (!reused) {
          const nextToken: DraftRefToken = {
            alias,
            kind: mention.kind,
            uri: mention.uri,
            entityId: mention.entityId ?? mention.id,
            origin: "mention",
          };
          updateRefTokens([...activeRefTokens, nextToken]);
        }
        const inserted = `@${alias} `;
        const nextVal = `${before}${inserted}${after}`;
        onChange(nextVal);
        const nextCaret = before.length + inserted.length;
        setCaretPos(nextCaret);
        onSelectMention?.(mention);
        window.requestAnimationFrame(() => {
          const el = textareaRef.current;
          if (!el) return;
          el.focus();
          el.setSelectionRange(nextCaret, nextCaret);
        });
      } else {
        const inserted = onSelectMention ? "" : `@${mention.label} `;
        const nextVal = `${before}${inserted}${after}`;
        onChange(nextVal);
        setCaretPos(before.length + inserted.length);
        onSelectMention?.(mention);
        window.requestAnimationFrame(() => textareaRef.current?.focus());
      }
    }
    setMenuDismissedAt(null);
  };

  const renderMentionKindIcon = (kind: ToneMentionKind) => {
    const IconComp =
      kind === "file"
        ? FileText
        : kind === "kb_doc"
          ? BookOpen
          : kind === "table"
            ? Database
            : kind === "table_record"
              ? Rows3
              : kind === "ontology_type" || kind === "ontology_obj"
                ? Layers
                : kind === "skill"
                  ? Cpu
                  : kind === "plugin"
                    ? Plug
                    : kind === "agent"
                      ? Bot
                      : Terminal;
    return (
      <IconComp
        size={12}
        strokeWidth={TONE_ICON_STROKE}
        absoluteStrokeWidth
        aria-hidden="true"
        className="shrink-0 text-[var(--tone-ink-muted)]"
      />
    );
  };

  const restoreStashAt = React.useCallback(
    (index: number) => {
      const result = popComposerStash(index, resolvedStashScope);
      if (!result) return;
      setStashItems(result.remaining);
      setStashPickerOpen(false);
      onChange(result.item.text);
      updateRefTokens(result.item.refTokens);
      const nextCaret = result.item.text.length;
      setCaretPos(nextCaret);
      window.requestAnimationFrame(() => {
        const el = textareaRef.current;
        if (!el) return;
        el.focus();
        el.setSelectionRange(nextCaret, nextCaret);
      });
    },
    [resolvedStashScope, onChange, updateRefTokens],
  );

  const handleStashAction = React.useCallback(() => {
    if (value.trim().length > 0) {
      const next = pushComposerStash(
        {
          text: value,
          refTokens: [...activeRefTokens],
          createdAt: (now ?? Date.now)(),
        },
        resolvedStashScope,
      );
      setStashItems(next);
      setStashPickerOpen(false);
      onChange("");
      updateRefTokens([]);
      setCaretPos(0);
      return;
    }

    if (stashItems.length === 1) {
      restoreStashAt(0);
      return;
    }

    if (stashItems.length > 1) {
      setStashPickerOpen((prev) => !prev);
      setActiveStashIdx(0);
    }
  }, [
    value,
    activeRefTokens,
    now,
    resolvedStashScope,
    onChange,
    updateRefTokens,
    stashItems.length,
    restoreStashAt,
  ]);

  const dismissFloatingOverlay = React.useCallback(() => {
    if (activeTrigger) setMenuDismissedAt(activeTrigger.key);
    if (stashPickerOpen) setStashPickerOpen(false);
  }, [activeTrigger, stashPickerOpen]);

  useModalStack(Boolean(activeTrigger || stashPickerOpen), dismissFloatingOverlay, "floating");

  const activeOptionId = activeTrigger
    ? `${listboxId}-opt-${activeMenuIdx}`
    : stashPickerOpen
      ? `${stashListboxId}-opt-${activeStashIdx}`
      : undefined;
  const canSend = streaming ? Boolean(onStop) : value.trim().length > 0 || attachments.length > 0;
  const canAttach = Boolean(onAddAttachment || onFilesAdded);
  const canUseStash = value.trim().length > 0 || stashItems.length > 0;

  const emitFiles = React.useCallback(
    (list: FileList | null | undefined) => {
      if (!onFilesAdded || !list || list.length === 0) return;
      onFilesAdded(Array.from(list));
    },
    [onFilesAdded],
  );

  // Type-to-Focus + Global Cmd/Ctrl+V paste (yields to other inputs, dialogs, or non-empty selections)
  React.useEffect(() => {
    if (!enableTypeToFocus) return;

    const handleGlobalKeyDown = (e: KeyboardEvent) => {
      const el = textareaRef.current;
      if (!el || el.disabled) return;
      if (isEditableOrDialogElement(document.activeElement, el)) return;
      if (hasOpenExternalDialog(el)) return;
      if (hasNonEmptySelection()) return;
      if (e.ctrlKey || e.metaKey || e.altKey) return;
      if (e.key.length !== 1) return;
      if (e.isComposing || e.keyCode === 229) return;
      el.focus();
    };

    const handleGlobalPaste = (e: ClipboardEvent) => {
      const el = textareaRef.current;
      if (!el || el.disabled) return;
      if (isEditableOrDialogElement(document.activeElement, el)) return;
      if (hasOpenExternalDialog(el)) return;
      if (hasNonEmptySelection()) return;

      const files = e.clipboardData?.files;
      if (files && files.length > 0 && (onFilesAdded || onPasteFiles)) {
        e.preventDefault();
        el.focus();
        const arr = Array.from(files);
        if (onPasteFiles) {
          onPasteFiles(arr);
        } else {
          onFilesAdded?.(arr);
        }
        return;
      }

      const text = e.clipboardData?.getData("text/plain");
      if (text) {
        e.preventDefault();
        el.focus();
        const nextVal = `${value}${text}`;
        onChange(nextVal);
        const nextCaret = nextVal.length;
        setCaretPos(nextCaret);
        window.requestAnimationFrame(() => {
          el.setSelectionRange(nextCaret, nextCaret);
        });
      }
    };

    window.addEventListener("keydown", handleGlobalKeyDown);
    window.addEventListener("paste", handleGlobalPaste);
    return () => {
      window.removeEventListener("keydown", handleGlobalKeyDown);
      window.removeEventListener("paste", handleGlobalPaste);
    };
  }, [enableTypeToFocus, onFilesAdded, onPasteFiles, onChange, value]);

  const handleRemoveAttachmentClick = (att: TonePromptAttachment, idx: number) => {
    if (!onRemoveAttachment) return;
    setAttachmentUndoStack((prev) =>
      pushRemovedAttachmentUndo(prev, {
        attachment: att,
        index: idx,
        draftTextSnapshot: value,
        removedAt: (now ?? Date.now)(),
      }),
    );
    onRemoveAttachment(att.id);
  };

  const renderMirrorContent = () => {
    if (!value) return null;
    if (tokenSegments.length === 0) {
      return value.endsWith("\n") ? `${value}\u200b` : value;
    }

    const parts: React.ReactNode[] = [];
    let cursor = 0;
    for (const seg of tokenSegments) {
      if (seg.start > cursor) {
        parts.push(
          <React.Fragment key={`txt-${cursor}`}>{value.slice(cursor, seg.start)}</React.Fragment>,
        );
      }
      parts.push(
        <span
          key={`tok-${seg.start}-${seg.end}`}
          data-slot="composer-token-pill"
          data-token-type={seg.type}
          className="rounded-[var(--tone-radius-sm)] bg-[var(--tone-bg-subtle)] text-transparent ring-1 ring-[var(--tone-border)]"
        >
          {value.slice(seg.start, seg.end)}
        </span>,
      );
      cursor = seg.end;
    }
    if (cursor < value.length) {
      const tail = value.slice(cursor);
      parts.push(
        <React.Fragment key={`txt-${cursor}`}>
          {tail.endsWith("\n") ? `${tail}\u200b` : tail}
        </React.Fragment>,
      );
    }
    return parts;
  };

  return (
    <div
      data-slot="tone-prompt-composer"
      data-drag-over={isDragOver ? "true" : undefined}
      onDragOver={
        onFilesAdded
          ? (e) => {
              e.preventDefault();
              if (!isDragOver) setIsDragOver(true);
            }
          : undefined
      }
      onDragLeave={
        onFilesAdded
          ? (e) => {
              if (!e.currentTarget.contains(e.relatedTarget as Node | null)) {
                setIsDragOver(false);
              }
            }
          : undefined
      }
      onDrop={
        onFilesAdded
          ? (e) => {
              e.preventDefault();
              setIsDragOver(false);
              emitFiles(e.dataTransfer?.files);
            }
          : undefined
      }
      style={
        keyboardInset > 0
          ? { transform: "translate3d(0, calc(var(--tone-keyboard-inset, 0px) * -1), 0)" }
          : undefined
      }
      className={toneCn(
        "tone-card relative overflow-visible p-3.5 transition-[border-color,box-shadow,transform] duration-[var(--tone-dur-micro)] focus-within:border-[var(--tone-control-accent)] focus-within:shadow-[var(--tone-shadow-input-focus)]",
        isDragOver && "border-[var(--tone-accent)] ring-1 ring-[var(--tone-ring)]",
        className,
      )}
    >
      {onFilesAdded && (
        <input
          ref={fileInputRef}
          type="file"
          multiple
          accept={accept}
          tabIndex={-1}
          aria-hidden="true"
          className="hidden"
          onChange={(e) => {
            emitFiles(e.currentTarget.files);
            e.currentTarget.value = "";
          }}
        />
      )}

      {/* Floating / Slash Command & @ Mention Completion Menu */}
      <AnimatePresence>
        {activeTrigger && (
          <motion.div
            key={`trigger-${activeTrigger.kind}`}
            id={listboxId}
            role="listbox"
            aria-label={
              activeTrigger.kind === "slash"
                ? isZh
                  ? "斜杠命令"
                  : "Slash commands"
                : isZh
                  ? "引用候选项"
                  : "Mention suggestions"
            }
            data-tone-glass-host=""
            data-tone-glass-surface="true"
            data-tone-glass-overlay="true"
            initial={reduced ? { opacity: 0 } : { opacity: 0, y: 6, scale: 0.98 }}
            animate={{ opacity: 1, y: 0, scale: 1 }}
            exit={reduced ? { opacity: 0 } : { opacity: 0, y: 4, scale: 0.98 }}
            transition={resolveToneTransition(
              {
                ...TONE_SPRING_SNAPPY,
                opacity: { duration: TONE_DURATIONS.control, ease: TONE_EASE_OUT },
              },
              motionMode,
            )}
            className="tone-glass-floating absolute inset-x-0 bottom-full z-[var(--tone-z-popover)] mb-2 overflow-hidden rounded-[var(--tone-radius-lg)] border"
          >
            <ToneGlassSurfaceProvider tier="floating">
              <div className="tone-scrollbar relative z-10 max-h-56 overflow-y-auto rounded-[inherit] p-1.5">
                <div className="px-2 py-1 text-[length:var(--tone-text-sm)] font-medium text-[var(--tone-ink-muted)]">
                  {activeTrigger.kind === "slash"
                    ? isZh
                      ? "命令 (/)"
                      : "Commands (/)"
                    : isZh
                      ? "引用 (@)"
                      : "Mentions (@)"}
                </div>

                {activeTrigger.kind === "mention" && activeTrigger.showPublicBanner && (
                  <div
                    data-slot="composer-visibility-banner"
                    className="mx-1.5 mb-1.5 rounded-[var(--tone-radius-sm)] border border-[var(--tone-border)] bg-[var(--tone-bg-subtle)] px-2.5 py-1 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]"
                  >
                    {activeTrigger.visibilityNotice ??
                      (isZh
                        ? "仅显示本空间全员可见的资料"
                        : "Showing workspace-public references only")}
                  </div>
                )}

                {activeTrigger.kind === "slash" ? (
                  activeTrigger.items.map((cmd, idx) => {
                    const active = idx === activeMenuIdx;
                    const groupLabel =
                      cmd.group ?? (cmd.source ? getSlashSourceLabel(cmd.source, isZh) : undefined);
                    const prev = idx > 0 ? activeTrigger.items[idx - 1] : undefined;
                    const prevGroupLabel =
                      prev?.group ??
                      (prev?.source ? getSlashSourceLabel(prev.source, isZh) : undefined);
                    const showGroupHeader = Boolean(groupLabel && groupLabel !== prevGroupLabel);
                    return (
                      <React.Fragment key={cmd.id}>
                        {showGroupHeader && (
                          <div className="px-2 pt-1.5 pb-0.5 text-[length:var(--tone-text-xs)] font-medium text-[var(--tone-ink-faint)]">
                            {groupLabel}
                          </div>
                        )}
                        <button
                          id={`${listboxId}-opt-${idx}`}
                          type="button"
                          data-slot="composer-option"
                          data-source={cmd.source}
                          role="option"
                          tabIndex={-1}
                          aria-selected={active}
                          onMouseEnter={() => setActiveMenuIdx(idx)}
                          onMouseDown={(e) => {
                            e.preventDefault();
                            commitTriggerSelection(idx);
                          }}
                          className={toneCn(
                            "flex w-full cursor-pointer items-center justify-between gap-2 rounded-[var(--tone-radius-md)] px-2.5 py-1.5 text-start transition-colors duration-[var(--tone-dur-micro)] ease-[var(--tone-ease-out)] [@media(hover:none),(pointer:coarse)]:min-h-[44px]",
                            active
                              ? "tone-nav-item-active"
                              : "text-[var(--tone-ink-secondary)] hover:bg-[var(--tone-bg-hover)]",
                          )}
                        >
                          <span className="flex min-w-0 items-center gap-2">
                            {cmd.icon && (
                              <span className="shrink-0 text-[var(--tone-ink-muted)]">
                                {cmd.icon}
                              </span>
                            )}
                            <span
                              style={{ fontFamily: "var(--tone-font-mono)" }}
                              className="shrink-0 text-[length:var(--tone-text-sm)] font-semibold text-[var(--tone-ink)]"
                            >
                              /{cmd.command}
                            </span>
                            <span className="truncate text-[length:var(--tone-text-sm)] text-[var(--tone-ink-muted)]">
                              {cmd.description ?? cmd.label}
                            </span>
                          </span>
                        </button>
                      </React.Fragment>
                    );
                  })
                ) : activeTrigger.items.length === 0 ? (
                  <div className="px-2.5 py-2 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
                    {remoteSearchLoading
                      ? isZh
                        ? "正在检索引用..."
                        : "Searching references..."
                      : isZh
                        ? "未找到匹配资料"
                        : "No matching references"}
                  </div>
                ) : (
                  activeTrigger.items.map((m, idx) => {
                    const active = idx === activeMenuIdx;
                    return (
                      <button
                        key={m.id}
                        id={`${listboxId}-opt-${idx}`}
                        type="button"
                        data-slot="composer-option"
                        role="option"
                        tabIndex={-1}
                        aria-selected={active}
                        onMouseEnter={() => setActiveMenuIdx(idx)}
                        onMouseDown={(e) => {
                          e.preventDefault();
                          commitTriggerSelection(idx);
                        }}
                        className={toneCn(
                          "flex w-full cursor-pointer items-center justify-between gap-2 rounded-[var(--tone-radius-md)] px-2.5 py-1.5 text-start transition-colors duration-[var(--tone-dur-micro)] ease-[var(--tone-ease-out)] [@media(hover:none),(pointer:coarse)]:min-h-[44px]",
                          active
                            ? "tone-nav-item-active"
                            : "text-[var(--tone-ink-secondary)] hover:bg-[var(--tone-bg-hover)]",
                        )}
                      >
                        <span className="flex min-w-0 items-center gap-2">
                          {renderMentionKindIcon(m.kind)}
                          <span className="min-w-0 truncate">
                            <span
                              style={{ fontFamily: "var(--tone-font-mono)" }}
                              className="text-[length:var(--tone-text-sm)] font-medium text-[var(--tone-ink)]"
                            >
                              {m.label}
                            </span>
                            {m.snippet && (
                              <span className="ms-2 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
                                {m.snippet}
                              </span>
                            )}
                          </span>
                        </span>
                        <span className="shrink-0 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
                          {m.kind}
                        </span>
                      </button>
                    );
                  })
                )}
              </div>
            </ToneGlassSurfaceProvider>
          </motion.div>
        )}
      </AnimatePresence>

      {/* Floating Draft Stash Picker (>1 stashed items) */}
      <AnimatePresence>
        {stashPickerOpen && !activeTrigger && stashItems.length > 0 && (
          <motion.div
            key="composer-stash-picker"
            id={stashListboxId}
            role="listbox"
            aria-label={isZh ? "暂存草稿" : "Stashed drafts"}
            data-slot="composer-stash-picker"
            data-tone-glass-host=""
            data-tone-glass-surface="true"
            data-tone-glass-overlay="true"
            initial={reduced ? { opacity: 0 } : { opacity: 0, y: 6, scale: 0.98 }}
            animate={{ opacity: 1, y: 0, scale: 1 }}
            exit={reduced ? { opacity: 0 } : { opacity: 0, y: 4, scale: 0.98 }}
            transition={resolveToneTransition(
              {
                ...TONE_SPRING_SNAPPY,
                opacity: { duration: TONE_DURATIONS.control, ease: TONE_EASE_OUT },
              },
              motionMode,
            )}
            className="tone-glass-floating absolute inset-x-0 bottom-full z-[var(--tone-z-popover)] mb-2 overflow-hidden rounded-[var(--tone-radius-lg)] border"
          >
            <ToneGlassSurfaceProvider tier="floating">
              <div className="tone-scrollbar relative z-10 max-h-56 overflow-y-auto rounded-[inherit] p-1.5">
                <div className="px-2 py-1 text-[length:var(--tone-text-sm)] font-medium text-[var(--tone-ink-muted)]">
                  {isZh
                    ? `暂存草稿 (${stashItems.length})`
                    : `Stashed drafts (${stashItems.length})`}
                </div>
                {stashItems.map((item, idx) => {
                  const active = idx === activeStashIdx;
                  return (
                    <button
                      key={item.id}
                      id={`${stashListboxId}-opt-${idx}`}
                      type="button"
                      data-slot="composer-stash-option"
                      role="option"
                      tabIndex={-1}
                      aria-selected={active}
                      onMouseEnter={() => setActiveStashIdx(idx)}
                      onMouseDown={(e) => {
                        e.preventDefault();
                        restoreStashAt(idx);
                      }}
                      className={toneCn(
                        "flex w-full cursor-pointer items-center justify-between gap-2 rounded-[var(--tone-radius-md)] px-2.5 py-1.5 text-start transition-colors duration-[var(--tone-dur-micro)] ease-[var(--tone-ease-out)] [@media(hover:none),(pointer:coarse)]:min-h-[44px]",
                        active
                          ? "tone-nav-item-active"
                          : "text-[var(--tone-ink-secondary)] hover:bg-[var(--tone-bg-hover)]",
                      )}
                    >
                      <span className="min-w-0 truncate text-[length:var(--tone-text-sm)] text-[var(--tone-ink)]">
                        {item.text}
                      </span>
                      {item.refTokens.length > 0 && (
                        <span className="tone-tabular shrink-0 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
                          @{item.refTokens.length}
                        </span>
                      )}
                    </button>
                  );
                })}
              </div>
            </ToneGlassSurfaceProvider>
          </motion.div>
        )}
      </AnimatePresence>

      {/* Multimodal Attachments Bar */}
      <ToneCollapse open={attachments.length > 0} unmountOnExit>
        <div className="mb-2 flex flex-wrap items-center gap-2">
          <AnimatePresence mode="popLayout" initial={false}>
            {attachments.map((att, idx) => (
              <motion.div
                key={att.id}
                layout={reduced ? false : "position"}
                initial={reduced ? { opacity: 0 } : { opacity: 0, scale: 0.9 }}
                animate={{ opacity: 1, scale: 1 }}
                exit={reduced ? { opacity: 0 } : { opacity: 0, scale: 0.9 }}
                transition={resolveToneTransition(TONE_SPRING_SNAPPY, motionMode)}
                className="group relative inline-flex max-w-[200px] items-center gap-2 rounded-[var(--tone-radius-md)] bg-[var(--tone-bg-subtle)] p-1 pe-2 text-[length:var(--tone-text-sm)] text-[var(--tone-ink-secondary)]"
              >
                {att.kind === "image" && att.previewUrl ? (
                  <img
                    src={att.previewUrl}
                    alt={att.name}
                    className="h-7 w-7 shrink-0 rounded-[var(--tone-radius-sm)] object-cover"
                  />
                ) : (
                  <span className="flex h-7 w-7 shrink-0 items-center justify-center rounded-[var(--tone-radius-sm)] bg-[var(--tone-bg-surface)] text-[var(--tone-ink-muted)]">
                    {att.kind === "audio" ? (
                      <Volume2 size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                    ) : (
                      <ToneFileIcon
                        fileName={att.name}
                        aria-hidden="true"
                        className="h-4 w-4 shrink-0"
                      />
                    )}
                  </span>
                )}
                <div className="min-w-0 flex-1">
                  <div className="truncate font-medium text-[var(--tone-ink)]">{att.name}</div>
                  {att.size && (
                    <div className="tone-tabular text-[length:var(--tone-text-sm)] text-[var(--tone-ink-muted)]">
                      {att.size}
                    </div>
                  )}
                </div>
                {onRemoveAttachment && (
                  <button
                    type="button"
                    data-slot="composer-chip-remove"
                    aria-label={isZh ? `移除附件 ${att.name}` : `Remove attachment ${att.name}`}
                    onClick={() => handleRemoveAttachmentClick(att, idx)}
                    className="tone-focus tone-touch-target inline-flex h-5 w-5 shrink-0 cursor-pointer items-center justify-center rounded-[var(--tone-radius-sm)] text-[var(--tone-ink-muted)] transition-colors duration-[var(--tone-dur-micro)] ease-[var(--tone-ease-out)] hover:bg-[var(--tone-bg-hover)] hover:text-[var(--tone-ink)]"
                  >
                    <X size={11} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                  </button>
                )}
              </motion.div>
            ))}
          </AnimatePresence>
        </div>
      </ToneCollapse>

      <ToneCollapse open={mentions.length > 0} unmountOnExit>
        <div className="mb-2 flex flex-wrap items-center gap-1.5">
          <AnimatePresence mode="popLayout" initial={false}>
            {mentions.map((m) => (
              <motion.span
                key={m.id}
                layout={reduced ? false : "position"}
                initial={reduced ? { opacity: 0 } : { opacity: 0, scale: 0.9 }}
                animate={{ opacity: 1, scale: 1 }}
                exit={reduced ? { opacity: 0 } : { opacity: 0, scale: 0.9 }}
                transition={resolveToneTransition(TONE_SPRING_SNAPPY, motionMode)}
                className="inline-flex"
              >
                <ToneBadge
                  tone="neutral"
                  style={{ fontFamily: "var(--tone-font-mono)" }}
                  className="gap-1.5 pe-1.5"
                >
                  {renderMentionKindIcon(m.kind)}
                  <span>{m.label}</span>
                  {onRemoveMention && (
                    <button
                      type="button"
                      data-slot="composer-chip-remove"
                      aria-label={isZh ? `移除 ${m.label}` : `Remove ${m.label}`}
                      onClick={() => onRemoveMention(m.id)}
                      className="tone-focus tone-touch-target inline-flex h-4 w-4 cursor-pointer items-center justify-center rounded-[var(--tone-radius-sm)] text-[var(--tone-ink-muted)] transition-colors duration-[var(--tone-dur-micro)] ease-[var(--tone-ease-out)] hover:text-[var(--tone-ink)] [@media(hover:none),(pointer:coarse)]:-my-1 [@media(hover:none),(pointer:coarse)]:-me-1 [@media(hover:none),(pointer:coarse)]:h-6 [@media(hover:none),(pointer:coarse)]:w-6"
                    >
                      <X size={11} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                    </button>
                  )}
                </ToneBadge>
              </motion.span>
            ))}
          </AnimatePresence>
        </div>
      </ToneCollapse>

      {/* Pure <textarea> + Lightweight Scroll-Synced Mirror Capsule Overlay */}
      <div data-slot="composer-editor-wrap" className="relative">
        <div
          ref={mirrorRef}
          aria-hidden="true"
          data-slot="composer-token-mirror"
          style={{ fontFamily: "var(--tone-font-sans)" }}
          className="pointer-events-none absolute inset-0 z-0 max-h-[200px] min-h-[44px] w-full overflow-hidden whitespace-pre-wrap break-words text-[16px] leading-relaxed text-transparent select-none sm:text-[length:var(--tone-text-base)]"
        >
          {renderMirrorContent()}
        </div>

        <textarea
          ref={textareaRef}
          rows={2}
          role="combobox"
          aria-label={resolvedPlaceholder}
          aria-expanded={Boolean(activeTrigger || stashPickerOpen)}
          aria-controls={activeTrigger ? listboxId : stashPickerOpen ? stashListboxId : undefined}
          aria-activedescendant={activeOptionId}
          aria-autocomplete="list"
          value={value}
          onCompositionStart={imeGuard.onCompositionStart}
          onCompositionEnd={() => {
            imeGuard.onCompositionEnd();
            setCompositionTick((t) => t + 1);
          }}
          onScroll={(e) => {
            if (mirrorRef.current) {
              mirrorRef.current.scrollTop = e.currentTarget.scrollTop;
              mirrorRef.current.scrollLeft = e.currentTarget.scrollLeft;
            }
          }}
          onChange={(e) => {
            onTypingActivity?.();
            const nextValue = e.target.value;
            onChange(nextValue);
            setCaretPos(e.target.selectionStart ?? nextValue.length);
            setMenuDismissedAt(null);
            if (stashPickerOpen) setStashPickerOpen(false);
          }}
          onSelect={(e) => {
            setCaretPos(e.currentTarget.selectionStart ?? e.currentTarget.value.length);
          }}
          onPaste={
            onFilesAdded || onPasteFiles
              ? (e) => {
                  const files = e.clipboardData?.files;
                  if (files && files.length > 0) {
                    const arr = Array.from(files);
                    if (onPasteFiles) {
                      e.preventDefault();
                      onPasteFiles(arr);
                    } else {
                      emitFiles(files);
                    }
                  }
                }
              : undefined
          }
          onKeyDown={(e) => {
            if (e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) {
              onTypingActivity?.();
            }
            if (isImeComposing(e) || imeGuard.isBlockedByIme(e)) return;

            // Stash shortcuts (Cmd/Ctrl+S ONLY when textarea is focused, plus Alt+Shift+S)
            const lowerKey = e.key.toLowerCase();
            if ((e.metaKey || e.ctrlKey) && !e.shiftKey && !e.altKey && lowerKey === "s") {
              e.preventDefault();
              handleStashAction();
              return;
            }
            if (e.altKey && e.shiftKey && !e.metaKey && !e.ctrlKey && lowerKey === "s") {
              e.preventDefault();
              handleStashAction();
              return;
            }

            // 20-level Attachment Undo (Cmd/Ctrl+Z ONLY when draftTextSnapshot === value)
            if (
              (e.metaKey || e.ctrlKey) &&
              !e.shiftKey &&
              !e.altKey &&
              lowerKey === "z" &&
              onRestoreAttachment
            ) {
              const undoResult = popRemovedAttachmentUndo(attachmentUndoStack, value);
              if (undoResult) {
                e.preventDefault();
                setAttachmentUndoStack(undoResult.nextStack);
                onRestoreAttachment(undoResult.restored.attachment, undoResult.restored.index);
                return;
              }
            }

            // Stash picker keyboard navigation
            if (stashPickerOpen && stashItems.length > 0 && !activeTrigger) {
              if (
                e.key === "ArrowDown" ||
                (e.ctrlKey && !e.metaKey && !e.altKey && lowerKey === "n") ||
                (e.key === "Tab" && !e.shiftKey)
              ) {
                e.preventDefault();
                setActiveStashIdx((prev) => (prev + 1) % stashItems.length);
                return;
              }
              if (
                e.key === "ArrowUp" ||
                (e.ctrlKey && !e.metaKey && !e.altKey && lowerKey === "p") ||
                (e.key === "Tab" && e.shiftKey)
              ) {
                e.preventDefault();
                setActiveStashIdx((prev) => (prev - 1 + stashItems.length) % stashItems.length);
                return;
              }
              if (e.key === "Enter") {
                e.preventDefault();
                restoreStashAt(activeStashIdx);
                return;
              }
              if (e.key === "Escape") {
                e.preventDefault();
                setStashPickerOpen(false);
                return;
              }
            }

            // Active / or @ menu keyboard navigation (Arrow, Ctrl+N/P, Tab/Shift+Tab, Enter, Esc)
            if (activeTrigger) {
              const itemCount = activeTrigger.items.length;
              if (
                itemCount > 0 &&
                (e.key === "ArrowDown" ||
                  (e.ctrlKey && !e.metaKey && !e.altKey && lowerKey === "n") ||
                  (e.key === "Tab" && !e.shiftKey))
              ) {
                e.preventDefault();
                setActiveMenuIdx((prev) => (prev + 1) % itemCount);
                return;
              }
              if (
                itemCount > 0 &&
                (e.key === "ArrowUp" ||
                  (e.ctrlKey && !e.metaKey && !e.altKey && lowerKey === "p") ||
                  (e.key === "Tab" && e.shiftKey))
              ) {
                e.preventDefault();
                setActiveMenuIdx((prev) => (prev - 1 + itemCount) % itemCount);
                return;
              }
              if (e.key === "Enter" && itemCount > 0) {
                e.preventDefault();
                commitTriggerSelection(activeMenuIdx);
                return;
              }
              if (e.key === "Escape") {
                e.preventDefault();
                setMenuDismissedAt(activeTrigger.key);
                return;
              }
            }

            // Atomic Backspace / Delete for @alias token segments
            if (
              (e.key === "Backspace" || e.key === "Delete") &&
              !e.metaKey &&
              !e.ctrlKey &&
              !e.altKey &&
              tokenSegments.length > 0
            ) {
              const selStart = e.currentTarget.selectionStart;
              const selEnd = e.currentTarget.selectionEnd;
              if (selStart !== null && selEnd !== null && selStart === selEnd) {
                const atomicRange = resolveAtomicDeleteRange(value, selStart, e.key, tokenSegments);
                if (atomicRange) {
                  e.preventDefault();
                  const nextVal = value.slice(0, atomicRange.start) + value.slice(atomicRange.end);
                  onChange(nextVal);
                  setCaretPos(atomicRange.start);
                  const remainingSegments = findComposerTokenSegments(nextVal, activeRefTokens);
                  const remainingUris = new Set(remainingSegments.map((s) => s.token.uri));
                  const remainingAliases = new Set(remainingSegments.map((s) => s.token.alias));
                  const prunedTokens = activeRefTokens.filter(
                    (tok) =>
                      tok !== atomicRange.removedToken ||
                      remainingUris.has(tok.uri) ||
                      remainingAliases.has(tok.alias),
                  );
                  if (prunedTokens.length !== activeRefTokens.length) {
                    updateRefTokens(prunedTokens);
                  }
                  window.requestAnimationFrame(() => {
                    const el = textareaRef.current;
                    if (!el) return;
                    el.setSelectionRange(atomicRange.start, atomicRange.start);
                  });
                  return;
                }
              }
            }

            // Ghost follow-up Tab acceptance (zero reflow)
            if (e.key === "Tab" && !e.shiftKey && canUseGhostSuggestion && ghostSuggestion) {
              e.preventDefault();
              onChange(ghostSuggestion);
              const nextCaret = ghostSuggestion.length;
              setCaretPos(nextCaret);
              window.requestAnimationFrame(() => {
                const el = textareaRef.current;
                if (!el) return;
                el.setSelectionRange(nextCaret, nextCaret);
              });
              return;
            }

            if (!activeTrigger && e.key === "ArrowUp" && !value && onEditLastMessage) {
              e.preventDefault();
              onEditLastMessage();
              return;
            }

            if (e.key === "Escape" && streaming && onStop) {
              e.preventDefault();
              coyoteGuard.markManualStop();
              onStop();
              return;
            }

            if (e.key === "Enter" && !e.shiftKey) {
              if (streaming) {
                if (value.trim() || attachments.length > 0) {
                  if ((e.metaKey || e.ctrlKey || e.altKey) && onQueue) {
                    e.preventDefault();
                    dispatchSubmit("queue");
                    return;
                  }
                  if (!e.metaKey && !e.ctrlKey && !e.altKey && onSteer) {
                    e.preventDefault();
                    dispatchSubmit("steer");
                    return;
                  }
                }
                return;
              }
              e.preventDefault();
              if (
                coyoteGuard.canTriggerKeyboardSubmit() &&
                (value.trim() || attachments.length > 0)
              ) {
                dispatchSubmit("send");
              }
            }
          }}
          placeholder={resolvedPlaceholder}
          style={{ fontFamily: "var(--tone-font-sans)" }}
          className="tone-input-focus tone-scrollbar tone-field-autosize relative z-10 max-h-[200px] min-h-[44px] w-full resize-none overflow-y-auto bg-transparent text-[16px] leading-relaxed text-[var(--tone-ink)] outline-none placeholder:text-[var(--tone-ink-faint)] sm:text-[length:var(--tone-text-base)]"
        />
      </div>

      <div className="mt-2 flex items-end justify-between gap-1.5 pt-1">
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-1">
          {canAttach && (
            <ToneButton
              variant="ghost"
              size="icon-sm"
              className="tone-touch-target"
              onClick={() => {
                if (onAddAttachment) {
                  onAddAttachment();
                } else if (fileInputRef.current) {
                  fileInputRef.current.click();
                }
              }}
              aria-label={isZh ? "添加附件" : "Add attachment"}
              title={isZh ? "添加附件" : "Add attachment"}
            >
              <Paperclip size={14} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
            </ToneButton>
          )}
          {canUseStash && (
            <ToneButton
              variant="ghost"
              size={stashItems.length > 0 ? "xs" : "icon-sm"}
              data-slot="composer-stash-button"
              className="tone-touch-target gap-1"
              onClick={handleStashAction}
              aria-label={
                value.trim().length > 0
                  ? isZh
                    ? "暂存草稿"
                    : "Stash draft"
                  : isZh
                    ? `恢复暂存草稿 (${stashItems.length})`
                    : `Restore stashed draft (${stashItems.length})`
              }
              title={
                value.trim().length > 0
                  ? isZh
                    ? "暂存草稿 (Cmd/Ctrl+S)"
                    : "Stash draft (Cmd/Ctrl+S)"
                  : isZh
                    ? "恢复暂存草稿 (Cmd/Ctrl+S)"
                    : "Restore stashed draft (Cmd/Ctrl+S)"
              }
            >
              <Archive size={14} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
              {stashItems.length > 0 && (
                <span className="tone-tabular text-[length:var(--tone-text-xs)]">
                  {stashItems.length}
                </span>
              )}
            </ToneButton>
          )}
          {toolbarLeading}
          {models && model && onModelChange && (
            <ToneModelSwitcher
              size="sm"
              side="top"
              triggerVariant="ghost"
              models={models}
              value={model}
              onValueChange={onModelChange}
              params={modelParams}
              onParamsChange={onModelParamsChange}
              locale={locale}
              ariaLabel={isZh ? "选择模型" : "Select model"}
            />
          )}
          {toolbarTrailing}
          {showContext && clampedCtx !== null && (
            <span
              title={
                contextLabel
                  ? `${contextLabel} ${clampedCtx}%`
                  : isZh
                    ? `上下文 ${clampedCtx}%`
                    : `Context ${clampedCtx}%`
              }
              className="tone-tabular inline-flex shrink-0 items-center gap-1.5 rounded-[var(--tone-radius-sm)] px-1.5 py-1 text-[length:var(--tone-text-sm)] font-medium text-[var(--tone-ink-muted)] sm:px-2"
            >
              <ToneProgressRing
                value={clampedCtx}
                size="xs"
                tone={clampedCtx > 80 ? "warning" : "accent"}
                label={
                  contextLabel
                    ? `${contextLabel} ${clampedCtx}%`
                    : isZh
                      ? `上下文 ${clampedCtx}%`
                      : `Context ${clampedCtx}%`
                }
                locale={locale}
              />
              <span className="hidden sm:inline">
                {contextLabel ? `${contextLabel} ${clampedCtx}%` : `${clampedCtx}%`}
              </span>
              <span className="sm:hidden">{clampedCtx}%</span>
            </span>
          )}
        </div>

        <div className="ms-auto flex shrink-0 items-center gap-1.5">
          {statusSlot}
          <ToneButton
            variant="primary"
            size="icon-sm"
            className="tone-touch-target"
            onClick={() => {
              if (streaming) {
                coyoteGuard.markManualStop();
                onStop?.();
                return;
              }
              if (!coyoteGuard.canTriggerPointerSubmit()) return;
              dispatchSubmit("send");
            }}
            disabled={!canSend}
            aria-label={streaming ? (isZh ? "停止" : "Stop") : isZh ? "发送" : "Send"}
          >
            <AnimatePresence mode="popLayout" initial={false}>
              {streaming ? (
                <motion.span
                  key="stop"
                  initial={reduced ? { opacity: 0 } : { opacity: 0, scale: 0.78 }}
                  animate={{ opacity: 1, scale: 1 }}
                  exit={reduced ? { opacity: 0 } : { opacity: 0, scale: 0.78 }}
                  transition={resolveToneTransition(
                    { duration: TONE_DURATIONS.micro, ease: TONE_EASE_OUT },
                    motionMode,
                  )}
                  className="inline-flex items-center justify-center"
                >
                  <Square
                    size={12}
                    strokeWidth={TONE_ICON_STROKE}
                    absoluteStrokeWidth
                    fill="currentColor"
                  />
                </motion.span>
              ) : (
                <motion.span
                  key="send"
                  initial={reduced ? { opacity: 0 } : { opacity: 0, scale: 0.78 }}
                  animate={{ opacity: 1, scale: 1 }}
                  exit={reduced ? { opacity: 0 } : { opacity: 0, scale: 0.78 }}
                  transition={resolveToneTransition(
                    { duration: TONE_DURATIONS.micro, ease: TONE_EASE_OUT },
                    motionMode,
                  )}
                  className="inline-flex items-center justify-center"
                >
                  <ToneIconSend size={14} />
                </motion.span>
              )}
            </AnimatePresence>
          </ToneButton>
        </div>
      </div>
    </div>
  );
}
