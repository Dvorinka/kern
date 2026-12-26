// A small WebGL2 renderer for one kind of thing: rounded boxes on a floor, with
// soft shadows and words printed on top. It draws what it is told and keeps no
// scene of its own.
import { Atlas, UV_PER_RATIO, type Stamp } from "./atlas";
import {
	basis,
	hitBox,
	mul,
	norm,
	ortho,
	perspective,
	view,
	type Basis,
	type Mat4,
	type Vec3,
} from "./math";

export type Rgb = [number, number, number];

export interface Box {
	id?: string;
	/** Centre of the footprint; y is the underside. */
	x: number;
	y: number;
	z: number;
	w: number;
	h: number;
	d: number;
	color: Rgb;
	/** 0 is matte, 1 is lit from inside. */
	glow?: number;
	round?: number;
	label?: Stamp & { size: number; inset?: number; dz?: number };
}

export interface Look {
	sky: Rgb;
	floor: Rgb;
	line: Rgb;
	/** 0 in daylight, 1 at night: dimmer key light, and lit boxes spill onto the floor. */
	night: number;
}

export interface Camera {
	target: Vec3;
	/** Radians. Yaw 0 looks along -z; pitch is up from the floor. */
	yaw: number;
	pitch: number;
	dist: number;
	shift: [number, number];
}

const FOV = 0.46;
const SHADOW = 2048;
const MAX = 6000;
const STRIDE = 12;
const MARKS = 32;
const LAMPS = 16;

const COMMON = `#version 300 es
precision highp float;
precision highp sampler2DShadow;
`;
const SHADING = `
uniform sampler2DShadow uShadow;
uniform vec3 uLight, uEye, uSky;
uniform float uNight, uFog;
const vec2 TAPS[12]=vec2[](vec2(-.326,-.406),vec2(-.84,-.074),vec2(-.696,.457),vec2(-.203,.621),vec2(.962,-.195),vec2(.473,-.48),vec2(.519,.767),vec2(.185,-.893),vec2(.507,.064),vec2(.896,.412),vec2(-.322,-.933),vec2(-.792,-.598));
float shade(vec4 s,float spread){
	vec3 p=s.xyz*.5+.5;
	if(p.x<0.||p.y<0.||p.x>1.||p.y>1.)return 1.;
	float a=fract(52.9829*fract(dot(gl_FragCoord.xy,vec2(.06711,.00584))))*6.283;
	mat2 m=mat2(cos(a),sin(a),-sin(a),cos(a));
	float r=0.;
	for(int i=0;i<12;i++)r+=texture(uShadow,vec3(p.xy+m*TAPS[i]*spread,p.z-.0011));
	return r/12.;
}
float haze(vec3 p){
	vec2 q=vec2(max(0.,-p.x-uFog),max(0.,-p.z-16.)*1.4);
	return clamp(length(q)/(uFog*1.15),0.,1.);
}
`;

const BOX_VS = `${COMMON}
layout(location=0) in vec3 aCorner;
layout(location=1) in vec3 aNormal;
layout(location=2) in vec3 iPos;
layout(location=3) in vec3 iSize;
layout(location=4) in vec4 iColor;
layout(location=5) in vec2 iMisc;
uniform mat4 uVP,uShadowVP;
out vec3 vN,vP;out vec4 vColor,vS;
void main(){
	float r=min(iMisc.x,min(iSize.x,min(iSize.y,iSize.z))*.5);
	vec3 p=iPos+aCorner*(iSize*.5-r)+aNormal*r;
	vN=aNormal;vP=p;vColor=iColor;vS=uShadowVP*vec4(p+aNormal*.03,1.);
	gl_Position=uVP*vec4(p,1.);
}`;
const BOX_FS = `${COMMON}${SHADING}
in vec3 vN,vP;in vec4 vColor,vS;out vec4 o;
void main(){
	vec3 N=normalize(vN),V=normalize(uEye-vP),H=normalize(uLight+V);
	float key=max(dot(N,uLight),0.)*shade(vS,.0016);
	float sky=.5+.5*N.y;
	float low=smoothstep(0.,.55,vP.y)*.16+.84;
	// Sides facing the viewer get some fill, so white blocks stay white.
	float fill=max(N.z*.6+N.x*.8,0.)*mix(.2,.1,uNight);
	float base=(mix(.64,.5,uNight)*mix(.8,1.,sky)+fill)*low;
	vec3 c=vColor.rgb*(base+key*mix(.44,.42,uNight));
	c+=pow(max(dot(N,H),0.),46.)*key*.22;
	c+=pow(1.-max(dot(N,V),0.),4.)*mix(.06,.1,uNight);
	c=mix(c,vColor.rgb*(1.02+.12*N.y),vColor.a*mix(.45,.85,uNight));
	o=vec4(mix(c,uSky,haze(vP)),1.);
}`;
const DEPTH_FS = `${COMMON}void main(){}`;

