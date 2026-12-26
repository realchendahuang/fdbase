"use client";

import { Compass, Lock, Send, Sparkles, X } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";

import {
  type CopilotArtifactItem,
  type CopilotClarificationQuestion,
  type CopilotExecutionMode,
  CopilotStreamClient,
  type CopilotToolCallItem,
  type CopilotTurnMessage,
} from "@/components/copilot/CopilotStreamClient";
import { useActiveFdbContext } from "@/components/copilot/useActiveFdbContext";
import {
  ToneArtifactCanvas,
  ToneChatThread,
  type ToneChatThreadMessage,
  TonePromptComposer,
  ToneReasoningPanel,
  ToneToolCallCard,
  useAiStream,
} from "@/components/tone/ai";
import { ToneBadge } from "@/components/ui/badge";
import { ToneButton } from "@/components/ui/button";
import { TONE_ICON_STROKE } from "@/components/ui/icon-constants";
import type { FdbNavigateHandler } from "@/lib/navigation";
import { toneCn } from "@/lib/tone-cn";
import { isToneZhLocale, type ToneLocale } from "@/lib/tone-format";
import { isImeComposing, useToneLocale } from "@/lib/tone-runtime";
import { HubContextProviderHost, HubToolRendererHost } from "@/shell/HubSlotHosts";

export interface CopilotDrawerProps {
  readonly open: boolean;
  readonly activeNav: string;
  readonly spaceSlug: string;
  readonly routeTargetId?: string | null;
  readonly routeTitle?: string;
  readonly locale?: ToneLocale;
  readonly onClose: () => void;
  readonly onNavigateUri?: FdbNavigateHandler;
  readonly streamClient?: CopilotStreamClient;
}

const COPILOT_COPY = Object.freeze({
  zh: {
    title: "副驾助手",
    readOnlyBadge: "只读规划 (Plan)",
    contextLabel: "当前上下文",
    emptyTitle: "基于当前页面随时提问",
    emptyHint: "默认以只读规划模式运行，直连知识库、多维表、本体、技能与 MCP 上下文。",
    placeholder: "询问当前页面，或输入分析指令…",
    steerPlaceholder: "运行中插话纠偏…",
    steerButton: "插话纠偏",
    clarifySubmit: "提交确认",
    closeLabel: "关闭副驾",
    reasoningTitle: "思考过程",
    artifactClose: "收起产物",
    steeredPrefix: "已纠偏：",
    requestFailed: "副驾请求未能完成，请稍后重试。",
  },
  en: {
    title: "Copilot",
    readOnlyBadge: "Read-only Plan",
    contextLabel: "Active context",
    emptyTitle: "Ask about what you are viewing",
    emptyHint:
      "Runs in read-only plan mode by default with Living KB, Tables, Ontology, Skills, and MCP context.",
    placeholder: "Ask about the active view or request an analysis…",
    steerPlaceholder: "Steer the active run mid-flight…",
    steerButton: "Steer",
    clarifySubmit: "Submit answer",
    closeLabel: "Close Copilot",
    reasoningTitle: "Reasoning",
    artifactClose: "Close artifact",
    steeredPrefix: "Steered: ",
    requestFailed: "The copilot request could not be completed. Please try again.",
  },
});

function getCopilotCopy(locale: ToneLocale) {
  if (isToneZhLocale(locale)) return COPILOT_COPY.zh;
  return COPILOT_COPY.en;
}

/**
 * Lazy-loaded global companion CopilotDrawer (`⌘/Ctrl+J`) for the FDBase microkernel shell.
 *
 * Strictly read-only `mode: "plan"` by default, zero office-domain code (no group chat,
 * channels, calendar, or meetings), wired directly to PR-02 `/events` + `/steer` +
 * `/clarify/{qid}` and reconciled via PR-04 `ThreadStateLedger`.
 */
