export function sessionLinkHostQualifier(raw: string): { hostId?: string } | undefined {
	const link = raw.split("#", 1)[0]!;
	const query = link.indexOf("?");
	const search = query < 0 ? "" : link.slice(query);
	if (/[\u0000-\u001f\u007f]/.test(search) || search.startsWith("??")) return undefined;
	const hosts = new URLSearchParams(search).getAll("host");
	if (hosts.length === 0) return {};
	if (hosts.length !== 1 || !/^[A-Za-z0-9_-]+$/.test(hosts[0]!)) return undefined;
	return { hostId: hosts[0] };
}