const FLOOR_VS = `${COMMON}
layout(location=0) in vec2 aAt;
uniform mat4 uVP,uShadowVP;
out vec3 vP;out vec4 vS;
void main(){vP=vec3(aAt.x*400.,0.,aAt.y*400.);vS=uShadowVP*vec4(vP,1.);gl_Position=uVP*vec4(vP,1.);}`;
const FLOOR_FS = `${COMMON}${SHADING}
uniform vec3 uFloor,uLine;
uniform float uMarks[${MARKS}];
uniform int uMarkCount,uLampCount;
uniform vec4 uLamps[${LAMPS}];
uniform vec3 uLampColors[${LAMPS}];
in vec3 vP;in vec4 vS;out vec4 o;
void main(){
	vec3 c=uFloor*mix(mix(.8,.62,uNight),1.,shade(vS,.0034));
	float px=fwidth(vP.x);
	for(int i=0;i<uMarkCount;i++){
		float d=abs(vP.x-uMarks[i]);
		c=mix(c,uLine,(1.-smoothstep(.012,.012+px*1.3,d))*.9);
	}
	for(int i=0;i<uLampCount;i++){
		vec2 q=max(abs(vP.xz-uLamps[i].xy)-uLamps[i].zw,0.);
		c+=uLampColors[i]*exp(-dot(q,q)*.42)*mix(.05,.34,uNight);
	}
	o=vec4(mix(c,uSky,max(haze(vP),smoothstep(46.,90.,length(vP.xz-uEye.xz)))),1.);
}`;

const WORD_VS = `${COMMON}
layout(location=0) in vec2 aAt;
layout(location=1) in vec3 iPos;
layout(location=2) in vec2 iSize;
layout(location=3) in vec4 iUv;
uniform mat4 uVP;
out vec2 vUv;out vec3 vP;
void main(){vP=iPos+vec3(aAt.x*iSize.x,0.,aAt.y*iSize.y);vUv=iUv.xy+aAt*iUv.zw;gl_Position=uVP*vec4(vP,1.);}`;
const WORD_FS = `${COMMON}
uniform sampler2D uAtlas;uniform float uFog;
in vec2 vUv;in vec3 vP;out vec4 o;
void main(){
	float a=1.-clamp(max(0.,-vP.x-uFog)/(uFog*.8),0.,1.);
	o=texture(uAtlas,vUv)*a;
}`;

/** A cube whose edges are arcs: corner signs plus unit normals, scaled per box. */
function roundedCube(): { data: Float32Array; index: Uint16Array } {
	const arcs = [0, 1, 2].map((i) => Math.tan((i / 2 - 1) * (Math.PI / 4)));
	const line = [...arcs.map((t) => [-1, t]), ...arcs.map((t) => [1, t + 1])];
	const data: number[] = [];
	const index: number[] = [];
	for (let axis = 0; axis < 3; axis++)
		for (const side of [-1, 1]) {
			const first = data.length / 6;
			for (const [su, tu] of line)
				for (const [sv, tv] of line) {
					const corner = [0, 0, 0];
					const n = [0, 0, 0];
					corner[axis] = side;
					corner[(axis + 1) % 3] = su!;
					corner[(axis + 2) % 3] = sv!;
					n[axis] = side;
					n[(axis + 1) % 3] = tu!;
					n[(axis + 2) % 3] = tv!;
					data.push(...corner, ...norm(n as Vec3));
				}
			const k = line.length;
			for (let u = 0; u < k - 1; u++)
				for (let v = 0; v < k - 1; v++) {
					const a = first + u * k + v;
					const quad = [a, a + k, a + 1, a + 1, a + k, a + k + 1];
					index.push(...(side > 0 ? quad : quad.reverse()));
				}
		}
	return { data: new Float32Array(data), index: new Uint16Array(index) };
}

