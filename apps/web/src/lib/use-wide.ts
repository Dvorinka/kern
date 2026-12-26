import { useEffect, useState } from "react";

const QUERY = "(min-width: 1001px)";

/** Room for a list and its open item at once; matches the .desk breakpoint. */
export function useWide(): boolean {
	const [wide, setWide] = useState(() => matchMedia(QUERY).matches);
	useEffect(() => {
		const m = matchMedia(QUERY);
		const change = () => setWide(m.matches);
		m.addEventListener("change", change);
		return () => m.removeEventListener("change", change);
	}, []);
	return wide;
}
