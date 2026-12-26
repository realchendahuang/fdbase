"use client";

/* @tone-ui-primitive */

/**
 * Tone UI v1.3 — AI Workbench & Agent Streaming Barrel (`ai`)
 *
 * Re-exports all 22 official Tone UI AI workbench primitives, streaming hooks,
 * and composition helpers cleanly so Vite tree-shakes unused components out of
 * the main bundle.
 */

export {
  computeToneDagLayout,
  ToneAgentGraph,
  type ToneAgentGraphEdge,
  type ToneAgentGraphNode,
  type ToneAgentGraphProps,
  type ToneDagNodePosition,
} from "@/components/tone/agent-graph";

export {
  ToneAgentPlanCard,
  type ToneAgentPlanCardProps,
  type ToneAgentPlanStep,
  type TonePlanStepStatus,
} from "@/components/tone/agent-plan-card";

export {
  ToneAgentTree,
  type ToneAgentTreeNode,
  type ToneAgentTreeProps,
} from "@/components/tone/agent-tree";

export {
  ACTIVITY_OUTPUT_TAIL_MAX_BYTES,
  classifyActivityPhase,
  formatActivityPhaseSummary,
  getActivityItemCompositeKey,
  groupActivityRailItems,
  resolveActivityBreakoutKind,
  ToneActivityRail,
  truncateOutputTail64KiB,
  useTurnSnapCollapse,
  type ActivityBreakoutEntry,
  type ActivityBreakoutKind,
  type ActivityItemStatus,
  type ActivityPhase,
  type ActivityPhaseGroupEntry,
  type ActivityRailEntry,
  type ActivityRailItem,
  type ToneActivityRailProps,
  type UseTurnSnapCollapseOptions,
  type UseTurnSnapCollapseReturn,
} from "@/components/tone/activity-rail";

export {
  BACKGROUND_THREAD_FLUSH_MS,
  buildToolPartKey,
  extractAiSdkMessageText,
  fromAiSdkMessages,
  StreamingTurnStore,
  useAiStream,
  useStreamingTurnSnapshot,
  useToneAiChat,
  type StreamVisibilityTier,
  type StreamingTurnSnapshot,
  type StreamingTurnStoreOptions,
  type ToneAiChatStatus,
  type ToneAiSdkMessagePart,
  type ToneAiSdkUIMessage,
  type ToneAiStreamState,
  type ToneAiStreamStatus,
  type ToneNormalizedAiFilePart,
  type ToneNormalizedAiMessage,
  type ToneNormalizedAiSourcePart,
  type ToneNormalizedAiToolPart,
  type UseAiStreamOptions,
  type UseAiStreamReturn,
  type UseToneAiChatOptions,
} from "@/components/tone/ai-stream";

export {
  ToneArtifactCanvas,
  type ToneArtifactCanvasProps,
  type ToneArtifactOutlineItem,
  type ToneArtifactVersion,
  type ToneArtifactViewMode,
  type ToneArtifactViewport,
} from "@/components/tone/artifact-canvas";

export {
  ToneChatThread,
  type ToneChatFeedback,
  type ToneChatThreadMessage,
  type ToneChatThreadProps,
  type ToneMessageBranch,
} from "@/components/tone/chat-thread";

export {
  ToneCitationChip,
  type ToneCitationChipProps,
  type ToneCitationSource,
} from "@/components/tone/citation-chip";

export {
  ToneContextTray,
  type ToneContextItem,
  type ToneContextItemCategory,
  type ToneContextTrayProps,
} from "@/components/tone/context-tray";

export {
  createToneDiffHunks,
  ToneDiffViewer,
  type ToneDiffFile,
  type ToneDiffHunk,
  type ToneDiffLine,
  type ToneDiffViewerProps,
} from "@/components/tone/diff-viewer";

export {
  ToneInlineReview,
  type ToneInlineReviewProps,
  type ToneInlineReviewSource,
  type ToneInlineReviewStatus,
} from "@/components/tone/inline-review";

export {
  createMermaidThrottleScheduler,
  extractMermaidNodeIdentity,
  MERMAID_COMPILE_THROTTLE_MS,
  MERMAID_MORPH_DURATION_MS,
  MERMAID_MORPH_EASING,
  MERMAID_MORPH_MAX_NODES,
  morphMermaidSvg,
  shouldSkipMermaidMorph,
  type MermaidMorphOptions,
  type MermaidMorphResult,
  type MermaidThrottleScheduler,
} from "@/components/tone/mermaid-morph";

export {
  ToneReasoningPanel,
  type ToneReasoningPanelProps,
} from "@/components/tone/reasoning-panel";

export {
  SHARED_TICK_INTERVAL_MS,
  SharedTickClock,
  sharedTickClock,
  useSharedTickClock,
  type SharedTickClockOptions,
  type TickListener,
} from "@/components/tone/shared-tick-clock";

export {
  ToneSourcesBar,
  type ToneModifiedFileStat,
  type ToneSourcesBarProps,
  type ToneTurnTelemetry,
} from "@/components/tone/sources-bar";

export {
  healIncompleteStreamMarkdown,
  splitIncrementalMarkdown,
  ToneStreamMarkdown,
  type ToneStreamCitation,
  type ToneStreamMarkdownArtifactPayload,
  type ToneStreamMarkdownProps,
} from "@/components/tone/stream-markdown";

