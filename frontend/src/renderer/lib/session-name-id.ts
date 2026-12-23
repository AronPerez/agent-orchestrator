/** "name · ID", so that two sessions with one name can be told apart. Without a name of its own, the ID once. */
export function sessionNameAndId(name: string | undefined, id: string): string {
	return name && name !== id ? `${name} · ${id}` : id;
}
