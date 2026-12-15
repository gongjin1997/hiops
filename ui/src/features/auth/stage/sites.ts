import type { Group } from "three";
import { colors as C, group, type Kit, V } from "./kit";
import { character } from "./people";
import { cable, foliage, station } from "./platform";
import { eventTag, label, ticket } from "./screens";
import { APPROVE, ARRIVE, ease, journey, mix, queuePosition, SUBMIT } from "./timeline";

function suitcase(k: Kit, root: Group) {
  const g = group(root, -5.166, 0, 1.756);
  g.rotation.y = 0.36;
  k.shadow(g, 0, 0.02, 0, 1.714, 1.1);
  for (const side of [-1, 1]) {
    k.rod(g, C.dark, V(side * 0.26, 1.14, 0), V(side * 0.26, 2.056, 0), 0.046);
    k.ball(g, C.night, side * 0.37, 0.148, 0, 0.12);
  }
  k.box(g, C.dark, 0, 2.08, 0, 0.667, 0.164, 0.165);
  k.box(g, C.gold, 0, 0.857, 0, 1.12, 1.319, 0.647, 0.171);
  for (let i = -2; i <= 2; i++) k.box(g, C.peach, i * 0.19, 0.859, 0.327, 0.081, 1.056, 0.066, 0.03);
  k.box(g, C.dark, 0, 0.86, 0, 1.145, 1.321, 0.121, 0.059);
  k.box(g, C.white, 0.224, 1.31, 0.398, 0.262, 0.389, 0.06).rotation.z = -0.37;
  k.fuse(g);
}

