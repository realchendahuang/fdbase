/**
 * Pure token, trigger, alias, materialization, slash-source sorting,
 * attachment undo, and draft stash helpers for TonePromptComposer (ADR-0017 PR-07).
 *
 * Strictly zero DOM/React runtime dependencies and zero raw `fdb://` URI leaks in S0 draft text.
 */
import type * as React from "react";
import type { ToneModelOption, ToneModelParams } from "@/components/ui/model-switcher";
import type { ToneLocale } from "@/lib/tone-format";

export type ToneMentionKind =
  | "file"
  | "kb_doc"
  | "table"
  | "table_record"
  | "ontology_type"
  | "ontology_obj"
  | "skill"
  | "command"
  | "plugin"
  | "agent";

export interface DraftRefToken {
  alias: string;
  kind: ToneMentionKind;
  uri: string;
  entityId: string;
  origin: "mention" | "drop" | "quote" | "unmaterialize";
}

export interface ComposerTokenSegment {
  start: number;
  end: number;
  type: "ref" | "skill";
  token: DraftRefToken;
}

export const SLASH_TRIGGER_RE = /(?:^|[\s\u3000\p{Z}])\/(\S*)$/u;
export const MENTION_TRIGGER_RE = /(?:^|[\s\u3000\p{Z}])@([^\s\u3000/@]*)$/u;

export const SLASH_SOURCE_PRIORITY = ["builtin", "skill", "prompt", "agent", "plugin"] as const;
export type ToneSlashCommandSource = (typeof SLASH_SOURCE_PRIORITY)[number];

const SLASH_SOURCE_RANK: Record<ToneSlashCommandSource, number> = {
  builtin: 0,
  skill: 1,
  prompt: 2,
  agent: 3,
  plugin: 4,
};

const MENTION_PREFIX_KIND_MAP: Record<string, ToneMentionKind> = {
  kb: "kb_doc",
  table: "table",
  obj: "ontology_obj",
  skill: "skill",
  agent: "agent",
  plugin: "plugin",
};

const WHITESPACE_CHAR_RE = /[\s\u3000\p{Z}]/u;
const WORD_CHAR_RE = /[A-Za-z0-9_]/;
const MATERIALIZED_REF_RE = /@\[([^\]]+)\]\((fdb:\/\/[^)\s]+)\)/g;

export interface ComposerTriggerScanResult {
  kind: "slash" | "mention";
  triggerChar: "/" | "@";
  tokenStart: number;
  tokenEnd: number;
  rawQuery: string;
  query: string;
  prefixKind?: ToneMentionKind;
  prefixRaw?: string;
}

function isWhitespaceChar(ch: string | undefined): boolean {
  return Boolean(ch && WHITESPACE_CHAR_RE.test(ch));
}

function isTokenBoundaryChar(ch: string | undefined): boolean {
  if (!ch) return true;
  return !WORD_CHAR_RE.test(ch);
}

/**
 * Strictly O(tail) trigger scanner at caret position:
 * walks backwards from `caretPos` to the previous whitespace/CJK `\u3000`/`\p{Z}` boundary
 * without regex-scanning the entire draft.
 */
export function scanComposerTriggerAtCaret(
  text: string,
  caretPos: number,
): ComposerTriggerScanResult | null {
  const end = Math.max(0, Math.min(caretPos, text.length));
  if (end === 0) return null;

  let cursor = end - 1;
  while (cursor >= 0 && !isWhitespaceChar(text[cursor])) {
    cursor -= 1;
  }
  const tokenStart = cursor + 1;
  if (tokenStart >= end) return null;

  const triggerChar = text[tokenStart];
  if (triggerChar === "/") {
    const rawQuery = text.slice(tokenStart + 1, end);
    return {
      kind: "slash",
      triggerChar: "/",
      tokenStart,
      tokenEnd: end,
      rawQuery,
      query: rawQuery,
    };
  }

  if (triggerChar === "@") {
    const rawQuery = text.slice(tokenStart + 1, end);
    if (rawQuery.includes("/") || rawQuery.includes("@")) {
      return null;
    }
    const colonIdx = rawQuery.indexOf(":");
    if (colonIdx > 0) {
      const candidatePrefix = rawQuery.slice(0, colonIdx).toLowerCase();
      const mappedKind = MENTION_PREFIX_KIND_MAP[candidatePrefix];
      if (mappedKind) {
        return {
          kind: "mention",
          triggerChar: "@",
          tokenStart,
          tokenEnd: end,
          rawQuery,
          query: rawQuery.slice(colonIdx + 1),
          prefixKind: mappedKind,
          prefixRaw: candidatePrefix,
        };
      }
    }
    return {
      kind: "mention",
      triggerChar: "@",
      tokenStart,
      tokenEnd: end,
      rawQuery,
      query: rawQuery,
    };
  }

  return null;
}

