export function withTerminalScrollGuard(showLatestOutput: () => void): () => void {
	return () => {
		try {
			showLatestOutput();
		} catch {
			console.warn("Unable to show latest terminal output");
		}
	};
}
