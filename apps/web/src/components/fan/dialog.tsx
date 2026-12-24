import { useEffect, useRef, useState, type ReactNode } from "react";
import { Check, Copy, X } from "lucide-react";

export function Dialog({
	title,
	onClose,
	children,
	bare,
}: {
	title: string;
	onClose: () => void;
	children: ReactNode;
	bare?: boolean;
}) {
	const ref = useRef<HTMLDialogElement>(null);
	useEffect(() => {
		const el = ref.current;
		if (el && !el.open) el.showModal();
	}, []);
	return (
		<dialog
			ref={ref}
			aria-label={title}
			className={bare ? "fan-dialog bare" : "fan-dialog"}
			onClose={onClose}
			onClick={(e) => e.target === ref.current && ref.current?.close()}
		>
			<div className="fan-dialog-body">
				{!bare && (
					<header className="fan-dialog-head">
						<h2>{title}</h2>
						<button
							type="button"
							className="icon-btn"
							aria-label="Close"
							onClick={() => ref.current?.close()}
						>
							<X size={18} />
						</button>
					</header>
				)}
				{children}
			</div>
		</dialog>
	);
}

export function CopyButton({ text, label = "Copy" }: { text: string; label?: string }) {
	const [result, setResult] = useState<"copied" | "failed" | null>(null);
	const timeout = useRef<ReturnType<typeof setTimeout> | null>(null);
	useEffect(
		() => () => {
			if (timeout.current != null) clearTimeout(timeout.current);
		},
		[],
	);

	return (
		<button
			type="button"
			className="btn"
			disabled={!text}
			onClick={async () => {
				if (timeout.current != null) clearTimeout(timeout.current);
				try {
					await navigator.clipboard.writeText(text);
					setResult("copied");
				} catch {
					setResult("failed");
				}
				timeout.current = setTimeout(() => setResult(null), 2000);
			}}
		>
			{result === "copied" ? (
				<Check size={14} aria-hidden="true" />
			) : (
				<Copy size={14} aria-hidden="true" />
			)}
			<span aria-live="polite">
				{result === "copied" ? "Copied" : result === "failed" ? "Copy unavailable" : label}
			</span>
		</button>
	);
}

export function CopyLine({ text }: { text: string }) {
	return (
		<div className="copyline">
			<code>{text}</code>
			<CopyButton text={text} />
		</div>
	);
}
