// The run list's filters live in the URL next to the open run's job and step.
// Moving to another run keeps the first and drops the second.
export function listSearch(params: URLSearchParams): string {
	const next = new URLSearchParams(params);
	next.delete("job");
	next.delete("step");
	return next.toString();
}
