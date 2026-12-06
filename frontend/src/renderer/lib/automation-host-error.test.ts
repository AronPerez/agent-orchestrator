import { describe, expect, it } from "vitest";
import { AutomationChangedError, classifyAutomationError } from "./automation-host-error";

const failure = (code: string | undefined, status?: number) => Object.assign(new Error("failed"), { code, status });

describe("classifyAutomationError", () => {
	it.each([
		["a host without the automation routes", failure("ROUTE_NOT_FOUND", 404), "unsupported"],
		["the proxy cannot reach the host", failure("UPSTREAM_UNAVAILABLE", 502), "offline"],
		["the address now belongs to another machine", failure("HOST_IDENTITY_UNVERIFIED", 502), "offline"],
		["a tunnel's offline answer", failure(undefined, 530), "offline"],
		["a fetch that never got an answer", new TypeError("Failed to fetch"), "offline"],
		["a refused credential", failure("UNAUTHORIZED", 401), "unauthorized"],
		["a scoped credential", failure("CREDENTIAL_SCOPE_DENIED", 403), "unauthorized"],
		["an automation that does not exist", failure("AUTOMATION_NOT_FOUND", 404), "other"],
		["a validation failure", failure("INVALID_AUTOMATION_SCHEDULE", 400), "other"],
		["a server error", failure("AUTOMATION_UPDATE_FAILED", 500), "other"],
		["no information at all", undefined, "other"],
	])("%s", (_name, error, kind) => {
		expect(classifyAutomationError(error)).toBe(kind);
	});

	it("reads a stale form as changed", () => {
		expect(classifyAutomationError(new AutomationChangedError("box-a", { id: "automation-1" }))).toBe("changed");
	});
});