interface Program {
	id: WebGLProgram;
	at: (name: string) => WebGLUniformLocation | null;
}

export class Stage {
	readonly atlas = new Atlas();
	width = 1;
	height = 1;
	private canvas: HTMLCanvasElement;
	private gl: WebGL2RenderingContext;
	private box: Program;
	private depth: Program;
	private floor: Program;
	private word: Program;
	private boxVao: WebGLVertexArrayObject;
	private floorVao: WebGLVertexArrayObject;
	private wordVao: WebGLVertexArrayObject;
	private boxBuf: WebGLBuffer;
	private wordBuf: WebGLBuffer;
	private indices: number;
	private shadowTex: WebGLTexture;
	private shadowFbo: WebGLFramebuffer;
	private atlasTex: WebGLTexture;
	private inst = new Float32Array(MAX * STRIDE);
	private words = new Float32Array(MAX * 9);
	private boxes: Box[] = [];
	private frame: { vp: Mat4; basis: Basis; f: number; shift: [number, number] } | null = null;

	/** Throws when the browser has no WebGL2; callers fall back to the flat view. */
	constructor(canvas: HTMLCanvasElement) {
		this.canvas = canvas;
		const gl = canvas.getContext("webgl2", { antialias: true, alpha: false });
		if (!gl) throw new Error("WebGL2 is not available");
		this.gl = gl;
		this.box = this.program(BOX_VS, BOX_FS);
		this.depth = this.program(BOX_VS, DEPTH_FS);
		this.floor = this.program(FLOOR_VS, FLOOR_FS);
		this.word = this.program(WORD_VS, WORD_FS);

		const cube = roundedCube();
		this.indices = cube.index.length;
		this.boxVao = gl.createVertexArray()!;
		gl.bindVertexArray(this.boxVao);
		this.buffer(gl.ARRAY_BUFFER, cube.data);
		this.attr(0, 3, 24, 0);
		this.attr(1, 3, 24, 12);
		this.buffer(gl.ELEMENT_ARRAY_BUFFER, cube.index);
		this.boxBuf = this.buffer(gl.ARRAY_BUFFER, this.inst, gl.DYNAMIC_DRAW);
		this.attr(2, 3, STRIDE * 4, 0, 1);
		this.attr(3, 3, STRIDE * 4, 12, 1);
		this.attr(4, 4, STRIDE * 4, 24, 1);
		this.attr(5, 2, STRIDE * 4, 40, 1);

		this.floorVao = gl.createVertexArray()!;
		gl.bindVertexArray(this.floorVao);
		this.buffer(gl.ARRAY_BUFFER, new Float32Array([-1, -1, -1, 1, 1, -1, 1, 1]));
		this.attr(0, 2, 8, 0);

		this.wordVao = gl.createVertexArray()!;
		gl.bindVertexArray(this.wordVao);
		this.buffer(gl.ARRAY_BUFFER, new Float32Array([0, 0, 0, 1, 1, 0, 1, 1]));
		this.attr(0, 2, 8, 0);
		this.wordBuf = this.buffer(gl.ARRAY_BUFFER, this.words, gl.DYNAMIC_DRAW);
		this.attr(1, 3, 36, 0, 1);
		this.attr(2, 2, 36, 12, 1);
		this.attr(3, 4, 36, 20, 1);
		gl.bindVertexArray(null);

		this.shadowTex = gl.createTexture()!;
		gl.bindTexture(gl.TEXTURE_2D, this.shadowTex);
		gl.texStorage2D(gl.TEXTURE_2D, 1, gl.DEPTH_COMPONENT24, SHADOW, SHADOW);
		for (const [k, v] of [
			[gl.TEXTURE_MIN_FILTER, gl.LINEAR],
			[gl.TEXTURE_MAG_FILTER, gl.LINEAR],
			[gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE],
			[gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE],
			[gl.TEXTURE_COMPARE_MODE, gl.COMPARE_REF_TO_TEXTURE],
			[gl.TEXTURE_COMPARE_FUNC, gl.LEQUAL],
		] as const)
			gl.texParameteri(gl.TEXTURE_2D, k, v);
		this.shadowFbo = gl.createFramebuffer()!;
		gl.bindFramebuffer(gl.FRAMEBUFFER, this.shadowFbo);
		gl.framebufferTexture2D(gl.FRAMEBUFFER, gl.DEPTH_ATTACHMENT, gl.TEXTURE_2D, this.shadowTex, 0);
		gl.bindFramebuffer(gl.FRAMEBUFFER, null);
		this.atlasTex = gl.createTexture()!;
		gl.enable(gl.DEPTH_TEST);
		gl.enable(gl.CULL_FACE);
		gl.blendFunc(gl.ONE, gl.ONE_MINUS_SRC_ALPHA);
	}

