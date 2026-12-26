// monogram: "payments-api" is PA, "docs" is DO.
export function monogram(slug: string): string {
	const words = slug.split(/[^\p{L}\p{N}]+/u).filter(Boolean);
	const letters = words.length > 1 ? words[0]![0]! + words[1]![0]! : (words[0] ?? "?").slice(0, 2);
	return letters.toUpperCase();
}
