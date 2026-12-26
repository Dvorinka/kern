import { useEffect, useRef, useState, type ReactNode } from "react";
import { Check, Copy, X } from "lucide-react";

export function Dialog({
	title,
	onClose,
	children,
	sheet,
	wide,
}: {
	title: string;
	onClose: () => void;
	children: ReactNode;
	/** Rises out of the dock instead of opening in the middle. */
	sheet?: boolean;
	wide?: boolean;
}) {
	const ref = useRef<HTMLDialogElement>(null);
	useEffect(() => {
		const el = ref.current;
		if (!el || el.open) return;
		el.showModal();
		// A form starts in its first field, not on the close button.
		el.querySelector<HTMLElement>(
			"form :is(input:not([type=checkbox], [type=radio]), textarea)",
		)?.focus();
	}, []);
	return (
		<dialog
			ref={ref}
			aria-label={title}
			className={`fan-dialog${sheet ? " sheet" : ""}${wide ? " wide" : ""}`}
			onClose={onClose}
			onClick={(e) => e.target === ref.current && ref.current?.close()}
		>
			<div className="fan-dialog-body">
				{!sheet && (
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

/** A button that asks before it does something that cannot be undone. */
export function ConfirmButton({
	ask,
	hint,
	action,
	onConfirm,
	className = "btn",
	children,
	...rest
}: {
	ask: string;
	hint?: ReactNode;
	/** What the confirming button says. */
	action: string;
	onConfirm: () => void;
	className?: string;
	children: ReactNode;
	disabled?: boolean;
	title?: string;
	"aria-label"?: string;
}) {
	const [open, setOpen] = useState(false);
	return (
		<>
			<button type="button" className={className} {...rest} onClick={() => setOpen(true)}>
				{children}
			</button>
			{open && (
				<Dialog title={ask} onClose={() => setOpen(false)}>
					{hint && <p>{hint}</p>}
					<div className="acts dialog-acts">
						<button
							type="button"
							className="btn danger"
							onClick={() => {
								setOpen(false);
								onConfirm();
							}}
						>
							{action}
						</button>
						<button type="button" className="btn" onClick={() => setOpen(false)}>
							Cancel
						</button>
					</div>
				</Dialog>
			)}
		</>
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

export function CopyLine({ text, label }: { text: string; label?: string }) {
	return (
		<div className="copyline">
			<code>{text}</code>
			<CopyButton text={text} label={label} />
		</div>
	);
}
