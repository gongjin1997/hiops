// Hand Infra 的八种基础服务和中心枢纽（D31），像素风：主体是体素，指示灯、屏幕、发光的芯片不受光照。
// 每个模型占平台上的一块地（约 2.4 × 2.4 米），原点在底面中心。
import { CylinderGeometry, Group, Mesh, RingGeometry, type MeshBasicMaterial } from "three";
import type { TokenName } from "@/design/tokens";
import { solid, type Kit } from "./kit";
import type { InfraId } from "./products";
import { clamp01, easeOutBack, progress } from "./timeline";
import { hash, pixel, Shape, staged, V, voxelMesh, type Model } from "./voxel";

const TAU = Math.PI * 2;
const frac = (x: number) => x - Math.floor(x);

/** 网络：深色交换机，上面一台带两根天线的路由器，端口灯一直在闪。 */
function network(kit: Kit): Model {
  const s = new Shape()
    .box(-5, 0, -2, 11, 2, 5, "color-primary")
    .box(-3, 2, -1, 7, 2, 3, "color-text-secondary")
    .box(-2, 4, 0, 1, 3, 1, "color-text-secondary")
    .box(2, 4, 0, 1, 3, 1, "color-text-secondary")
    .put(-2, 7, 0, "chart-3", true)
    .put(2, 7, 0, "chart-3", true);
  for (let x = -4; x <= 4; x++) s.put(x, 0, 2, "color-bg-spotlight");
  const body = voxelMesh(kit, s);
  const leds: Mesh[] = [];
  for (let i = 0; i < 9; i++) {
    const led = pixel(kit, i % 3 === 2 ? "chart-1" : "chart-3", true, 0.5);
    led.position.set((i - 4) * V, 1.5 * V, 2.5 * V + 0.02);
    leds.push(led);
  }
  for (let i = 0; i < 4; i++) {
    const led = pixel(kit, "chart-3", true, 0.5);
    led.position.set(5.5 * V + 0.02, 1.5 * V, (i - 1.5) * V);
    leds.push(led);
  }
  const group = new Group().add(body.group, ...leds);
  let built = 0;
  return {
    group,
    top: body.top,
    reveal(k) {
      built = k;
      body.reveal(k);
    },
    tick(t, still) {
      leds.forEach((l, j) => {
        l.visible = built >= 1 && (still || hash(j, Math.floor(t * 5 + j * 0.37)) > 0.3);
      });
    },
  };
}

/** 云平台：三台机柜，上面浮着一朵云，数据在云和机柜之间来回。 */
function cloud(kit: Kit): Model {
  const racks = new Shape();
  for (const x0 of [-5, -1, 3]) {
    racks.box(x0, 0, -2, 3, 6, 4, "color-primary");
    for (let y = 1; y < 6; y += 2) racks.put(x0 + 1, y, 1, y === 3 ? "chart-1" : "chart-3", true);
  }
  for (let y = 1; y < 6; y += 2) racks.put(5, y, -1, "chart-3", true);
  const sky = new Shape().blob(
    [[0, 2.6, 0, 2.7], [-2.8, 2, 0.3, 2], [2.9, 2.1, -0.2, 2.1], [0.6, 4, 0.2, 2], [-1.3, 3.4, -0.6, 1.6]],
    "color-bg-container",
  );
  sky.paint((v) => v.y <= 1, "chart-1-tint");
  const base = voxelMesh(kit, racks);
  const puff = voxelMesh(kit, sky);
  const lift = 2.0;
  puff.group.position.y = lift;
  const bits = (["chart-1", "color-accent", "chart-3"] as const).map((c) => pixel(kit, c, true, 0.6));
  const group = new Group().add(base.group, puff.group, ...bits);
  const reveal = staged([[base, 0, 0.6], [puff, 0.35, 1]]);
  let built = 0;
  return {
    group,
    top: lift + puff.top,
    reveal(k) {
      built = k;
      reveal(k);
    },
    tick(t, still) {
      puff.group.position.y = lift + (still ? 0 : Math.sin(t * 0.9) * 0.05);
      bits.forEach((b, j) => {
        const u = still ? 0.5 : frac(t * 0.55 + j / 3);
        const up = j % 2 === 1;
        b.visible = built >= 1;
        b.position.set((j - 1) * 4 * V, 1.25 + (lift + 0.15 - 1.25) * (up ? u : 1 - u), 0);
        b.scale.setScalar(Math.max(0.001, Math.sin(Math.PI * u)));
      });
    },
  };
}

