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
import { ToneBadge } from "@/components/ui/badge";
import { ToneButton } from "@/components/ui/button";
import {
  COMPOSER_UI_COPY,
  filterAndSortSlashCommands,
  findComposerTokenSegments,
  getSlashSourceLabel,
  hasNonEmptySelection,
  hasOpenExternalDialog,
  isComposerStashShortcut,
  isComposerUndoShortcut,
  isEditableOrDialogElement,
  loadComposerStash,
  matchComposerListNavKey,
  materializeComposerDraft,
  mergeMentionCandidates,
  normalizeMentionSearchResult,
  popComposerStash,
  popRemovedAttachmentUndo,
  pruneOrphanedDraftRefTokens,
  pushComposerStash,
  pushRemovedAttachmentUndo,
  resolveAtomicDeleteRange,
  resolveMentionInsertion,
  scanComposerTriggerAtCaret,
  type ComposerStashItem,
  type DraftRefToken,
  type RemovedAttachmentUndoEntry,
  type ToneComposerFollowUpPayload,
  type ToneComposerSubmitPayload,
  type ToneMentionChip,
  type ToneMentionKind,
  type ToneMentionSearchResult,
  type TonePromptAttachment,
  type TonePromptComposerProps,
  type ToneSlashCommand,
  type ToneSlashCommandSource,
} from "@/components/ui/composer-tokens";
import { TONE_ICON_STROKE, ToneFileIcon, ToneIconSend } from "@/components/ui/icons";
import { ToneModelSwitcher } from "@/components/ui/model-switcher";
import { ToneCollapse } from "@/components/ui/presence";
import { ToneProgressRing } from "@/components/ui/progress-ring";
import { useImeGuard } from "@/components/ui/use-ime-guard";
import { useStopSendCoyoteGuard } from "@/components/ui/use-stop-send-coyote-guard";
import { toneCn } from "@/lib/tone-cn";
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

export type {
  DraftRefToken,
  ToneComposerFollowUpPayload,
  ToneComposerSubmitPayload,
  ToneMentionChip,
  ToneMentionKind,
  ToneMentionSearchResult,
  TonePromptAttachment,
  TonePromptComposerProps,
  ToneSlashCommand,
  ToneSlashCommandSource,
};

type MentionIconComponent = React.ComponentType<{
  size?: number;
  strokeWidth?: number;
  absoluteStrokeWidth?: boolean;
  "aria-hidden"?: boolean | "true" | "false";
  className?: string;
}>;

const MENTION_KIND_ICONS: Record<ToneMentionKind, MentionIconComponent> = {
  file: FileText,
  kb_doc: BookOpen,
  table: Database,
  table_record: Rows3,
  ontology_type: Layers,
  ontology_obj: Layers,
  skill: Cpu,
  command: Terminal,
  plugin: Plug,
  agent: Bot,
};

const MENU_OPT_CLS =
  "flex w-full cursor-pointer items-center justify-between gap-2 rounded-[var(--tone-radius-md)] px-2.5 py-1.5 text-start transition-colors duration-[var(--tone-dur-micro)] ease-[var(--tone-ease-out)] [@media(hover:none),(pointer:coarse)]:min-h-[44px]";
const MENU_OPT_IDLE = "text-[var(--tone-ink-secondary)] hover:bg-[var(--tone-bg-hover)]";

function renderMentionKindIcon(kind: ToneMentionKind) {
  const IconComp = MENTION_KIND_ICONS[kind] ?? Terminal;
  return (
    <IconComp
      size={12}
      strokeWidth={TONE_ICON_STROKE}
      absoluteStrokeWidth
      aria-hidden="true"
      className="shrink-0 text-[var(--tone-ink-muted)]"
    />
  );
}