export function business(k: Kit, root: Group) {
  const office = group(root);
  const staff = character(k, office, "staff", -4.27, -0.097, SUBMIT);
  const manager = character(k, office, "manager", 4.27, -0.097, APPROVE);
  const submit = station(k, office, -2.98, 1);
  const approve = station(k, office, 2.98, 1);
  suitcase(k, office);
  foliage(k, office, 5.337, 1.364);
  const desk = group(office);
  for (const side of [-1, 1]) {
    k.shadow(desk, side * 3.216, 0.016, -1.63, 3.11, 1.88);
    k.box(desk, C.teal, side * 3.62, 0.402, -1.847, 3.62, 0.788, 1.14, 0.216);
    k.box(desk, C.ivory, side * 3.62, 0.877, -1.847, 3.69, 0.195, 1.25, 0.095);
    for (let i = 0; i < 4; i++) {
      const h = 0.34 + i * 0.082;
      k.box(desk, i % 2 ? C.coral : C.teal, side * (2.074 + i * 0.166), 1 + h / 2, -1.66, 0.127, h, 0.55, 0.02);
    }
  }
  k.fuse(desk);

  const decor = office.children.slice();
  const mq = group(root, 2, 0, 1.915);
  const hull = group(mq);
  k.shadow(hull, 0, 0.024, 0, 6.631, 2.83);
  k.box(hull, C.night, 0, 0.211, 0, 4.98, 0.411, 1.211, 0.145);
  k.box(hull, C.teal, 0, 0.593, 0, 5.054, 0.404, 1.319, 0.084);
  k.box(hull, C.dark, 0, 0.8, 0, 4.72, 0.148, 1.013);
  for (const side of [-1, 1]) {
    k.box(hull, C.ivory, side * 2.349, 1.068, 0, 0.298, 1.095, 1.338, 0.13);
    k.box(hull, C.gold, side * 2.355, 1.63, 0, 0.185, 0.078, 1.127, 0.033);
    k.box(hull, C.silver, 0, 0.868, side * 0.561, 4.692, 0.085, 0.074, 0.037);
    for (let n = 0; n < 4; n++) k.box(hull, C.aqua, side * (0.925 + n * 0.322), 0.552, 0.664, 0.19, 0.09, 0.036);
  }
  k.fuse(hull);
  k.decal(mq, label("MQ", C.ivory, C.night), 0, 0.521, 0.696, 2.351, 0.607);
  const traces = [-1, 1].map((side) =>
    cable(
      k,
      office,
      [
        V(side * 2.318, 0.084, 2.35),
        V(side * 3.067, 0.084, 2.35),
        V(side * 3.34, 0.084, 2.153),
        V(side * 3.34, 0.084, 1.49),
        V(side * 2.96, 0.08, 1.08),
      ],
      10.5,
      11.85,
    ),
  );
  const supports = [-1, 1].map((side) => k.drum(root, C.teal, side * 1.76, 0, 2.42, 0.159, 1));
  const waiting = [0, 1].map((i) => {
    const m = group(mq);
    k.box(m, C.silver, 0, 0, 0, 1.002, 0.568, 0.511, 0.103);
    k.box(m, i ? C.blue : C.teal, 0, 0, 0.217, 0.88, 0.373, 0.123);
    for (let j = -1; j < 2; j++) k.ball(m, C.white, j * 0.19, 0, 0.295, 0.045);
    k.fuse(m);
    return m;
  });
  const application = group(root);
  k.panel(application, C.night, 0, 0, 0, 4.35, 2.85, 0.235, 0.299);
  k.panel(application, C.silver, 0, 0, 0.134, 4.311, 2.806, 0.052, 0.267);
  const panels = [0, 1, 2, 3, 4].map((i) => k.decal(application, ticket(i), 0, 0.016, 0.184, 4.18, 2.588));
  k.box(application, C.night, 0, -1.336, 0.195, 0.757, 0.045, 0.019, 0.01);
  const event = group(root);
  k.box(event, C.green, 0, 0, 0, 1.554, 0.701, 0.473, 0.108);
  k.decal(event, eventTag(), 0, 0, 0.246, 1.445, 0.551);
  const wave = k.hoop(root, k.paint(C.mint, true), 0, 0, 0, 1, 0.03);
  return (t: number) => {
    const { office: open, submitted, approved, delivered } = journey(t);
    const up = ease(t, 3.07, 4.348);
    const lift = ease(t, 16.58, 17.67) - ease(t, 19.85, 20.91);
    mq.visible = up > 0;
    mq.position.set(mix(2.382, 0, open), 1.09 * lift, mix(1.66, 2.358, open) + 0.29 * lift);
    const size = (0.647 + 0.353 * open + 0.39 * lift) * up;
    mq.scale.setScalar(size);
    for (const post of supports) {
      post.visible = lift > 0;
      post.position.y = lift * 0.57;
      post.scale.y = lift * 1.136;
    }
    const q = queuePosition(t);
    waiting.forEach((obj, i) => {
      const shift = Math.min(1, i ? ease(t, 18.58, 19.02) : ease(t, 17.8, 18.26));
      obj.position.set(-1.423 + 1.25 * i - q * 1.22, 1.197, 0);
      obj.scale.setScalar(1 - shift);
      obj.visible = shift < 1;
    });
    office.visible = open > 0;
    for (const piece of decor) piece.scale.setScalar(open);
    if (office.visible) {
      submit(staff(t), submitted);
      approve(manager(t), approved);
      traces.forEach((move) => move(t));
    }
    const handoff = ease(t, 12.55, 14.365);
    const fold = ease(t, 16.39, 17.1);
    const arrive = ease(t, ARRIVE, 21.61);
    const shown = ease(t, 10.83, 11.75) * (1 - fold) + arrive;
    application.visible = shown > 0.001;
    const x = delivered ? mix(-2.98, -0.705, arrive) : mix(-1.05, 1.05, handoff);
    const y = delivered ? mix(2.015, 2.883, arrive) : 2.972 + 0.146 * Math.sin(handoff * Math.PI);
    application.position.set(x, y - 0.31 * (1 - shown), 0.982 + 0.36 * Math.sin(Math.PI * handoff));
    application.scale.setScalar(shown * (0.858 + 0.264 * arrive));
    application.rotation.set(-0.173, mix(0.184, -0.168, handoff) + 0.358 * arrive, 0.036 * Math.sin(4 * Math.PI * handoff));
    const state = delivered ? 3 : approved ? 2 : submitted ? (t < 14 ? 4 : 1) : 0;
    panels.forEach((p, i) => {
      p.m.visible = i === state;
    });
    const enter = ease(t, 16.69, 17.48),
      exit = ease(t, 19.81, 20.8);
    event.visible = fold > 0.14 && t < 21.1;
    event.position.set(
      mix(mix(1.05, (1.383 - q * 0.929) * size, enter), -2.98, exit),
      mix(mix(3.04, 1.26 * size + mq.position.y, enter), 2.05, exit) +
        0.31 * Math.sin(Math.PI * enter) +
        1.12 * Math.sin(Math.PI * exit),
      mix(mix(0.963, mq.position.z, enter), 1.073, exit),
    );
    event.rotation.set(-0.098, 0.44 * (1 - enter) + 0.261 * exit, 0);
    event.scale.setScalar(ease(t, 16.54, 16.886) * (1 - ease(t, 20.823, 21.12)) * (1 + 0.39 * lift));
    const pulse = ease(t, APPROVE, APPROVE + 0.64) + ease(t, ARRIVE, ARRIVE + 0.719);
    wave.visible = pulse > 0 && pulse < 2 && pulse !== 1;
    wave.position.set(delivered ? -2.98 : 2.98, 1.729, 1);
    wave.rotation.x = -Math.PI / 2;
    wave.scale.setScalar(0.4 + 0.66 * (pulse % 1));
  };
}