export function CopilotDrawer({
  open,
  activeNav,
  spaceSlug,
  routeTargetId,
  routeTitle,
  locale: localeProp,
  onClose,
  onNavigateUri,
  streamClient: injectedClient,
}: CopilotDrawerProps) {
  const activeLocale = useToneLocale(localeProp);
  const copy = getCopilotCopy(activeLocale);

  const fdbContext = useActiveFdbContext({
    activeNav,
    spaceSlug,
    routeTargetId,
    routeTitle,
  });

  const [defaultClient] = useState(() => new CopilotStreamClient());
  const client = injectedClient ?? defaultClient;

  const [mode] = useState<CopilotExecutionMode>("plan");
  const [providerOverrides, setProviderOverrides] = useState<Record<string, boolean>>({});
  const selectedProviders = useMemo(() => {
    const next = new Set<string>(fdbContext.recommendedProviderIds);
    for (const [id, enabled] of Object.entries(providerOverrides)) {
      if (enabled) next.add(id);
      else next.delete(id);
    }
    return next;
  }, [fdbContext.recommendedProviderIds, providerOverrides]);
  const [messages, setMessages] = useState<CopilotTurnMessage[]>([]);
  const [activeRunId, setActiveRunId] = useState<string | null>(null);
  const [composerValue, setComposerValue] = useState("");
  const [steerInput, setSteerInput] = useState("");
  const [pendingClarify, setPendingClarify] = useState<CopilotClarificationQuestion | null>(null);
  const [clarifyText, setClarifyText] = useState("");
  const [activeArtifact, setActiveArtifact] = useState<CopilotArtifactItem | null>(null);
  const [errorBanner, setErrorBanner] = useState<string | null>(null);

  const aiStream = useAiStream();

  useEffect(() => {
    return () => {
      client.stop();
    };
  }, [client]);

  const handleSend = useCallback(
    async (rawText: string) => {
      const prompt = rawText.trim();
      if (!prompt) return;
      setErrorBanner(null);
      setComposerValue("");

      const sendKey = `copilot-${Date.now()}`;
      const userMsg: CopilotTurnMessage = {
        id: `optimistic-u-${sendKey}`,
        clientSendKey: sendKey,
        role: "user",
        content: prompt,
      };
      const assistantId = `optimistic-a-${sendKey}`;
      const assistantPlaceholder: CopilotTurnMessage = {
        id: assistantId,
        role: "assistant",
        content: "",
        reasoning: "",
        toolCalls: [],
        steeredNotes: [],
      };

      setMessages((prev) => {
        const withUser = client.mergeTurn(prev, userMsg);
        return client.mergeTurn(withUser, assistantPlaceholder);
      });

      aiStream.start();
      client.markGenerating(true, "start");

      try {
        const contextUris = [
          fdbContext.fdbUri,
          ...Array.from(selectedProviders).map((id) => `fdb://context/${id}`),
        ];

        const { runId } = await client.startRun(
          {
            spaceSlug: fdbContext.spaceSlug,
            prompt,
            contextUris,
            mode,
            clientSendKey: sendKey,
          },
          {
            onRunStarted: (id) => setActiveRunId(id),
            onTextDelta: (delta) => {
              aiStream.push(delta);
              setMessages((prev) =>
                prev.map((m) =>
                  m.id === assistantId ? { ...m, content: `${m.content}${delta}` } : m,
                ),
              );
            },
            onThinkingDelta: (delta) => {
              aiStream.pushReasoning(delta);
              setMessages((prev) =>
                prev.map((m) =>
                  m.id === assistantId ? { ...m, reasoning: `${m.reasoning ?? ""}${delta}` } : m,
                ),
              );
            },
            onToolCall: (toolCall: CopilotToolCallItem) => {
              setMessages((prev) =>
                prev.map((m) => {
                  if (m.id !== assistantId) return m;
                  const existing = m.toolCalls ?? [];
                  const idx = existing.findIndex((t) => t.id === toolCall.id);
                  const nextTools =
                    idx >= 0
                      ? existing.map((t, i) => (i === idx ? { ...t, ...toolCall } : t))
                      : [...existing, toolCall];
                  return { ...m, toolCalls: nextTools };
                }),
              );
            },
            onClarification: (q) => setPendingClarify(q),
            onClarificationResolved: (qid) => {
              setPendingClarify((cur) => (cur?.questionId === qid ? null : cur));
            },
            onSteered: (instruction) => {
              setMessages((prev) =>
                prev.map((m) =>
                  m.id === assistantId
                    ? { ...m, steeredNotes: [...(m.steeredNotes ?? []), instruction] }
                    : m,
                ),
              );
            },
            onArtifact: (artifact) => {
              setActiveArtifact(artifact);
              setMessages((prev) =>
                prev.map((m) => (m.id === assistantId ? { ...m, artifact } : m)),
              );
            },
            onTerminal: () => {
              aiStream.complete();
              client.markGenerating(false, "completed");
              setActiveRunId(null);
            },
            onError: () => {
              aiStream.fail(copy.requestFailed);
              client.markGenerating(false, "error");
              setErrorBanner(copy.requestFailed);
              setActiveRunId(null);
            },
          },
        );
        setActiveRunId(runId);
      } catch {
        aiStream.fail(copy.requestFailed);
        client.markGenerating(false, "error");
        setErrorBanner(copy.requestFailed);
      }
    },
    [
      aiStream,
      client,
      copy.requestFailed,
      fdbContext.fdbUri,
      fdbContext.spaceSlug,
      mode,
      selectedProviders,
    ],
  );

  const handleStop = useCallback(() => {
    const rid = activeRunId;
    aiStream.abort();
    client.markGenerating(false, "stopped");
    setActiveRunId(null);
    if (rid) {
      void client.cancelRun(rid).catch(() => undefined);
    }
  }, [activeRunId, aiStream, client]);

  const handleSteerSubmit = useCallback(async () => {
    const content = steerInput.trim();
    if (!content || !activeRunId) return;
    setSteerInput("");
    try {
      await client.steer({ runId: activeRunId, content, mode: "interrupt" });
    } catch {
      setErrorBanner(copy.requestFailed);
    }
  }, [activeRunId, client, copy.requestFailed, steerInput]);

  const handleClarifySubmit = useCallback(
    async (answerValue?: string) => {
      if (!pendingClarify || !activeRunId) return;
      const value = (answerValue ?? clarifyText).trim();
      if (!value) return;
      setClarifyText("");
      try {
        await client.clarify({
          runId: activeRunId,
          questionId: pendingClarify.questionId,
          answers: { answer: value },
        });
        setPendingClarify(null);
      } catch {
        setErrorBanner(copy.requestFailed);
      }
    },
    [activeRunId, clarifyText, client, copy.requestFailed, pendingClarify],
  );

  const threadMessages = useMemo<ToneChatThreadMessage[]>(
    () =>
      messages.map((msg) => ({
        id: msg.id,
        role: msg.role,
        content: msg.content,
        streaming:
          msg.role === "assistant" && aiStream.isStreaming && msg.id === messages.at(-1)?.id,
        extra:
          msg.role === "assistant" ? (
            <div className="space-y-2">
              {msg.reasoning ? (
                <ToneReasoningPanel
                  content={msg.reasoning}
                  status={
                    aiStream.isStreaming && msg.id === messages.at(-1)?.id ? "thinking" : "done"
                  }
                  label={copy.reasoningTitle}
                  locale={activeLocale}
                />
              ) : null}
              {msg.steeredNotes && msg.steeredNotes.length > 0 ? (
                <div className="flex flex-wrap gap-1.5">
                  {msg.steeredNotes.map((note, idx) => (
                    <ToneBadge key={`${msg.id}-steer-${idx}`} tone="info">
                      {copy.steeredPrefix}
                      {note}
                    </ToneBadge>
                  ))}
                </div>
              ) : null}
              {msg.toolCalls && msg.toolCalls.length > 0 ? (
                <div className="space-y-1.5">
                  {msg.toolCalls.map((tc) => {
                    const mappedStatus = tc.status === "pending" ? "queued" : tc.status;
                    const standardCard = (
                      <ToneToolCallCard
                        toolName={tc.name}
                        status={mappedStatus}
                        input={tc.input}
                        output={tc.output}
                        error={tc.error}
                        durationMs={tc.durationMs}
                        locale={activeLocale}
                      />
                    );
                    return (
                      <div key={tc.id} className="space-y-1">
                        <HubToolRendererHost
                          toolCallId={tc.id}
                          toolName={tc.name}
                          status={tc.status}
                          input={tc.input}
                          output={tc.output}
                          error={tc.error}
                          locale={activeLocale}
                          spaceSlug={fdbContext.spaceSlug}
                          onNavigateUri={onNavigateUri}
                          fallbackToolCard={standardCard}
                        />
                        {standardCard}
                      </div>
                    );
                  })}
                </div>
              ) : null}
            </div>
          ) : undefined,
      })),
    [
      activeLocale,
      aiStream.isStreaming,
      copy.reasoningTitle,
      copy.steeredPrefix,
      fdbContext.spaceSlug,
      messages,
      onNavigateUri,
    ],
  );

  if (!open) return null;

  return (
    <aside
      data-slot="copilot-drawer"
      data-mode={mode}
      data-active-uri={fdbContext.fdbUri}
      role="complementary"
      aria-label={copy.title}
      className={toneCn(
        "fixed inset-y-0 right-0 z-[var(--tone-z-drawer,40)] flex w-full max-w-[440px] flex-col border-l border-[var(--tone-border)] bg-[var(--tone-bg-surface)] text-[var(--tone-ink)] shadow-[var(--tone-shadow-drawer,0_12px_32px_rgba(0,0,0,0.14))]",
      )}
    >
      {/* Header */}
      <div className="flex items-center justify-between gap-2 border-b border-[var(--tone-border)] bg-[var(--tone-bg)] px-4 py-3">
        <div className="flex min-w-0 items-center gap-2">
          <Sparkles
            className="h-4 w-4 shrink-0 text-[var(--tone-accent)]"
            strokeWidth={TONE_ICON_STROKE}
            absoluteStrokeWidth
          />
          <h2 className="truncate text-[length:var(--tone-text-sm)] font-semibold">{copy.title}</h2>
          <ToneBadge tone="neutral">
            <Lock className="h-3 w-3" strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
            <span>{copy.readOnlyBadge}</span>
          </ToneBadge>
        </div>
        <ToneButton variant="ghost" size="icon-sm" onClick={onClose} aria-label={copy.closeLabel}>
          <X className="h-4 w-4" strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
        </ToneButton>
      </div>

      {/* Active fdb:// Context Capsule */}
      <div
        data-slot="copilot-context-capsule"
        className="flex items-center gap-2 border-b border-[var(--tone-border-subtle)] bg-[var(--tone-bg-subtle)] px-4 py-2 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-secondary)]"
      >
        <Compass
          className="h-3.5 w-3.5 shrink-0 text-[var(--tone-ink-muted)]"
          strokeWidth={TONE_ICON_STROKE}
          absoluteStrokeWidth
        />
        <span className="shrink-0 font-medium text-[var(--tone-ink-muted)]">
          {copy.contextLabel}:
        </span>
        <span className="truncate font-mono text-[var(--tone-ink)]" title={fdbContext.fdbUri}>
          {fdbContext.title} ({fdbContext.fdbUri})
        </span>
      </div>

      {/* 5 Built-in Read-Only Context Providers */}
      <HubContextProviderHost
        locale={activeLocale}
        includeBuiltin
        selectedIds={selectedProviders}
        onToggleProvider={(provider, selected) => {
          setProviderOverrides((prev) => ({ ...prev, [provider.id]: selected }));
        }}
      />

      {/* Error Banner */}
      {errorBanner && (
        <div
          role="alert"
          className="border-b border-[var(--tone-danger-border)] bg-[var(--tone-danger-soft)] px-4 py-2 text-[length:var(--tone-text-xs)] text-[var(--tone-danger-ink)]"
        >
          {errorBanner}
        </div>
      )}

      {/* Main Conversation Stream */}
      <div className="tone-scrollbar flex min-h-0 flex-1 flex-col overflow-y-auto px-3 py-3">
        {messages.length === 0 ? (
          <div className="flex flex-1 flex-col items-center justify-center gap-1.5 px-4 text-center">
            <p className="text-[length:var(--tone-text-sm)] font-medium text-[var(--tone-ink)]">
              {copy.emptyTitle}
            </p>
            <p className="text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
              {copy.emptyHint}
            </p>
          </div>
        ) : (
          <ToneChatThread messages={threadMessages} locale={activeLocale} />
        )}

        {activeArtifact && (
          <div className="mt-3 border-t border-[var(--tone-border)] pt-3">
            <ToneArtifactCanvas
              title={activeArtifact.title}
              code={activeArtifact.content}
              defaultViewMode="code"
              language={activeArtifact.language}
              onClose={() => setActiveArtifact(null)}
              locale={activeLocale}
            />
          </div>
        )}
      </div>

      {/* Pending Clarify Prompt Card */}
      {pendingClarify && (
        <div
          data-slot="copilot-clarify-card"
          className="space-y-2 border-t border-[var(--tone-border)] bg-[var(--tone-bg-subtle)] px-4 py-2.5"
        >
          <p className="text-[length:var(--tone-text-xs)] font-medium text-[var(--tone-ink)]">
            {pendingClarify.prompt}
          </p>
          {pendingClarify.options && pendingClarify.options.length > 0 ? (
            <div className="flex flex-wrap gap-1.5">
              {pendingClarify.options.map((opt) => (
                <ToneButton
                  key={opt.id}
                  size="xs"
                  variant="secondary"
                  onClick={() => void handleClarifySubmit(opt.id)}
                >
                  {opt.label}
                </ToneButton>
              ))}
            </div>
          ) : (
            <div className="flex items-center gap-2">
              <input
                type="text"
                value={clarifyText}
                onChange={(e) => setClarifyText(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && !isImeComposing(e)) {
                    e.preventDefault();
                    void handleClarifySubmit();
                  }
                }}
                className="tone-field-surface flex-1 px-2.5 py-1 text-[length:var(--tone-text-xs)]"
              />
              <ToneButton size="xs" variant="primary" onClick={() => void handleClarifySubmit()}>
                {copy.clarifySubmit}
              </ToneButton>
            </div>
          )}
        </div>
      )}

      {/* Mid-Flight Steer Bar (only when a run is actively streaming) */}
      {activeRunId && aiStream.isStreaming && (
        <div
          data-slot="copilot-steer-bar"
          className="flex items-center gap-2 border-t border-[var(--tone-border-subtle)] bg-[var(--tone-bg-subtle)] px-3 py-2"
        >
          <input
            type="text"
            value={steerInput}
            onChange={(e) => setSteerInput(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && !isImeComposing(e)) {
                e.preventDefault();
                void handleSteerSubmit();
              }
            }}
            placeholder={copy.steerPlaceholder}
            aria-label={copy.steerPlaceholder}
            className="tone-field-surface flex-1 px-2.5 py-1 text-[length:var(--tone-text-xs)]"
          />
          <ToneButton
            size="xs"
            variant="secondary"
            disabled={!steerInput.trim()}
            onClick={() => void handleSteerSubmit()}
          >
            <Send className="h-3 w-3" strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
            <span>{copy.steerButton}</span>
          </ToneButton>
        </div>
      )}

      {/* Prompt Composer */}
      <div className="border-t border-[var(--tone-border)] bg-[var(--tone-bg)] p-3">
        <TonePromptComposer
          value={composerValue}
          onChange={setComposerValue}
          onSubmit={() => void handleSend(composerValue)}
          onStop={handleStop}
          streaming={aiStream.isStreaming}
          placeholder={copy.placeholder}
          locale={activeLocale}
        />
      </div>
    </aside>
  );
}
