import { installMock } from "./mock";

// A sandboxed frame throws on storage access; keep preferences in memory there.
for (const name of ["localStorage", "sessionStorage"] as const) {
	try {
		void window[name].length;
	} catch {
		const kept = new Map<string, string>();
		const storage: Storage = {
			get length() {
				return kept.size;
			},
			clear: () => kept.clear(),
			getItem: (key) => kept.get(key) ?? null,
			key: (index) => [...kept.keys()][index] ?? null,
			removeItem: (key) => void kept.delete(key),
			setItem: (key, value) => void kept.set(key, value),
		};
		Object.defineProperty(window, name, { value: storage });
	}
}

installMock();
// Dynamic, so the app's module graph evaluates after the mock is in place.
void import("../src/main");
