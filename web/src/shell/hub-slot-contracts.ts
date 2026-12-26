/**
 * Runtime TypeScript contracts for activated `hub.contextProvider` and
 * `hub.toolRenderer` slots (ADR-0017 PR-03 / Spec 04 Module 2).
 */

export type BuiltinContextSourceKind = "spaces" | "tables" | "ontology" | "skills" | "mcp";

export interface HubContextAttachment {
  /** Globally stable resource URI, e.g. `fdb://default/vfs/file/arch.md` or `fdb://default/tables/tbl_123`. */
  readonly uri: string;
  readonly sourceKind: BuiltinContextSourceKind | "plugin";
  readonly providerId: string;
  readonly label: string;
  /** Redacted, bounded read-only summary text (never raw secrets or cookies). */
  readonly snippet: string;
  readonly estimatedTokens: number;
  readonly redacted?: boolean;
  readonly metadata?: Readonly<Record<string, string | number | boolean>>;
}

export interface HubContextResolveInput {
  readonly spaceSlug: string;
  readonly activeNav: string;
  readonly activeResourceUri?: string | null;
  readonly searchQuery?: string;
  /** Per-provider token ceiling (default 4000). */
  readonly maxTokens: number;
  readonly signal?: AbortSignal;
}

export interface HubContextProviderContract {
  readonly providerId: string;
  readonly slotId: string;
  readonly sourceKind: BuiltinContextSourceKind | "plugin";
  readonly title: string;
  readonly titleZh: string;
  readonly defaultMaxTokens: number;
  readonly readonlyEndpoint: string;
  readonly defaultEnabled: boolean;
  readonly matchesRoute?: (activeNav: string, activeUri?: string | null) => boolean;
}

export interface HubToolRendererContractPayload {
  readonly toolCallId: string;
  readonly toolName: string;
  readonly status: "pending" | "running" | "completed" | "failed" | "awaiting_approval";
  readonly inputPreview?: string;
  readonly output?: unknown;
  readonly toneIrDocument?: Record<string, unknown>;
  readonly durationMs?: number;
  readonly isError?: boolean;
  readonly onNavigateUri?: (uri: string) => void;
}

/** Default total token ceiling across all selected context providers per Copilot turn. */
export const HUB_CONTEXT_TOTAL_TOKEN_BUDGET = 12_000;

/**
 * Canonical 5 built-in read-only `hub.contextProvider` descriptors covering
 * Living KB (Spaces), Tables, Ontology, Skills, and MCP tools.
 */
export const BUILTIN_HUB_CONTEXT_PROVIDERS: ReadonlyArray<HubContextProviderContract> =
  Object.freeze([
    Object.freeze({
      providerId: "ctx.spaces.files",
      slotId: "ctx.spaces.files",
      sourceKind: "spaces" as const,
      title: "Living KB Docs",
      titleZh: "知识库文档",
      defaultMaxTokens: 4_000,
      readonlyEndpoint: "/api/v1/spaces/{slug}/files",
      defaultEnabled: true,
      matchesRoute: (nav: string, uri?: string | null) =>
        nav === "spaces" || Boolean(uri && /\/(vfs|file|code|space)\b/i.test(uri)),
    }),
    Object.freeze({
      providerId: "ctx.tables.records",
      slotId: "ctx.tables.records",
      sourceKind: "tables" as const,
      title: "Tables Views & Records",
      titleZh: "多维表视图/记录",
      defaultMaxTokens: 3_500,
      readonlyEndpoint: "/api/v1/tables",
      defaultEnabled: true,
      matchesRoute: (nav: string, uri?: string | null) =>
        nav === "tables" || Boolean(uri && /\/(tables|table|record)\b/i.test(uri)),
    }),
    Object.freeze({
      providerId: "ctx.ontology.graph",
      slotId: "ctx.ontology.graph",
      sourceKind: "ontology" as const,
      title: "Ontology Objects & Classes",
      titleZh: "数据本体对象/类",
      defaultMaxTokens: 3_000,
      readonlyEndpoint: "/api/v1/spaces/{slug}/ontology/entities?limit=30",
      defaultEnabled: false,
      matchesRoute: (nav: string, uri?: string | null) =>
        nav === "ontology" || Boolean(uri && /\/(ontology|connector)\b/i.test(uri)),
    }),
    Object.freeze({
      providerId: "ctx.skills.catalog",
      slotId: "ctx.skills.catalog",
      sourceKind: "skills" as const,
      title: "Skills Catalog",
      titleZh: "技能目录",
      defaultMaxTokens: 2_000,
      readonlyEndpoint: "/api/v1/spaces/{slug}/skills/manifest",
      defaultEnabled: false,
      matchesRoute: (nav: string, uri?: string | null) =>
        nav === "dev_studio" || Boolean(uri && /\/(app|skills)\b/i.test(uri)),
    }),
    Object.freeze({
      providerId: "ctx.mcp.tools",
      slotId: "ctx.mcp.tools",
      sourceKind: "mcp" as const,
      title: "MCP Tools",
      titleZh: "MCP 工具服务",
      defaultMaxTokens: 2_000,
      readonlyEndpoint: "/api/v1/spaces/{slug}/mcp/servers/summary",
      defaultEnabled: false,
      matchesRoute: (_nav: string, uri?: string | null) => Boolean(uri && /\/mcp\b/i.test(uri)),
    }),
  ]);

/**
 * Computes auto-recommended built-in provider IDs for the active route/URI.
 */
export function resolveRecommendedContextProviderIds(
  activeNav: string,
  activeResourceUri?: string | null,
): ReadonlyArray<string> {
  const matched = BUILTIN_HUB_CONTEXT_PROVIDERS.filter((p) =>
    p.matchesRoute?.(activeNav, activeResourceUri),
  ).map((p) => p.slotId);
  return matched.length > 0 ? matched : ["ctx.spaces.files"];
}

/**
 * Trims a prioritized list of context attachments so total `estimatedTokens`
 * stays strictly within `maxTotalTokens` (default 12,000).
 */
export function trimContextAttachmentsToBudget(
  attachments: ReadonlyArray<HubContextAttachment>,
  maxTotalTokens = HUB_CONTEXT_TOTAL_TOKEN_BUDGET,
): { items: HubContextAttachment[]; totalTokens: number; trimmed: boolean } {
  const items: HubContextAttachment[] = [];
  let totalTokens = 0;
  let trimmed = false;

  for (const att of attachments) {
    const cost = Math.max(0, Math.trunc(att.estimatedTokens));
    if (totalTokens + cost > maxTotalTokens) {
      trimmed = true;
      continue;
    }
    items.push(att);
    totalTokens += cost;
  }

  return { items, totalTokens, trimmed };
}
