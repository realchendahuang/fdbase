import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { CopilotDrawer } from "@/components/copilot/CopilotDrawer";
import { ToneToolCallCard } from "@/components/tone/ai";
import { ensureBuiltinShellPlugins } from "@/shell/builtin-plugins";
import { BUILTIN_HUB_CONTEXT_PROVIDERS } from "@/shell/hub-slot-contracts";
import { HubToolRendererHost } from "@/shell/HubSlotHosts";
import { shellPluginRegistry } from "@/shell/plugin-registry";
import { TrustedEsmMountBoundary } from "@/shell/TrustedEsmMountBoundary";

describe("ADR-0017 PR-03 CopilotDrawer, hub slots & TrustedEsmMountBoundary UI", () => {
  beforeEach(() => {
    ensureBuiltinShellPlugins(shellPluginRegistry);
  });

  it("renders CopilotDrawer in read-only plan mode with active fdb:// capsule and all 5 built-in context providers", () => {
    render(
      <CopilotDrawer
        open
        activeNav="tables"
        spaceSlug="default"
        routeTargetId="orders"
        routeTitle="Orders"
        locale="en"
        onClose={vi.fn()}
      />,
    );

    const drawer = screen.getByRole("complementary", { name: "Copilot" });
    expect(drawer.getAttribute("data-mode")).toBe("plan");
    expect(drawer.getAttribute("data-active-uri")).toBe("fdb://default/tables/table/orders");
    expect(screen.getByText("Read-only Plan")).toBeTruthy();

    for (const provider of BUILTIN_HUB_CONTEXT_PROVIDERS) {
      const btn = drawer.querySelector(`[data-slot-id="${provider.slotId}"]`);
      expect(btn, `expected built-in context provider button ${provider.slotId}`).toBeTruthy();
    }
  });

  it("isolates throwing hub.toolRenderer plugins via HubSlotErrorBoundary and silently falls back to ToneToolCallCard", () => {
    const consoleErrorSpy = vi.spyOn(console, "error").mockImplementation(() => undefined);

    try {
      const crashingSlot = {
        id: "plugin.crash.renderer",
        pluginId: "plugin.crash",
        slot: "hub.toolRenderer" as const,
        order: 10,
        label: "Crashing Renderer",
        meta: { toolNames: ["search_kb"] },
        render: () => {
          throw new Error("plugin renderer exploded");
        },
      };

      const { container } = render(
        <HubToolRendererHost
          toolCallId="tc-1"
          toolName="search_kb"
          status="success"
          input={{ query: "adr-0017" }}
          output={{ hits: 3 }}
          locale="en"
          slots={[crashingSlot]}
          fallbackToolCard={
            <ToneToolCallCard
              toolName="search_kb"
              status="success"
              input={{ query: "adr-0017" }}
              output={{ hits: 3 }}
              locale="en"
            />
          }
        />,
      );

      const fallbackWrapper = container.querySelector('[data-slot-fallback="true"]');
      expect(fallbackWrapper).toBeTruthy();
      expect(screen.getByText("search_kb")).toBeTruthy();
    } finally {
      consoleErrorSpy.mockRestore();
    }
  });

  it("degrades untrusted or incompatible TrustedEsmMountBoundary plugins safely without crashing", () => {
    const { container } = render(
      <TrustedEsmMountBoundary
        pluginId="third-party-untrusted"
        signerTrust="untrusted"
        hostSdkRange=">=1.0.0 <2.0.0"
        mountProps={{ locale: "en" }}
      />,
    );

    const card = container.querySelector('[data-trusted-esm-fallback="diagnostic_card"]');
    expect(card).toBeTruthy();
    expect(card?.getAttribute("data-fallback-reason")).toBe("unsigned_or_third_party");
    expect(screen.getByRole("alert")).toBeTruthy();
  });
});
