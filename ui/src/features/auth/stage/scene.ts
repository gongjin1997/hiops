// 登录页左侧的动画（DESIGN.md 7.9、D31）：Hand Infra 团队搭建基础服务 → 汉得产品建在上面 → 服务用户。
// 等轴测正交相机。下层平台是基础服务，上层半透明圆盘是产品层（H-ZERO 居中，其余产品围成一圈），
// 前面两条边外站着用户，数据从产品层沿弧线流向用户。讲完之后进入空闲：产品轮流亮起并显示名称和说明。
// 只由 LoginStage 在宽屏、可用 WebGL 时按需加载；减少动态效果时只画一帧；机器跑不动时先降画质，再停在最后一帧。
import {
  CylinderGeometry, DirectionalLight, Group, HemisphereLight, Mesh, OrthographicCamera, PCFShadowMap, PlaneGeometry,
  QuadraticBezierCurve3, RingGeometry, Scene, ShadowMaterial, SphereGeometry, TorusGeometry, TubeGeometry, Vector3,
  WebGLRenderer, type MeshBasicMaterial, type Texture,
} from "three";
import type { TokenName } from "@/design/tokens";
import { buildHalo, buildInfra, buildPerson, buildPlatform, buildTile, createKit, iconTexture, type InfraParts } from "./parts";
import { INFRA, type InfraId, type ProductArt } from "./products";
import * as TL from "./timeline";

export type Insets = { top: number; right: number; bottom: number; left: number };

export type SceneOptions = {
  canvas: HTMLCanvasElement;
  host: HTMLElement;
  products: readonly ProductArt[];
  /** 标签元素：键是基础服务或产品的 id。场景每帧更新它们的位置和透明度。 */
  labels: Map<string, HTMLElement>;
  /** 画面四周要让出的空间（CSS 像素），例如顶部的三幕说明。 */
  insets: () => Insets;
  reducedMotion: boolean;
  onAct: (act: number) => void;
  onReady: () => void;
  onFail: () => void;
};

export type LoginScene = {
  /** 跳到某一时刻并画一帧，不再播放（开发时截图用）。 */
  seek(t: number): void;
  dispose(): void;
};

const EL = (30 * Math.PI) / 180;
const AZ = Math.PI / 4;
const SIZE = 11;
const LOT_D = 3.4;
const PAD = 2.7;
const LAYER_Y = 6.4;
const DISC_R = 4.9;
const RING_R = 4.0;
const TILE = 1.2;
const CORE_TILE = 1.75;
const GROUND = -0.6;
const HALO_R = 0.82;

type XZ = readonly [number, number];
// 高的机柜放在左角，矮的网络设备放在后角：后角在画面上正好被产品层盖住
const LOT: Record<InfraId, XZ> = {
  compute: [-LOT_D, LOT_D],
  database: [-LOT_D, 0],
  storage: [0, -LOT_D],
  network: [-LOT_D, -LOT_D],
  cluster: [LOT_D, -LOT_D],
};
const CORE: XZ = [0, 0];
const ALL_LOTS: XZ[] = [...INFRA.map((id) => LOT[id]), CORE, [0, LOT_D], [LOT_D, 0], [LOT_D, LOT_D]];
/** 各基础服务的顶高（光柱从这里出发）。 */
const INFRA_TOP = [1.9, 1.2, 1.2, 0.75, 0.65];

/** 用户分四组，每组三人，站在平台前面两条边外。 */
const EDGE_OUT = SIZE / 2 + 1.35;
const GROUPS: XZ[] = [[EDGE_OUT, -2.6], [EDGE_OUT, 1.9], [1.9, EDGE_OUT], [-2.6, EDGE_OUT]];
const PEOPLE: TokenName[] = ["chart-1", "chart-3", "chart-5", "chart-4", "chart-7", "chart-6"];