	resize(width: number, height: number, dpr: number): void {
		this.width = width;
		this.height = height;
		const w = Math.max(1, Math.round(width * dpr));
		const h = Math.max(1, Math.round(height * dpr));
		if (this.canvas.width !== w || this.canvas.height !== h) {
			this.canvas.width = w;
			this.canvas.height = h;
		}
	}

	draw(boxes: Box[], cam: Camera, look: Look, marks: number[], fog: number): void {
		const { gl } = this;
		const list = boxes.length > MAX ? boxes.slice(0, MAX) : boxes;
		this.boxes = list;
		const aspect = this.width / this.height;
		const cp = Math.cos(cam.pitch);
		const eye: Vec3 = [
			cam.target[0] + cam.dist * Math.sin(cam.yaw) * cp,
			cam.target[1] + cam.dist * Math.sin(cam.pitch),
			cam.target[2] + cam.dist * Math.cos(cam.yaw) * cp,
		];
		const b = basis(eye, cam.target);
		const vp = mul(perspective(FOV, aspect, 1, 400, cam.shift), view(b));
		this.frame = { vp, basis: b, f: 1 / Math.tan(FOV / 2), shift: cam.shift };
		const light = norm([-0.5, 1, -0.28]);
		const reach = Math.max(24, cam.dist * 0.62);
		const focus: Vec3 = [cam.target[0] - reach * 0.22, 0, cam.target[2] - reach * 0.1];
		const lamp = basis(
			[focus[0] + light[0] * 90, focus[1] + light[1] * 90, focus[2] + light[2] * 90],
			focus,
		);
		const shadowVP = mul(ortho(reach, 1, 180), view(lamp));

		const lamps: Box[] = [];
		list.forEach((x, i) => {
			this.inst.set(
				[
					x.x,
					x.y + x.h / 2,
					x.z,
					x.w,
					x.h,
					x.d,
					x.color[0],
					x.color[1],
					x.color[2],
					x.glow ?? 0,
					x.round ?? 0.09,
					0,
				],
				i * STRIDE,
			);
			if ((x.glow ?? 0) > 0.35 && x.w > 0.5 && lamps.length < LAMPS) lamps.push(x);
		});
		gl.bindBuffer(gl.ARRAY_BUFFER, this.boxBuf);
		gl.bufferSubData(gl.ARRAY_BUFFER, 0, this.inst, 0, list.length * STRIDE);

		// ---- shadows
		gl.bindFramebuffer(gl.FRAMEBUFFER, this.shadowFbo);
		gl.viewport(0, 0, SHADOW, SHADOW);
		gl.clear(gl.DEPTH_BUFFER_BIT);
		gl.useProgram(this.depth.id);
		gl.uniformMatrix4fv(this.depth.at("uVP"), false, shadowVP);
		gl.bindVertexArray(this.boxVao);
		gl.drawElementsInstanced(gl.TRIANGLES, this.indices, gl.UNSIGNED_SHORT, 0, list.length);

		// ---- picture
		gl.bindFramebuffer(gl.FRAMEBUFFER, null);
		gl.viewport(0, 0, this.canvas.width, this.canvas.height);
		gl.clearColor(...look.sky, 1);
		gl.clear(gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT);
		gl.activeTexture(gl.TEXTURE0);
		gl.bindTexture(gl.TEXTURE_2D, this.shadowTex);
		for (const p of [this.floor, this.box]) {
			gl.useProgram(p.id);
			gl.uniformMatrix4fv(p.at("uVP"), false, vp);
			gl.uniformMatrix4fv(p.at("uShadowVP"), false, shadowVP);
			gl.uniform1i(p.at("uShadow"), 0);
			gl.uniform3fv(p.at("uLight"), light);
			gl.uniform3fv(p.at("uEye"), eye);
			gl.uniform3fv(p.at("uSky"), look.sky);
			gl.uniform1f(p.at("uNight"), look.night);
			gl.uniform1f(p.at("uFog"), fog);
			if (p === this.floor) {
				gl.uniform3fv(p.at("uFloor"), look.floor);
				gl.uniform3fv(p.at("uLine"), look.line);
				const m = marks.slice(0, MARKS);
				gl.uniform1i(p.at("uMarkCount"), m.length);
				if (m.length > 0) gl.uniform1fv(p.at("uMarks"), m);
				gl.uniform1i(p.at("uLampCount"), lamps.length);
				if (lamps.length > 0) {
					gl.uniform4fv(
						p.at("uLamps"),
						lamps.flatMap((l) => [l.x, l.z, l.w / 2, l.d / 2]),
					);
					gl.uniform3fv(
						p.at("uLampColors"),
						lamps.flatMap((l) => l.color.map((c) => c * (l.glow ?? 0))),
					);
				}
				gl.bindVertexArray(this.floorVao);
				gl.disable(gl.CULL_FACE);
				gl.drawArrays(gl.TRIANGLE_STRIP, 0, 4);
				gl.enable(gl.CULL_FACE);
			} else {
				gl.bindVertexArray(this.boxVao);
				gl.drawElementsInstanced(gl.TRIANGLES, this.indices, gl.UNSIGNED_SHORT, 0, list.length);
			}
		}
		this.drawWords(list, vp, fog);
	}

