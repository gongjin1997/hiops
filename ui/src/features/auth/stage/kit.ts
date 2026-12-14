// 登录页场景的资源登记（D31）：几何体、材质都登记在这里，卸载时一起释放。颜色只取设计令牌（tokens.ts）。
import { Color, Mesh, MeshBasicMaterial, MeshLambertMaterial, type BufferGeometry, type Material } from "three";
import { RoundedBoxGeometry } from "three/addons/geometries/RoundedBoxGeometry.js";
import { tokens, type TokenName } from "@/design/tokens";

type Disposable = { dispose(): void };

export function createKit() {
  const owned: Disposable[] = [];
  const geos = new Map<string, BufferGeometry>();
  const mats = new Map<string, Material>();
  const own = <T extends Disposable>(x: T): T => {
    owned.push(x);
    return x;
  };
  const shared = <M extends Material>(key: string, make: () => M): M => {
    let m = mats.get(key) as M | undefined;
    if (!m) {
      m = own(make());
      mats.set(key, m);
    }
    return m;
  };
  return {
    own,
    color: (name: TokenName): Color => new Color(tokens[name]),
    /** 同一个键只建一次几何体。 */
    geo<G extends BufferGeometry>(key: string, make: () => G): G {
      let g = geos.get(key) as G | undefined;
      if (!g) {
        g = own(make());
        geos.set(key, g);
      }
      return g;
    },
    /** 受光照的哑光材质（同色共用）。 */
    lambert: (name: TokenName) => shared(`l:${name}`, () => new MeshLambertMaterial({ color: new Color(tokens[name]) })),
    /** 不受光照的纯色材质：指示灯、光柱、流动的数据。 */
    basic: (name: TokenName) => shared(`b:${name}`, () => new MeshBasicMaterial({ color: new Color(tokens[name]) })),
    /** 体素用的白色材质，颜色由每个实例自己带。 */
    voxelLit: () => shared("v:lit", () => new MeshLambertMaterial({ color: 0xffffff })),
    voxelGlow: () => shared("v:glow", () => new MeshBasicMaterial({ color: 0xffffff })),
    /** 单独一份可调透明度的材质（不共用，透明度各自动画）。 */
    fade(name: TokenName, opacity: number, lit = false): MeshBasicMaterial | MeshLambertMaterial {
      const params = { color: new Color(tokens[name]), transparent: true, opacity, depthWrite: false };
      return own(lit ? new MeshLambertMaterial(params) : new MeshBasicMaterial(params));
    },
    dispose() {
      for (const x of owned) x.dispose();
      owned.length = 0;
      geos.clear();
      mats.clear();
    },
  };
}

export type Kit = ReturnType<typeof createKit>;

/** 投影、受影的网格。 */
export function solid(geo: BufferGeometry, mat: Material, cast = true): Mesh {
  const m = new Mesh(geo, mat);
  m.castShadow = cast;
  m.receiveShadow = true;
  return m;
}

export const rounded = (kit: Kit, w: number, h: number, d: number, r: number) =>
  kit.geo(`rb:${w}:${h}:${d}:${r}`, () => new RoundedBoxGeometry(w, h, d, 3, r));
