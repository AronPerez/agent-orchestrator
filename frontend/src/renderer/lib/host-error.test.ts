import { describe, expect, it } from "vitest";
import { classifyHostError, hostErrorCode } from "./host-error";

const failure = (code: string | undefined, status?: number) => Object.assign(new Error("failed"), { code, status });

describe("classifyHostError", () => {
	it.each([
		["a host without the route", failure("ROUTE_NOT_FOUND", 404), "unsupported"],
		["the proxy cannot reach the host", failure("UPSTREAM_UNAVAILABLE", 502), "offline"],
		["the address now belongs to another machine", failure("HOST_IDENTITY_UNVERIFIED", 502), "offline"],
		["a tunnel's offline answer", failure(undefined, 530), "offline"],
		["a gateway timeout", failure(undefined, 504), "offline"],
		["a fetch that never got an answer", new TypeError("Failed to fetch"), "offline"],
		["a refused credential", failure("UNAUTHORIZED", 401), "unauthorized"],
		["a forbidden request", failure(undefined, 403), "unauthorized"],
		["a scoped credential", failure("CREDENTIAL_SCOPE_DENIED", 403), "unauthorized"],
		["a feature's own refusal", failure("CONNECTOR_LOOPBACK_REQUIRED", 403), "other"],
		["a thing that does not exist", failure("AUTOMATION_NOT_FOUND", 404), "other"],
		["a validation failure", failure("INVALID_NAME", 400), "other"],
		["a server error", failure("UPDATE_FAILED", 500), "other"],
		["a bare daemon error body", { code: "ROUTE_NOT_FOUND" }, "unsupported"],
		["no information at all", undefined, "other"],
		["a string", "boom", "other"],
	])("%s", (_name, error, kind) => {
		expect(classifyHostError(error)).toBe(kind);
	});

	it("reads the code off an error or a bare daemon body, and nothing else", () => {
		expect(hostErrorCode(failure("ROUTE_NOT_FOUND"))).toBe("ROUTE_NOT_FOUND");
		expect(hostErrorCode({ code: "X" })).toBe("X");
		expect(hostErrorCode({ code: "" })).toBeUndefined();
		expect(hostErrorCode({ code: 4 })).toBeUndefined();
		expect(hostErrorCode(null)).toBeUndefined();
	});
});
