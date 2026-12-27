import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { ArtifactRow } from "../../lib/artifacts";
import type { Swarm, SwarmWorker } from "../swarm/swarm-record";
import { REQUESTED_WORKERS_HEADING } from "../swarm/swarm-request";
import { FromSwarmRow } from "./FromSwarmRow";

const service = vi.hoisted(() => ({
	get: vi.fn(),
	navigate: vi.fn(),
	hosts: [] as (string | undefined)[],
}));

vi.mock("@tanstack/react-router", () => ({ useNavigate: () => service.navigate }));
vi.mock("../../lib/host-clients", () => ({
	clientForSessionHost: (hostId?: string) => {
		service.hosts.push(hostId);
		return { GET: service.get };
	},
}));

const worker = (overrides: Partial<SwarmWorker> = {}): SwarmWorker => ({
	sessionId: "w1",
	name: "Wishlist filter",
	agent: "claude-code",
	state: "finished",
	files: ["notes.md"],
	...overrides,
});
const swarm = (overrides: Partial<Swarm> = {}): Swarm =>
	({ id: "sw1", goal: "Add a size filter to the wishlist.", workers: [worker()], ...overrides }) as Swarm;
const file = (overrides: Partial<ArtifactRow> = {}) => ({ sessionId: "w1", path: "notes.md", ...overrides }) as ArtifactRow;

const reply = (swarms: Swarm[]) => service.get.mockResolvedValue({ data: { swarms, total: swarms.length } });

function show(artifact: ArtifactRow, onLeave = vi.fn()) {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const view = render(
		<QueryClientProvider client={client}>
			<FromSwarmRow artifact={artifact} onLeave={onLeave} />
		</QueryClientProvider>,
	);
	/** Once the read has answered and been drawn. */
	const read = () => waitFor(() => expect(client.isFetching()).toBe(0));
	return { ...view, onLeave, read };
}

const row = () => screen.queryByRole("button", { name: /^From swarm/ });

describe("FromSwarmRow", () => {
	beforeEach(() => {
		service.get.mockReset();
		service.navigate.mockReset();
		service.hosts = [];
	});

	it("names the swarm that made the file and opens that swarm", async () => {
		reply([swarm()]);
		const { onLeave } = show(file());

		await userEvent.click(await screen.findByRole("button", { name: "From swarm · Add a size filter to the wishlist." }));

		expect(service.get).toHaveBeenCalledWith("/api/v1/swarms", { params: { query: { workerSessionId: "w1" } } });
		expect(onLeave).toHaveBeenCalled();
		expect(service.navigate).toHaveBeenCalledWith({ to: "/swarms/$swarmId", params: { swarmId: "sw1" }, search: {} });
	});

	it("reads and opens the swarm on the computer the file is on", async () => {
		reply([swarm()]);
		show(file({ hostId: "h_near" }));

		await userEvent.click(await screen.findByRole("button", { name: /^From swarm/ }));

		expect(service.hosts).toContain("h_near");
		expect(service.navigate).toHaveBeenCalledWith({ to: "/swarms/$swarmId", params: { swarmId: "sw1" }, search: { host: "h_near" } });
	});

	it("finds a file that was renamed after the swarm recorded it", async () => {
		reply([swarm()]);
		show(file({ path: "findings.md", previousPaths: ["notes.md"] }));

		expect(await screen.findByRole("button", { name: /^From swarm/ })).toBeInTheDocument();
	});

	it("leaves the requested workers and the file list out of the goal", async () => {
		reply([swarm({ goal: `Add a size filter.\n\n${REQUESTED_WORKERS_HEADING}\n1. Codex: Check the keyboard.` })]);
		show(file());

		expect(await screen.findByRole("button", { name: "From swarm · Add a size filter." })).toBeInTheDocument();
	});

	it.each([
		["a file no swarm lists", [swarm({ workers: [worker({ files: ["other.md"] })] })]],
		["a reused worker's file", [swarm({ workers: [worker({ reused: true })] })]],
		["another worker's file of the same name", [swarm({ workers: [worker({ sessionId: "w2" })] })]],
		["a session no swarm started", []],
	])("shows nothing for %s", async (_, swarms) => {
		reply(swarms);
		const { read } = show(file());

		await read();

		expect(service.get).toHaveBeenCalled();
		expect(row()).not.toBeInTheDocument();
	});

	it.each([
		// It ignores the filter and answers with every swarm, without a count.
		["a service with the record but no list options", { data: { swarms: [swarm()] } }],
		["a service with no record", { error: { code: "ROUTE_NOT_FOUND" }, response: { status: 404 } }],
		["a read that fails", { error: { code: "INTERNAL" }, response: { status: 500 } }],
	])("shows nothing for %s", async (_, answer) => {
		service.get.mockResolvedValue(answer);
		const { read } = show(file());

		await read();

		expect(service.get).toHaveBeenCalled();
		expect(row()).not.toBeInTheDocument();
	});

	it.each([
		["a cloud session's file", file({ cloud: { orgId: "org" } as ArtifactRow["cloud"] })],
		["someone else's shared link", file({ shared: { linkId: "link" } as ArtifactRow["shared"] })],
	])("does not ask for %s", async (_, artifact) => {
		reply([swarm()]);
		const { read } = show(artifact);

		await read();

		expect(service.get).not.toHaveBeenCalled();
		expect(row()).not.toBeInTheDocument();
	});
});
