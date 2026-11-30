// Web stand-in for expo-secure-store, which has no web implementation (its
// calls throw "…is not a function" in a browser). metro.config.js resolves
// `expo-secure-store` to this file on the web target only, so every caller
// keeps importing the real module and native storage stays keystore-backed.
//
// A browser has no keystore, so secrets fall back to origin-scoped
// localStorage: a deliberate web-only trade-off (plaintext at rest for a
// LAN/Tailscale daemon credential). In-memory only would force re-pairing on
// every reload.

export type SecureStoreOptions = { keychainAccessible?: number; keychainService?: string };
export const WHEN_UNLOCKED_THIS_DEVICE_ONLY = 0;

const storage = (): Storage | null => {
	try {
		return typeof localStorage !== "undefined" ? localStorage : null;
	} catch {
		return null;
	}
};

export async function getItemAsync(key: string, _options?: SecureStoreOptions): Promise<string | null> {
	try {
		return storage()?.getItem(key) ?? null;
	} catch {
		return null;
	}
}

export async function setItemAsync(key: string, value: string, _options?: SecureStoreOptions): Promise<void> {
	try {
		storage()?.setItem(key, value);
	} catch {
		// best-effort: a full or blocked localStorage must not crash the connect flow
	}
}

export async function deleteItemAsync(key: string, _options?: SecureStoreOptions): Promise<void> {
	try {
		storage()?.removeItem(key);
	} catch {
		// best-effort
	}
}
