import * as React from "react";

const MOBILE_BREAKPOINT = 768;

/** The same test outside rendering: for an event handler, or a first mount the hook has not measured yet. */
export function isMobileWidth() {
	return window.innerWidth < MOBILE_BREAKPOINT;
}

export function useIsMobile() {
	const [isMobile, setIsMobile] = React.useState<boolean | undefined>(undefined);

	React.useEffect(() => {
		const mql = window.matchMedia(`(max-width: ${MOBILE_BREAKPOINT - 1}px)`);
		const onChange = () => {
			setIsMobile(window.innerWidth < MOBILE_BREAKPOINT);
		};
		mql.addEventListener("change", onChange);
		setIsMobile(window.innerWidth < MOBILE_BREAKPOINT);
		return () => mql.removeEventListener("change", onChange);
	}, []);

	return !!isMobile;
}
