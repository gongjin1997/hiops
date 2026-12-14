// 用户场景（D31）：不画人物，用四种场景代表用户：集团总部、智能工厂、零售门店、移动端。像素风，站在小圆台上，
// 被服务时脚下的光圈变亮。原点在圆台底面中心。
import { CylinderGeometry, Group, Mesh, RingGeometry, type BufferGeometry, type MeshBasicMaterial, type MeshLambertMaterial } from "three";
import { solid, type Kit } from "./kit";
import type { SiteId } from "./products";
import { easeOutBack, progress } from "./timeline";
import { hash, pixel, Shape, staged, V, voxelMesh, type Model, type VoxelMesh } from "./voxel";

const frac = (x: number) => x - Math.floor(x);
/** 圆台的高度：模型站在它上面。 */
const BASE_H = 0.08;
export const SITE_RADIUS = 1.05;

type Body = { meshes: VoxelMesh[]; top: number; extra: Mesh[]; tick(t: number, still: boolean, built: boolean): void };

/** 集团总部：一栋玻璃幕墙的楼和一座裙楼，楼顶天线闪灯。 */
function hq(kit: Kit): Body {
  const s = new Shape().box(-2, 0, -2, 4, 10, 4, "color-bg-container").box(2, 0, -1, 3, 5, 3, "color-fill-3");
  for (let y = 1; y < 10; y += 2) {
    for (let i = -2; i <= 1; i++) {
      const warm = hash(i, y) > 0.78;
      s.put(i, y, 1, warm ? "color-highlight" : "chart-1-tint", true).put(1, y, i, warm ? "color-highlight" : "chart-1-tint", true);
    }
  }
  for (const y of [1, 3]) for (const x of [2, 3, 4]) s.put(x, y, 1, "chart-1-tint", true);
  s.box(0, 10, 0, 1, 2, 1, "color-text-secondary");
  const body = voxelMesh(kit, s);
  const tip = pixel(kit, "color-accent", true, 0.8);
  tip.position.set(0, 12.5 * V, 0);
  return {
    meshes: [body],
    top: 13 * V,
    extra: [tip],
    tick(t, still, built) {
      tip.visible = built && (still || frac(t * 0.8) < 0.5);
    },
  };
}

/** 智能工厂：锯齿屋顶的厂房，亮着的窗，烟囱冒着白烟。 */
function factory(kit: Kit): Body {
  const s = new Shape().box(-4, 0, -2, 9, 3, 5, "color-fill-3");
  for (let k = 0; k < 3; k++) {
    const x0 = -4 + k * 3;
    s.box(x0, 3, -2, 3, 1, 5, "color-brand").box(x0, 4, -2, 2, 1, 5, "color-brand").box(x0, 5, -2, 1, 1, 5, "color-brand");
  }
  for (const x of [-3, -1, 1, 3]) s.put(x, 1, 2, "color-highlight", true);
  for (const z of [-1, 1]) s.put(4, 1, z, "color-highlight", true);
  s.box(5, 0, -2, 1, 7, 1, "color-text-secondary");
  const body = voxelMesh(kit, s);
  const smoke = [0, 1, 2].map(() => pixel(kit, "color-bg-container", false, 1.4));
  return {
    meshes: [body],
    top: 7 * V,
    extra: smoke,
    tick(t, still, built) {
      smoke.forEach((p, j) => {
        const u = still ? 0.15 + j * 0.3 : frac(t * 0.35 + j / 3);
        p.visible = built;
        p.position.set(5 * V + u * 0.25, 7.5 * V + u * 0.8, -2 * V);
        p.scale.setScalar(Math.max(0.001, 1 - u * 0.9));
      });
    },
  };
}

/** 零售门店：白色小店，条纹遮阳棚，玻璃门，屋顶的招牌亮着。 */
function store(kit: Kit): Body {
  const s = new Shape().box(-3, 0, -2, 6, 4, 5, "color-bg-container");
  for (let x = -3; x < 3; x++) s.put(x, 3, 3, Math.abs(x) % 2 ? "color-accent" : "color-bg-container");
  s.box(-1, 0, 2, 2, 2, 1, "chart-1-tint", true);
  for (const x of [-3, -2, 1, 2]) s.put(x, 1, 2, "color-highlight", true);
  s.box(-2, 4, 0, 4, 1, 1, "color-accent", true);
  const body = voxelMesh(kit, s);
  return { meshes: [body], top: 5 * V, extra: [], tick() {} };
}

/** 移动端：一部手机，屏幕上一排排应用，通知从顶上冒出来。 */
function mobile(kit: Kit): Body {
  const s = new Shape().box(-2, 0, -1, 5, 9, 2, "color-primary").box(-1, 1, 0, 3, 7, 1, "chart-1-tint", true);
  const apps = ["chart-1", "color-accent", "chart-3", "chart-7", "chart-4", "chart-5"] as const;
  apps.forEach((c, i) => s.put(-1 + (i % 3), 6 - Math.floor(i / 3), 0, c, true));
  const body = voxelMesh(kit, s);
  const pings = [0, 1].map(() => pixel(kit, "color-accent", true, 0.7));
  return {
    meshes: [body],
    top: 9 * V,
    extra: pings,
    tick(t, still, built) {
      pings.forEach((p, j) => {
        const u = still ? 0.4 : frac(t * 0.45 + j / 2);
        p.visible = built;
        p.position.set((j ? 1 : -1) * 0.5 * V, 9.5 * V + u * 0.6, 0);
        p.scale.setScalar(Math.max(0.001, Math.sin(Math.PI * u)));
      });
    },
  };
}

const BODIES: Record<SiteId, (kit: Kit) => Body> = { hq, factory, store, mobile };

/** halo：脚下的光圈，scene 每帧按“是否被服务”写它的透明度。 */
export type Site = Model & { halo: Mesh<BufferGeometry, MeshBasicMaterial | MeshLambertMaterial> };

export function buildSite(kit: Kit, id: SiteId): Site {
  const b = BODIES[id](kit);
  const base = solid(kit.geo("site-base", () => new CylinderGeometry(SITE_RADIUS, SITE_RADIUS, BASE_H, 40)), kit.lambert("color-bg-container"), false);
  base.position.y = BASE_H / 2;
  const holder = new Group().add(...b.meshes.map((m) => m.group), ...b.extra);
  holder.position.y = BASE_H;
  // 手机侧过来，让屏幕朝向画面
  if (id === "mobile") holder.rotation.y = Math.PI / 4;
  const halo = new Mesh(kit.geo("site-halo", () => new RingGeometry(SITE_RADIUS + 0.12, SITE_RADIUS + 0.2, 64)), kit.fade("color-accent", 0));
  halo.rotation.x = -Math.PI / 2;
  halo.position.y = 0.01;
  const group = new Group().add(base, holder, halo);
  const reveal = staged(b.meshes.map((m) => [m, 0.2, 1] as const));
  let built = false;
  return {
    group,
    halo,
    top: BASE_H + b.top,
    reveal(k) {
      built = k >= 1;
      base.scale.setScalar(Math.max(0.001, easeOutBack(progress(k, 0, 0.3))));
      reveal(k);
    },
    tick(t, still) {
      b.tick(t, still, built);
    },
  };
}