/** AI 基础设施：四台 GPU 机柜（发光的算力条），上面一块慢慢转的芯片，四个“神经元”绕着它转。 */
function ai(kit: Kit): Model {
  const racks = new Shape();
  for (const [x0, z0] of [[-5, -5], [1, -5], [-5, 1], [1, 1]] as const) racks.box(x0, 0, z0, 4, 8, 4, "color-bg-spotlight");
  for (let y = 1; y < 8; y += 2) {
    const c: TokenName = y % 4 === 1 ? "color-accent" : "chart-7";
    for (const x0 of [-5, 1]) for (const x of [x0 + 1, x0 + 2]) racks.put(x, y, 4, c, true);
    for (const z0 of [-5, 1]) for (const z of [z0 + 1, z0 + 2]) racks.put(4, y, z, c, true);
  }
  const chip = new Shape().box(-3, 0, -3, 7, 1, 7, "color-primary").box(-1, 1, -1, 3, 1, 3, "color-accent", true);
  for (let i = -2; i <= 2; i += 2) chip.put(i, 0, -4, "chart-7").put(i, 0, 4, "chart-7").put(-4, 0, i, "chart-7").put(4, 0, i, "chart-7");
  const base = voxelMesh(kit, racks);
  const die = voxelMesh(kit, chip);
  const lift = 2.0;
  const spin = new Group().add(die.group);
  spin.position.y = lift;
  const halo = new Mesh(kit.geo("ai-halo", () => new RingGeometry(0.86, 0.94, 48)), kit.fade("color-accent", 0));
  halo.rotation.x = -Math.PI / 2;
  halo.position.y = 8 * V + 0.02;
  const sparks = (["chart-1", "chart-3", "chart-4", "color-accent"] as const).map((c) => pixel(kit, c, true, 0.6));
  const group = new Group().add(base.group, spin, halo, ...sparks);
  const reveal = staged([[base, 0, 0.7], [die, 0.55, 1]]);
  let built = 0;
  return {
    group,
    top: lift + die.top,
    reveal(k) {
      built = k;
      reveal(k);
    },
    tick(t, still) {
      spin.rotation.y = still ? 0.3 : t * 0.5;
      (halo.material as MeshBasicMaterial).opacity = built >= 1 ? 0.25 + (still ? 0.2 : 0.2 * Math.sin(t * 3)) : 0;
      sparks.forEach((p, j) => {
        const a = (still ? 0.4 : t * 1.3) + (j * TAU) / sparks.length;
        p.visible = built >= 1;
        p.position.set(Math.cos(a) * 1.05, lift + 0.12 + (still ? 0 : Math.sin(t * 2 + j) * 0.12), Math.sin(a) * 1.05);
      });
    },
  };
}

/** 云原生：七格蜂窝（与标志、蜂窝图同一几何），容器在格子之间调度。 */
function native(kit: Kit): Model {
  const group = new Group();
  const hex = kit.geo("hex", () => new CylinderGeometry(0.5, 0.5, 0.3, 6));
  const cells: [number, number][] = [[0, 0]];
  for (let k = 0; k < 6; k++) {
    const a = Math.PI / 6 + (k * Math.PI) / 3;
    cells.push([Math.sin(a) * 0.95, Math.cos(a) * 0.95]);
  }
  const tiles = cells.map(([x, z], i) => {
    const h = solid(hex, kit.lambert(i === 0 ? "color-brand-light" : i % 2 ? "color-bg-container" : "color-fill-3"));
    h.position.set(x, 0.15, z);
    group.add(h);
    return h;
  });
  // 中心一只不动；外圈六格放五只，空出的格子由下一格的容器补上，一格格转下去（30 步回到原样）
  const colors: TokenName[] = ["color-brand", "chart-1", "chart-3", "chart-7", "chart-4", "chart-1"];
  const boxes = colors.map((c) => {
    const b = pixel(kit, c, false, 1.8);
    group.add(b);
    return b;
  });
  const ringAt = (moves: number): number[] => {
    const pos = [1, 2, 3, 4, 5];
    let hole = 0;
    for (let m = 0; m < moves % 30; m++) {
      const from = (hole + 1) % 6;
      pos[pos.indexOf(from)] = hole;
      hole = from;
    }
    return pos;
  };
  const rest = 0.3 + 0.17;
  const PERIOD = 1.4;
  const HOP = 0.55;
  let built = 0;
  const seat = (b: Mesh, cell: number, lift = 0) => b.position.set(cells[cell][0], rest + lift, cells[cell][1]);
  return {
    group,
    top: 0.85,
    reveal(k) {
      built = k;
      tiles.forEach((h, i) => h.scale.setScalar(Math.max(0.001, easeOutBack(progress(k, i * 0.06, 0.45)))));
      boxes.forEach((b, i) => {
        const u = progress(k, 0.45 + i * 0.07, 0.3);
        b.visible = u > 0;
        seat(b, i === 0 ? 0 : i + 1, (1 - u) * 1.2);
      });
    },
    tick(t, still) {
      if (built < 1) return;
      seat(boxes[0], 0);
      const n = still ? 0 : Math.floor(t / PERIOD);
      const u = still ? 1 : clamp01((t - n * PERIOD) / HOP);
      const pos = ringAt(n);
      const hole = n % 6;
      const mover = pos.indexOf((hole + 1) % 6);
      pos.forEach((p, j) => {
        const b = boxes[j + 1];
        if (j !== mover || u >= 1) {
          seat(b, (j === mover ? hole : p) + 1);
          return;
        }
        const [ax, az] = cells[p + 1];
        const [bx, bz] = cells[hole + 1];
        b.position.set(ax + (bx - ax) * u, rest + Math.sin(Math.PI * u) * 0.35, az + (bz - az) * u);
      });
    },
  };
}