export {
  computeSubRowWindow,
  CV_ROW_ESTIMATE_PX,
  MSG_ROW_ESTIMATE_PX,
  sharedSubRowHeightLRU,
  shouldCullSubRow,
  SUBROW_CULL_MARGIN_PX,
  SUBROW_CULL_THRESHOLD,
  SUBROW_HEIGHT_LRU_MAX,
  SUBROW_TAIL_KEEP_COUNT,
  SubRowHeightLRU,
  useFindInPageUncull,
  useSubRowViewportCuller,
  type MeasuredSubRow,
  type ShouldCullSubRowInput,
  type SubRowWindowItem,
  type SubRowWindowResult,
  type UseFindInPageUncullOptions,
  type UseFindInPageUncullResult,
  type UseSubRowViewportCullerOptions,
  type UseSubRowViewportCullerResult,
} from "@/components/tone/subrow-viewport-culler";

export {
  buildMultiSelectQuoteBundle,
  createLivingKbProposalDraft,
  extractLazyTurnSnippet,
  MINIMAP_CLOSE_DELAY_MS,
  MINIMAP_GAP_DENSE_PX,
  MINIMAP_GAP_NORMAL_PX,
  MINIMAP_MAX_HEIGHT_PX,
  MINIMAP_MIN_MESSAGES,
  MINIMAP_PREVIEW_WIDTH_PX,
  ToneThreadMinimap,
  type LivingKbProposalDraft,
  type MinimapTurnNode,
  type ToneThreadMinimapProps,
} from "@/components/tone/thread-minimap";

export {
  computeHonestCompactTriggerPct,
  resolveContextGaugeState,
  ToneTokenMeter,
  type ContextGaugeState,
  type ContextGaugeStateInput,
  type HonestCompactTriggerInput,
  type ToneTokenBreakdown,
  type ToneTokenMeterProps,
} from "@/components/tone/token-meter";

export {
  ToneToolCallCard,
  type ToneToolCallCardProps,
  type ToneToolCallKind,
  type ToneToolCallStatus,
  type ToneToolSearchResult,
  type ToneToolSqlResult,
} from "@/components/tone/tool-call-card";

export {
  ToneToolTrace,
  type ToneToolTraceProps,
  type ToneToolTraceStep,
} from "@/components/tone/tool-trace";

export {
  applyCrossClientApprovalDecision,
  canKeyboardActOnApproval,
  createApprovalDecisionOverlayState,
  registerIncomingApproval,
  ToneApprovalCard,
  type ApprovalDecisionOverlayState,
  type ApprovalTypingGuardContext,
  type ToneApprovalApprovePayload,
  type ToneApprovalCardProps,
  type ToneApprovalImpactFieldDiff,
  type ToneApprovalImpactPreview,
  type ToneApprovalOrgMode,
  type ToneApprovalParameter,
  type ToneApprovalResolvedRecord,
  type ToneApprovalRiskLevel,
} from "@/components/ui/approval-card";

export {
  shouldShowApprovalStickyToast,
  ToneApprovalStickyToast,
  type ApprovalStickyItem,
  type ApprovalStickyVisibilityContext,
  type ToneApprovalStickyToastProps,
} from "@/components/ui/approval-sticky-toast";

export { ToneChatMessage } from "@/components/ui/chat-message";

export {
  mergeReturnedClarifyDraft,
  RECOMMENDED_SUFFIXES,
  stripRecommendedSuffix,
  ToneClarificationCard,
  type StrippedRecommendedLabel,
  type ToneClarificationCardProps,
  type ToneClarificationOption,
  type ToneClarificationQuestion,
} from "@/components/ui/clarification-card";

export {
  allocateDraftRefAlias,
  ATTACHMENT_UNDO_MAX_DEPTH,
  COMPOSER_STASH_MAX_ITEMS,
  COMPOSER_STASH_STORAGE_KEY,
  findComposerTokenSegments,
  loadComposerStash,
  materializeComposerDraft,
  MENTION_TRIGGER_RE,
  popComposerStash,
  popRemovedAttachmentUndo,
  pushComposerStash,
  pushRemovedAttachmentUndo,
  resolveAtomicDeleteRange,
  saveComposerStash,
  scanComposerTriggerAtCaret,
  SLASH_SOURCE_PRIORITY,
  SLASH_TRIGGER_RE,
  sortSlashCommandsBySource,
  unmaterializeDraftForComposer,
  type ComposerStashItem,
  type ComposerTokenSegment,
  type ComposerTriggerScanResult,
  type DraftRefToken,
  type RemovedAttachmentUndoEntry,
  type ToneMentionKind,
  type ToneSlashCommandSource,
} from "@/components/ui/composer-tokens";

export {
  ToneModelSwitcher,
  type ToneModelOption,
  type ToneModelParams,
  type ToneModelSwitcherProps,
} from "@/components/ui/model-switcher";

export {
  TonePromptComposer,
  type ToneComposerFollowUpPayload,
  type ToneComposerSubmitPayload,
  type ToneMentionChip,
  type ToneMentionSearchResult,
  type TonePromptAttachment,
  type ToneSlashCommand,
} from "@/components/ui/prompt-composer";

export { ToneThinkingShimmer } from "@/components/ui/thinking-shimmer";

export const TONE_AI_OFFICIAL_SLUGS = [
  "ai",
  "ai-stream",
  "prompt-composer",
  "chat-message",
  "chat-thread",
  "stream-markdown",
  "thinking-shimmer",
  "reasoning-panel",
  "tool-call-card",
  "tool-trace",
  "sources-bar",
  "citation-chip",
  "context-tray",
  "token-meter",
  "model-switcher",
  "approval-card",
  "diff-viewer",
  "inline-review",
  "artifact-canvas",
  "agent-plan-card",
  "agent-tree",
  "agent-graph",
] as const;

export type ToneAiOfficialSlug = (typeof TONE_AI_OFFICIAL_SLUGS)[number];