	private drawWords(list: Box[], vp: Mat4, fog: number): void {
		const { gl } = this;
		let n = 0;
		for (const b of list) {
			if (!b.label || b.h < 0.05) continue;
			const { size, inset = 0.14, dz = 0 } = b.label;
			const cell = this.atlas.get(b.label);
			const room = b.w - inset * 2;
			// Cut at the edge, but never show half a tile or a lone letter.
			let ratio = Math.min(cell.ratio, room / size);
			if (ratio < cell.ratio && ratio < cell.tile + 0.9) ratio = b.label.tile ? cell.tile : 0;
			if (ratio <= 0 || ratio * size > room + 0.02 || n >= MAX) continue;
			this.words.set(
				[
					b.x - b.w / 2 + inset,
					b.y + b.h + 0.012,
					b.z - size / 2 + dz,
					ratio * size,
					size,
					cell.u,
					cell.v,
					ratio * UV_PER_RATIO,
					UV_PER_RATIO,
				],
				n++ * 9,
			);
		}
		if (n === 0) return;
		gl.bindTexture(gl.TEXTURE_2D, this.atlasTex);
		if (this.atlas.dirty) {
			this.atlas.dirty = false;
			gl.pixelStorei(gl.UNPACK_PREMULTIPLY_ALPHA_WEBGL, true);
			gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, this.atlas.canvas);
			gl.generateMipmap(gl.TEXTURE_2D);
			gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR_MIPMAP_LINEAR);
			const ext = gl.getExtension("EXT_texture_filter_anisotropic");
			if (ext) gl.texParameteri(gl.TEXTURE_2D, ext.TEXTURE_MAX_ANISOTROPY_EXT, 8);
		}
		gl.useProgram(this.word.id);
		gl.uniformMatrix4fv(this.word.at("uVP"), false, vp);
		gl.uniform1f(this.word.at("uFog"), fog);
		gl.uniform1i(this.word.at("uAtlas"), 0);
		gl.bindVertexArray(this.wordVao);
		gl.bindBuffer(gl.ARRAY_BUFFER, this.wordBuf);
		gl.bufferSubData(gl.ARRAY_BUFFER, 0, this.words, 0, n * 9);
		gl.enable(gl.BLEND);
		gl.depthMask(false);
		gl.disable(gl.CULL_FACE);
		gl.drawArraysInstanced(gl.TRIANGLE_STRIP, 0, 4, n);
		gl.enable(gl.CULL_FACE);
		gl.depthMask(true);
		gl.disable(gl.BLEND);
	}

	/** Where a point in the scene is on the canvas, in CSS pixels. */
	project(x: number, y: number, z: number): { x: number; y: number; front: boolean } {
		const m = this.frame?.vp;
		if (!m) return { x: 0, y: 0, front: false };
		const w = m[3]! * x + m[7]! * y + m[11]! * z + m[15]!;
		const cx = (m[0]! * x + m[4]! * y + m[8]! * z + m[12]!) / w;
		const cy = (m[1]! * x + m[5]! * y + m[9]! * z + m[13]!) / w;
		return { x: ((cx + 1) / 2) * this.width, y: ((1 - cy) / 2) * this.height, front: w > 0 };
	}

	private ray(px: number, py: number): { eye: Vec3; dir: Vec3 } | null {
		if (!this.frame) return null;
		const { basis: b, f, shift } = this.frame;
		const nx = (px / this.width) * 2 - 1 - shift[0];
		const ny = 1 - (py / this.height) * 2 - shift[1];
		const kx = (nx * (this.width / this.height)) / f;
		const ky = ny / f;
		const dir = norm([
			b.right[0] * kx + b.up[0] * ky - b.back[0],
			b.right[1] * kx + b.up[1] * ky - b.back[1],
			b.right[2] * kx + b.up[2] * ky - b.back[2],
		]);
		return { eye: b.eye, dir };
	}

	/** The nearest box with an id under a canvas point. */
	pick(px: number, py: number): string | null {
		const r = this.ray(px, py);
		if (!r) return null;
		let best = Infinity;
		let id: string | null = null;
		for (const b of this.boxes) {
			const t = hitBox(r.eye, r.dir, { ...b, y: b.y + b.h / 2, w: Math.max(b.w, 0.3) });
			if (t != null && t < best) {
				best = t;
				id = b.id ?? null;
			}
		}
		return id;
	}

	/** Floor point under a canvas point. */
	ground(px: number, py: number): { x: number; z: number } | null {
		const r = this.ray(px, py);
		if (!r || r.dir[1] > -1e-4) return null;
		const t = -r.eye[1] / r.dir[1];
		return { x: r.eye[0] + r.dir[0] * t, z: r.eye[2] + r.dir[2] * t };
	}

	/** Free the context: browsers allow only a handful at once. */
	dispose(): void {
		this.gl.getExtension("WEBGL_lose_context")?.loseContext();
	}

	private buffer(
		target: number,
		data: Float32Array | Uint16Array,
		usage: number = this.gl.STATIC_DRAW,
	): WebGLBuffer {
		const b = this.gl.createBuffer()!;
		this.gl.bindBuffer(target, b);
		this.gl.bufferData(target, data, usage);
		return b;
	}

	private attr(at: number, size: number, stride: number, offset: number, divisor = 0): void {
		this.gl.enableVertexAttribArray(at);
		this.gl.vertexAttribPointer(at, size, this.gl.FLOAT, false, stride, offset);
		if (divisor) this.gl.vertexAttribDivisor(at, divisor);
	}

	private program(vs: string, fs: string): Program {
		const { gl } = this;
		const id = gl.createProgram();
		for (const [type, src] of [
			[gl.VERTEX_SHADER, vs],
			[gl.FRAGMENT_SHADER, fs],
		] as const) {
			const s = gl.createShader(type)!;
			gl.shaderSource(s, src);
			gl.compileShader(s);
			gl.attachShader(id, s);
		}
		gl.linkProgram(id);
		if (!gl.getProgramParameter(id, gl.LINK_STATUS)) {
			const why = gl
				.getAttachedShaders(id)
				?.map((s) => gl.getShaderInfoLog(s))
				.join(" ");
			throw new Error(`Shader failed: ${why || gl.getProgramInfoLog(id)}`);
		}
		const cache = new Map<string, WebGLUniformLocation | null>();
		const at = (name: string) => {
			if (!cache.has(name)) cache.set(name, gl.getUniformLocation(id, name));
			return cache.get(name)!;
		};
		return { id, at };
	}
}
