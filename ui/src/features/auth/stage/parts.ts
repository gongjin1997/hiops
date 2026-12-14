// 登录页动画的零件（D31）：平台、五种基础服务、产品牌、人物。颜色全部取设计令牌（tokens.ts），
// 尺寸单位是场景里的“米”：平台 12 × 12，基础服务 1–2 米高，人 1 米高。每个零件的原点在底面中心，便于从地面长出来。
import {
  BoxGeometry, CanvasTexture, CapsuleGeometry, Color, CylinderGeometry, Group, Mesh, MeshBasicMaterial, MeshLambertMaterial,
  PlaneGeometry, RingGeometry, SphereGeometry, SRGBColorSpace, TorusGeometry,
  type BufferGeometry, type Material, type Texture,
} from "three";
import { RoundedBoxGeometry } from "three/addons/geometries/RoundedBoxGeometry.js";
import { tokens, type TokenName } from "@/design/tokens";

type Disposable = { dispose(): void };

/** 一个场景用到的几何体、材质、贴图都登记在这里，卸载时一起释放。 */
export function createKit() {
  const owned: Disposable[] = [];
  const geos = new Map<string, BufferGeometry>();
  const mats = new Map<string, Material>();
  const own = <T extends Disposable>(x: T): T => {
    owned.push(x);
    return x;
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
    lambert(name: TokenName): MeshLambertMaterial {
      const key = `l:${name}`;
      let m = mats.get(key) as MeshLambertMaterial | undefined;
      if (!m) {
        m = own(new MeshLambertMaterial({ color: new Color(tokens[name]) }));
        mats.set(key, m);
      }
      return m;
    },
    /** 不受光照的纯色材质：指示灯、光柱、流动的数据。 */
    basic(name: TokenName): MeshBasicMaterial {
      const key = `b:${name}`;
      let m = mats.get(key) as MeshBasicMaterial | undefined;
      if (!m) {
        m = own(new MeshBasicMaterial({ color: new Color(tokens[name]) }));
        mats.set(key, m);
      }
      return m;
    },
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

const rounded = (kit: Kit, w: number, h: number, d: number, r: number) =>
  kit.geo(`rb:${w}:${h}:${d}:${r}`, () => new RoundedBoxGeometry(w, h, d, 3, r));

/** 平台：一块白色方形底板（边长 size），九块浅色地基（中心、五种基础服务、前面三块留空）。 */
export function buildPlatform(kit: Kit, size: number, pad: number, lots: readonly (readonly [number, number])[]) {
  const group = new Group();
  const slab = solid(rounded(kit, size, 0.6, size, 0.24), kit.lambert("color-bg-container"));
  slab.position.y = -0.3;
  group.add(slab);
  const pads: Mesh[] = [];
  for (const [x, z] of lots) {
    const p = solid(rounded(kit, pad, 0.06, pad, 0.03), kit.lambert("color-fill-2"), false);
    p.position.set(x, 0.03, z);
    group.add(p);
    pads.push(p);
  }
  return { group, pads };
}

/** 一个机柜：陶土色柜体，两个可见面上各五条槽位，每条带一个指示灯。 */
function rack(kit: Kit, leds: Mesh[]) {
  const g = new Group();
  const body = solid(rounded(kit, 0.8, 1.9, 0.8, 0.06), kit.lambert("color-brand"));
  body.position.y = 0.95;
  g.add(body);
  const slot = kit.geo("slot", () => new BoxGeometry(0.6, 0.08, 0.02));
  const led = kit.geo("led", () => new SphereGeometry(0.04, 8, 6));
  for (let i = 0; i < 5; i++) {
    const y = 0.38 + i * 0.32;
    for (const side of [0, 1]) {
      const s = solid(slot, kit.lambert("color-brand-dark"), false);
      const l = new Mesh(led, kit.basic(i % 2 ? "color-success-on-dark" : "color-text-inverse"));
      if (side === 0) {
        s.position.set(0, y, 0.405);
        l.position.set(0.22, y, 0.43);
      } else {
        s.rotation.y = Math.PI / 2;
        s.position.set(0.405, y, 0);
        l.position.set(0.43, y, -0.22);
      }
      g.add(s, l);
      leds.push(l);
    }
  }
  return g;
}

/** 计算：一排三个机柜。 */
function compute(kit: Kit, leds: Mesh[]) {
  const g = new Group();
  for (const dx of [-1, 0, 1]) {
    const r = rack(kit, leds);
    r.position.set(dx * 0.95, 0, 0);
    g.add(r);
  }
  return g;
}

/** 数据库：三层圆盘，中间夹深色分隔。 */
function database(kit: Kit) {
  const g = new Group();
  const disc = kit.geo("db-disc", () => new CylinderGeometry(0.9, 0.9, 0.36, 40));
  const sep = kit.geo("db-sep", () => new CylinderGeometry(0.84, 0.84, 0.06, 40));
  for (let i = 0; i < 3; i++) {
    const d = solid(disc, kit.lambert("color-brand-light"));
    d.position.y = 0.18 + i * 0.42;
    g.add(d);
    if (i < 2) {
      const s = solid(sep, kit.lambert("color-brand-dark"), false);
      s.position.y = 0.39 + i * 0.42;
      g.add(s);
    }
  }
  return g;
}

/** 对象存储：一只桶（MinIO、S3 一类），中间一圈白色腰带，上方不断有小方块（对象）落进去。 */
function bucket(kit: Kit, objects: Mesh[]) {
  const g = new Group();
  const body = solid(kit.geo("bucket", () => new CylinderGeometry(0.95, 0.72, 1.15, 40)), kit.lambert("color-accent"));
  body.position.y = 0.575;
  const band = solid(kit.geo("bucket-band", () => new CylinderGeometry(0.87, 0.85, 0.16, 40)), kit.lambert("color-bg-container"), false);
  band.position.y = 0.62;
  const mouth = new Mesh(kit.geo("bucket-mouth", () => new CylinderGeometry(0.82, 0.82, 0.02, 40)), kit.lambert("color-brand-dark"));
  mouth.position.y = 1.16;
  const rim = solid(kit.geo("bucket-rim", () => new TorusGeometry(0.92, 0.05, 8, 48)), kit.lambert("color-bg-container"), false);
  rim.rotation.x = Math.PI / 2;
  rim.position.y = 1.15;
  g.add(body, band, mouth, rim);
  const cube = rounded(kit, 0.24, 0.24, 0.24, 0.04);
  for (let i = 0; i < 3; i++) {
    const o = solid(cube, kit.lambert(i === 1 ? "color-bg-container" : "color-brand-light"));
    o.visible = false;
    g.add(o);
    objects.push(o);
  }
  return g;
}

/** 网络：深色交换机，正面一排端口指示灯，上面一台带两根天线的路由器。 */
function network(kit: Kit, leds: Mesh[]) {
  const g = new Group();
  const sw = solid(rounded(kit, 2.1, 0.42, 1.1, 0.06), kit.lambert("color-primary"));
  sw.position.y = 0.21;
  const router = solid(rounded(kit, 1.2, 0.3, 0.8, 0.06), kit.lambert("color-text-secondary"));
  router.position.y = 0.57;
  g.add(sw, router);
  const port = kit.geo("port", () => new BoxGeometry(0.15, 0.1, 0.02));
  const led = kit.geo("led", () => new SphereGeometry(0.04, 8, 6));
  for (let i = 0; i < 8; i++) {
    const x = -0.84 + i * 0.24;
    const p = new Mesh(port, kit.lambert("color-bg-spotlight"));
    p.position.set(x, 0.17, 0.555);
    const l = new Mesh(led, kit.basic(i % 3 === 2 ? "color-info-on-dark" : "color-success-on-dark"));
    l.position.set(x, 0.31, 0.56);
    g.add(p, l);
    leds.push(l);
  }
  const antenna = kit.geo("antenna", () => new CylinderGeometry(0.025, 0.025, 0.55, 6));
  for (const x of [-0.45, 0.45]) {
    const a = solid(antenna, kit.lambert("color-text-secondary"), false);
    a.position.set(x, 0.98, -0.25);
    g.add(a);
  }
  return g;
}

/** 容器集群：七个六边形格子拼成一片蜂窝（与标志、蜂窝图同一几何），每格上一只容器小方块。 */
function cluster(kit: Kit, containers: Mesh[]) {
  const g = new Group();
  const hex = kit.geo("hex", () => new CylinderGeometry(0.5, 0.5, 0.3, 6));
  const cube = rounded(kit, 0.34, 0.34, 0.34, 0.05);
  const cells: [number, number][] = [[0, 0]];
  for (let k = 0; k < 6; k++) {
    const a = Math.PI / 6 + (k * Math.PI) / 3;
    cells.push([Math.sin(a) * 0.95, Math.cos(a) * 0.95]);
  }
  cells.forEach(([x, z], i) => {
    const h = solid(hex, kit.lambert(i === 0 ? "color-brand-dark" : i % 2 ? "color-brand" : "color-brand-light"));
    h.position.set(x, 0.15, z);
    const c = solid(cube, kit.lambert(i % 3 === 0 ? "color-brand-light" : "color-bg-container"));
    c.position.set(x, 0.3 + 0.17, z);
    g.add(h, c);
    containers.push(c);
  });
  return g;
}

export type InfraParts = { group: Group; leds: Mesh[]; objects: Mesh[]; containers: Mesh[] };

/** 五种基础服务，顺序与 products.ts 的 INFRA 一致。 */
export function buildInfra(kit: Kit): InfraParts[] {
  const make = (fill: (p: InfraParts) => Group): InfraParts => {
    const p: InfraParts = { group: new Group(), leds: [], objects: [], containers: [] };
    p.group.add(fill(p));
    return p;
  };
  return [
    make((p) => compute(kit, p.leds)),
    make(() => database(kit)),
    make((p) => bucket(kit, p.objects)),
    make((p) => network(kit, p.leds)),
    make((p) => cluster(kit, p.containers)),
  ];
}

/** 一个人：身体、头，Hand Infra 团队的人戴陶土色安全帽。 */
export function buildPerson(kit: Kit, body: TokenName, hardHat: boolean) {
  const g = new Group();
  const torso = solid(kit.geo("torso", () => new CapsuleGeometry(0.2, 0.34, 4, 12)), kit.lambert(body));
  torso.position.y = 0.37;
  const head = solid(kit.geo("head", () => new SphereGeometry(0.17, 16, 12)), kit.lambert("color-fill-3"));
  head.position.y = 0.96;
  g.add(torso, head);
  if (hardHat) {
    const hat = solid(kit.geo("hat", () => new SphereGeometry(0.19, 16, 8, 0, Math.PI * 2, 0, Math.PI / 2)), kit.lambert("color-brand"));
    hat.position.y = 0.99;
    const brim = solid(kit.geo("brim", () => new CylinderGeometry(0.26, 0.26, 0.03, 20)), kit.lambert("color-brand-dark"), false);
    brim.position.set(0, 1.0, 0.03);
    g.add(hat, brim);
  }
  return g;
}

/** 产品牌：白色圆角牌，正面贴产品图标（贴图不受光照，颜色与官网一致）。原点在牌的中心。
 *  牌子悬在空中，不投影（影子落到下面的平台上会显得脏）。 */
export function buildTile(kit: Kit, size: number, icon: Texture | null) {
  const g = new Group();
  const body = solid(rounded(kit, size, size, 0.2, Math.min(0.16, size * 0.1)), kit.lambert("color-bg-container"), false);
  g.add(body);
  if (icon) {
    const face = new Mesh(
      kit.geo(`face:${size}`, () => new PlaneGeometry(size * 0.74, size * 0.74)),
      kit.own(new MeshBasicMaterial({ map: icon, transparent: true })),
    );
    face.position.z = 0.106;
    g.add(face);
  }
  return g;
}

/** 用户脚下的细光圈（被服务时变亮）。 */
export function buildHalo(kit: Kit, radius: number) {
  const mat = kit.fade("color-accent", 0.28) as MeshBasicMaterial;
  const ring = new Mesh(kit.geo(`halo:${radius}`, () => new RingGeometry(radius - 0.06, radius, 64)), mat);
  ring.rotation.x = -Math.PI / 2;
  return { ring, mat };
}

/** 把产品图标（SVG 文本）画到画布上做贴图。用同源的 blob 地址加载，画布不会被污染。 */
export function iconTexture(kit: Kit, svg: string): Promise<CanvasTexture> {
  return new Promise((resolve, reject) => {
    const url = URL.createObjectURL(new Blob([svg], { type: "image/svg+xml" }));
    const img = new Image();
    img.onload = () => {
      URL.revokeObjectURL(url);
      const size = 256;
      const canvas = document.createElement("canvas");
      canvas.width = size;
      canvas.height = size;
      const ctx = canvas.getContext("2d");
      if (!ctx) {
        reject(new Error("canvas 2d unavailable"));
        return;
      }
      const w = img.naturalWidth || 32;
      const h = img.naturalHeight || 32;
      const scale = (size * 0.86) / Math.max(w, h);
      ctx.drawImage(img, (size - w * scale) / 2, (size - h * scale) / 2, w * scale, h * scale);
      const tex = kit.own(new CanvasTexture(canvas));
      tex.colorSpace = SRGBColorSpace;
      tex.anisotropy = 4;
      resolve(tex);
    };
    img.onerror = () => {
      URL.revokeObjectURL(url);
      reject(new Error("icon load failed"));
    };
    img.src = url;
  });
}
