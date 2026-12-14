// 体素：像素风的小方块（D31）。模型先在格坐标里拼（Shape），再画成两组实例网格：受光的主体、
// 不受光的发光格（指示灯、屏幕、芯片）。搭建动画按高度从下往上，一层层落到位。格边长 V 米。
import { BoxGeometry, Group, InstancedMesh, Matrix4, Mesh } from "three";
import type { TokenName } from "@/design/tokens";
import type { Kit } from "./kit";
import { clamp01, easeOutCubic } from "./timeline";

export const V = 0.2;

export type Voxel = { x: number; y: number; z: number; c: TokenName; glow: boolean };
type Ball = readonly [x: number, y: number, z: number, r: number];

const key = (x: number, y: number, z: number) => `${x},${y},${z}`;
const frac = (x: number) => x - Math.floor(x);
/** 由格坐标得到的 0–1 伪随机数（同一格每次一样）。 */
export const hash = (x: number, z: number) => frac(Math.sin(x * 127.1 + z * 311.7) * 43758.5453);

export class Shape {
  private readonly cells = new Map<string, Voxel>();

  /** 加一格；同一格后加的覆盖先加的，细节可以直接画在主体上。 */
  put(x: number, y: number, z: number, c: TokenName, glow = false): this {
    this.cells.set(key(x, y, z), { x, y, z, c, glow });
    return this;
  }

  box(x0: number, y0: number, z0: number, w: number, h: number, d: number, c: TokenName, glow = false): this {
    for (let x = x0; x < x0 + w; x++) for (let y = y0; y < y0 + h; y++) for (let z = z0; z < z0 + d; z++) this.put(x, y, z, c, glow);
    return this;
  }

  /** 竖直的圆盘：圆心在格 (cx, cz)，半径 r 格；inner ≥ 0 时挖空成环。 */
  disc(cx: number, cz: number, r: number, y0: number, h: number, c: TokenName, inner = -1, glow = false): this {
    const n = Math.ceil(r);
    for (let x = -n; x <= n; x++) {
      for (let z = -n; z <= n; z++) {
        const d = Math.hypot(x, z);
        if (d > r || d <= inner) continue;
        for (let y = y0; y < y0 + h; y++) this.put(cx + x, y, cz + z, c, glow);
      }
    }
    return this;
  }

  /** 几个球的并集（云朵），只取 y ≥ 0 的部分。 */
  blob(balls: readonly Ball[], c: TokenName): this {
    for (const [bx, by, bz, r] of balls) {
      for (let x = Math.floor(bx - r); x <= Math.ceil(bx + r); x++) {
        for (let y = Math.max(0, Math.floor(by - r)); y <= Math.ceil(by + r); y++) {
          for (let z = Math.floor(bz - r); z <= Math.ceil(bz + r); z++) {
            if (Math.hypot(x - bx, y - by, z - bz) <= r) this.put(x, y, z, c);
          }
        }
      }
    }
    return this;
  }

  /** 一行行的点阵图案（"#" 是一格），画在 z = z0 的竖直面上，第一行在最上面。 */
  pattern(rows: readonly string[], x0: number, y0: number, z0: number, c: TokenName, glow = false): this {
    rows.forEach((row, r) => {
      for (let i = 0; i < row.length; i++) if (row[i] === "#") this.put(x0 + i, y0 + rows.length - 1 - r, z0, c, glow);
    });
    return this;
  }

  /** 给已有的格换颜色。 */
  paint(pick: (v: Voxel) => boolean, c: TokenName, glow = false): this {
    for (const v of this.cells.values()) {
      if (!pick(v)) continue;
      v.c = c;
      v.glow = glow;
    }
    return this;
  }

  has(x: number, y: number, z: number): boolean {
    return this.cells.has(key(x, y, z));
  }

  /** 输出全部格，去掉六面都被挡住、看不见的。 */
  voxels(): Voxel[] {
    const out: Voxel[] = [];
    for (const v of this.cells.values()) {
      const { x, y, z } = v;
      const buried =
        this.has(x + 1, y, z) && this.has(x - 1, y, z) && this.has(x, y + 1, z) &&
        this.has(x, y - 1, z) && this.has(x, y, z + 1) && this.has(x, y, z - 1);
      if (v.glow || !buried) out.push(v);
    }
    return out;
  }
}

export type VoxelMesh = {
  group: Group;
  /** 顶面高度（米，相对 group）。 */
  top: number;
  /** 搭建进度 0→1：各格按高度从下往上落到位；0 时全部隐藏。 */
  reveal(k: number): void;
};

/** 体素落下的高度（米）。 */
const DROP = 0.9;

