import { useId, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { cn } from "../lib/utils";
import { Button } from "./ui/button";

export function SessionGoal({ goal, className }: { goal: string; className?: string }) {
	const { t } = useTranslation();
	const id = useId();
	const text = useRef<HTMLParagraphElement>(null);
	const toggle = useRef<HTMLButtonElement>(null);
	const [open, setOpen] = useState(false);
	const [cut, setCut] = useState(false);
	useLayoutEffect(() => {
		const element = text.current;
		if (!element) return;
		const measure = () => {
			element.classList.add("line-clamp-3");
			const isCut = element.scrollHeight > element.clientHeight + 1;
			if (!isCut && toggle.current === document.activeElement) element.focus({ preventScroll: true });
			setCut(isCut);
			element.classList.toggle("line-clamp-3", !open);
		};
		measure();
		const resized = new ResizeObserver(measure);
		resized.observe(element);
		return () => resized.disconnect();
	}, [goal, open]);
	return (
		<div className="flex min-w-0 flex-1 flex-col space-y-2">
			<p ref={text} id={id} tabIndex={-1} className={cn("break-words whitespace-pre-line", className, !open && "line-clamp-3")}>{goal}</p>
			{cut ? (
				<Button
					ref={toggle}
					type="button"
					variant="quiet"
					size="xs"
					className="-ms-2 self-start"
					aria-expanded={open}
					aria-controls={id}
					onClick={() => setOpen(!open)}
				>
					{t(open ? "shell.showLess" : "shell.showMore")}
				</Button>
			) : null}
		</div>
	);
}
