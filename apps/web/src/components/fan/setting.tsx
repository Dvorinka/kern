import type { ReactNode } from "react";

/** One setting: what it is on the left, the control on the right. */
export function Setting({
	label,
	hint,
	children,
}: {
	label: string;
	hint?: ReactNode;
	children: ReactNode;
}) {
	return (
		<div className="set">
			<div>
				<b>{label}</b>
				{hint && <small>{hint}</small>}
			</div>
			<div className="set-ctl">{children}</div>
		</div>
	);
}

/** Saves when the field is left or Enter is pressed, and only when it changed. */
export function CommitInput({
	label,
	value,
	onCommit,
	disabled,
	...rest
}: {
	label: string;
	value: string;
	onCommit: (v: string) => void;
	disabled?: boolean;
	type?: string;
	min?: number;
	max?: number;
	placeholder?: string;
	list?: string;
	className?: string;
}) {
	return (
		<input
			{...rest}
			key={value}
			className={`fld ${rest.className ?? ""}`}
			aria-label={label}
			disabled={disabled}
			defaultValue={value}
			onKeyDown={(e) => e.key === "Enter" && e.currentTarget.blur()}
			onBlur={(e) => {
				const v = e.currentTarget.value.trim();
				if (v !== value) onCommit(v);
			}}
		/>
	);
}

export function Switch({
	label,
	on,
	onChange,
	disabled,
	title,
}: {
	label: string;
	on: boolean;
	onChange: (on: boolean) => void;
	disabled?: boolean;
	title?: string;
}) {
	return (
		<button
			type="button"
			role="switch"
			className="switch"
			aria-label={label}
			aria-checked={on}
			disabled={disabled}
			title={title}
			onClick={() => onChange(!on)}
		/>
	);
}