/** Hand Infra 团队的三个人：先落到第一个工地，干完活走到下一个，最后回到前排站着。 */
type Stop = { x: number; z: number; from: number; until: number; work?: readonly [number, number] };
const stand = (lot: XZ, from: number, until: number, work?: readonly [number, number]): Stop => ({
  x: lot[0] + 1.3, z: lot[1] + 1.3, from, until, work,
});
const PLANS: Stop[][] = [
  [stand(LOT.compute, 0.4, 2.5, [0.9, 1.65]), stand(CORE, 3.4, 4.5, [3.6, 4.4]), { x: LOT_D, z: LOT_D, from: 5.6, until: Infinity }],
  [stand(LOT.database, 0.6, 2.25, [1.5, 2.25]), stand(LOT.network, 2.75, 3.5, [2.7, 3.45]), { x: 0.2, z: 3.9, from: 4.6, until: Infinity }],
  [stand(LOT.storage, 0.8, 2.85, [2.1, 2.85]), stand(LOT.cluster, 3.35, 4.1, [3.3, 4.05]), { x: 3.9, z: 0.2, from: 5.2, until: Infinity }],
];

const frac = (x: number) => x - Math.floor(x);
const noise = (i: number) => frac(Math.sin(i * 12.9898) * 43758.5453);

