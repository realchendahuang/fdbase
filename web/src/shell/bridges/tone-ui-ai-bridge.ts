/**
 * Lazy-loaded secondary Tier 1.5 ESM importmap bridge:
 *   `@fdbase/tone-ui/ai` -> `/assets/tone-ui-ai-bridge.js`
 *
 * Strictly isolated from `index.html` / `main.tsx` / `ShellWorkspace.tsx` so the main
 * bundle stays <= 185 KB gzip with zero `TONE_AI_OFFICIAL_SLUGS` symbol leakage.
 *
 * Exports:
 * - All 22 official Tone UI AI workbench primitives + `TONE_AI_OFFICIAL_SLUGS` + `useAiStream`
 * - PR-04 `ThreadStateLedger`, `SendKey`, snapshot & turn-completion guards, `TONE_UX_TIMINGS`
 * - PR-07 `ToneClarificationCard`, `ToneApprovalStickyToast`, upgraded `TonePromptComposer`,
 *   `ToneApprovalCard`, `ToneTokenMeter` & atomic `@` / What-If helpers (via `tone/ai.tsx`)
 * - PR-08 60fps `SubRowViewportCuller`, `ToneActivityRail`, `ToneThreadMinimap`,
 *   `SideChatPanel`, `SelectionFloatingToolbar`, `AttentionSidebar`
 * - `HubContextProviderHost`, `HubToolRendererHost`, `HubSlotErrorBoundary`
 * - Controlled same-origin `openHostEventStream` SSE helper
 */

export const TONE_UI_AI_BRIDGE_VERSION = "1.0.0" as const;

export * from "../../components/tone/ai.tsx";

export {
  AttentionSidebar,
  ATTENTION_SECTION_RANK,
  resolveDisplaySection,
  type AttentionSection,
  type AttentionSidebarProps,
  type AttentionThreadItem,
  type OpenSectionPin,
} from "../../components/copilot/AttentionSidebar.tsx";

export {
  evaluateSelectionForToolbar,
  formatDiffSelectionQuote,
  SELECTION_CJK_MIN_CHARS,
  SELECTION_LATIN_MIN_CHARS,
  SELECTION_MAX_CHARS,
  SelectionFloatingToolbar,
  type DiffSelectionLine,
  type SelectionEvaluationInput,
  type SelectionEvaluationResult,
  type SelectionFloatingToolbarProps,
  type SelectionToolbarRect,
} from "../../components/copilot/SelectionFloatingToolbar.tsx";

export {
  buildSideChatDraftKey,
  isSideChatShortcut,
  parseSideChatCommand,
  SIDE_CHAT_DRAFT_PREFIX,
  SideChatPanel,
  type SideChatBranchCreatePayload,
  type SideChatBringBackSnippet,
  type SideChatMessage,
  type SideChatMode,
  type SideChatPanelProps,
} from "../../components/copilot/SideChatPanel.tsx";

export {
  applyThreadGeneratingEvent,
  BoundedMap,
  decideSnapshotApplication,
  isFreshThreadEntrySnapshot,
  isGenuineEntryFetch,
  isOptimisticId,
  isTurnCompletionTransition,
  LEDGER_MAX_ENTRIES,
  resolveSendKey,
  sendKey,
  ThreadStateLedger,
  type GenuineEntryFetchInput,
  type LedgerMessage,
  type LedgerMessageMetadata,
  type MergeMessageOptions,
  type ReconcileSnapshotOptions,
  type ReconcileSnapshotResult,
  type SendKeyLike,
  type SnapshotDecision,
  type SnapshotDecisionInput,
  type ThreadGeneratingEvent,
  type ThreadGeneratingHooks,
  type ThreadGeneratingReason,
  type ThreadGeneratingResult,
  type ThreadStateLedgerOptions,
  type ToolPartKeyInput,
  type VanishGuardAlert,
} from "../../components/ui/thread-state-ledger.ts";

export {
  APPROVAL_OPTIMISTIC_ROLLBACK_MS,
  APPROVAL_TYPING_GUARD_MS,
  CLARIFY_HOTKEY_IDLE_MS,
  HITSTOP_CONFIRM_MS,
  IME_POST_COMPOSITION_GUARD_MS,
  MENTION_DEBOUNCE_MS,
  STOP_MANUAL_COYOTE_MS,
  STOP_NATURAL_COYOTE_MS,
  STOP_PATIENCE_MS,
  SUBMENU_SAFE_TRIANGLE_MS,
  TONE_UX_TIMINGS,
  TURN_SNAP_FOLD_MS,
  VANISH_GUARD_WINDOW_MS,
  type ToneUxTimings,
} from "../../lib/tone-ux-timings.ts";

export { isImeComposing } from "../../lib/tone-runtime.tsx";

export {
  HubContextProviderHost,
  HubSlotErrorBoundary,
  HubToolRendererHost,
  type HubContextProviderHostProps,
  type HubToolRendererHostProps,
  type HubToolRendererPayload,
} from "../HubSlotHosts.tsx";

export {
  openHostEventStream,
  parseSseLines,
  validateSameOriginEventStreamPath,
  type HostSDKEventStreamFrame,
  type HostSDKEventStreamHandle,
  type HostSDKOpenEventStreamOptions,
} from "../sse-event-stream.ts";
