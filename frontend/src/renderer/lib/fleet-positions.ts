import { fleetCanvasClash, isFleetStackKey, type FleetCanvasBox } from "./fleet-canvas-layout";

export type Point = { x: number; y: number };
export type Positions = ReadonlyMap<string, Point>;

const STORAGE_KEY = "ao.fleet.positions.v1";
const MAX_COORDINATE = 1_000_000;

const storageKeyOf = (scope: string) => `${STORAGE_KEY}:${scope}`;
const isCoordinate = (value: unknown): value is number => typeof value === "number" && Math.abs(value) <= MAX_COORDINATE;

function isSavedPosition(entry: unknown): entry is [string, Point] {
	if (!Array.isArray(entry) || typeof entry[0] !== "string" || isFleetStackKey(entry[0])) return false;
	const point = entry[1] as Partial<Point> | null | undefined;
	return isCoordinate(point?.x) && isCoordinate(point?.y);
}

export function readPositions(scope: string): Positions {
	try {
		const saved: unknown = JSON.parse(window.localStorage.getItem(storageKeyOf(scope)) ?? "[]");
		return new Map(Array.isArray(saved) ? saved.filter(isSavedPosition).map(([key, { x, y }]) => [key, { x, y }]) : []);
	} catch {
		return new Map();
	}
}

export function writePositions(scope: string, positions: Positions): boolean {
	const cards = [...positions].filter(([key]) => !isFleetStackKey(key));
	if (!cards.every(isSavedPosition)) return false;
	try {
		window.localStorage.setItem(storageKeyOf(scope), JSON.stringify(cards));
		return true;
	} catch {
		return false;
	}
}

export function moveCard(boxes: readonly FleetCanvasBox[], key: string, to: Point): Positions | undefined {
	const card = boxes.find((box) => box.key === key);
	if (!card || !isCoordinate(to.x) || !isCoordinate(to.y)) return undefined;
	const moved = { ...card, ...to };
	if (boxes.some((box) => box.key !== key && fleetCanvasClash(moved, box))) return undefined;
	const positions = new Map<string, Point>();
	for (const { key: boxKey, parentKey, x, y } of boxes) {
		if (boxKey !== key && !(parentKey && isFleetStackKey(parentKey))) positions.set(boxKey, { x, y });
	}
	return positions.set(key, { x: to.x, y: to.y });
}
