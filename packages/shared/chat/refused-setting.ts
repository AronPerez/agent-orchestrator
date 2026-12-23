// The daemon's sentence for a refused chat setting (ports.ChatSettingRefusedError),
// with the technical text on the lines after it. Desktop and phone both read it here.
const REFUSED_SETTING = /^(The agent refused the (?:effort|model|permission) setting "[^\n]*"\. Choose another one in the chat's settings, then send your message again\.)(?:\n([\s\S]*))?$/;

export function refusedSettingFailure(error: string): { sentence: string; technical?: string } | undefined {
	const match = REFUSED_SETTING.exec(error.trim());
	return match ? { sentence: match[1]!, technical: match[2] } : undefined;
}