/** DevOps：立着的 ∞（左环 Dev 蓝、右环 Ops 陶土），正对镜头，构建产物沿着环一直跑。 */
function devops(kit: Kit): Model {
  const a = 6.5;
  /** ∞ 中心的高度（格）。 */
  const mid = 4;
  const curve = (u: number): [number, number] => {
    const s = Math.sin(u);
    const c = Math.cos(u);
    const d = 1 + s * s;
    return [(a * c) / d, (a * s * c) / d];
  };
  const s = new Shape().box(-5, 0, -1, 11, 1, 3, "color-fill-3").box(0, 1, 0, 1, mid - 1, 1, "color-text-secondary");
  for (let i = 0; i < 480; i++) {
    const [x, y] = curve((i / 480) * TAU);
    const gx = Math.round(x);
    s.put(gx, Math.round(y) + mid, 0, gx < 0 ? "chart-1" : "color-accent");
  }
  const body = voxelMesh(kit, s);
  const runners = (["chart-3", "chart-7", "color-brand-light", "chart-3"] as const).map((c) => pixel(kit, c, true, 0.9));
  const group = new Group().add(body.group, ...runners);
  // 立面转 45°，正对镜头
  group.rotation.y = Math.PI / 4;
  let built = 0;
  return {
    group,
    top: body.top,
    reveal(k) {
      built = k;
      body.reveal(k);
    },
    tick(t, still) {
      runners.forEach((r, j) => {
        const [x, y] = curve(((still ? 0.1 : t * 0.16) + j / runners.length) * TAU);
        r.visible = built >= 1;
        r.position.set(x * V, (y + mid + 0.5) * V, 0.6 * V);
      });
    },
  };
}

/** 数据库：三层圆盘，分隔层上一圈指示灯轮流亮，顶上冒出数据。 */
function database(kit: Kit): Model {
  const s = new Shape();
  for (let i = 0; i < 3; i++) {
    s.disc(0, 0, 4.6, i * 3, 2, "color-brand-light");
    if (i < 2) s.disc(0, 0, 4.1, i * 3 + 2, 1, "color-brand-dark");
  }
  const body = voxelMesh(kit, s);
  const leds: Mesh[] = [];
  for (const y of [2, 5]) {
    for (let k = 0; k < 7; k++) {
      const a = -0.35 + k * 0.32;
      const led = pixel(kit, "chart-3", true, 0.6);
      led.position.set(Math.cos(a) * 4.35 * V, (y + 0.5) * V, Math.sin(a) * 4.35 * V);
      leds.push(led);
    }
  }
  const bits = [0, 1, 2].map((j) => pixel(kit, j === 1 ? "color-accent" : "chart-1", true, 0.6));
  const group = new Group().add(body.group, ...leds, ...bits);
  let built = 0;
  return {
    group,
    top: body.top,
    reveal(k) {
      built = k;
      body.reveal(k);
    },
    tick(t, still) {
      const head = Math.floor(t * 6);
      leds.forEach((l, j) => {
        l.visible = built >= 1 && (still || (((j % 7) - head) % 7 + 7) % 7 < 3);
      });
      bits.forEach((b, j) => {
        const u = still ? 0.3 : frac(t * 0.5 + j / 3);
        b.visible = built >= 1;
        b.position.set((j - 1) * 2 * V, body.top + 0.1 + u * 0.7, (1 - j) * V);
        b.scale.setScalar(Math.max(0.001, 1 - u));
      });
    },
  };
}