export function voxelMesh(kit: Kit, shape: Shape, cast = true): VoxelMesh {
  const all = shape.voxels();
  const group = new Group();
  let minY = Infinity;
  let maxY = -Infinity;
  for (const v of all) {
    minY = Math.min(minY, v.y);
    maxY = Math.max(maxY, v.y);
  }
  const span = Math.max(1, maxY - minY + 1);
  const geo = kit.geo("voxel", () => new BoxGeometry(V * 0.94, V * 0.94, V * 0.94));
  const parts = [false, true].flatMap((glow) => {
    const vs = all.filter((v) => v.glow === glow);
    if (!vs.length) return [];
    const mesh = new InstancedMesh(geo, glow ? kit.voxelGlow() : kit.voxelLit(), vs.length);
    mesh.castShadow = cast && !glow;
    mesh.receiveShadow = !glow;
    // 实例在动画里会移动、缩放，包围球不准，干脆不做视锥裁剪（场景很小）
    mesh.frustumCulled = false;
    const order = new Float32Array(vs.length);
    vs.forEach((v, i) => {
      mesh.setColorAt(i, kit.color(v.c));
      order[i] = ((v.y - minY) / span) * 0.85 + hash(v.x, v.z + v.y) * 0.15;
    });
    group.add(mesh);
    return [{ mesh, vs, order }];
  });
  const m = new Matrix4();
  let last = -1;
  const reveal = (k: number) => {
    if (k === last) return;
    last = k;
    for (const p of parts) {
      for (let i = 0; i < p.vs.length; i++) {
        const v = p.vs[i];
        const u = clamp01((k - p.order[i] * 0.75) / 0.25);
        if (u <= 0) m.makeScale(0, 0, 0);
        else m.makeTranslation(v.x * V, (v.y + 0.5) * V + (1 - easeOutCubic(u)) * DROP, v.z * V);
        p.mesh.setMatrixAt(i, m);
      }
      p.mesh.instanceMatrix.needsUpdate = true;
    }
  };
  reveal(0);
  return { group, top: (maxY + 1) * V, reveal };
}

/** 场景里的一个模型：原点在底面中心。reveal(0→1) 是搭建动画，搭好之后 tick 让它“活”起来。 */
export type Model = {
  group: Group;
  /** 顶高（米）：光柱、连线从这里出发。 */
  top: number;
  reveal(k: number): void;
  /** still：减少动态效果或停播时保持静止。 */
  tick(t: number, still: boolean): void;
};

/** 几块体素按先后搭：每块占进度的 [from, to]。返回总进度到各块进度的换算。 */
export const staged = (parts: readonly (readonly [VoxelMesh, number, number])[]) => (k: number) => {
  for (const [vm, from, to] of parts) vm.reveal(clamp01((k - from) / (to - from)));
};

/** 单独一格（会动的小方块：数据包、指示灯、容器）。size 以格为单位。 */
export function pixel(kit: Kit, c: TokenName, glow = true, size = 1): Mesh {
  const m = new Mesh(kit.geo(`px:${size}`, () => new BoxGeometry(V * size * 0.94, V * size * 0.94, V * size * 0.94)), glow ? kit.basic(c) : kit.lambert(c));
  m.castShadow = !glow;
  return m;
}

/** 5 × 7 点阵字（只收标牌用到的字母）。 */
const GLYPHS: Record<string, readonly string[]> = {
  H: ["#...#", "#...#", "#...#", "#####", "#...#", "#...#", "#...#"],
  A: [".###.", "#...#", "#...#", "#####", "#...#", "#...#", "#...#"],
  N: ["#...#", "##..#", "#.#.#", "#..##", "#...#", "#...#", "#...#"],
  D: ["####.", "#...#", "#...#", "#...#", "#...#", "#...#", "####."],
  I: [".###.", "..#..", "..#..", "..#..", "..#..", "..#..", ".###."],
  F: ["#####", "#....", "#....", "####.", "#....", "#....", "#...."],
  R: ["####.", "#...#", "#...#", "####.", "#.#..", "#..#.", "#...#"],
};

/** 把一行字排成点阵：返回列数和每个点（col 从左往右，row 从上往下，on 表示亮）。字间空一列，空格占三列。 */
export function dotText(text: string): { cols: number; dots: { col: number; row: number; on: boolean }[] } {
  const dots: { col: number; row: number; on: boolean }[] = [];
  let col = 0;
  for (const ch of text) {
    const g = GLYPHS[ch];
    if (!g) {
      col += 3;
      continue;
    }
    for (let r = 0; r < 7; r++) for (let c = 0; c < 5; c++) dots.push({ col: col + c, row: r, on: g[r][c] === "#" });
    col += 6;
  }
  return { cols: col - 1, dots };
}
