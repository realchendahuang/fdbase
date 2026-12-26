import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, it } from "node:test";

import { BUILTIN_HUB_CONTEXT_PROVIDERS } from "../shell/hub-slot-contracts.ts";
import {
  HOST_SDK_EXPORT_SYMBOLS,
  HOST_SDK_VERSION,
  getHostSDKFacade,
  hasHostSDKFacadeSymbol,
} from "../shell/plugin-host-facade.ts";

const WEB_SRC_ROOT = resolve(import.meta.dirname, "..");

function readSource(relPath: string): string {
  return readFileSync(resolve(WEB_SRC_ROOT, relPath), "utf8");
}

function listStaticImportSpecifiers(source: string): string[] {
  const specifiers: string[] = [];
  const staticImportRe = /^\s*import\s+(?:type\s+)?(?:[\s\S]*?\s+from\s+)?["']([^"']+)["']/gm;
  for (const match of source.matchAll(staticImportRe)) {
    if (match[1]) specifiers.push(match[1]);
  }
  return specifiers;
}

describe("ADR-0017 PR-03 @fdbase/tone-ui/ai lazy isolation & Host SDK v1.2.0 ratchet", () => {
  it("prevents main shell entry files from statically importing tone-ui-ai-bridge, tone/ai, or CopilotDrawer", () => {
    const guardedMainFiles = [
      "main.tsx",
      "shell/ShellWorkspace.tsx",
      "shell/ShellHeader.tsx",
      "shell/bridges/tone-ui-bridge.ts",
      "shell/copilot/useCopilotShortcut.ts",
    ];
    const forbiddenPatterns = [
      /tone-ui-ai-bridge/,
      /components\/tone\/ai/,
      /CopilotDrawer/,
      /@fdbase\/tone-ui\/ai/,
    ];

    for (const relPath of guardedMainFiles) {
      const src = readSource(relPath);
      const staticImports = listStaticImportSpecifiers(src);
      for (const spec of staticImports) {
        for (const forbidden of forbiddenPatterns) {
          assert.equal(
            forbidden.test(spec),
            false,
            `${relPath} must not statically import ${spec} (breaks PR-03 main bundle budget)`,
          );
        }
      }
    }
  });

  it("uses React.lazy() for CopilotDrawer inside ShellWorkspace", () => {
    const shellWorkspaceSrc = readSource("shell/ShellWorkspace.tsx");
    assert.match(
      shellWorkspaceSrc,
      /lazy\(\(\)\s*=>\s*import\(["']@\/components\/copilot\/CopilotDrawer["']\)/,
    );
  });

  it("pins HOST_SDK_VERSION=1.2.0 and exposes all PR-03 symbols on the frozen facade", () => {
    assert.equal(HOST_SDK_VERSION, "1.2.0");

    const facade = getHostSDKFacade();
    assert.equal(facade.sdkVersion, "1.2.0");
    assert.equal(Object.isFrozen(facade), true);

    const requiredNewSymbols = [
      "api.openEventStream",
      "context.getActiveViewContext",
      "context.registerProvider",
    ] as const;

    for (const sym of requiredNewSymbols) {
      assert.equal(
        (HOST_SDK_EXPORT_SYMBOLS as readonly string[]).includes(sym),
        true,
        `missing ${sym} in HOST_SDK_EXPORT_SYMBOLS`,
      );
      assert.equal(
        hasHostSDKFacadeSymbol(facade, sym),
        true,
        `missing ${sym} on live HostSDKFacade`,
      );
    }
  });

  it("declares all 5 built-in read-only hub.contextProvider slots and preserves WORKSPACE_SUITE_COMPILED_IN=false", () => {
    const providerIds = BUILTIN_HUB_CONTEXT_PROVIDERS.map((p) => p.slotId);
    assert.deepEqual(providerIds, [
      "ctx.spaces.files",
      "ctx.tables.records",
      "ctx.ontology.graph",
      "ctx.skills.catalog",
      "ctx.mcp.tools",
    ]);

    const builtinSrc = readSource("shell/builtin-plugins.ts");
    assert.match(builtinSrc, /WORKSPACE_SUITE_COMPILED_IN:\s*boolean\s*=\s*false/);
    for (const id of providerIds) {
      assert.equal(
        builtinSrc.includes(`"${id}"`),
        true,
        `builtin-plugins.ts must register built-in hub.contextProvider ${id}`,
      );
    }
  });

  it("configures independent tone-ui-ai-bridge entry in vite.config.ts", () => {
    const viteConfigSrc = readFileSync(resolve(WEB_SRC_ROOT, "../vite.config.ts"), "utf8");
    assert.equal(viteConfigSrc.includes('"tone-ui-ai-bridge"'), true);
    assert.equal(viteConfigSrc.includes("tone-ui-ai-bridge.ts"), true);
    assert.equal(viteConfigSrc.includes("assets/[name].js"), true);
  });
});
