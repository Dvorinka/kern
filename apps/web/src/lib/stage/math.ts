// The little linear algebra the stage needs. Matrices are column-major.
export type Vec3 = [number, number, number];
export type Mat4 = Float32Array;

export const sub = (a: Vec3, b: Vec3): Vec3 => [a[0] - b[0], a[1] - b[1], a[2] - b[2]];
export const dot = (a: Vec3, b: Vec3): number => a[0] * b[0] + a[1] * b[1] + a[2] * b[2];
export const cross = (a: Vec3, b: Vec3): Vec3 => [
	a[1] * b[2] - a[2] * b[1],
	a[2] * b[0] - a[0] * b[2],
	a[0] * b[1] - a[1] * b[0],
];
export const norm = (a: Vec3): Vec3 => {
	const l = Math.hypot(a[0], a[1], a[2]) || 1;
	return [a[0] / l, a[1] / l, a[2] / l];
};
export const lerp = (a: number, b: number, k: number): number => a + (b - a) * k;

export function mul(a: Mat4, b: Mat4): Mat4 {
	const o = new Float32Array(16);
	for (let c = 0; c < 4; c++)
		for (let r = 0; r < 4; r++)
			o[c * 4 + r] =
				a[r]! * b[c * 4]! +
				a[4 + r]! * b[c * 4 + 1]! +
				a[8 + r]! * b[c * 4 + 2]! +
				a[12 + r]! * b[c * 4 + 3]!;
	return o;
}

/** `shift` moves the picture in clip space, to leave room for text on one side. */
export function perspective(
	fov: number,
	aspect: number,
	near: number,
	far: number,
	shift: [number, number],
): Mat4 {
	const f = 1 / Math.tan(fov / 2);
	const nf = 1 / (near - far);
	// prettier-ignore
	return new Float32Array([
		f / aspect, 0, 0, 0,
		0, f, 0, 0,
		-shift[0], -shift[1], (far + near) * nf, -1,
		0, 0, 2 * far * near * nf, 0,
	]);
}

export function ortho(r: number, near: number, far: number): Mat4 {
	const nf = 1 / (near - far);
	// prettier-ignore
	return new Float32Array([
		1 / r, 0, 0, 0,
		0, 1 / r, 0, 0,
		0, 0, 2 * nf, 0,
		0, 0, (far + near) * nf, 1,
	]);
}

export interface Basis {
	eye: Vec3;
	right: Vec3;
	up: Vec3;
	back: Vec3;
}

export function basis(eye: Vec3, target: Vec3): Basis {
	const back = norm(sub(eye, target));
	const right = norm(cross([0, 1, 0], back));
	return { eye, right, up: cross(back, right), back };
}

export function view({ eye, right, up, back }: Basis): Mat4 {
	// prettier-ignore
	return new Float32Array([
		right[0], up[0], back[0], 0,
		right[1], up[1], back[1], 0,
		right[2], up[2], back[2], 0,
		-dot(right, eye), -dot(up, eye), -dot(back, eye), 1,
	]);
}

export interface Bounds {
	x: number;
	y: number;
	z: number;
	w: number;
	h: number;
	d: number;
}

/** Distance along a ray to a box given by its centre and size, or null. */
export function hitBox(o: Vec3, dir: Vec3, b: Bounds): number | null {
	let near = -Infinity;
	let far = Infinity;
	const c = [b.x, b.y, b.z];
	const s = [b.w / 2, b.h / 2, b.d / 2];
	for (let i = 0; i < 3; i++) {
		if (Math.abs(dir[i]!) < 1e-9) {
			if (Math.abs(o[i]! - c[i]!) > s[i]!) return null;
			continue;
		}
		const t1 = (c[i]! - s[i]! - o[i]!) / dir[i]!;
		const t2 = (c[i]! + s[i]! - o[i]!) / dir[i]!;
		near = Math.max(near, Math.min(t1, t2));
		far = Math.min(far, Math.max(t1, t2));
	}
	return far >= Math.max(near, 0) ? Math.max(near, 0) : null;
}