function sanitizeAliasLabel(label: string): string {
  const withoutUri = label.replace(/fdb:\/\/\S*/gi, "");
  const normalized = withoutUri
    .replace(/[\r\n\t]+/g, " ")
    .replace(/\s+/g, " ")
    .trim();
  return normalized || "ref";
}

/**
 * Allocates a human-readable alias for a draft reference token.
 * - Reuses existing alias when `uri` already exists in `existingTokens`.
 * - Auto-numbers collisions (`订单表` -> `订单表 2` -> `订单表 3`).
 * - Never leaks raw `fdb://` URIs.
 */
export function allocateDraftRefAlias(
  label: string,
  uri: string,
  existingTokens: ReadonlyArray<DraftRefToken>,
): { alias: string; reused: boolean } {
  const existing = existingTokens.find((t) => t.uri === uri && t.alias.trim().length > 0);
  if (existing) {
    return { alias: existing.alias, reused: true };
  }

  const base = sanitizeAliasLabel(label);
  const used = new Set(existingTokens.map((t) => t.alias));
  if (!used.has(base)) {
    return { alias: base, reused: false };
  }

  let suffix = 2;
  while (used.has(`${base} ${suffix}`)) {
    suffix += 1;
  }
  return { alias: `${base} ${suffix}`, reused: false };
}

/**
 * Finds non-overlapping `@alias` token segments in `text` using longest-alias-first matching
 * with whitespace, CJK, and punctuation boundary checks.
 */
export function findComposerTokenSegments(
  text: string,
  tokens: ReadonlyArray<DraftRefToken>,
): ComposerTokenSegment[] {
  if (!text || tokens.length === 0) return [];

  const sortedTokens = [...tokens]
    .filter((t) => t.alias.length > 0)
    .sort((a, b) => b.alias.length - a.alias.length);
  if (sortedTokens.length === 0) return [];

  const segments: ComposerTokenSegment[] = [];
  let pos = 0;

  while (pos < text.length) {
    if (text[pos] === "@" && (pos === 0 || isTokenBoundaryChar(text[pos - 1]))) {
      let matched: ComposerTokenSegment | null = null;
      for (const token of sortedTokens) {
        const end = pos + 1 + token.alias.length;
        if (end <= text.length && text.startsWith(token.alias, pos + 1)) {
          const nextChar = end < text.length ? text[end] : undefined;
          if (isTokenBoundaryChar(nextChar)) {
            matched = {
              start: pos,
              end,
              type: token.kind === "skill" ? "skill" : "ref",
              token,
            };
            break;
          }
        }
      }
      if (matched) {
        segments.push(matched);
        pos = matched.end;
        continue;
      }
    }
    pos += 1;
  }

  return segments;
}

function getTrailingSingleSpaceLength(text: string, segEnd: number): number {
  const ch = text[segEnd];
  return ch === " " || ch === "\u3000" ? 1 : 0;
}

/**
 * Resolves atomic Backspace/Delete range for a token segment.
 * - `Backspace` at `seg.end` or `seg.end + 1` (single trailing space / `\u3000`) deletes `[seg.start, seg.end + trailingSpace]`.
 * - `Delete` at `seg.start` deletes `[seg.start, seg.end + trailingSpace]`.
 */
