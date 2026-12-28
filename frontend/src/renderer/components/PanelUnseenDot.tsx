/** The dot on a closed side panel's button: something new waits in the panel. Its parent is `relative`. */
export function PanelUnseenDot() {
	return (
		<span
			aria-hidden="true"
			className="pointer-events-none absolute -right-0.5 -top-0.5 size-1.5 rounded-full bg-primary ring-2 ring-background"
			data-testid="inspector-unseen-indicator"
		/>
	);
}
