import { build } from "esbuild"
import { copyFile, mkdir } from "node:fs/promises"
await mkdir("dist", { recursive: true })
await build({
  entryPoints: ["src/main.jsx"],
  bundle: true,
  format: "esm",
  minify: true,
  target: "safari15",
  external: ["/wails/runtime.js"],
  outfile: "dist/panel.js",
  jsx: "automatic",
  legalComments: "none",
  define: { "process.env.NODE_ENV": '"production"' },
})
await copyFile("src/index.html", "dist/index.html")