export function resolveAtomicDeleteRange(
  text: string,
  caretPos: number,
  key: "Backspace" | "Delete",
  segments: ReadonlyArray<ComposerTokenSegment>,
): { start: number; end: number; removedToken: DraftRefToken } | null {
  if (segments.length === 0) return null;

  if (key === "Backspace") {
    for (const seg of segments) {
      const trailingSpace = getTrailingSingleSpaceLength(text, seg.end);
      if (caretPos === seg.end || (trailingSpace === 1 && caretPos === seg.end + 1)) {
        return {
          start: seg.start,
          end: seg.end + trailingSpace,
          removedToken: seg.token,
        };
      }
    }
    return null;
  }

  for (const seg of segments) {
    if (caretPos === seg.start) {
      const trailingSpace = getTrailingSingleSpaceLength(text, seg.end);
      return {
        start: seg.start,
        end: seg.end + trailingSpace,
        removedToken: seg.token,
      };
    }
  }
  return null;
}

/**
 * Converts human-readable `@alias` mentions into materialized `@[alias](fdb://...)` references
 * and returns deduplicated `contextRefs` in appearance order.
 */
export function materializeComposerDraft(
  text: string,
  tokens: ReadonlyArray<DraftRefToken>,
): { materializedText: string; contextRefs: DraftRefToken[] } {
  const segments = findComposerTokenSegments(text, tokens);
  if (segments.length === 0) {
    return { materializedText: text, contextRefs: [] };
  }

  let out = "";
  let cursor = 0;
  const seenUris = new Set<string>();
  const contextRefs: DraftRefToken[] = [];

  for (const seg of segments) {
    out += text.slice(cursor, seg.start);
    out += `@[${seg.token.alias}](${seg.token.uri})`;
    cursor = seg.end;

    const dedupeKey = seg.token.uri || `${seg.token.kind}:${seg.token.entityId}:${seg.token.alias}`;
    if (!seenUris.has(dedupeKey)) {
      seenUris.add(dedupeKey);
      contextRefs.push(seg.token);
    }
  }
  out += text.slice(cursor);

  return { materializedText: out, contextRefs };
}

