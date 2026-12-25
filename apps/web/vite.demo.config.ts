import { readFileSync } from "node:fs";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig, type Plugin } from "vite";

// Design demo: the real console on sample data, no API needed.
//   pnpm demo         dev server
//   pnpm demo:build   dist-demo/index.html, one self-contained file
const demoEntry: Plugin = {
	name: "kern-demo-entry",
	transformIndexHtml: {
		order: "pre",
		handler: (html) => html.replace("/src/main.tsx", "/demo/main.ts"),
	},
};

// A single file opened from disk or in a sandboxed frame has no usable URL
// history, so the build routes in memory and inlines every asset.
const singleFile: Plugin = {
	name: "kern-demo-single-file",
	apply: "build",
	enforce: "post",
	transform(code, id) {
		if (!id.endsWith("/src/main.tsx")) return;
		return code.replaceAll("createBrowserRouter", "createMemoryRouter");
	},
	// Last, so Vite has already filled in its import placeholders.
	generateBundle: {
		order: "post",
		handler(_, bundle) {
			const html = bundle["index.html"];
			if (html?.type !== "asset") return;
			let out = String(html.source);
			for (const [name, item] of Object.entries(bundle)) {
				if (item.type === "chunk") {
					const code = item.code.replaceAll("</script", "<\\/script");
					out = out
						.replace(/<script type="module"[^>]*><\/script>/, "")
						.replace("</body>", () => `<script type="module">${code}</script></body>`);
					delete bundle[name];
				} else if (name.endsWith(".css")) {
					out = out.replace(
						/<link rel="stylesheet"[^>]*href="\/assets[^>]*>/,
						() => `<style>${item.source}</style>`,
					);
					delete bundle[name];
				}
			}
			const inline = (file: string) => readFileSync(new URL(`./public/${file}`, import.meta.url));
			out = out
				.replace(
					'<script src="/theme-init.js"></script>',
					() => `<script>try{${inline("theme-init.js")}}catch{}</script>`,
				)
				.replaceAll(
					/url\(["']?(\/fonts\/[^"')]+)["']?\)/g,
					(_m, f: string) => `url(data:font/woff2;base64,${inline(f.slice(1)).toString("base64")})`,
				)
				.replaceAll(/<link\s[^>]*rel="preload"[^>]*>/g, "")
				.replace(
					"/favicon.svg",
					`data:image/svg+xml;base64,${inline("favicon.svg").toString("base64")}`,
				);
			html.source = out;
		},
	},
};

export default defineConfig({
	plugins: [react(), tailwindcss(), demoEntry, singleFile],
	server: { port: 5199 },
	build: {
		outDir: "dist-demo",
		copyPublicDir: false,
		modulePreload: false,
		cssCodeSplit: false,
		rollupOptions: { output: { codeSplitting: false } },
	},
});