export function TonePromptComposer(props: TonePromptComposerProps) {
  const {
    value,
    onChange,
    onSubmit,
    onSubmitPayload,
    onSteer,
    onQueue,
    onStop,
    streaming = false,
    mentions = [],
    refTokens,
    onRefTokensChange,
    attachments = [],
    onFilesAdded,
    onPasteFiles,
    slashCommands = [],
    mentionCandidates = [],
    onSearchMentions,
    channelVisibility,
    enableTypeToFocus = false,
    showContext = true,
    stickyKeyboard = true,
    threadId,
    now,
  } = props;
  const locale = useToneLocale(props.locale);
  const isZh = locale === "zh" || locale === "zh-tw";
  const lang: "zh" | "en" = isZh ? "zh" : "en";
  const copy = COMPOSER_UI_COPY[lang];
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

  const [internalRefTokens, setInternalRefTokens] = React.useState<DraftRefToken[]>([]);
  const activeRefTokens = refTokens ?? internalRefTokens;
  const updateRefTokens = React.useCallback(
    (next: DraftRefToken[]) => {
      if (refTokens === undefined) setInternalRefTokens(next);
      onRefTokensChange?.(next);
    },
    [refTokens, onRefTokensChange],
  );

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

  const [attachmentUndoStack, setAttachmentUndoStack] = React.useState<
    RemovedAttachmentUndoEntry<TonePromptAttachment>[]
  >([]);

  const resolvedStashScope = props.stashScopeKey ?? threadId ?? "default";
  const [stashItems, setStashItems] = React.useState<ComposerStashItem[]>([]);
  const [stashPickerOpen, setStashPickerOpen] = React.useState(false);
  const [activeStashIdx, setActiveStashIdx] = React.useState(0);

  React.useEffect(() => {
    setStashItems(loadComposerStash(resolvedStashScope));
    setStashPickerOpen(false);
    setActiveStashIdx(0);
  }, [resolvedStashScope]);

  const clampedCtx =
    props.contextPercent !== undefined && Number.isFinite(props.contextPercent)
      ? Math.min(100, Math.max(0, props.contextPercent))
      : null;

  const canUseGhostSuggestion = Boolean(
    props.ghostSuggestion?.trim() &&
    !value &&
    !streaming &&
    attachments.length === 0 &&
    mentions.length === 0 &&
    activeRefTokens.length === 0 &&
    !props.isEditing,
  );

  const resolvedPlaceholder = canUseGhostSuggestion
    ? `${props.ghostSuggestion}   Tab ⇥`
    : (props.placeholder ?? copy.placeholder);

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

  const scannedTrigger = React.useMemo(() => {
    const clampedCaret = Math.min(caretPos, value.length);
    const scanned = scanComposerTriggerAtCaret(value, clampedCaret);
    if (!scanned) return null;
    const key = `${scanned.tokenStart}:${scanned.triggerChar}${scanned.rawQuery}`;
    return menuDismissedAt === key ? null : { ...scanned, key };
  }, [caretPos, value, menuDismissedAt]);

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
    if (isImeComposingNow()) return;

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
          const norm = normalizeMentionSearchResult(res);
          setRemoteMentions(norm.items);
          setRemoteVisibilityScope(norm.visibilityScope);
          setRemoteVisibilityNotice(norm.visibilityNotice);
        })
        .catch(() => {
          if (!cancelled && !controller.signal.aborted) setRemoteMentions([]);
        })
        .finally(() => {
          if (!cancelled && !controller.signal.aborted) setRemoteSearchLoading(false);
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
      const items = filterAndSortSlashCommands(slashCommands, scannedTrigger.query);
      if (items.length === 0) return null;
      return {
        kind: "slash" as const,
        tokenStart: scannedTrigger.tokenStart,
        tokenEnd: scannedTrigger.tokenEnd,
        key: scannedTrigger.key,
        items,
      };
    }
    if (scannedTrigger.kind === "mention") {
      const items = mergeMentionCandidates(
        remoteMentions,
        mentionCandidates,
        scannedTrigger.query,
        scannedTrigger.prefixKind,
      );
      const showPublicBanner =
        channelVisibility === "public" || remoteVisibilityScope === "space_public";
      if (items.length === 0 && !remoteSearchLoading && !showPublicBanner) return null;
      return {
        kind: "mention" as const,
        tokenStart: scannedTrigger.tokenStart,
        tokenEnd: scannedTrigger.tokenEnd,
        key: scannedTrigger.key,
        items,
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
      const base = { rawText: value, ...materializeComposerDraft(value, activeRefTokens) };
      if (mode === "steer") onSteer?.(base);
      else if (mode === "queue") onQueue?.(base);
      onSubmitPayload?.({ ...base, mode });
      if (mode === "send") onSubmit();
    },
    [value, activeRefTokens, onSteer, onQueue, onSubmitPayload, onSubmit],
  );

  const commitTriggerSelection = (index: number) => {
    if (!activeTrigger) return;
    if (activeTrigger.kind === "slash") {
      const cmd = activeTrigger.items[index];
      if (!cmd) return;
      const inserted = props.onSelectSlashCommand ? "" : `/${cmd.command} `;
      const before = value.slice(0, activeTrigger.tokenStart);
      onChange(`${before}${inserted}${value.slice(activeTrigger.tokenEnd)}`);
      setCaretPos(before.length + inserted.length);
      props.onSelectSlashCommand?.(cmd);
    } else {
      const mention = activeTrigger.items[index];
      if (!mention) return;
      const ins = resolveMentionInsertion(
        value,
        activeTrigger.tokenStart,
        activeTrigger.tokenEnd,
        mention,
        activeRefTokens,
        Boolean(props.onSelectMention),
      );
      if (ins.nextTokens) updateRefTokens(ins.nextTokens);
      onChange(ins.nextValue);
      setCaretPos(ins.nextCaret);
      props.onSelectMention?.(mention);
      window.requestAnimationFrame(() => {
        const el = textareaRef.current;
        if (!el) return;
        el.focus();
        if (ins.focusCaret) el.setSelectionRange(ins.nextCaret, ins.nextCaret);
      });
    }
    setMenuDismissedAt(null);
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
        { text: value, refTokens: [...activeRefTokens], createdAt: (now ?? Date.now)() },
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
    } else if (stashItems.length > 1) {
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
  const canAttach = Boolean(props.onAddAttachment || onFilesAdded);
  const canUseStash = value.trim().length > 0 || stashItems.length > 0;

  const emitFiles = React.useCallback(
    (list: FileList | null | undefined) => {
      if (onFilesAdded && list && list.length > 0) onFilesAdded(Array.from(list));
    },
    [onFilesAdded],
  );

  React.useEffect(() => {
    if (!enableTypeToFocus) return;
    const getTarget = () => {
      const el = textareaRef.current;
      if (
        !el ||
        el.disabled ||
        isEditableOrDialogElement(document.activeElement, el) ||
        hasOpenExternalDialog(el) ||
        hasNonEmptySelection()
      )
        return null;
      return el;
    };
    const onKey = (e: KeyboardEvent) => {
      const el = getTarget();
      if (!el || e.ctrlKey || e.metaKey || e.altKey || e.key.length !== 1) return;
      if (!e.isComposing && e.keyCode !== 229) el.focus();
    };
    const onPaste = (e: ClipboardEvent) => {
      const el = getTarget();
      if (!el) return;
      const files = e.clipboardData?.files;
      if (files && files.length > 0 && (onFilesAdded || onPasteFiles)) {
        e.preventDefault();
        el.focus();
        (onPasteFiles ?? onFilesAdded)?.(Array.from(files));
        return;
      }
      const text = e.clipboardData?.getData("text/plain");
      if (!text) return;
      e.preventDefault();
      el.focus();
      const nextVal = `${value}${text}`;
      onChange(nextVal);
      setCaretPos(nextVal.length);
      window.requestAnimationFrame(() => el.setSelectionRange(nextVal.length, nextVal.length));
    };
    window.addEventListener("keydown", onKey);
    window.addEventListener("paste", onPaste);
    return () => {
      window.removeEventListener("keydown", onKey);
      window.removeEventListener("paste", onPaste);
    };
  }, [enableTypeToFocus, onFilesAdded, onPasteFiles, onChange, value]);

  const handleRemoveAttachmentClick = (att: TonePromptAttachment, idx: number) => {
    if (!props.onRemoveAttachment) return;
    setAttachmentUndoStack((prev) =>
      pushRemovedAttachmentUndo(prev, {
        attachment: att,
        index: idx,
        draftTextSnapshot: value,
        removedAt: (now ?? Date.now)(),
      }),
    );
    props.onRemoveAttachment(att.id);
  };

  const renderMirrorContent = () => {
    if (!value) return null;
    if (tokenSegments.length === 0) return value.endsWith("\n") ? `${value}\u200b` : value;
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

  const fadeScale = (scale: number, y = 0, exitY = 0) => ({
    initial: reduced ? { opacity: 0 } : { opacity: 0, scale, ...(y ? { y } : {}) },
    animate: { opacity: 1, scale: 1, ...(y ? { y: 0 } : {}) },
    exit: reduced ? { opacity: 0 } : { opacity: 0, scale, ...(exitY ? { y: exitY } : {}) },
  });
  const floatingMotion = {
    ...fadeScale(0.98, 6, 4),
    transition: resolveToneTransition(
      { ...TONE_SPRING_SNAPPY, opacity: { duration: TONE_DURATIONS.control, ease: TONE_EASE_OUT } },
      motionMode,
    ),
  };
  const chipMotion = {
    layout: (reduced ? false : "position") as false | "position",
    ...fadeScale(0.9),
    transition: resolveToneTransition(TONE_SPRING_SNAPPY, motionMode),
  };
  const sendIconMotion = {
    ...fadeScale(0.78),
    transition: resolveToneTransition(
      { duration: TONE_DURATIONS.micro, ease: TONE_EASE_OUT },
      motionMode,
    ),
  };

  const contextTitle =
    clampedCtx !== null
      ? props.contextLabel
        ? `${props.contextLabel} ${clampedCtx}%`
        : isZh
          ? `上下文 ${clampedCtx}%`
          : `Context ${clampedCtx}%`
      : "";

  const dragProps = onFilesAdded
    ? {
        onDragOver: (e: React.DragEvent) => {
          e.preventDefault();
          if (!isDragOver) setIsDragOver(true);
        },
        onDragLeave: (e: React.DragEvent) => {
          if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setIsDragOver(false);
        },
        onDrop: (e: React.DragEvent) => {
          e.preventDefault();
          setIsDragOver(false);
          emitFiles(e.dataTransfer?.files);
        },
      }
    : {};

  return (
    <div
      data-slot="tone-prompt-composer"
      data-drag-over={isDragOver ? "true" : undefined}
      {...dragProps}
      style={
        keyboardInset > 0
          ? { transform: "translate3d(0, calc(var(--tone-keyboard-inset, 0px) * -1), 0)" }
          : undefined
      }
      className={toneCn(
        "tone-card relative overflow-visible p-3.5 transition-[border-color,box-shadow,transform] duration-[var(--tone-dur-micro)] focus-within:border-[var(--tone-control-accent)] focus-within:shadow-[var(--tone-shadow-input-focus)]",
        isDragOver && "border-[var(--tone-accent)] ring-1 ring-[var(--tone-ring)]",
        props.className,
      )}
    >
      {onFilesAdded && (
        <input
          ref={fileInputRef}
          type="file"
          multiple
          accept={props.accept}
          tabIndex={-1}
          aria-hidden="true"
          className="hidden"
          onChange={(e) => {
            emitFiles(e.currentTarget.files);
            e.currentTarget.value = "";
          }}
        />
      )}

      {/* Floating Slash / Mention / Draft Stash Menu */}
      <AnimatePresence>
        {(activeTrigger || (stashPickerOpen && stashItems.length > 0)) && (
          <motion.div
            key={activeTrigger ? `trigger-${activeTrigger.kind}` : "composer-stash-picker"}
            id={activeTrigger ? listboxId : stashListboxId}
            role="listbox"
            aria-label={
              activeTrigger
                ? activeTrigger.kind === "slash"
                  ? copy.slashAria
                  : copy.mentionAria
                : copy.stashAria
            }
            data-slot={activeTrigger ? undefined : "composer-stash-picker"}
            data-tone-glass-host=""
            data-tone-glass-surface="true"
            data-tone-glass-overlay="true"
            {...floatingMotion}
            className="tone-glass-floating absolute inset-x-0 bottom-full z-[var(--tone-z-popover)] mb-2 overflow-hidden rounded-[var(--tone-radius-lg)] border"
          >
            <ToneGlassSurfaceProvider tier="floating">
              <div className="tone-scrollbar relative z-10 max-h-56 overflow-y-auto rounded-[inherit] p-1.5">
                <div className="px-2 py-1 text-[length:var(--tone-text-sm)] font-medium text-[var(--tone-ink-muted)]">
                  {activeTrigger
                    ? activeTrigger.kind === "slash"
                      ? copy.slashHeader
                      : copy.mentionHeader
                    : `${copy.stashAria} (${stashItems.length})`}
                </div>
                {activeTrigger?.kind === "mention" && activeTrigger.showPublicBanner && (
                  <div
                    data-slot="composer-visibility-banner"
                    className="mx-1.5 mb-1.5 rounded-[var(--tone-radius-sm)] border border-[var(--tone-border)] bg-[var(--tone-bg-subtle)] px-2.5 py-1 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]"
                  >
                    {activeTrigger.visibilityNotice ?? copy.publicBanner}
                  </div>
                )}
                {(() => {
                  const optBtn = (
                    id: string,
                    slot: string,
                    active: boolean,
                    onHover: () => void,
                    onPick: () => void,
                    body: React.ReactNode,
                    source?: string,
                  ) => (
                    <button
                      id={id}
                      type="button"
                      data-slot={slot}
                      data-source={source}
                      role="option"
                      tabIndex={-1}
                      aria-selected={active}
                      onMouseEnter={onHover}
                      onMouseDown={(e) => {
                        e.preventDefault();
                        onPick();
                      }}
                      className={toneCn(
                        MENU_OPT_CLS,
                        active ? "tone-nav-item-active" : MENU_OPT_IDLE,
                      )}
                    >
                      {body}
                    </button>
                  );
                  if (!activeTrigger) {
                    return stashItems.map((item, idx) => (
                      <React.Fragment key={item.id}>
                        {optBtn(
                          `${stashListboxId}-opt-${idx}`,
                          "composer-stash-option",
                          idx === activeStashIdx,
                          () => setActiveStashIdx(idx),
                          () => restoreStashAt(idx),
                          <>
                            <span className="min-w-0 truncate text-[length:var(--tone-text-sm)] text-[var(--tone-ink)]">
                              {item.text}
                            </span>
                            {item.refTokens.length > 0 && (
                              <span className="tone-tabular shrink-0 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
                                @{item.refTokens.length}
                              </span>
                            )}
                          </>,
                        )}
                      </React.Fragment>
                    ));
                  }
                  if (activeTrigger.kind === "slash") {
                    return activeTrigger.items.map((cmd, idx) => {
                      const grp =
                        cmd.group ??
                        (cmd.source ? getSlashSourceLabel(cmd.source, lang) : undefined);
                      const prev = idx > 0 ? activeTrigger.items[idx - 1] : undefined;
                      const prevGrp =
                        prev?.group ??
                        (prev?.source ? getSlashSourceLabel(prev.source, lang) : undefined);
                      return (
                        <React.Fragment key={cmd.id}>
                          {grp && grp !== prevGrp && (
                            <div className="px-2 pt-1.5 pb-0.5 text-[length:var(--tone-text-xs)] font-medium text-[var(--tone-ink-faint)]">
                              {grp}
                            </div>
                          )}
                          {optBtn(
                            `${listboxId}-opt-${idx}`,
                            "composer-option",
                            idx === activeMenuIdx,
                            () => setActiveMenuIdx(idx),
                            () => commitTriggerSelection(idx),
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
                            </span>,
                            cmd.source,
                          )}
                        </React.Fragment>
                      );
                    });
                  }
                  if (activeTrigger.items.length === 0) {
                    return (
                      <div className="px-2.5 py-2 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
                        {remoteSearchLoading ? copy.searchingRefs : copy.noMatchingRefs}
                      </div>
                    );
                  }
                  return activeTrigger.items.map((m, idx) => (
                    <React.Fragment key={m.id}>
                      {optBtn(
                        `${listboxId}-opt-${idx}`,
                        "composer-option",
                        idx === activeMenuIdx,
                        () => setActiveMenuIdx(idx),
                        () => commitTriggerSelection(idx),
                        <>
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
                        </>,
                      )}
                    </React.Fragment>
                  ));
                })()}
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
                {...chipMotion}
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
                {props.onRemoveAttachment && (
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
              <motion.span key={m.id} {...chipMotion} className="inline-flex">
                <ToneBadge
                  tone="neutral"
                  style={{ fontFamily: "var(--tone-font-mono)" }}
                  className="gap-1.5 pe-1.5"
                >
                  {renderMentionKindIcon(m.kind)}
                  <span>{m.label}</span>
                  {props.onRemoveMention && (
                    <button
                      type="button"
                      data-slot="composer-chip-remove"
                      aria-label={isZh ? `移除 ${m.label}` : `Remove ${m.label}`}
                      onClick={() => props.onRemoveMention?.(m.id)}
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
            props.onTypingActivity?.();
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
                    if (onPasteFiles) {
                      e.preventDefault();
                      onPasteFiles(Array.from(files));
                    } else {
                      emitFiles(files);
                    }
                  }
                }
              : undefined
          }
          onKeyDown={(e) => {
            if (e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey)
              props.onTypingActivity?.();
            if (isImeComposing(e) || imeGuard.isBlockedByIme(e)) return;

            if (isComposerStashShortcut(e)) {
              e.preventDefault();
              handleStashAction();
              return;
            }

            if (isComposerUndoShortcut(e) && props.onRestoreAttachment) {
              const undoResult = popRemovedAttachmentUndo(attachmentUndoStack, value);
              if (undoResult) {
                e.preventDefault();
                setAttachmentUndoStack(undoResult.nextStack);
                props.onRestoreAttachment(
                  undoResult.restored.attachment,
                  undoResult.restored.index,
                );
                return;
              }
            }

            const navAction = matchComposerListNavKey(e);
            if (stashPickerOpen && stashItems.length > 0 && !activeTrigger && navAction) {
              e.preventDefault();
              if (navAction === "next") setActiveStashIdx((prev) => (prev + 1) % stashItems.length);
              else if (navAction === "prev")
                setActiveStashIdx((prev) => (prev - 1 + stashItems.length) % stashItems.length);
              else if (navAction === "commit") restoreStashAt(activeStashIdx);
              else if (navAction === "dismiss") setStashPickerOpen(false);
              return;
            }

            if (activeTrigger && navAction) {
              const itemCount = activeTrigger.items.length;
              if (navAction === "dismiss") {
                e.preventDefault();
                setMenuDismissedAt(activeTrigger.key);
                return;
              }
              if (itemCount > 0) {
                e.preventDefault();
                if (navAction === "next") setActiveMenuIdx((prev) => (prev + 1) % itemCount);
                else if (navAction === "prev")
                  setActiveMenuIdx((prev) => (prev - 1 + itemCount) % itemCount);
                else if (navAction === "commit") commitTriggerSelection(activeMenuIdx);
                return;
              }
            }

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
                  const pruned = pruneOrphanedDraftRefTokens(
                    nextVal,
                    activeRefTokens,
                    atomicRange.removedToken,
                  );
                  if (pruned.length !== activeRefTokens.length) updateRefTokens(pruned);
                  window.requestAnimationFrame(() => {
                    textareaRef.current?.setSelectionRange(atomicRange.start, atomicRange.start);
                  });
                  return;
                }
              }
            }

            if (e.key === "Tab" && !e.shiftKey && canUseGhostSuggestion && props.ghostSuggestion) {
              e.preventDefault();
              const g = props.ghostSuggestion;
              onChange(g);
              setCaretPos(g.length);
              window.requestAnimationFrame(() =>
                textareaRef.current?.setSelectionRange(g.length, g.length),
              );
              return;
            }

            if (!activeTrigger && e.key === "ArrowUp" && !value && props.onEditLastMessage) {
              e.preventDefault();
              props.onEditLastMessage();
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
                  } else if (!e.metaKey && !e.ctrlKey && !e.altKey && onSteer) {
                    e.preventDefault();
                    dispatchSubmit("steer");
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
                if (props.onAddAttachment) props.onAddAttachment();
                else fileInputRef.current?.click();
              }}
              aria-label={copy.addAttachment}
              title={copy.addAttachment}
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
                  ? copy.stashDraft
                  : `${copy.stashAria} (${stashItems.length})`
              }
              title={value.trim().length > 0 ? copy.stashDraftTitle : copy.restoreStashTitle}
            >
              <Archive size={14} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
              {stashItems.length > 0 && (
                <span className="tone-tabular text-[length:var(--tone-text-xs)]">
                  {stashItems.length}
                </span>
              )}
            </ToneButton>
          )}
          {props.toolbarLeading}
          {props.models && props.model && props.onModelChange && (
            <ToneModelSwitcher
              size="sm"
              side="top"
              triggerVariant="ghost"
              models={props.models}
              value={props.model}
              onValueChange={props.onModelChange}
              params={props.modelParams}
              onParamsChange={props.onModelParamsChange}
              locale={locale}
              ariaLabel={copy.selectModel}
            />
          )}
          {props.toolbarTrailing}
          {showContext && clampedCtx !== null && (
            <span
              title={contextTitle}
              className="tone-tabular inline-flex shrink-0 items-center gap-1.5 rounded-[var(--tone-radius-sm)] px-1.5 py-1 text-[length:var(--tone-text-sm)] font-medium text-[var(--tone-ink-muted)] sm:px-2"
            >
              <ToneProgressRing
                value={clampedCtx}
                size="xs"
                tone={clampedCtx > 80 ? "warning" : "accent"}
                label={contextTitle}
                locale={locale}
              />
              <span className="hidden sm:inline">
                {props.contextLabel ? `${props.contextLabel} ${clampedCtx}%` : `${clampedCtx}%`}
              </span>
              <span className="sm:hidden">{clampedCtx}%</span>
            </span>
          )}
        </div>

        <div className="ms-auto flex shrink-0 items-center gap-1.5">
          {props.statusSlot}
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
            aria-label={streaming ? copy.stop : copy.send}
          >
            <AnimatePresence mode="popLayout" initial={false}>
              <motion.span
                key={streaming ? "stop" : "send"}
                {...sendIconMotion}
                className="inline-flex items-center justify-center"
              >
                {streaming ? (
                  <Square
                    size={12}
                    strokeWidth={TONE_ICON_STROKE}
                    absoluteStrokeWidth
                    fill="currentColor"
                  />
                ) : (
                  <ToneIconSend size={14} />
                )}
              </motion.span>
            </AnimatePresence>
          </ToneButton>
        </div>
      </div>
    </div>
  );
}