/** 缓存：两根内存条插在主板上，上面一道闪电，表示快。 */
function cache(kit: Kit): Model {
  const s = new Shape().box(-5, 0, -3, 11, 1, 7, "color-fill-3");
  for (const z of [-2, 1]) {
    s.box(-4, 1, z, 9, 4, 1, "chart-5");
    for (let x = -4; x <= 4; x++) s.put(x, 1, z, "chart-7");
    for (let x = -3; x <= 3; x += 2) s.box(x, 2, z, 1, 2, 1, "color-primary");
  }
  const bolt = new Shape().pattern(["..##", ".##.", "####", ".##.", "##.."], -2, 0, 0, "chart-7", true);
  const body = voxelMesh(kit, s);
  const zap = voxelMesh(kit, bolt, false);
  const lift = 1.15;
  const holder = new Group().add(zap.group);
  holder.position.y = lift;
  holder.rotation.y = Math.PI / 4;
  const leds = [-3, -1, 1, 3].map((x) => {
    const l = pixel(kit, "color-accent", true, 0.5);
    l.position.set(x * V, 5 * V + 0.06, 1 * V);
    return l;
  });
  const group = new Group().add(body.group, holder, ...leds);
  const reveal = staged([[body, 0, 0.7], [zap, 0.6, 1]]);
  let built = 0;
  return {
    group,
    top: lift + zap.top,
    reveal(k) {
      built = k;
      reveal(k);
    },
    tick(t, still) {
      const flick = still ? 1 : 1 + 0.08 * Math.sin(t * 9) - (hash(3, Math.floor(t * 3)) > 0.85 ? 0.25 : 0);
      holder.scale.setScalar(flick);
      leds.forEach((l, j) => {
        l.visible = built >= 1 && (still || hash(j, Math.floor(t * 12)) > 0.4);
      });
    },
  };
}

/** 对象存储：一只桶，中间一圈白色腰带，对象一个个落进去。 */
function storage(kit: Kit): Model {
  const s = new Shape();
  for (let y = 0; y < 7; y++) {
    const r = 3.4 + y * 0.22;
    const c: TokenName = y === 3 || y === 4 ? "color-bg-container" : y === 6 ? "color-brand-dark" : "color-accent";
    s.disc(0, 0, r, y, 1, c, y === 0 ? -1 : r - 1.15);
  }
  const body = voxelMesh(kit, s);
  const objects = [0, 1, 2].map((i) => pixel(kit, i === 1 ? "color-bg-container" : "color-brand-light", false, 1.6));
  const group = new Group().add(body.group, ...objects);
  let built = 0;
  return {
    group,
    top: body.top,
    reveal(k) {
      built = k;
      body.reveal(k);
    },
    tick(t, still) {
      objects.forEach((o, j) => {
        const u = still ? 0.2 + j * 0.25 : frac(t / 2.1 + j / 3);
        o.visible = built >= 1;
        o.position.set(Math.sin(j * 2.1) * 0.22, 2.3 - 1.6 * Math.min(1, u * 1.25) ** 2, Math.cos(j * 2.1) * 0.22);
        o.rotation.y = u * 3;
        o.scale.setScalar(u > 0.82 ? Math.max(0.001, (1 - u) / 0.18) : 1);
      });
    },
  };
}

const BUILDERS: Record<InfraId, (kit: Kit) => Model> = { network, cloud, ai, native, devops, database, cache, storage };

export const buildInfra = (kit: Kit, id: InfraId): Model => BUILDERS[id](kit);

/** 中心枢纽：平台标志的立方体（顶面浅、左面中、右面深），两圈光环从中心向外扩散，像心跳。 */
export function buildCore(kit: Kit): Model {
  const s = new Shape().box(-3, 0, -3, 7, 1, 7, "color-fill-3").box(-2, 1, -2, 5, 5, 5, "color-brand");
  s.paint((v) => v.x === 2 && v.y >= 1, "color-brand-dark");
  s.paint((v) => v.y === 5, "color-brand-light");
  const body = voxelMesh(kit, s);
  const rings = [0, 1].map(() => {
    const m = new Mesh(kit.geo("core-ring", () => new RingGeometry(0.92, 1, 64)), kit.fade("color-accent", 0));
    m.rotation.x = -Math.PI / 2;
    m.position.y = 0.075;
    return m;
  });
  const group = new Group().add(body.group, ...rings);
  let built = 0;
  return {
    group,
    top: body.top,
    reveal(k) {
      built = k;
      body.reveal(k);
    },
    tick(t, still) {
      rings.forEach((r, j) => {
        const u = still ? 0.35 + j * 0.3 : frac(t * 0.45 + j * 0.5);
        r.scale.setScalar(1 + u * 1.6);
        (r.material as MeshBasicMaterial).opacity = built >= 1 ? (1 - u) * 0.45 : 0;
      });
    },
  };
}