/** 创建场景并开始播放。WebGL 不可用时抛错（由调用方改用静态图）。 */
export function createLoginScene(o: SceneOptions): LoginScene {
  const renderer = new WebGLRenderer({ canvas: o.canvas, antialias: true, alpha: true, powerPreference: "low-power" });
  renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, 2));
  renderer.setClearColor(0x000000, 0);
  renderer.shadowMap.enabled = true;
  renderer.shadowMap.type = PCFShadowMap;

  const kit = createKit();
  const scene = new Scene();
  const camera = new OrthographicCamera(-10, 10, 10, -10, 0.1, 200);

  // 光：天空光打底，一盏偏左前方的平行光投影，让方块像标志一样分出三档明暗
  scene.add(new HemisphereLight(kit.color("color-bg-container"), kit.color("color-fill-3"), 1.7));
  const sun = new DirectionalLight(kit.color("color-bg-container"), 2.3);
  sun.position.set(5, 14, 9);
  sun.castShadow = true;
  sun.shadow.mapSize.set(2048, 2048);
  sun.shadow.radius = 3;
  sun.shadow.bias = -0.0004;
  sun.shadow.normalBias = 0.02;
  Object.assign(sun.shadow.camera, { left: -12, right: 12, top: 12, bottom: -12, near: 1, far: 40 });
  scene.add(sun, sun.target);

  // 地面只接影子，底色交给页面背景
  const ground = new Mesh(kit.own(new PlaneGeometry(80, 80)), kit.own(new ShadowMaterial({ color: kit.color("color-primary"), opacity: 0.1 })));
  ground.rotation.x = -Math.PI / 2;
  ground.position.y = GROUND;
  ground.receiveShadow = true;
  scene.add(ground);

  const world = new Group();
  scene.add(world);

  // —— 第一幕：平台、地基、五种基础服务、走线、三个搭建的人 ——
  const platform = buildPlatform(kit, SIZE, PAD, ALL_LOTS);
  world.add(platform.group);

  const infra: InfraParts[] = buildInfra(kit);
  infra.forEach((p, i) => {
    const [x, z] = LOT[INFRA[i]];
    p.group.position.set(x, 0.06, z);
    p.group.visible = false;
    world.add(p.group);
  });

  const traceMat = kit.basic("color-accent-border");
  const traces = INFRA.map((id) => {
    const [x, z] = LOT[id];
    const len = Math.hypot(x, z);
    const m = new Mesh(kit.geo("trace", () => new CylinderGeometry(0.045, 0.045, 1, 6)), traceMat);
    m.rotation.z = Math.PI / 2;
    const holder = new Group();
    holder.position.set(x, 0.075, z);
    holder.rotation.y = Math.atan2(z, -x);
    holder.add(m);
    holder.visible = false;
    world.add(holder);
    return { holder, mesh: m, len };
  });

  const builders = PLANS.map(() => {
    const b = buildPerson(kit, "color-primary", true);
    b.visible = false;
    world.add(b);
    return b;
  });

  // —— 第二幕：光柱、产品层、H-ZERO 与其余产品 ——
  const beamMat = kit.basic("color-accent");
  const beamGeo = kit.geo("beam", () => new CylinderGeometry(0.035, 0.035, 1, 8));
  const pulseGeo = kit.geo("pulse", () => new SphereGeometry(0.085, 12, 8));
  const beamEnds: [Vector3, Vector3][] = [
    [new Vector3(0, 0.06, 0), new Vector3(0, LAYER_Y - 0.05, 0)],
    ...INFRA.map((id, i): [Vector3, Vector3] => {
      const [x, z] = LOT[id];
      const d = Math.hypot(x, z);
      return [new Vector3(x, INFRA_TOP[i] + 0.06, z), new Vector3((x / d) * 2.6, LAYER_Y - 0.05, (z / d) * 2.6)];
    }),
  ];
  const beams = beamEnds.map(([a, b]) => {
    const m = new Mesh(beamGeo, beamMat);
    m.quaternion.setFromUnitVectors(new Vector3(0, 1, 0), b.clone().sub(a).normalize());
    m.visible = false;
    world.add(m);
    const pulses = [0, 1].map(() => {
      const p = new Mesh(pulseGeo, beamMat);
      p.visible = false;
      world.add(p);
      return p;
    });
    return { a, b, mesh: m, pulses };
  });

  const layer = new Group();
  layer.position.y = LAYER_Y;
  layer.visible = false;
  const disc = new Mesh(kit.own(new CylinderGeometry(DISC_R, DISC_R, 0.1, 96)), kit.fade("color-fill-1", 0.8, true));
  disc.receiveShadow = true;
  const edge = new Mesh(kit.own(new TorusGeometry(DISC_R, 0.045, 6, 160)), kit.basic("color-accent-border"));
  edge.rotation.x = Math.PI / 2;
  const coreRing = new Mesh(kit.own(new RingGeometry(1.25, 1.33, 64)), kit.basic("color-accent"));
  coreRing.rotation.x = -Math.PI / 2;
  coreRing.position.y = 0.06;
  layer.add(disc, edge, coreRing);
  world.add(layer);

  const n = o.products.length;
  const tiles = o.products.map((_, i) => {
    const size = i === 0 ? CORE_TILE : TILE;
    const holder = new Group();
    holder.visible = false;
    world.add(holder);
    const angle = AZ + ((i - 1) * 2 * Math.PI) / Math.max(1, n - 1);
    const lift = size / 2 + 0.12;
    const home =
      i === 0
        ? new Vector3(0, LAYER_Y + lift + 0.25, 0)
        : new Vector3(Math.cos(angle) * RING_R, LAYER_Y + lift, Math.sin(angle) * RING_R);
    return { holder, size, home };
  });

  // —— 第三幕：用户、光圈、从产品层流向用户的弧线 ——
  const tangent = new Vector3(1, 0, -1).normalize();
  const people: Group[] = [];
  const halos = GROUPS.map(([x, z], g) => {
    const { ring, mat } = buildHalo(kit, HALO_R);
    ring.position.set(x, GROUND + 0.01, z);
    ring.visible = false;
    world.add(ring);
    [-1, 0, 1].forEach((side, j) => {
      const p = buildPerson(kit, PEOPLE[(g * 3 + j) % PEOPLE.length], false);
      const back = side === 0 ? -0.18 : 0.08;
      p.position.set(x + tangent.x * side * 0.4 + back, GROUND, z + tangent.z * side * 0.4 + back);
      p.rotation.y = Math.atan2(-x, -z);
      p.visible = false;
      world.add(p);
      people.push(p);
    });
    return { ring, mat };
  });

  const dotGeo = kit.geo("dot", () => new SphereGeometry(0.09, 12, 8));
  const dotMat = kit.basic("color-accent");
  const TUBE_SEG = 48;
  const flows = GROUPS.map(([gx, gz], g) => {
    const a = Math.atan2(gz, gx);
    const start = new Vector3(Math.cos(a) * (DISC_R - 0.1), LAYER_Y - 0.06, Math.sin(a) * (DISC_R - 0.1));
    const end = new Vector3(gx, GROUND + 1.45, gz);
    const out = new Vector3(Math.cos(a), 0, Math.sin(a));
    const mid = start.clone().lerp(end, 0.45).addScaledVector(out, 1.5).add(new Vector3(0, 0.6, 0));
    const curve = new QuadraticBezierCurve3(start, mid, end);
    const mat = kit.fade("color-accent-border", 0.9) as MeshBasicMaterial;
    const tube = new Mesh(kit.own(new TubeGeometry(curve, TUBE_SEG, 0.024, 6, false)), mat);
    tube.visible = false;
    world.add(tube);
    const dots = [0, 1, 2].map(() => {
      const d = new Mesh(dotGeo, dotMat);
      d.visible = false;
      world.add(d);
      return d;
    });
    return { group: g, curve, tube, mat, dots, phase: noise(g + 3) };
  });
  /** 亮起的产品连到哪组用户：按产品在环上的方位找最近的一组；H-ZERO 连全部（-1）。 */
  const groupOf = tiles.map((tl, i) => {
    if (i === 0) return -1;
    const a = Math.atan2(tl.home.z, tl.home.x);
    let best = 0;
    let bestD = Infinity;
    GROUPS.forEach(([gx, gz], g) => {
      const b = Math.atan2(gz, gx);
      const d = Math.abs(Math.atan2(Math.sin(a - b), Math.cos(a - b)));
      if (d < bestD) {
        bestD = d;
        best = g;
      }
    });
    return best;
  });

  // —— 相机取景：按画面让出的空间，把整个场景放进剩下的区域 ——
  const framePoints: Vector3[] = [];
  for (const y of [GROUND, 0]) for (const x of [-SIZE / 2, SIZE / 2]) for (const z of [-SIZE / 2, SIZE / 2]) framePoints.push(new Vector3(x, y, z));
  for (const [x, z] of GROUPS) {
    for (let a = 0; a < 8; a++) framePoints.push(new Vector3(x + Math.cos((a * Math.PI) / 4) * HALO_R, GROUND, z + Math.sin((a * Math.PI) / 4) * HALO_R));
    framePoints.push(new Vector3(x, GROUND + 1.3, z));
  }
  for (let a = 0; a < 16; a++) framePoints.push(new Vector3(Math.cos((a * Math.PI) / 8) * DISC_R, LAYER_Y, Math.sin((a * Math.PI) / 8) * DISC_R));
  for (const tl of tiles) framePoints.push(tl.home.clone().add(new Vector3(0, tl.size / 2 + 0.45, 0)));
  const target = new Vector3(0, 2.6, 0);
  const frame = { left: -10, right: 10, top: 10, bottom: -10 };
  let width = 1;
  let height = 1;

  const aim = (az: number) => {
    const dist = 40;
    camera.position.set(
      target.x + Math.cos(EL) * Math.sin(az) * dist,
      target.y + Math.sin(EL) * dist,
      target.z + Math.cos(EL) * Math.cos(az) * dist,
    );
    camera.lookAt(target);
    camera.updateMatrixWorld();
  };

  const fit = () => {
    const rect = o.host.getBoundingClientRect();
    width = Math.max(1, Math.round(rect.width));
    height = Math.max(1, Math.round(rect.height));
    renderer.setSize(width, height, false);
    aim(AZ);
    let minX = Infinity;
    let maxX = -Infinity;
    let minY = Infinity;
    let maxY = -Infinity;
    const v = new Vector3();
    for (const p of framePoints) {
      v.copy(p).applyMatrix4(camera.matrixWorldInverse);
      minX = Math.min(minX, v.x);
      maxX = Math.max(maxX, v.x);
      minY = Math.min(minY, v.y);
      maxY = Math.max(maxY, v.y);
    }
    const ins = o.insets();
    const availW = Math.max(40, width - ins.left - ins.right);
    const availH = Math.max(40, height - ins.top - ins.bottom);
    // 大屏上不无限放大：每米最多 64 像素
    const scale = Math.min(availW / (maxX - minX), availH / (maxY - minY), 64);
    const cx = ins.left + availW / 2;
    const cy = ins.top + availH / 2;
    const rx = (minX + maxX) / 2;
    const ry = (minY + maxY) / 2;
    frame.left = rx - cx / scale;
    frame.right = frame.left + width / scale;
    frame.top = ry + cy / scale;
    frame.bottom = frame.top - height / scale;
    Object.assign(camera, frame);
    camera.updateProjectionMatrix();
  };

  // —— 每一帧：按时间线摆放（still：减少动态效果或停播时，不加摇摆、跳动） ——
  let lastAct = -1;
  const tmp = new Vector3();
  const tmp2 = new Vector3();

  const place = (t: number, still: boolean) => {
    const idle = Math.max(0, t - TL.STORY_END);
    const sway = still ? 0 : Math.sin((idle / 28) * Math.PI * 2) * 0.06;
    const intro = still ? 0 : -0.16 * (1 - TL.easeInOutCubic(TL.progress(t, 0, TL.STORY_END)));
    aim(AZ + intro + sway);

    // 平台与地基
    platform.group.position.y = -0.4 * (1 - TL.easeOutCubic(TL.progress(t, 0, 0.5)));
    platform.pads.forEach((pad, i) => {
      const s = TL.easeOutBack(TL.progress(t, 0.2 + i * 0.05, 0.4));
      pad.scale.set(Math.max(0.001, s), 1, Math.max(0.001, s));
    });

    // 基础服务长出来
    infra.forEach((p, i) => {
      const k = TL.progress(t, TL.INFRA_START[i], TL.INFRA_BUILD);
      p.group.visible = k > 0;
      const s = TL.easeOutBack(k);
      p.group.scale.set(0.7 + 0.3 * s, Math.max(0.001, s), 0.7 + 0.3 * s);
      p.leds.forEach((led, j) => {
        led.visible = k >= 1 && noise(j * 7 + i * 31 + Math.floor(t * 3 + noise(j) * 3)) > 0.22;
      });
      // 对象一个个落进桶里
      p.objects.forEach((obj, j) => {
        const u = frac((t - TL.INFRA_START[i] - 0.6) / 2.1 + j / 3);
        obj.visible = k >= 1;
        obj.position.set(Math.sin(j * 2.1) * 0.22, 2.4 - 1.5 * TL.easeInOutCubic(Math.min(1, u * 1.25)), Math.cos(j * 2.1) * 0.22);
        obj.rotation.y = u * 3;
        obj.scale.setScalar(u > 0.82 ? Math.max(0.001, (1 - u) / 0.18) : 1);
      });
      // 容器在蜂窝上轮流跳一下
      p.containers.forEach((c, j) => {
        const pop = TL.easeOutBack(TL.progress(t, TL.INFRA_START[i] + 0.35 + j * 0.06, 0.35));
        c.scale.setScalar(Math.max(0.001, pop));
        c.position.y = 0.47 + (k >= 1 && !still ? Math.max(0, Math.sin(t * 2.4 - j * 0.9)) ** 6 * 0.25 : 0);
      });
    });

    traces.forEach((tr, i) => {
      const k = TL.easeInOutCubic(TL.progress(t, TL.TRACE_START + i * 0.08, TL.TRACE_DUR));
      tr.holder.visible = k > 0;
      tr.mesh.scale.y = Math.max(0.001, tr.len * k);
      tr.mesh.position.x = (tr.len * k) / 2;
    });

    builders.forEach((b, i) => placeBuilder(b, PLANS[i], t, still));

    // 第二幕
    beams.forEach((bm, i) => {
      const k = TL.easeOutCubic(TL.progress(t, TL.BEAM_START + i * 0.12, 0.6));
      bm.mesh.visible = k > 0;
      const len = bm.a.distanceTo(bm.b);
      tmp.copy(bm.b).sub(bm.a);
      bm.mesh.scale.set(1, Math.max(0.001, len * k), 1);
      bm.mesh.position.copy(bm.a).addScaledVector(tmp, k / 2);
      bm.pulses.forEach((p, j) => {
        const u = frac(t * 0.42 + i * 0.17 + j * 0.5);
        p.visible = k >= 1;
        p.position.copy(bm.a).addScaledVector(tmp, u);
        p.scale.setScalar(0.5 + 0.5 * Math.sin(Math.PI * u));
      });
    });

    const lk = TL.easeOutCubic(TL.progress(t, TL.LAYER_START, 0.6));
    layer.visible = lk > 0;
    disc.scale.set(Math.max(0.001, lk), 1, Math.max(0.001, lk));
    edge.scale.setScalar(Math.max(0.001, lk));
    coreRing.scale.setScalar(Math.max(0.001, TL.easeOutBack(TL.progress(t, TL.CORE_PRODUCT_START, 0.5))));

    const spot = TL.spotlightAt(t, n);
    const level = still ? 1 : TL.spotlightLevel(t);
    tiles.forEach((tl, i) => {
      const start = i === 0 ? TL.CORE_PRODUCT_START : TL.ringStart(i - 1);
      const k = TL.progress(t, start, TL.PRODUCT_RISE);
      tl.holder.visible = k > 0;
      const e = TL.easeOutBack(k);
      if (i === 0) tl.holder.position.copy(tmp2.copy(tl.home).setY(LAYER_Y + 0.3)).lerp(tl.home, TL.easeOutCubic(k));
      else tl.holder.position.lerpVectors(tiles[0].home, tl.home, e);
      const lit = i === spot ? level : 0;
      const bob = still ? 0 : Math.sin(t * 1.1 + i * 0.7) * 0.05 * TL.progress(t, start + 1, 1);
      tl.holder.position.y += bob + lit * 0.3;
      tl.holder.scale.setScalar(Math.max(0.001, (0.3 + 0.7 * e) * (1 + lit * 0.12)));
      // 牌面正对视线，图标不变形
      tl.holder.rotation.set(-EL, AZ + intro + sway, 0, "YXZ");
    });

    // 第三幕
    people.forEach((p, i) => {
      const k = TL.easeOutBack(TL.progress(t, TL.USERS_START + i * TL.USER_STEP, 0.45));
      p.visible = k > 0;
      p.scale.setScalar(Math.max(0.001, k));
    });
    const servedGroup = spot >= 0 ? groupOf[spot] : -2;
    halos.forEach((h, g) => {
      const k = TL.progress(t, TL.USERS_START + g * TL.USER_STEP * 3, 0.5);
      h.ring.visible = k > 0;
      const served = servedGroup === g || servedGroup === -1 ? level : 0;
      const pulse = still ? 0.5 : 0.5 + 0.5 * Math.sin(t * 2 + g * 1.3);
      h.mat.opacity = k * (0.3 + 0.2 * pulse * TL.progress(t, TL.FLOW_START, 1) + 0.45 * served);
      h.ring.scale.setScalar(0.9 + 0.1 * k + 0.1 * served);
    });
    flows.forEach((f, i) => {
      const k = TL.easeInOutCubic(TL.progress(t, TL.FLOW_START + i * 0.12, TL.FLOW_DUR));
      f.tube.visible = k > 0;
      f.tube.geometry.setDrawRange(0, Math.round(k * TUBE_SEG) * 6 * 6);
      const served = servedGroup === f.group || servedGroup === -1 ? level : 0;
      f.mat.opacity = 0.6 + 0.4 * served;
      const on = TL.progress(t, TL.FLOW_START + TL.FLOW_DUR * 0.6 + i * 0.12, 0.3);
      f.dots.forEach((d, j) => {
        const u = frac(t * (0.3 + 0.12 * served) + f.phase + j / 3);
        d.visible = on > 0;
        f.curve.getPoint(u, d.position);
        d.scale.setScalar(Math.max(0.001, on * (0.5 + 0.5 * Math.sin(Math.PI * u))));
      });
    });

    // 当前第几幕：顶部的说明跟着高亮
    const act = TL.actAt(t);
    if (act !== lastAct) {
      lastAct = act;
      o.onAct(act);
    }
    placeLabels(t, spot, level);
  };

  const placeBuilder = (b: Group, plan: Stop[], t: number, still: boolean) => {
    const first = plan[0];
    if (t < first.from - 0.45) {
      b.visible = false;
      return;
    }
    b.visible = true;
    if (t < first.from) {
      const k = TL.progress(t, first.from - 0.45, 0.45);
      b.position.set(first.x, 2.6 * (1 - k * k), first.z);
      b.rotation.y = AZ;
      return;
    }
    for (let i = 0; i < plan.length; i++) {
      const s = plan[i];
      if (t > s.until) continue;
      if (t >= s.from) {
        const working = s.work !== undefined && t >= s.work[0] && t <= s.work[1];
        const resting = s.until === Infinity;
        const hop = working
          ? Math.abs(Math.sin((t - s.from) * 13)) * 0.2
          : resting && !still
            ? Math.max(0, Math.sin(t * 1.6 + s.x * 2.3)) ** 24 * 0.22
            : 0;
        b.position.set(s.x, hop, s.z);
        b.rotation.y = resting ? AZ : Math.atan2(-1, -1);
        return;
      }
      const prev = plan[i - 1];
      const k = TL.easeInOutCubic(TL.progress(t, prev.until, s.from - prev.until));
      b.position.set(prev.x + (s.x - prev.x) * k, Math.abs(Math.sin(t * 15)) * 0.08, prev.z + (s.z - prev.z) * k);
      b.rotation.y = Math.atan2(s.x - prev.x, s.z - prev.z);
      return;
    }
  };

  // 标签：基础服务的名字在地基前角；亮起的产品在牌子右侧（靠右的牌子放左侧）显示名称和说明
  const toScreen = (v: Vector3): [number, number] => {
    tmp.copy(v).project(camera);
    return [((tmp.x + 1) / 2) * width, ((1 - tmp.y) / 2) * height];
  };
  const anchor = new Vector3();
  const placeLabels = (t: number, spot: number, level: number) => {
    INFRA.forEach((id, i) => {
      const el = o.labels.get(id);
      if (!el) return;
      const [x, z] = LOT[id];
      const [sx, sy] = toScreen(anchor.set(x + PAD / 2, 0.06, z + PAD / 2));
      el.style.transform = `translate3d(${sx.toFixed(1)}px, ${sy.toFixed(1)}px, 0)`;
      el.style.opacity = String(TL.progress(t, TL.INFRA_START[i] + 0.3, 0.4));
    });
    const unit = width / (frame.right - frame.left);
    o.products.forEach((p, i) => {
      const el = o.labels.get(p.id);
      if (!el) return;
      const tl = tiles[i];
      const lit = i === spot ? level : 0;
      el.style.opacity = String(lit);
      if (lit <= 0) return;
      const [cx, cy] = toScreen(tl.holder.position);
      const half = (tl.size / 2 + 0.2) * unit * (1 + lit * 0.12);
      const flip = cx > width * 0.62;
      el.dataset.side = flip ? "left" : "right";
      el.style.transform = `translate3d(${(flip ? cx - half : cx + half).toFixed(1)}px, ${cy.toFixed(1)}px, 0)`;
    });
  };

  // —— 播放：讲完之后降到每秒 30 帧左右；连续卡顿先降画质，仍卡就停在讲完后的一帧 ——
  let disposed = false;
  let raf = 0;
  let t = 0;
  let last = 0;
  let slow = 0;
  let quality = 2;
  const render = () => renderer.render(scene, camera);
  const stop = () => {
    cancelAnimationFrame(raf);
    raf = 0;
  };
  const degrade = () => {
    if (quality === 2) {
      quality = 1;
      renderer.setPixelRatio(1);
      renderer.shadowMap.enabled = false;
      scene.traverse((obj) => {
        if (obj instanceof Mesh) for (const m of Array.isArray(obj.material) ? obj.material : [obj.material]) m.needsUpdate = true;
      });
      fit();
      slow = 0;
      return;
    }
    stop();
    t = Math.max(t, TL.STORY_END + TL.SPOT_PERIOD / 2);
    place(t, true);
    render();
  };
  const loop = (now: number) => {
    raf = requestAnimationFrame(loop);
    if (!last) last = now;
    const dt = now - last;
    if (t > TL.STORY_END && dt < 30) return;
    last = now;
    slow = dt > 70 ? slow + 1 : Math.max(0, slow - 1);
    if (slow > 12) {
      degrade();
      if (!raf) return;
    }
    t += Math.min(0.1, dt / 1000);
    place(t, false);
    render();
  };

  const ro = new ResizeObserver(() => {
    if (disposed) return;
    fit();
    place(t, o.reducedMotion || raf === 0);
    render();
  });

  const onLost = (e: Event) => {
    e.preventDefault();
    stop();
    o.onFail();
  };
  o.canvas.addEventListener("webglcontextlost", onLost);

  // 图标贴图到齐再开始（同源 blob，通常几毫秒）
  const textures = Promise.all(o.products.map((p) => iconTexture(kit, p.svg).catch(() => null as Texture | null)));
  void textures.then((texs) => {
    if (disposed) return;
    texs.forEach((tex, i) => tiles[i].holder.add(buildTile(kit, tiles[i].size, tex)));
    fit();
    if (o.reducedMotion) t = TL.STORY_END + TL.SPOT_PERIOD / 2;
    place(t, o.reducedMotion);
    render();
    ro.observe(o.host);
    o.onReady();
    if (!o.reducedMotion) raf = requestAnimationFrame(loop);
  });

  return {
    seek(at: number) {
      if (disposed) return;
      stop();
      t = at;
      place(t, false);
      render();
    },
    dispose() {
      disposed = true;
      stop();
      ro.disconnect();
      o.canvas.removeEventListener("webglcontextlost", onLost);
      kit.dispose();
      renderer.dispose();
      renderer.forceContextLoss();
    },
  };
}
