import type { Group } from "three";
import { msg } from "@/i18n";
import { colors as C, group, type Kit, V } from "./kit";
import { character } from "./people";
import { cable, station } from "./platform";
import { label, logoPanel } from "./screens";
import { ease, journey, mix } from "./timeline";

const T = msg.auth.stage;

export function buildLab(k: Kit, root: Group, brand: HTMLImageElement) {
  const lab = group(root);
  const engineer = character(k, lab, "engineer", -4.34, 0.15, 1.38);
  const power = station(k, lab, -3.05, 1.245);
  const light = k.paint(C.mint, true);
  const unlit = k.paint(C.dark);
  const servers = group(lab, 4, 0, -1.05);
  k.shadow(servers, 0, 0.012, 0, 5, 3.95, 0.95);
  const lamps: ReturnType<Kit["ball"]>[] = [];
  for (const j of [-1, 1]) {
    const x = j * 0.776,
      h = j < 0 ? 3.87 : 3.33;
    k.box(servers, C.dark, x, 0.188, 0, 1.521, 0.32, 1.91, 0.127);
    k.box(servers, j < 0 ? C.dark : C.teal, x, h / 2 + 0.252, 0, 1.49, h, 1.84, 0.118);
    k.box(servers, C.silver, x, h + 0.244, 0, 1.36, 0.117, 1.738, 0.054);
    k.box(servers, C.night, x, h / 2 + 0.252, 0.89, 1.279, h - 0.27, 0.113);
    for (let u = -2; u <= 2; u++) k.box(servers, C.dark, x + u * 0.192, h + 0.315, 0, 0.106, 0.036, 0.925, 0.015);
    for (let i = 0; i < (j < 0 ? 6 : 5); i++) {
      const y = 0.724 + i * 0.54;
      k.box(servers, 0x385669, x, y, 0.987, 1.123, 0.425, 0.134);
      for (let v = 0; v < 4; v++) k.box(servers, C.night, x - 0.413 + v * 0.121, y, 1.063, 0.053, 0.233, 0.036, 0.012);
      lamps.push(k.ball(lab, unlit, x + 4 + 0.344, y, 0.035, 0.08, 0.08, 0.055));
      k.box(servers, C.silver, x + 0.11, y, 1.063, 0.112, 0.06, 0.04);
    }
  }
  k.fuse(servers);
  k.decal(servers, label(T.rack), 0, 4.564, 0.21, 2.65, 0.594);
  const cloud = group(lab, -1.37, 4.77, -1.8);
  const white = 0xf7feff;
  for (const [x, y, r] of [
    [-1.09, -0.26, 0.73],
    [-0.42, 0.065, 1.017],
    [0.536, -0.125, 0.78],
    [1.177, -0.386, 0.58],
  ]) {
    k.ball(cloud, white, x, y, 0, r, r, r * 0.85);
  }
  k.box(cloud, white, -0.013, -0.633, 0, 2.624, 0.73, 1.068, 0.36);
  k.fuse(cloud);
  const cloudLabel = k.decal(cloud, label(T.cloud, C.white, C.teal), -0.16, -0.275, 1.064, 2.047, 0.46);
  k.shadow(lab, -1.38, 0.022, -1.91, 4.28, 2.52, 0.5);
  const streams = [-1, 0, 1].map((i) => {
    const x = -1.27 + i * 0.395;
    return cable(
      k,
      lab,
      [V(x - 0.45, 3.93, -1.83), V(x, 2.39, -1.83), V(x, 1.98, -1.66), V(x + 0.53, 1.85, -1.397)],
      1.42 + 0.24 * (i + 1),
      2.92 + 0.1 * i,
    );
  });
  const data = group(lab, -1.651, 0, 1.87);
  k.shadow(data, 0, 0.02, 0, 2.73, 2.13);
  for (let i = 0; i < 3; i++) {
    k.drum(data, C.teal, 0, 0.234 + i * 0.456, 0, 0.72, 0.32);
    k.drum(data, i === 2 ? C.aqua : C.silver, 0, 0.414 + i * 0.456, 0, 0.725, 0.081);
    k.ball(data, C.gold, 0.17, 0.23 + i * 0.456, 0.69, 0.05);
    k.ball(data, C.mint, 0.359, 0.23 + i * 0.456, 0.602, 0.05);
  }
  k.hoop(data, C.ivory, 0, 1.396, 0, 0.38, 0.024).rotation.x = Math.PI / 2;
  k.fuse(data);
  const circuits = [
    cable(k, lab, [V(-3.04, 0.103, 1.27), V(-3.04, 0.103, -1.45), V(-2.79, 0.103, -1.84), V(-1.32, 0.103, -1.84)], 1.34, 2.19),
    cable(k, lab, [V(4.58, 0.1, 0.02), V(4.58, 0.1, 1.49), V(4.23, 0.1, 1.9), V(1.05, 0.1, 1.9)], 2.1, 3.88),
    cable(k, lab, [V(-1.67, 0.1, 1.92), V(-0.18, 0.1, 1.92), V(0.1, 0.1, 1.63), V(0.1, 0.1, -0.26)], 3.25, 4.5),
    cable(k, lab, [V(3.723, 0.104, 0), V(3.49, 0.104, 0.476), V(2.331, 0.104, 0.476), V(1.195, 0.104, -0.364)], 2.68, 4.3),
  ];

  const parts = lab.children.filter((obj) => obj.type === "Group");
  const wires = lab.children.filter((obj) => obj.type !== "Group");
  const dock = group(root, 0.15, 0, -1.15);
  const base = group(dock);
  k.shadow(base, 0, 0.017, 0.07, 6.58, 4.22);
  k.box(base, C.dark, 0, 0.237, 0, 4.16, 0.463, 2.19, 0.217);
  k.box(base, C.ivory, 0, 0.794, 0, 3.962, 0.882, 2.036, 0.16);
  k.box(base, C.night, 0, 1.235, 0, 4.02, 0.189, 2.127, 0.092);
  k.box(base, C.teal, 0, 1.364, 0, 3.66, 0.14, 1.76, 0.065);
  for (let i = -4; i <= 4; i++) k.box(base, C.gold, 0.26 * i, 1.494, 0, 0.107, 0.305, 0.687);
  k.fuse(base);
  const status = k.decal(dock, label(T.connect), 0, 0.816, 1.039, 2.32, 0.519);
  const ready = k.decal(dock, label(T.control, C.white, C.green), 0, 0.816, 1.039, 2.32, 0.519);
  const uprights = [-1, 1].map((side) => {
    const lock = k.box(dock, C.coral, side * 2.2, 1.759, 0, 0.373, 0.82, 1.786, 0.091);
    const strut = k.box(dock, C.silver, side * 1.274, 1.731, 0, 0.253, 1, 1.157);
    const led = k.ball(dock, unlit, side * 1.575, 0.793, 1.008, 0.116, 0.116, 0.063);
    return { side, lock, strut, led };
  });
  const product = group(dock);
  const shell = group(product);
  k.box(shell, C.teal, 0, 0.116, 0, 3.45, 0.221, 1.521, 0.073);
  k.box(shell, C.night, 0, 0.317, 0, 3.865, 0.297, 1.729, 0.109);
  k.box(shell, C.blue, 0, 1.141, 0, 3.834, 1.7, 1.623, 0.219);
  k.box(shell, C.ivory, 0, 1.387, 0.03, 3.935, 1.311, 1.755, 0.207);
  k.box(shell, C.silver, 0, 2.044, 0, 2.928, 0.083, 0.992);
  for (let i = 0; i < 10; i++) k.box(shell, C.dark, -1.138 + 0.249 * i, 2.099, 0, 0.121, 0.033, 0.61, 0.012);
  k.fuse(shell);
  k.decal(product, logoPanel(brand), 0, 1.402, 0.922, 3.56, 0.958);
  const progressBar = k.box(product, light, 0, 0.573, 0.845, 3.24, 0.097, 0.045);
  const display = k.decal(product, label(T.deploy, C.white, C.dark), 0, 0.307, 1.097, 2.3, 0.404);
  const started = k.decal(product, label(T.ready, C.white, C.green), 0, 0.488, 0.97, 2.66, 0.594);
  return (t: number) => {
    const { built, dock: landing, lock, boot, office } = journey(t);
    const off = ease(t, 9.38, 10.36);
    lab.visible = off < 1;
    for (const part of parts) part.scale.setScalar(1 - off);
    for (const wire of wires) wire.visible = true;
    if (lab.visible) {
      power(engineer(t), t >= 1.38);
      lamps.forEach((m, i) => {
        m.material = t > 1.68 + i * 0.149 ? light : unlit;
      });
      cloud.position.y = 4.82 + 0.083 * Math.sin(2 * t);
      cloudLabel.m.visible = t < 5.2;
      cloud.position.x = -1.37 - 1.016 * ease(t, 5.23, 7.25);
      streams.forEach((move) => move(t));
      circuits.forEach((move) => move(t));
      if (off > 0) for (const wire of wires) wire.visible = false;
      data.scale.setScalar(ease(t, 2.57, 3.87) * (1 - off));
      data.visible = data.scale.x > 0;
    }
    base.visible = office < 1;
    base.scale.y = 1 - office;
    status.m.visible = t < 4.35;
    ready.m.visible = t >= 4.35 && office < 0.15;
    product.visible = t > 5.2;
    product.position.y = 1.416 + (1 - landing) * 3.49 + office * 2.55;
    product.rotation.y = (1 - landing) * 0.73;
    product.scale.setScalar(ease(t, 5.2, 5.78) * (1 - 0.125 * office));
    dock.position.z = mix(-1.15, -1.88, office);
    progressBar.visible = boot < 1;
    progressBar.scale.x = Math.max(0.016, boot);
    progressBar.position.x = -1.62 * (1 - progressBar.scale.x);
    display.m.visible = landing > 0.84 && boot < 1;
    started.m.visible = boot >= 1;
    for (const o of uprights) {
      o.lock.position.x = o.side * (2.496 - 0.486 * lock - 0.232 * office);
      o.lock.position.y = 1.154 + 0.752 * lock + office * 2.43;
      o.lock.scale.setScalar(1 - 0.22 * office);
      o.strut.position.y = mix(0.948, 2.044, office);
      o.strut.scale.y = 0.735 + 3.125 * office;
      o.led.material = built >= 1 ? light : unlit;
      o.led.visible = office < 0.2;
    }
  };
}
