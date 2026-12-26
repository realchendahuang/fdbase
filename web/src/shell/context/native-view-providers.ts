import { useEffect } from "react";

import {
  type HubContextProviderSnapshotInput,
  type HubNativeViewKind,
  hubContextRegistry,
} from "./hub-context-registry.ts";

export interface NativeViewContextInput {
  readonly viewKind: HubNativeViewKind;
  readonly spaceSlug: string;
  readonly resourceId?: string | null;
  readonly title: string;
  readonly selectionSummary?: string;
  readonly schemaHint?: Readonly<Record<string, unknown>>;
}

/**
 * Maps a shell navigation key (`spaces`, `tables`, `ontology`, `workflows`, `approvals`)
 * to one of the 5 canonical native microkernel `HubNativeViewKind` values.
 */
export function resolveNativeViewKind(navKey: string): HubNativeViewKind | null {
  switch (navKey.trim().toLowerCase()) {
    case "spaces":
    case "vault":
    case "kb":
      return "kb";
    case "tables":
      return "tables";
    case "ontology":
    case "data-foundation":
      return "ontology";
    case "workflows":
    case "automations":
      return "workflows";
    case "approvals":
      return "approvals";
    default:
      return null;
  }
}

/**
 * Builds a canonical read-only `fdb://` resource URI for a native microkernel view.
 */
export function buildNativeViewFdbUri(input: {
  viewKind: HubNativeViewKind;
  spaceSlug: string;
  resourceId?: string | null;
}): string {
  const space = encodeURIComponent(input.spaceSlug.trim() || "default");
  const target = input.resourceId?.trim();
  switch (input.viewKind) {
    case "kb":
      return target ? `fdb://${space}/vfs/file/${target}` : `fdb://${space}/vfs/space`;
    case "tables":
      return target ? `fdb://${space}/tables/table/${target}` : `fdb://${space}/tables`;
    case "ontology":
      return target ? `fdb://${space}/ontology/entity/${target}` : `fdb://${space}/ontology`;
    case "workflows":
      return target ? `fdb://${space}/workflows/workflow/${target}` : `fdb://${space}/workflows`;
    case "approvals":
      return target ? `fdb://${space}/approvals/approval/${target}` : `fdb://${space}/approvals`;
  }
}

export function buildNativeViewContextSnapshot(
  input: NativeViewContextInput,
): HubContextProviderSnapshotInput {
  const resourceId = input.resourceId?.trim() || undefined;
  return {
    viewKind: input.viewKind,
    spaceSlug: input.spaceSlug.trim() || "default",
    ...(resourceId ? { resourceId } : {}),
    resourceUri: buildNativeViewFdbUri({
      viewKind: input.viewKind,
      spaceSlug: input.spaceSlug,
      resourceId,
    }),
    title: input.title.trim() || input.viewKind,
    ...(input.selectionSummary ? { selectionSummary: input.selectionSummary } : {}),
    ...(input.schemaHint ? { schemaHint: input.schemaHint } : {}),
  };
}

/**
 * Registers the active native microkernel view's read-only context snapshot into
 * `hubContextRegistry` and automatically cleans up on unmount or route change.
 */
export function useRegisterHubViewContext(
  providerId: string,
  input: NativeViewContextInput | null,
  priority = 10,
): void {
  useEffect(() => {
    if (!input) return undefined;
    const snapshot = buildNativeViewContextSnapshot(input);
    return hubContextRegistry.registerProvider({
      providerId,
      priority,
      getContext: () => snapshot,
    });
  }, [providerId, priority, input]);
}
