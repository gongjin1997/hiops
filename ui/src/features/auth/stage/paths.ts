// 像素风的连线（D31）：一串小方块沿曲线排开，数据包（大一点的发光方块）沿线跑。
// 用在：基础服务到产品层的光柱、产品层到用户场景的数据流、空闲时亮起的产品连到它的基础服务 / 产品 / 场景。
import { BoxGeometry, InstancedMesh, Matrix4, type Curve, type Mesh, type Vector3 } from "three";
import type { TokenName } from "@/design/tokens";
import type { Kit } from "./kit";
import { pixel, V } from "./voxel";

/** 小方块的间距（米）。 */
const GAP = 0.22;

export class DotPath {
  readonly dots: InstancedMesh;
  readonly packets: Mesh[];
  private pts: Vector3[] = [];
  private curve: Curve<Vector3> | null = null;
  private readonly m = new Matrix4();

  /** max：最多几个小方块（曲线再长也不超过）；packets：数据包个数。 */
  constructor(kit: Kit, dot: TokenName, packet: TokenName, private readonly max: number, packets: number) {
    this.dots = new InstancedMesh(kit.geo("path-dot", () => new BoxGeometry(V * 0.42, V * 0.42, V * 0.42)), kit.voxelGlow(), max);
    const c = kit.color(dot);
    this.m.makeScale(0, 0, 0);
    for (let i = 0; i < max; i++) {
      this.dots.setColorAt(i, c);
      this.dots.setMatrixAt(i, this.m);
    }
    // 实例一直在变，包围球不准，不做视锥裁剪（场景很小）
    this.dots.frustumCulled = false;
    this.packets = Array.from({ length: packets }, () => pixel(kit, packet, true, 0.9));
    for (const p of this.packets) p.visible = false;
  }

  /** 换一条曲线；null 隐藏。 */
  set(curve: Curve<Vector3> | null): void {
    this.curve = curve;
    this.pts = curve ? curve.getSpacedPoints(Math.min(this.max, Math.max(2, Math.round(curve.getLength() / GAP) + 1)) - 1) : [];
  }

  /** k：从起点画到哪里（0→1）；size：方块大小（0 隐藏）；at：各个数据包在线上的位置（0–1，负数不画）。 */
  draw(k: number, size: number, at: readonly number[] = []): void {
    const n = this.pts.length;
    for (let i = 0; i < this.max; i++) {
      if (i < n && size > 0 && k > 0 && i / (n - 1) <= k) this.m.makeScale(size, size, size).setPosition(this.pts[i]);
      else this.m.makeScale(0, 0, 0);
      this.dots.setMatrixAt(i, this.m);
    }
    this.dots.instanceMatrix.needsUpdate = true;
    this.packets.forEach((p, j) => {
      const u = at[j] ?? -1;
      p.visible = this.curve !== null && size > 0 && k > 0 && u >= 0 && u <= k;
      if (!p.visible || !this.curve) return;
      this.curve.getPointAt(u, p.position);
      p.scale.setScalar(Math.max(0.001, size * (0.55 + 0.45 * Math.sin(Math.PI * u))));
    });
  }
}