function inferKindFromUri(uri: string): ToneMentionKind {
  const withoutScheme = uri.replace(/^fdb:\/\//i, "");
  const head = withoutScheme.split(/[/?#]/)[0]?.toLowerCase() ?? "";
  switch (head) {
    case "kb":
    case "kb_doc":
    case "doc":
      return "kb_doc";
    case "table":
    case "tables":
      return "table";
    case "table_record":
    case "record":
      return "table_record";
    case "ontology_type":
    case "type":
      return "ontology_type";
    case "ontology_obj":
    case "obj":
    case "object":
      return "ontology_obj";
    case "skill":
    case "skills":
      return "skill";
    case "command":
      return "command";
    case "plugin":
    case "plugins":
      return "plugin";
    case "agent":
    case "agents":
      return "agent";
    default:
      return "file";
  }
}

function inferEntityIdFromUri(uri: string): string {
  const clean = uri.split(/[?#]/)[0] ?? uri;
  const parts = clean
    .replace(/^fdb:\/\//i, "")
    .split("/")
    .filter(Boolean);
  return parts[parts.length - 1] ?? uri;
}

/**
 * Losslessly restores materialized `@[alias](fdb://...)` text back into human-readable
 * `@alias` draft text and `DraftRefToken[]` with `origin: "unmaterialize"`.
 */
export function unmaterializeDraftForComposer(
  materializedText: string,
  existingRefs?: ReadonlyArray<DraftRefToken>,
): { draftText: string; tokens: DraftRefToken[] } {
  if (!materializedText) {
    return { draftText: "", tokens: [] };
  }

  const refByUri = new Map<string, DraftRefToken>();
  for (const ref of existingRefs ?? []) {
    if (ref.uri && !refByUri.has(ref.uri)) {
      refByUri.set(ref.uri, ref);
    }
  }

  const tokens: DraftRefToken[] = [];
  const draftText = materializedText.replace(
    MATERIALIZED_REF_RE,
    (_full, rawAlias: string, uri: string) => {
      const existing = refByUri.get(uri);
      const { alias, reused } = allocateDraftRefAlias(rawAlias, uri, tokens);
      if (!reused) {
        tokens.push({
          alias,
          kind: existing?.kind ?? inferKindFromUri(uri),
          uri,
          entityId: existing?.entityId ?? inferEntityIdFromUri(uri),
          origin: "unmaterialize",
        });
      }
      return `@${alias}`;
    },
  );

  return { draftText, tokens };
}

/**
 * Stable sort of slash commands strictly by source priority:
 * `builtin -> skill -> prompt -> agent -> plugin`.
 */
export function sortSlashCommandsBySource<
  T extends { source?: ToneSlashCommandSource; command: string },
>(commands: ReadonlyArray<T>): T[] {
  return [...commands].sort((a, b) => {
    const rankA = a.source ? SLASH_SOURCE_RANK[a.source] : 0;
    const rankB = b.source ? SLASH_SOURCE_RANK[b.source] : 0;
    return rankA - rankB;
  });
}

// ============================================================================
// 20-level Attachment Undo Stack
// ============================================================================

export const ATTACHMENT_UNDO_MAX_DEPTH = 20;

export interface RemovedAttachmentUndoEntry<T> {
  attachment: T;
  index: number;
  draftTextSnapshot: string;
  removedAt: number;
}

export function pushRemovedAttachmentUndo<T>(
  stack: ReadonlyArray<RemovedAttachmentUndoEntry<T>>,
  entry: RemovedAttachmentUndoEntry<T>,
  maxDepth = ATTACHMENT_UNDO_MAX_DEPTH,
): RemovedAttachmentUndoEntry<T>[] {
  const next = [...stack, entry];
  return next.length > maxDepth ? next.slice(next.length - maxDepth) : next;
}

/**
 * Pops the top removed attachment ONLY when `draftTextSnapshot === currentDraftText`
 * so native text undo is never clobbered after the user edits the draft.
 */
export function popRemovedAttachmentUndo<T>(
  stack: ReadonlyArray<RemovedAttachmentUndoEntry<T>>,
  currentDraftText: string,
): { restored: RemovedAttachmentUndoEntry<T>; nextStack: RemovedAttachmentUndoEntry<T>[] } | null {
  if (stack.length === 0) return null;
  const top = stack[stack.length - 1];
  if (!top || top.draftTextSnapshot !== currentDraftText) {
    return null;
  }
  return {
    restored: top,
    nextStack: stack.slice(0, stack.length - 1),
  };
}

// ============================================================================
// Draft Stash Persistence (localStorage scoped, capped at 20 items)
// ============================================================================

export const COMPOSER_STASH_STORAGE_KEY = "fdbase:composer-stash:v1";
export const COMPOSER_STASH_MAX_ITEMS = 20;

export interface ComposerStashItem {
  id: string;
  text: string;
  refTokens: DraftRefToken[];
  createdAt: number;
}

function resolveStorage(storage?: Storage | null): Storage | null {
  if (storage !== undefined) return storage;
  if (typeof window === "undefined") return null;
  try {
    return window.localStorage;
  } catch {
    return null;
  }
}

function readStashStore(storage: Storage | null): Record<string, ComposerStashItem[]> {
  if (!storage) return {};
  try {
    const raw = storage.getItem(COMPOSER_STASH_STORAGE_KEY);
    if (!raw) return {};
    const parsed: unknown = JSON.parse(raw);
    if (Array.isArray(parsed)) {
      return { default: parsed as ComposerStashItem[] };
    }
    if (parsed && typeof parsed === "object") {
      return parsed as Record<string, ComposerStashItem[]>;
    }
    return {};
  } catch {
    return {};
  }
}

function writeStashStore(
  storage: Storage | null,
  store: Record<string, ComposerStashItem[]>,
): void {
  if (!storage) return;
  try {
    storage.setItem(COMPOSER_STASH_STORAGE_KEY, JSON.stringify(store));
  } catch {
    // Ignore storage quota or private-mode errors cleanly.
  }
}

export function loadComposerStash(
  scopeKey = "default",
  storage?: Storage | null,
): ComposerStashItem[] {
  const resolved = resolveStorage(storage);
  const store = readStashStore(resolved);
  const items = store[scopeKey];
  if (!Array.isArray(items)) return [];
  return items
    .filter(
      (item): item is ComposerStashItem =>
        Boolean(item) &&
        typeof item.id === "string" &&
        typeof item.text === "string" &&
        Array.isArray(item.refTokens) &&
        typeof item.createdAt === "number",
    )
    .slice(0, COMPOSER_STASH_MAX_ITEMS);
}

export function saveComposerStash(
  items: ReadonlyArray<ComposerStashItem>,
  scopeKey = "default",
  storage?: Storage | null,
): void {
  const resolved = resolveStorage(storage);
  if (!resolved) return;
  const store = readStashStore(resolved);
  store[scopeKey] = items.slice(0, COMPOSER_STASH_MAX_ITEMS);
  writeStashStore(resolved, store);
}

export function pushComposerStash(
  input: Omit<ComposerStashItem, "id" | "createdAt"> & { id?: string; createdAt?: number },
  scopeKey = "default",
  storage?: Storage | null,
): ComposerStashItem[] {
  const existing = loadComposerStash(scopeKey, storage);
  const createdAt = input.createdAt ?? Date.now();
  const item: ComposerStashItem = {
    id: input.id ?? `stash-${createdAt}-${Math.random().toString(36).slice(2, 7)}`,
    text: input.text,
    refTokens: [...input.refTokens],
    createdAt,
  };
  const next = [item, ...existing].slice(0, COMPOSER_STASH_MAX_ITEMS);
  saveComposerStash(next, scopeKey, storage);
  return next;
}

export function popComposerStash(
  indexOrId?: number | string,
  scopeKey = "default",
  storage?: Storage | null,
): { item: ComposerStashItem; remaining: ComposerStashItem[] } | null {
  const existing = loadComposerStash(scopeKey, storage);
  if (existing.length === 0) return null;

  let idx = 0;
  if (typeof indexOrId === "number") {
    idx = indexOrId;
  } else if (typeof indexOrId === "string") {
    idx = existing.findIndex((entry) => entry.id === indexOrId);
  }
  if (idx < 0 || idx >= existing.length) return null;

  const item = existing[idx];
  if (!item) return null;
  const remaining = [...existing.slice(0, idx), ...existing.slice(idx + 1)];
  saveComposerStash(remaining, scopeKey, storage);
  return { item, remaining };
}

// ============================================================================
// Pure Composer UI Copy, Filtering, Navigation & DOM Focus Guards
// ============================================================================

export const COMPOSER_UI_COPY = {
  zh: {
    placeholder: "输入任务、/ 命令或 @ 引用文件...",
    slashAria: "斜杠命令",
    mentionAria: "引用候选项",
    slashHeader: "命令 (/)",
    mentionHeader: "引用 (@)",
    publicBanner: "仅显示本空间全员可见的资料",
    searchingRefs: "正在检索引用...",
    noMatchingRefs: "未找到匹配资料",
    stashAria: "暂存草稿",
    addAttachment: "添加附件",
    stashDraft: "暂存草稿",
    stashDraftTitle: "暂存草稿 (Cmd/Ctrl+S)",
    restoreStashTitle: "恢复暂存草稿 (Cmd/Ctrl+S)",
    selectModel: "选择模型",
    stop: "停止",
    send: "发送",
    sources: {
      builtin: "内置",
      skill: "技能",
      prompt: "提示词",
      agent: "智能体",
      plugin: "插件",
    },
  },
  en: {
    placeholder: "Ask, type / command, or @mention...",
    slashAria: "Slash commands",
    mentionAria: "Mention suggestions",
    slashHeader: "Commands (/)",
    mentionHeader: "Mentions (@)",
    publicBanner: "Showing workspace-public references only",
    searchingRefs: "Searching references...",
    noMatchingRefs: "No matching references",
    stashAria: "Stashed drafts",
    addAttachment: "Add attachment",
    stashDraft: "Stash draft",
    stashDraftTitle: "Stash draft (Cmd/Ctrl+S)",
    restoreStashTitle: "Restore stashed draft (Cmd/Ctrl+S)",
    selectModel: "Select model",
    stop: "Stop",
    send: "Send",
    sources: {
      builtin: "Built-in",
      skill: "Skills",
      prompt: "Prompts",
      agent: "Agents",
      plugin: "Plugins",
    },
  },
} as const;

export function getSlashSourceLabel(source: ToneSlashCommandSource, lang: "zh" | "en"): string {
  return COMPOSER_UI_COPY[lang].sources[source];
}

export function isEditableOrDialogElement(
  el: Element | null,
  ownTextarea: HTMLTextAreaElement | null,
): boolean {
  if (!el) return false;
  if (el === ownTextarea) return true;
  const tag = el.tagName;
  if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return true;
  if ((el as HTMLElement).isContentEditable) return true;
  if (el.closest('[role="dialog"], [aria-modal="true"], dialog[open]')) return true;
  return false;
}

export function hasOpenExternalDialog(ownTextarea: HTMLTextAreaElement | null): boolean {
  if (typeof document === "undefined") return false;
  const dialogs = document.querySelectorAll('[role="dialog"][aria-modal="true"], dialog[open]');
  for (const dialog of dialogs) {
    if (!ownTextarea || !dialog.contains(ownTextarea)) return true;
  }
  return false;
}

export function hasNonEmptySelection(): boolean {
  if (typeof window === "undefined") return false;
  const sel = window.getSelection();
  return Boolean(sel && sel.toString().length > 0);
}

export function filterAndSortSlashCommands<
  T extends {
    command: string;
    label: string;
    description?: string;
    source?: ToneSlashCommandSource;
  },
>(commands: ReadonlyArray<T>, query: string): T[] {
  const q = query.toLowerCase();
  const filtered = commands.filter(
    (cmd) =>
      cmd.command.toLowerCase().includes(q) ||
      cmd.label.toLowerCase().includes(q) ||
      (cmd.description ?? "").toLowerCase().includes(q),
  );
  return sortSlashCommandsBySource(filtered);
}

export function mergeMentionCandidates<
  T extends { id: string; label: string; kind: ToneMentionKind; uri?: string; snippet?: string },
>(
  remote: ReadonlyArray<T>,
  local: ReadonlyArray<T>,
  query: string,
  kindFilter?: ToneMentionKind,
): T[] {
  const q = query.toLowerCase();
  const localMatches = local.filter((m) => {
    if (kindFilter && m.kind !== kindFilter) return false;
    if (!q) return true;
    return (
      m.label.toLowerCase().includes(q) ||
      m.kind.toLowerCase().includes(q) ||
      (m.snippet ?? "").toLowerCase().includes(q)
    );
  });
  const merged: T[] = [];
  const seen = new Set<string>();
  for (const item of [...remote, ...localMatches]) {
    if (kindFilter && item.kind !== kindFilter) continue;
    const key = item.uri || `${item.kind}:${item.id}`;
    if (seen.has(key)) continue;
    seen.add(key);
    merged.push(item);
  }
  return merged;
}

export function pruneOrphanedDraftRefTokens(
  nextVal: string,
  tokens: ReadonlyArray<DraftRefToken>,
  removedToken: DraftRefToken,
): DraftRefToken[] {
  const remaining = findComposerTokenSegments(nextVal, tokens);
  const remainingUris = new Set(remaining.map((s) => s.token.uri));
  const remainingAliases = new Set(remaining.map((s) => s.token.alias));
  return tokens.filter(
    (tok) => tok !== removedToken || remainingUris.has(tok.uri) || remainingAliases.has(tok.alias),
  );
}

export function matchComposerListNavKey(e: {
  key: string;
  ctrlKey: boolean;
  metaKey: boolean;
  altKey: boolean;
  shiftKey: boolean;
}): "next" | "prev" | "commit" | "dismiss" | null {
  const lower = e.key.toLowerCase();
  if (
    e.key === "ArrowDown" ||
    (e.ctrlKey && !e.metaKey && !e.altKey && lower === "n") ||
    (e.key === "Tab" && !e.shiftKey)
  ) {
    return "next";
  }
  if (
    e.key === "ArrowUp" ||
    (e.ctrlKey && !e.metaKey && !e.altKey && lower === "p") ||
    (e.key === "Tab" && e.shiftKey)
  ) {
    return "prev";
  }
  if (e.key === "Enter") return "commit";
  if (e.key === "Escape") return "dismiss";
  return null;
}

export function isComposerStashShortcut(e: {
  key: string;
  ctrlKey: boolean;
  metaKey: boolean;
  altKey: boolean;
  shiftKey: boolean;
}): boolean {
  return (
    e.key.toLowerCase() === "s" &&
    (((e.metaKey || e.ctrlKey) && !e.shiftKey && !e.altKey) ||
      (e.altKey && e.shiftKey && !e.metaKey && !e.ctrlKey))
  );
}

export function isComposerUndoShortcut(e: {
  key: string;
  ctrlKey: boolean;
  metaKey: boolean;
  altKey: boolean;
  shiftKey: boolean;
}): boolean {
  return (e.metaKey || e.ctrlKey) && !e.shiftKey && !e.altKey && e.key.toLowerCase() === "z";
}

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

export interface TonePromptComposerProps {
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
  onFilesAdded?: (files: File[]) => void;
  onPasteFiles?: (files: File[]) => void;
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
  contextPercent?: number;
  contextLabel?: string;
  showContext?: boolean;
  toolbarLeading?: React.ReactNode;
  toolbarTrailing?: React.ReactNode;
  statusSlot?: React.ReactNode;
  stickyKeyboard?: boolean;
  threadId?: string;
  onTypingActivity?: () => void;
  now?: () => number;
  locale?: ToneLocale;
  className?: string;
}

export function normalizeMentionSearchResult(res: ToneMentionSearchResult): {
  items: ReadonlyArray<ToneMentionChip>;
  visibilityScope?: "space_public" | "caller_private";
  visibilityNotice?: string;
} {
  if (Array.isArray(res)) return { items: res };
  const obj = res as {
    items: ReadonlyArray<ToneMentionChip>;
    visibilityScope?: "space_public" | "caller_private";
    visibilityNotice?: string;
  };
  return {
    items: obj.items ?? [],
    visibilityScope: obj.visibilityScope,
    visibilityNotice: obj.visibilityNotice,
  };
}

export function resolveMentionInsertion(
  value: string,
  tokenStart: number,
  tokenEnd: number,
  mention: ToneMentionChip,
  activeRefTokens: ReadonlyArray<DraftRefToken>,
  hasOnSelectMention: boolean,
): {
  nextValue: string;
  nextCaret: number;
  nextTokens?: DraftRefToken[];
  focusCaret: boolean;
} {
  const before = value.slice(0, tokenStart);
  const after = value.slice(tokenEnd);
  if (mention.uri) {
    const { alias, reused } = allocateDraftRefAlias(mention.label, mention.uri, activeRefTokens);
    const nextTokens = reused
      ? undefined
      : [
          ...activeRefTokens,
          {
            alias,
            kind: mention.kind,
            uri: mention.uri,
            entityId: mention.entityId ?? mention.id,
            origin: "mention" as const,
          },
        ];
    const inserted = `@${alias} `;
    return {
      nextValue: `${before}${inserted}${after}`,
      nextCaret: before.length + inserted.length,
      nextTokens,
      focusCaret: true,
    };
  }
  const inserted = hasOnSelectMention ? "" : `@${mention.label} `;
  return {
    nextValue: `${before}${inserted}${after}`,
    nextCaret: before.length + inserted.length,
    focusCaret: false,
  };
}
