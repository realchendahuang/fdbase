import { fileURLToPath, URL } from "node:url";

import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

export default defineConfig(() => {
  return {
    plugins: [react(), tailwindcss()],
    resolve: {
      alias: {
        "@": fileURLToPath(new URL("./src", import.meta.url)),
      },
    },
    build: {
      rollupOptions: {
        preserveEntrySignatures: "exports-only",
        input: {
          index: fileURLToPath(new URL("./index.html", import.meta.url)),
          "shell-sdk-bridge": fileURLToPath(
            new URL("./src/shell/bridges/shell-sdk-bridge.ts", import.meta.url),
          ),
          "tone-ui-bridge": fileURLToPath(
            new URL("./src/shell/bridges/tone-ui-bridge.ts", import.meta.url),
          ),
          "tone-ui-ai-bridge": fileURLToPath(
            new URL("./src/shell/bridges/tone-ui-ai-bridge.ts", import.meta.url),
          ),
        },
        output: {
          entryFileNames(chunkInfo) {
            if (
              chunkInfo.name === "shell-sdk-bridge" ||
              chunkInfo.name === "tone-ui-bridge" ||
              chunkInfo.name === "tone-ui-ai-bridge"
            ) {
              return "assets/[name].js";
            }
            return "assets/[name]-[hash].js";
          },
          manualChunks(id) {
            if (id.includes("commonjsHelpers")) return "react-core";
            if (
              id.includes("/src/components/tone/ai.tsx") ||
              id.includes("/src/components/tone/agent-graph") ||
              id.includes("/src/components/tone/agent-plan-card") ||
              id.includes("/src/components/tone/agent-tree") ||
              id.includes("/src/components/tone/activity-rail") ||
              id.includes("/src/components/tone/artifact-canvas") ||
              id.includes("/src/components/tone/chat-thread") ||
              id.includes("/src/components/tone/diff-viewer") ||
              id.includes("/src/components/tone/stream-markdown") ||
              id.includes("/src/components/tone/thread-minimap") ||
              id.includes("/src/components/tone/tool-call-card") ||
              id.includes("/src/components/tone/tool-trace")
            ) {
              return "tone-ai-primitives";
            }
            if (!id.includes("node_modules")) return undefined;
            if (
              id.includes("@base-ui/react/toast") ||
              id.includes("@base-ui/react/tooltip") ||
              id.includes("@base-ui/react/menu") ||
              id.includes("@base-ui/react/popover") ||
              id.includes("@base-ui/react/avatar") ||
              id.includes("@base-ui/react/separator") ||
              id.includes("@base-ui/react/direction-provider") ||
              id.includes("@base-ui/react/floating-ui-react") ||
              id.includes("@base-ui/react/utils") ||
              id.includes("@base-ui/react/internals") ||
              id.includes("@base-ui/react/merge-props") ||
              id.includes("@base-ui/react/use-render") ||
              id.includes("@base-ui/utils") ||
              id.includes("@floating-ui/")
            ) {
              return "base-ui-shell";
            }
            if (
              (id.includes("/motion/") ||
                id.includes("/framer-motion/") ||
                id.includes("/motion-dom/") ||
                id.includes("/motion-utils/")) &&
              !id.includes("dom-animation") &&
              !id.includes("dom-max") &&
              !id.includes("features/animation") &&
              !id.includes("features/gestures") &&
              !id.includes("features/exit")
            ) {
              return "motion-vendor";
            }
            if (id.includes("/lowlight/") || id.includes("/highlight.js/")) {
              return "markdown-highlight";
            }
            if (id.includes("/katex/")) return "markdown-math";
            // Keep Mermaid's entry module in a named chunk (avoiding `index-*.js` collision) while
            // letting Rollup preserve Mermaid v13's dynamic `@mermaid-js/*` sub-chunk splits.
            if (
              id.includes("/node_modules/mermaid/") ||
              /@mermaid-js\/core\/dist\/index\./.test(id)
            ) {
              return "markdown-mermaid-core";
            }
            if (id.includes("/@lexical/") || id.includes("/lexical/")) {
              return "wiki-editor";
            }
            if (id.includes("/@visactor/vtable-gantt/")) {
              return "tables-vtable-gantt";
            }
            if (id.includes("/@visactor/vtable/")) {
              return "tables-vtable";
            }
            if (id.includes("/@visactor/")) {
              return "tables-visactor-core";
            }
            if (id.includes("/@dnd-kit/")) {
              return "tables-dnd-kit";
            }
            if (
              id.includes("/@tanstack/react-virtual/") ||
              id.includes("/@tanstack/virtual-core/")
            ) {
              return "tables-virtual";
            }
            if (id.includes("/@xyflow/") || id.includes("/zustand/")) {
              return "workflow-canvas";
            }
            if (
              id.includes("/node_modules/react/") ||
              id.includes("/node_modules/react-dom/") ||
              id.includes("/node_modules/scheduler/")
            ) {
              return "react-core";
            }
            return undefined;
          },
        },
      },
    },
    server: {
      port: 5173,
      proxy: {
        "/api": "http://127.0.0.1:8080",
        "/openapi.json": "http://127.0.0.1:8080",
        "/docs": "http://127.0.0.1:8080",
      },
    },
  };
});
