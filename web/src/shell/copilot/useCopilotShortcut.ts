import { useCallback, useEffect, useState } from "react";

import { isImeComposing } from "@/lib/tone-runtime";

export interface UseCopilotShortcutReturn {
  readonly open: boolean;
  readonly mounted: boolean;
  readonly openDrawer: () => void;
  readonly closeDrawer: () => void;
  readonly toggleDrawer: () => void;
}

/**
 * Ultra-lightweight (< 1.5 KB) global `⌘J` / `Ctrl+J` shortcut and lazy-mount state hook
 * for the companion `CopilotDrawer`. Zero imports from `@/components/tone/ai` or
 * `tone-ui-ai-bridge.ts` so the main bundle pays 0 bytes before first activation.
 */
export function useCopilotShortcut(enabled = true): UseCopilotShortcutReturn {
  const [open, setOpen] = useState(false);
  const [mounted, setMounted] = useState(false);

  const openDrawer = useCallback(() => {
    setMounted(true);
    setOpen(true);
  }, []);

  const closeDrawer = useCallback(() => {
    setOpen(false);
  }, []);

  const toggleDrawer = useCallback(() => {
    setMounted(true);
    setOpen((prev) => !prev);
  }, []);

  useEffect(() => {
    if (!enabled || typeof window === "undefined") return undefined;

    const onKeyDown = (event: KeyboardEvent) => {
      if (isImeComposing(event)) return;
      if ((event.metaKey || event.ctrlKey) && !event.altKey && !event.shiftKey) {
        if (event.key.toLowerCase() === "j") {
          event.preventDefault();
          toggleDrawer();
          return;
        }
      }
      if (event.key === "Escape" && open) {
        event.preventDefault();
        closeDrawer();
      }
    };

    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [closeDrawer, enabled, open, toggleDrawer]);

  return {
    open,
    mounted,
    openDrawer,
    closeDrawer,
    toggleDrawer,
  };
}
