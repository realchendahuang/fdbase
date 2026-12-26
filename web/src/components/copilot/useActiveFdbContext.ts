import { useMemo } from "react";

import {
  type HubActiveViewContext,
  useActiveHubViewContext,
} from "@/shell/context/hub-context-registry";
import {
  buildNativeViewFdbUri,
  resolveNativeViewKind,
} from "@/shell/context/native-view-providers";
import { resolveRecommendedContextProviderIds } from "@/shell/hub-slot-contracts";

export interface ActiveFdbContextInput {
  readonly activeNav: string;
  readonly spaceSlug: string;
  readonly routeTargetId?: string | null;
  readonly routeTitle?: string;
}

export interface ActiveFdbContextSnapshot {
  readonly fdbUri: string;
  readonly spaceSlug: string;
  readonly title: string;
  readonly viewKind: string;
  readonly activeViewContext: HubActiveViewContext | null;
  readonly recommendedProviderIds: ReadonlyArray<string>;
}

/**
 * Combines active shell navigation state with any registered `hub.contextProvider`
 * native view snapshot to produce the current `fdb://` URI and auto-recommended
 * read-only context providers for `CopilotDrawer`.
 */
export function useActiveFdbContext(input: ActiveFdbContextInput): ActiveFdbContextSnapshot {
  const registeredContext = useActiveHubViewContext();

  return useMemo(() => {
    const spaceSlug = registeredContext?.spaceSlug?.trim() || input.spaceSlug.trim() || "default";
    const nativeKind = registeredContext?.viewKind ?? resolveNativeViewKind(input.activeNav);

    const fdbUri =
      registeredContext?.resourceUri ||
      (nativeKind
        ? buildNativeViewFdbUri({
            viewKind: nativeKind,
            spaceSlug,
            resourceId: registeredContext?.resourceId ?? input.routeTargetId,
          })
        : `fdb://${encodeURIComponent(spaceSlug)}/${encodeURIComponent(input.activeNav || "workspace")}`);

    const title =
      registeredContext?.title || input.routeTitle?.trim() || input.activeNav || spaceSlug;

    const recommendedProviderIds = resolveRecommendedContextProviderIds(input.activeNav, fdbUri);

    return {
      fdbUri,
      spaceSlug,
      title,
      viewKind: nativeKind ?? input.activeNav,
      activeViewContext: registeredContext,
      recommendedProviderIds,
    };
  }, [input.activeNav, input.routeTargetId, input.routeTitle, input.spaceSlug, registeredContext]);
}
