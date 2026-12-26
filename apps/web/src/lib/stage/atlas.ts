// Words printed on boxes. Each distinct word is drawn once into a shared
// texture and then stamped wherever it is needed.
const SIZE = 2048;
const COLS = 4;
const ROW = 48;
const COL = SIZE / COLS;
const FONT = 30;

export interface Stamp {
	text: string;
	ink: string;
	/** A coloured tile with one or two letters before the text. */
	tile?: { letters: string; color: string };
	bold?: boolean;
}

export interface Cell {
	u: number;
	v: number;
	/** Texture width in rows, so width / height on the box. */
	ratio: number;
	/** Where the tile alone ends, same unit. */
	tile: number;
}

export const UV_PER_RATIO = ROW / SIZE;

export class Atlas {
	readonly canvas = document.createElement("canvas");
	dirty = true;
	private cells = new Map<string, Cell>();
	private ctx: CanvasRenderingContext2D;

	constructor() {
		this.canvas.width = this.canvas.height = SIZE;
		this.ctx = this.canvas.getContext("2d")!;
	}

	clear(): void {
		this.cells.clear();
		this.ctx.clearRect(0, 0, SIZE, SIZE);
		this.dirty = true;
	}

	get(s: Stamp): Cell {
		const key = `${s.ink}|${s.bold ? 1 : 0}|${s.tile?.color ?? ""}${s.tile?.letters ?? ""}|${s.text}`;
		const hit = this.cells.get(key);
		if (hit) return hit;
		const capacity = COLS * Math.floor(SIZE / ROW);
		// Rare: a very long session with hundreds of job names starts over.
		if (this.cells.size >= capacity) this.clear();
		const i = this.cells.size;
		const x = (i % COLS) * COL;
		const y = Math.floor(i / COLS) * ROW;
		const c = this.ctx;
		c.save();
		c.beginPath();
		c.rect(x, y, COL - 4, ROW);
		c.clip();
		let at = x + 4;
		if (s.tile) {
			c.fillStyle = s.tile.color;
			c.beginPath();
			c.roundRect(at, y + 6, 36, 36, 8);
			c.fill();
			c.fillStyle = "#fff";
			c.font = "700 20px Archivo, sans-serif";
			c.textAlign = "center";
			c.textBaseline = "middle";
			c.fillText(s.tile.letters, at + 18, y + 25);
			at += 46;
		}
		const tile = (at - x) / ROW;
		c.fillStyle = s.ink;
		c.textAlign = "left";
		c.textBaseline = "middle";
		c.font = `${s.bold ? 750 : 620} ${FONT}px Archivo, sans-serif`;
		c.fillText(s.text, at, y + ROW / 2 + 1);
		const w = Math.min(COL - 8, at - x + c.measureText(s.text).width + 4);
		c.restore();
		const cell = { u: x / SIZE, v: y / SIZE, ratio: w / ROW, tile };
		this.cells.set(key, cell);
		this.dirty = true;
		return cell;
	}
}
