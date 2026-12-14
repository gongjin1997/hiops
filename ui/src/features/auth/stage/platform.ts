// Hand Infra 的平台（D31）：白色底板、浅色地块、顶面细网格；右前侧面是“HAND INFRA”点阵标牌，
// 第一幕逐列点亮，之后每隔几秒有一道亮光扫过。
import {
  BufferGeometry, Float32BufferAttribute, Group, InstancedMesh, LineBasicMaterial, LineSegments, Matrix4, PlaneGeometry,
  type Color, type Mesh,
} from "three";
import { rounded, solid, type Kit } from "./kit";
import { dotText } from "./voxel";

export type Platform = {
  group: Group;
  pads: Mesh[];
  grid: LineBasicMaterial;
  /** 标牌：lit 是逐列点亮的进度（0→1），sweep 是扫光所在的列（负数表示没有）。 */
  sign(lit: number, sweep: number): void;
  /** 标牌的列数（扫光按列走）。 */
  signCols: number;
};

/** size：边长；slab：厚度；lots：地块中心；pad：地块边长。 */
export function buildPlatform(kit: Kit, size: number, slab: number, lots: readonly (readonly [number, number])[], pad: number): Platform {
  const group = new Group();
  const top = solid(rounded(kit, size, slab, size, 0.08), kit.lambert("color-bg-container"));
  top.position.y = -slab / 2;
  group.add(top);

  // 顶面网格：每 1.1 米一条，画在地块下面
  const pts: number[] = [];
  const n = 10;
  for (let i = 1; i < n; i++) {
    const p = -size / 2 + (i * size) / n;
    pts.push(p, 0.004, -size / 2, p, 0.004, size / 2, -size / 2, 0.004, p, size / 2, 0.004, p);
  }
  const gridGeo = kit.own(new BufferGeometry());
  gridGeo.setAttribute("position", new Float32BufferAttribute(pts, 3));
  const grid = kit.own(new LineBasicMaterial({ color: kit.color("color-border-strong"), transparent: true, opacity: 0 }));
  group.add(new LineSegments(gridGeo, grid));

  const pads = lots.map(([x, z]) => {
    const p = solid(rounded(kit, pad, 0.06, pad, 0.03), kit.lambert("color-fill-2"), false);
    p.position.set(x, 0.03, z);
    group.add(p);
    return p;
  });

  // 点阵标牌：贴在 +x 侧面，从左往右读（沿 -z 方向）
  const { cols, dots } = dotText("HAND INFRA");
  const pitch = Math.min(0.105, (slab * 0.8) / 7);
  const sign = new InstancedMesh(kit.geo("sign-dot", () => new PlaneGeometry(pitch * 0.78, pitch * 0.78)), kit.voxelGlow(), dots.length);
  const m = new Matrix4();
  const turn = new Matrix4().makeRotationY(Math.PI / 2);
  const off: Color = kit.color("color-fill-2");
  const on: Color = kit.color("color-accent");
  const glint: Color = kit.color("color-brand-light");
  dots.forEach((d, i) => {
    m.makeTranslation(size / 2 + 0.004, -slab / 2 + (3 - d.row) * pitch, ((cols - 1) / 2 - d.col) * pitch).multiply(turn);
    sign.setMatrixAt(i, m);
    sign.setColorAt(i, off);
  });
  sign.frustumCulled = false;
  group.add(sign);
  let last = "";
  return {
    group,
    pads,
    grid,
    signCols: cols,
    sign(lit, sweep) {
      const edge = Math.floor(lit * (cols + 1));
      const at = Math.round(sweep);
      const state = `${edge}:${at}`;
      if (state === last) return;
      last = state;
      dots.forEach((d, i) => {
        const shown = d.on && d.col < edge;
        sign.setColorAt(i, !shown ? off : Math.abs(d.col - at) <= 1 ? glint : on);
      });
      if (sign.instanceColor) sign.instanceColor.needsUpdate = true;
    },
  };
}
