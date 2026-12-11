import { geoRegionDetails } from "../modules/region-model.js";
import { createSVGEl, monotonePath } from "./dashboard-panel.js";
import { clipLabel, formatDirBadgeMetric, resolveNodeGeoPoint, visualUnits } from "./dashboard-topo-shared.js";
import { PACIFIC_LAND_PATH, PACIFIC_MAP_BOUNDS, projectPacificGeo } from "./pacific-map-data.js";

// Flagship 3D Topology Globe shared by #dashboard and #topology.
// Ceramic-white dot-matrix 3D sphere + architectural twin-wall conduits +
// dual-layer optical laser sweep + regional cluster zoom unfolding.
const RAD = Math.PI / 180;
const NORTH = Object.freeze([0, 0, 1]);
const HORIZON = 16;
const ANCHOR = 0.56;
const SIN_MAX = 0.766;
const SIN_MIN = 0.06;
const GLOW = 26;
const VEIL = 56;
const STAGE_BOTTOM_INSET = 16;
const LIMB_FRAME_GAP = 2;
const DOT_PITCH = 4.35;
const LAND_STEP_RATIO = 1.04;
const LAND_LOG_STEP_RATIO = Math.log(LAND_STEP_RATIO);
const LAND_GRID_LIMIT = 12;
const LAND_TILE_SIZE = 96;
const LAND_DOT_WIDTHS = [1.26, 1.40, 1.54, 1.69, 1.84, 2.00];
const LAND_MIN_DEPTH = 0.03;
const ARC_STEPS = 52;
const FLOAT_X = 96;
const FLOAT_Y = 44;
const MASK_STEP = 0.25;
const MASK_COLS = 1440;
const MASK_ROWS = 560;
const MASK_LAT_MIN = -56;
const MASK_LAT_MAX = 84;
const MASK_SCALE = 2;
const PIP = 9;
const NAME_UNITS = 18;
const UNIT_PX = 6.5;
const FLAG_W = 14;
const FLAG_H = 10;
const FLAG_GAP = 4;
const FLEET_FLAG_W = 12;
const FLEET_FLAG_H = 8.5;
const FLEET_FLAG_GAP = 3.5;
const TRACE_SAMPLES = 40;
const SHADE_ID = "a-lm-shade";
const GLOW_ID = "a-lm-glow";
const VEIL_ID = "a-lm-veil";
const LAND_GRAD_ID = "a-lm-land-grad";
const STAGGER_SLOTS = 6;
const COMPARE_COLOR_SLOTS = 4;
const NO_VALUES = Object.freeze([]);

const clamp = (value, low, high) => Math.max(low, Math.min(high, value));
const fixed = (value) => Number(value.toFixed(1));
const isNumber = (value) => typeof value === "number" && Number.isFinite(value);
const dot3 = (a, b) => a[0] * b[0] + a[1] * b[1] + a[2] * b[2];
const cross3 = (a, b) => [a[1] * b[2] - a[2] * b[1], a[2] * b[0] - a[0] * b[2], a[0] * b[1] - a[1] * b[0]];
const mix3 = (a, ka, b, kb) => [a[0] * ka + b[0] * kb, a[1] * ka + b[1] * kb, a[2] * ka + b[2] * kb];

function unit3(vector) {
  const length = Math.hypot(vector[0], vector[1], vector[2]);
  return length < 1e-9 ? null : [vector[0] / length, vector[1] / length, vector[2] / length];
}

function geoVector(lat, lon) {
  const phi = lat * RAD, lam = lon * RAD;
  return [Math.cos(phi) * Math.cos(lam), Math.cos(phi) * Math.sin(lam), Math.sin(phi)];
}

const DEFAULT_LOOK = Object.freeze(geoVector(26, 108));

export function compareColorClass(slot = 0) {
  const norm = ((Number(slot) || 0) % COMPARE_COLOR_SLOTS + COMPARE_COLOR_SLOTS) % COMPARE_COLOR_SLOTS;
  return `is-cmp-${norm}`;
}

function shortNodeName(name) {
  const s = String(name || "").trim();
  const idx = s.indexOf("·");
  if (idx > 0) return s.slice(0, idx).trim();
  return s;
}

const LINE_SEVERITY = { broken: 4, degraded: 3, warn: 2, ok: 1, unavailable: 0, idle: 0 };

function dirState(dir) {
  if (!dir?.outcome) return "idle";
  if (dir.outcome === "inconclusive") return "unknown";
  if (dir.outcome === "unreachable") return "broken";
  const loss = dir.lossPercent ?? 0;
  if (loss >= 20) return "degraded";
  if (loss > 0 || dir.jitterHigh || dir.latencyHigh || (isNumber(dir.avgMS) && dir.avgMS >= 220)) return "warn";
  return "ok";
}

function resolveHopLineState({ group, hop, showFwd, showRev, isL1, pinnedSlot }) {
  const dirs = [showFwd && hop.forward, showRev && hop.reverse];
  const states = dirs.map(dirState);
  const reachable = dirs.map(dir => dir?.outcome === "reachable");
  let kind = "idle";
  const hasSample = states.some(state => state !== "idle");
  if (hop.ready === false && !(group?.running && hasSample)) kind = "unavailable";
  else if (states.includes("broken")) kind = reachable.some(Boolean) ? "degraded" : "broken";
  else if (states.includes("degraded")) kind = "degraded";
  else if (states.includes("warn") || states.includes("unknown")) kind = "warn";
  else if (reachable.some(Boolean)) kind = "ok";
  const paused = group?.autoEnabled === false && kind !== "unavailable" && kind !== "idle";
  const tone = kind === "ok"
    ? (isL1 ? (pinnedSlot != null ? compareColorClass(pinnedSlot) : "is-tone-accent") : "is-tone-quiet")
    : `is-tone-${kind === "broken" ? "bad" : kind}`;
  const mark = paused && kind !== "broken" ? (isL1 ? "paused" : "") : ["broken", "degraded", "warn"].includes(kind) ? kind : "";
  return { kind, tone, paused, mark, sev: paused ? 0.5 : LINE_SEVERITY[kind],
    animated: !paused && kind !== "unavailable" && kind !== "idle",
    forward: showFwd && reachable[0],
    reverse: showRev && reachable[1] };
}

// Keep the existing lane placement order separate from state/paint priority.
// Otherwise changing sample state would also shift the established arc paths.
function corridorGeometryRank(hop, metricDir) {
  const previouslyMarked = dir => {
    if (!dir?.available) return 0;
    if (dir.outcome === "unreachable" || dir.outcome === "inconclusive") return 3;
    return (dir.lossPercent ?? 0) > 0 || (isNumber(dir.avgMS) && dir.avgMS >= 220) ? 2 : 0;
  };
  const rank = Math.max(metricDir !== "reverse" ? previouslyMarked(hop.forward) : 0,
    hop.bidirectional && metricDir !== "forward" ? previouslyMarked(hop.reverse) : 0);
  const sampled = dir => dir?.outcome === "reachable" && isNumber(dir.avgMS);
  return rank || Number(Boolean(sampled(hop.forward) || (hop.bidirectional && sampled(hop.reverse))));
}

function titleElement(text) {
  const element = createSVGEl("title");
  element.textContent = text;
  return element;
}

export function linkMapSize(width, { minHeight = 220, maxHeight = 320, ratio = 0.36 } = {}) {
  const w = Math.round(clamp(Number(width) || 0, 280, 1600));
  return { width: w, height: Math.round(clamp(w * ratio, minHeight, maxHeight)) };
}

function resolveNodeGeo(item) {
  if (!item || item.kind === "ext") return { vector: null, flag: null };
  const geo = resolveNodeGeoPoint({ name: item.name, id: item.agentID, regionCode: item.region || item.region_code || item.regionCode, timeZone: item.timeZone, geo: item.geo }, 0);
  const rawRegion = String(item.region || item.regionCode || item.region_code || "").trim().toUpperCase();
  const flagCodeSrc = (rawRegion === "CN" && (geo?.country === "HK" || geo?.country === "MO"))
    ? geo.country
    : (rawRegion || geo?.country || "");
  const flag = geoRegionDetails(flagCodeSrc);
  return {
    vector: geo.matched ? geoVector(geo.lat, geo.lon) : null,
    flag: flag?.flagCode ? flag : null,
  };
}

function locateNodes(nodes) {
  return nodes.map(resolveNodeGeo);
}

// Computes the minimax spherical bounding center of unique vectors so dense
// regional clusters never pull distant trans-oceanic endpoints behind the limb.
function sphericalCenter(vectors) {
  if (!vectors.length) return DEFAULT_LOOK;
  const unique = [];
  for (const v of vectors) {
    if (!unique.some(u => dot3(u, v) > 0.999999)) unique.push(v);
  }
  if (unique.length === 1) return unique[0];
  let center = unit3(unique.reduce((sum, vec) => mix3(sum, 1, vec, 1), [0, 0, 0])) || unique[0];
  if (unique.length === 2) return center;
  for (let step = 0; step < 20; step++) {
    let worst = unique[0];
    let minDot = dot3(center, worst);
    for (let i = 1; i < unique.length; i++) {
      const d = dot3(center, unique[i]);
      if (d < minDot) { minDot = d; worst = unique[i]; }
    }
    const weight = 0.36 / (1 + step * 0.25);
    center = unit3(mix3(center, 1, worst, weight)) || center;
  }
  return center;
}

function makeView(camera, size) {
  const look = camera.look, radius = camera.radius;
  const east = unit3(cross3(NORTH, look)) || [1, 0, 0];
  const north = cross3(look, east);
  const anchorY = size.height * ANCHOR;
  const sin = clamp(1 - (anchorY - HORIZON) / radius, SIN_MIN, SIN_MAX);
  const cos = Math.sqrt(1 - sin * sin);
  // Keep globe horizon pinned at HORIZON on global views, and keep `look`
  // centered at `anchorY` during deep regional zoom into close city clusters.
  const cy = Math.min(HORIZON + radius, anchorY + radius * sin);
  return {
    width: size.width,
    height: size.height,
    radius,
    cx: size.width / 2,
    cy,
    right: east,
    up: mix3(north, cos, look, sin),
    front: mix3(look, cos, north, -sin),
  };
}

function project(view, point, lift = 1) {
  const reach = view.radius * lift;
  return { x: view.cx + reach * dot3(point, view.right), y: view.cy - reach * dot3(point, view.up), z: lift * dot3(point, view.front) };
}

export function projectGeo(camera, size, lat, lon) {
  return landing(makeView(camera, size), geoVector(lat, lon));
}

function fits(view, vectors, minZ = 0.14) {
  const side = clamp(view.width * 0.08, 26, 76);
  return vectors.every((vector) => {
    const p = project(view, vector);
    return p.z > minZ && p.x >= side && p.x <= view.width - side && p.y >= HORIZON + 20 && p.y <= view.height - 18;
  });
}

function cameraBounds(size) {
  const floor = Math.max(92, (size.height - HORIZON - 16) / 2);
  const ceiling = Math.max(size.width * 3.4, ((size.height * ANCHOR - HORIZON) / (1 - SIN_MAX)) * 3.2, 2400);
  return { floor, ceiling };
}

export function linkMapCamera(group, width, sizeOpts = undefined) {
  const size = linkMapSize(width, sizeOpts);
  const vectors = locateNodes(group.nodes).map(entry => entry.vector).filter(Boolean);
  const look = sphericalCenter(vectors);
  const { floor, ceiling } = cameraBounds(size);
  let maxSpread = 0;
  for (let i = 0; i < vectors.length; i++) {
    for (let j = i + 1; j < vectors.length; j++) {
      maxSpread = Math.max(maxSpread, Math.acos(clamp(dot3(vectors[i], vectors[j]), -1, 1)));
    }
  }
  const minZ = maxSpread > 2.0 ? 0.06 : 0.14;
  // Close regional routes (e.g. Frankfurt<->Amsterdam, HK<->Taipei) zoom in proportionally
  // so nearby stations open up to a clean ~200-280px span instead of huddling in the middle.
  const regionalTarget = maxSpread > 0 && maxSpread < 0.38
    ? Math.min(ceiling, Math.max(size.height * 2.6, Math.min(size.width * 0.44, 280) / Math.max(0.055, maxSpread)))
    : (size.height * ANCHOR - HORIZON) / (1 - SIN_MAX);
  let radius = Math.max(floor, regionalTarget);
  while (radius > floor && !fits(makeView({ look, radius }, size), vectors, minZ)) radius *= 0.94;
  return { look, radius: Math.max(radius, floor) };
}

export function clusterFocusCamera3D(spec, width, sizeOpts = undefined) {
  const raw = String(spec || "");
  if (!raw.startsWith("3d:")) return null;
  const parts = raw.slice(3).split(",").map(Number);
  if (parts.length < 4 || parts.some(v => !Number.isFinite(v))) return null;
  const look = unit3([parts[0], parts[1], parts[2]]);
  if (!look) return null;
  const spread = clamp(parts[3], 0.025, 0.45);
  const size = linkMapSize(width, sizeOpts);
  const { floor, ceiling } = cameraBounds(size);
  const targetSpan = clamp(Math.min(size.width * 0.36, size.height * 0.56), 150, 260);
  const radius = clamp(targetSpan / Math.max(0.055, spread), floor * 1.65, ceiling);
  return { look, radius };
}

export function fleetLinkCamera(groups, width, sizeOpts = undefined) {
  const size = linkMapSize(width, sizeOpts);
  const byID = new Map();
  for (const group of groups || NO_VALUES) {
    for (const item of group.nodes || NO_VALUES) {
      if (item.kind === "ext" || byID.has(item.agentID)) continue;
      const { vector } = resolveNodeGeo(item);
      if (vector) byID.set(item.agentID, vector);
    }
  }
  const vectors = [...byID.values()];
  const fullRadius = Math.min((size.height - HORIZON - LIMB_FRAME_GAP) / 2, size.width / 2 - 14);
  const floor = Math.min(cameraBounds(size).floor, fullRadius);
  if (!vectors.length) return { look: DEFAULT_LOOK, radius: fullRadius };
  let look = vectors.length <= 8
    ? sphericalCenter(vectors)
    : (unit3(vectors.reduce((sum, vec) => mix3(sum, 1, vec, 1), [0, 0, 0])) || DEFAULT_LOOK);
  const clampedZ = clamp(look[2], -0.45, 0.72);
  const horiz = Math.hypot(look[0], look[1]);
  if (horiz > 1e-6) {
    const scale = Math.sqrt(Math.max(0, 1 - clampedZ * clampedZ)) / horiz;
    look = [look[0] * scale, look[1] * scale, clampedZ];
  }
  // Start with the whole sphere in frame, then fit the visible endpoints.
  let radius = fullRadius;
  const fitsFleet = (view) => {
    const side = clamp(view.width * 0.06, 20, 52);
    let inside = 0;
    for (const vec of vectors) {
      const p = project(view, vec);
      if (p.z > 0.08 && p.x >= side && p.x <= view.width - side && p.y >= HORIZON + 18 && p.y <= view.height - 20) inside++;
    }
    return inside >= Math.ceil(vectors.length * (vectors.length <= 6 ? 1 : 0.85));
  };
  while (radius > floor && !fitsFleet(makeView({ look, radius }, size))) radius *= 0.93;
  return { look, radius: Math.max(radius, floor) };
}

export function rotateLinkCamera(camera, dx, dy) {
  if (!camera) return { look: DEFAULT_LOOK, radius: 180 };
  const sensitivity = 1.2 / Math.max(120, camera.radius);
  const dLon = -dx * sensitivity;
  const dLat = dy * sensitivity * 0.88;
  const cos = Math.cos(dLon), sin = Math.sin(dLon);
  const spun = [
    camera.look[0] * cos - camera.look[1] * sin,
    camera.look[0] * sin + camera.look[1] * cos,
    camera.look[2],
  ];
  const lat = clamp(Math.asin(clamp(spun[2], -1, 1)) + dLat, -58 * RAD, 66 * RAD);
  const lon = Math.atan2(spun[1], spun[0]);
  return {
    look: [Math.cos(lat) * Math.cos(lon), Math.cos(lat) * Math.sin(lon), Math.sin(lat)],
    radius: camera.radius,
  };
}

export function zoomLinkCamera(camera, factor, size) {
  if (!camera) return { look: DEFAULT_LOOK, radius: 180 };
  const { floor, ceiling } = cameraBounds(size || { width: 800, height: 320 });
  return { look: camera.look, radius: clamp(camera.radius * factor, floor, ceiling) };
}

export function sameLinkCamera(a, b) {
  return Boolean(a && b) && Math.abs(a.radius - b.radius) < 0.5 && dot3(a.look, b.look) > 0.999999;
}

export function blendLinkCamera(from, to, t) {
  const look = unit3(mix3(from.look, 1 - t, to.look, t)) || to.look;
  const turn = Math.acos(clamp(dot3(from.look, to.look), -1, 1));
  const pull = 1 - 0.26 * Math.sin(Math.PI * t) * clamp(turn / 1.2, 0, 1);
  return { look, radius: from.radius * Math.pow(to.radius / from.radius, t) * pull };
}

export function openingLinkCamera(camera) {
  const cos = Math.cos(-0.6), sin = Math.sin(-0.6);
  const look = [camera.look[0] * cos - camera.look[1] * sin, camera.look[0] * sin + camera.look[1] * cos, camera.look[2]];
  return { look, radius: camera.radius * 0.68 };
}

function maskRow(mask, pixels, stride, row) {
  const lat = MASK_LAT_MIN + (row + 0.5) * MASK_STEP;
  const mid = projectPacificGeo(lat, PACIFIC_MAP_BOUNDS.lon0);
  const perDegree = (projectPacificGeo(lat, PACIFIC_MAP_BOUNDS.lon0 + 90).x - mid.x) / 90;
  const line = Math.round(mid.y * MASK_SCALE) * stride;
  for (let col = 0; col < MASK_COLS; col++) {
    const delta = ((col + 0.5) * MASK_STEP - PACIFIC_MAP_BOUNDS.lon0 + 540) % 360 - 180;
    const px = Math.round((mid.x + delta * perDegree) * MASK_SCALE);
    if (pixels[(line + px) * 4 + 3] > 127) mask[row * MASK_COLS + col] = 1;
  }
}

function buildLandMask() {
  const mask = new Uint8Array(MASK_COLS * MASK_ROWS);
  if (typeof document === "undefined" || typeof Path2D === "undefined") return mask;
  const canvas = document.createElement("canvas");
  canvas.width = PACIFIC_MAP_BOUNDS.width * MASK_SCALE;
  canvas.height = PACIFIC_MAP_BOUNDS.height * MASK_SCALE;
  const pen = canvas.getContext("2d", { willReadFrequently: true });
  if (!pen) return mask;
  pen.scale(MASK_SCALE, MASK_SCALE);
  pen.fill(new Path2D(PACIFIC_LAND_PATH));
  const pixels = pen.getImageData(0, 0, canvas.width, canvas.height).data;
  for (let row = 0; row < MASK_ROWS; row++) maskRow(mask, pixels, canvas.width, row);
  return mask;
}

let landMask = null;
let dotCache = { key: "", tiles: [] };

const landGrids = new Map();

function landVectors(radius) {
  const requestedStep = clamp(DOT_PITCH / radius / RAD, 0.3, 6);
  const bucket = Math.round(Math.log(requestedStep) / LAND_LOG_STEP_RATIO);
  const cached = landGrids.get(bucket);
  if (cached) {
    landGrids.delete(bucket);
    landGrids.set(bucket, cached);
    return cached;
  }

  landMask ||= buildLandMask();
  const step = clamp(LAND_STEP_RATIO ** bucket, 0.3, 6);
  const vectors = [];
  let row = 0;
  for (let lat = MASK_LAT_MIN + step / 2; lat < MASK_LAT_MAX; lat += step, row++) {
    const cosPhi = Math.cos(lat * RAD), sinPhi = Math.sin(lat * RAD);
    const count = Math.max(1, Math.round(360 * cosPhi / step));
    const turn = 2 * Math.PI / count;
    const start = (row % 2) * turn / 2;
    const base = Math.min(MASK_ROWS - 1, Math.floor((lat - MASK_LAT_MIN) / MASK_STEP)) * MASK_COLS;
    for (let index = 0; index < count; index++) {
      const angle = start + index * turn;
      const col = Math.floor((index + (row % 2) / 2) * MASK_COLS / count);
      if (landMask[base + col]) vectors.push(cosPhi * Math.cos(angle), cosPhi * Math.sin(angle), sinPhi);
    }
  }

  const grid = new Float32Array(vectors);
  landGrids.set(bucket, grid);
  if (landGrids.size > LAND_GRID_LIMIT) landGrids.delete(landGrids.keys().next().value);
  return grid;
}

function landDots(view) {
  const { right, up, front, radius, cx, cy, width, height } = view;
  const key = [width, height, cx, cy, radius, ...front, ...right].join(" ");
  if (dotCache.key === key) return dotCache;
  const points = landVectors(radius);
  // Small path bounds let the SVG rasterizer process local clusters of dots.
  const columns = 1 + Math.floor((width + 4) / LAND_TILE_SIZE);
  const rows = 1 + Math.floor((height + 4) / LAND_TILE_SIZE);
  const tiles = LAND_DOT_WIDTHS.map(() => Array(columns * rows).fill(""));
  for (let i = 0; i < points.length; i += 3) {
    const ux = points[i], uy = points[i + 1], uz = points[i + 2];
    const z = ux * front[0] + uy * front[1] + uz * front[2];
    if (z < LAND_MIN_DEPTH) continue;
    const x = cx + radius * (ux * right[0] + uy * right[1] + uz * right[2]);
    const y = cy - radius * (ux * up[0] + uy * up[1] + uz * up[2]);
    if (x < -2 || x > width + 2 || y < -2 || y > height + 2) continue;
    const mark = `M${Math.round(x * 10) / 10} ${Math.round(y * 10) / 10}h.01`;
    const tile = Math.floor((y + 2) / LAND_TILE_SIZE) * columns + Math.floor((x + 2) / LAND_TILE_SIZE);
    const depth = Math.min(tiles.length - 1, Math.floor((z - LAND_MIN_DEPTH) / (1 - LAND_MIN_DEPTH) * tiles.length));
    tiles[depth][tile] += mark;
  }
  dotCache = { key, tiles };
  return dotCache;
}

function polyline(view, vectors) {
  let d = "", pen = false;
  for (const vector of vectors) {
    const p = project(view, vector);
    const seen = p.z > 0 && p.x > -40 && p.x < view.width + 40 && p.y > -40 && p.y < view.height + 40;
    if (seen) d += `${pen ? "L" : "M"}${fixed(p.x)} ${fixed(p.y)}`;
    pen = seen;
  }
  return d;
}

const gridMeridians = Array.from({ length: 12 }, (_, line) =>
  Array.from({ length: 57 }, (_, point) => geoVector(-84 + point / 56 * 168, line * 30)));
const gridParallels = Array.from({ length: 5 }, (_, line) =>
  Array.from({ length: 121 }, (_, point) => geoVector(-60 + line * 30, point / 120 * 360)));

function graticule(view) {
  let major = "", minor = "";
  for (const [index, vectors] of gridMeridians.entries()) {
    const seg = polyline(view, vectors);
    if (index === 0 || index === 6) major += seg;
    else minor += seg;
  }
  for (const [index, vectors] of gridParallels.entries()) {
    const seg = polyline(view, vectors);
    if (index === 2) major += seg;
    else minor += seg;
  }
  return { major, minor };
}

function stop(offset, name) {
  return createSVGEl("stop", { offset, class: name });
}

function buildGlowFilter(filterId, size, stdDev = 1.6) {
  const filter = createSVGEl("filter", {
    id: filterId,
    filterUnits: "userSpaceOnUse",
    x: -40,
    y: -40,
    width: size.width + 80,
    height: size.height + 80,
  });
  const blur = createSVGEl("feGaussianBlur", { stdDeviation: String(stdDev), result: "blur" });
  const merge = createSVGEl("feMerge");
  merge.append(createSVGEl("feMergeNode", { in: "blur" }), createSVGEl("feMergeNode", { in: "SourceGraphic" }));
  filter.append(blur, merge);
  return filter;
}

// Studio-lit ceramic-white 3D dot-matrix sphere with optical sweep glow filter.
function backdrop(view, idPrefix = "") {
  const pfx = idPrefix || "lm";
  const shadeId = `${pfx}-${SHADE_ID}`;
  const glowId = `${pfx}-${GLOW_ID}`;
  const veilId = `${pfx}-${VEIL_ID}`;
  const landGradId = `${pfx}-${LAND_GRAD_ID}`;
  const arcGlowId = `${pfx}-arcglow`;
  const cx = fixed(view.cx), cy = fixed(view.cy), radius = fixed(view.radius);
  const glowRadius = fixed(view.radius + GLOW);
  const needsBottomVeil = view.cy + view.radius > view.height - LIMB_FRAME_GAP;
  const stageHeight = view.height + STAGE_BOTTOM_INSET;
  const top = needsBottomVeil ? 0 : Math.min(0, Math.floor(cy - glowRadius));
  const bottom = needsBottomVeil ? stageHeight : Math.max(stageHeight, Math.ceil(cy + glowRadius));
  const viewBox = `0 ${top} ${view.width} ${bottom - top}`;

  const shade = createSVGEl("radialGradient", { id: shadeId, cx: "0.38", cy: "0.22", r: "0.76" });
  shade.append(stop(0, "a-lm-stop-paper"), stop(0.66, "a-lm-stop-mid"), stop(1, "a-lm-stop-rim"));
  const glow = createSVGEl("radialGradient", { id: glowId });
  glow.append(stop(Number((view.radius / (view.radius + GLOW)).toFixed(4)), "a-lm-stop-glow"), stop(1, "a-lm-stop-clear"));
  const landGradient = createSVGEl("radialGradient", { id: landGradId, gradientUnits: "userSpaceOnUse", cx, cy, r: radius });
  landGradient.append(stop(0, "a-lm-land-center"), stop(0.48, "a-lm-land-inner"), stop(0.72, "a-lm-land-middle"),
    stop(0.88, "a-lm-land-outer"), stop(1, "a-lm-land-edge"));

  const defs = createSVGEl("defs", { "data-refresh-key": `lm-defs-${pfx}` });
  defs.append(shade, glow, landGradient, buildGlowFilter(arcGlowId, view, 1.6));

  const grat = graticule(view);
  const dots = landDots(view);
  const globe = createSVGEl("g", { "aria-hidden": "true", "pointer-events": "none", "data-refresh-key": "lm-globe" });
  globe.append(
    createSVGEl("circle", { cx, cy, r: glowRadius, fill: `url(#${glowId})` }),
    createSVGEl("circle", { cx, cy, r: radius, fill: `url(#${shadeId})` }),
    createSVGEl("path", { d: grat.minor, class: "a-lm-grid" }),
    createSVGEl("path", { d: grat.major, class: "a-lm-grid is-major" }),
    ...dots.tiles.flatMap((paths, depth) => paths.flatMap((d, tile) => d ? [createSVGEl("path", {
      d, class: "a-lm-land", stroke: `url(#${landGradId})`, "stroke-width": LAND_DOT_WIDTHS[depth],
      "data-refresh-key": `land-${depth}-${tile}`,
    })] : [])),
    createSVGEl("circle", { cx, cy, r: radius, class: "a-lm-limb" }),
  );
  if (needsBottomVeil) {
    const veil = createSVGEl("linearGradient", { id: veilId, x1: 0, y1: 0, x2: 0, y2: 1 });
    veil.append(stop(0, "a-lm-stop-veil"), stop(0.45, "a-lm-stop-veil-mid"),
      stop(0.82, "a-lm-stop-veil-near"), stop(1, "a-lm-stop-veil-end"));
    defs.append(veil);
    globe.append(
      createSVGEl("rect", { x: 0, y: view.height - VEIL - 1, width: view.width, height: VEIL, fill: `url(#${veilId})` }),
      createSVGEl("rect", { x: 0, y: view.height - 1, width: view.width, height: STAGE_BOTTOM_INSET + 4, class: "a-lm-veil-floor" }),
    );
  }
  return { defs, globe, arcGlowId, viewBox };
}

function landing(view, vector) {
  const p = project(view, vector);
  return { ...p, on: p.z >= 0.01 };
}

function beside(anchor, item, view, way) {
  if (item.kind === "ext") return { x: anchor.x < view.width / 2 ? view.width - FLOAT_X : FLOAT_X, y: FLOAT_Y, on: false };
  const step = clamp(view.width * 0.24, 84, 220);
  const next = anchor.x + way * step;
  const side = next > view.width - 64 || next < 64 ? -way : way;
  return { x: anchor.x + side * step, y: anchor.y, on: false };
}

function place(view, vectors, nodes) {
  const { width, height } = view;
  const spots = vectors.map(vector => vector ? landing(view, vector) : null);
  const first = spots.findIndex(Boolean);
  if (first < 0) return spots.map((_, index) => ({ x: width * (index + 1) / (spots.length + 1), y: height * ANCHOR, on: false }));
  for (let index = first - 1; index >= 0; index--) spots[index] = beside(spots[index + 1], nodes[index], view, -1);
  for (let index = first + 1; index < spots.length; index++) {
    if (!spots[index]) spots[index] = beside(spots[index - 1], nodes[index], view, 1);
  }
  return spots;
}

function arcPoints(view, a, b, lift, sway = 0) {
  const omega = Math.acos(clamp(dot3(a, b), -1, 1));
  const sinOmega = Math.sin(omega);
  const side = Math.abs(sway) > 1e-5 ? unit3(cross3(a, b)) : null;
  const points = new Array(ARC_STEPS + 1);
  for (let index = 0; index <= ARC_STEPS; index++) {
    const t = index / ARC_STEPS;
    let point = sinOmega < 1e-6
      ? a
      : mix3(a, Math.sin((1 - t) * omega) / sinOmega, b, Math.sin(t * omega) / sinOmega);
    if (side) {
      const bent = unit3(mix3(point, 1, side, sway * Math.sin(Math.PI * t)));
      if (bent) point = bent;
    }
    const env = lift > 0 ? Math.pow(Math.sin(Math.PI * t), 0.86) : 0;
    points[index] = project(view, point, 1 + lift * env);
  }
  return points;
}

function isPointVisible(view, p, { strictLimb = false } = {}) {
  const dist = Math.hypot(p.x - view.cx, p.y - view.cy);
  if (strictLimb) {
    return p.z >= 0.01 && dist <= view.radius - 0.5;
  }
  if (p.z >= 0.01) return true;
  return dist >= view.radius && dist <= view.radius * 1.18 && p.z > -0.32;
}

function clampToLimb(view, a, b) {
  const r = view.radius - 0.5;
  const da = Math.hypot(a.x - view.cx, a.y - view.cy);
  const db = Math.hypot(b.x - view.cx, b.y - view.cy);
  if (Math.abs(db - da) > 1e-4 && ((da <= r && db > r) || (da > r && db <= r))) {
    const t = clamp((r - da) / (db - da), 0, 1);
    return { x: a.x + (b.x - a.x) * t, y: a.y + (b.y - a.y) * t, z: a.z + (b.z - a.z) * t };
  }
  const dx = b.x - view.cx, dy = b.y - view.cy;
  const len = Math.max(1, Math.hypot(dx, dy));
  return { x: view.cx + (dx / len) * r, y: view.cy + (dy / len) * r, z: 0.01 };
}

function buildVisiblePath(view, points, { strictLimb = false } = {}) {
  let d = "", pen = false;
  const visible = [];
  const limbExits = [];
  const inFrame = (p) => p.x >= 4 && p.x <= view.width - 4 && p.y >= 6 && p.y <= view.height - 6;
  for (let i = 0; i < points.length; i++) {
    const p = points[i];
    const seen = isPointVisible(view, p, { strictLimb }) && inFrame(p);
    if (seen) {
      if (!pen && i > 0 && strictLimb) {
        const edge = clampToLimb(view, points[i - 1], p);
        if (inFrame(edge)) {
          d += `M${fixed(edge.x)} ${fixed(edge.y)}`;
          visible.push(edge);
          limbExits.push(edge);
          pen = true;
        }
      }
      d += `${pen ? "L" : "M"}${fixed(p.x)} ${fixed(p.y)}`;
      visible.push(p);
    } else if (pen && i > 0) {
      if (strictLimb) {
        const edge = clampToLimb(view, points[i - 1], p);
        if (inFrame(edge)) {
          d += `L${fixed(edge.x)} ${fixed(edge.y)}`;
          visible.push(edge);
          limbExits.push(edge);
        }
      } else {
        limbExits.push(points[i - 1]);
      }
    }
    pen = seen;
  }
  return { d, visible, limbExits };
}

function boundsOf(points) {
  if (!points.length) return { x: 0, y: 0, width: 1, height: 1 };
  const xs = points.map(p => p.x), ys = points.map(p => p.y);
  const left = Math.min(...xs) - 10, top = Math.min(...ys) - 10;
  return { x: fixed(left), y: fixed(top), width: fixed(Math.max(...xs) + 10 - left), height: fixed(Math.max(...ys) + 10 - top) };
}

function joinPointPaths(segments, reverse = false) {
  const ordered = reverse ? [...segments].reverse() : segments;
  let d = "";
  let prev = null;
  for (const seg of ordered) {
    if (!seg?.length) continue;
    const pts = reverse ? [...seg].reverse() : seg;
    for (let i = 0; i < pts.length; i++) {
      const p = pts[i];
      if (!prev) {
        d += `M${fixed(p.x)} ${fixed(p.y)}`;
      } else {
        const gap = Math.hypot(p.x - prev.x, p.y - prev.y);
        if (gap < 0.2) continue;
        d += `${gap > 14 ? "M" : "L"}${fixed(p.x)} ${fixed(p.y)}`;
      }
      prev = p;
    }
  }
  return d;
}

// Single bounded great-circle arch with proportional short-hop rise and true 3D lateral sway.
function archShape(view, a, b, from, to, { altitudeScale = 1, strictLimb = false, sway = 0 } = {}) {
  const mid = unit3(mix3(a, 1, b, 1));
  if (!mid) return null;
  const omega = Math.acos(clamp(dot3(a, b), -1, 1));
  const ground = project(view, mid);
  const dx = to.x - from.x, dy = to.y - from.y;
  const span = Math.hypot(dx, dy);
  if (!span) return null;
  const fade = clamp((span - 16) / 24, 0, 1);
  const blend = fade * fade * (3 - 2 * fade);
  const rise = Math.min(span * 0.23 * altitudeScale, 70, Math.max(12, ground.y - 18));
  const upness = Math.sqrt(Math.max(0, 1 - dot3(mid, view.front) ** 2));
  const rawMaxLift = omega > 1.7 ? 0.24 : omega > 1.2 ? 0.34 : 0.46;
  const maxLift = Math.min(strictLimb ? 0.14 : rawMaxLift, rawMaxLift, omega * 0.42);
  let lift = Math.min(rise / (view.radius * Math.max(upness, 0.36)), maxLift) * blend;
  const bothVisible = from.on && to.on;
  const bow = clamp(span * 0.14, 1.5, 4.5);
  const flip = dx < 0 || (dx === 0 && dy > 0) ? -1 : 1;
  const samples = (height, transition) => arcPoints(view, a, b, height, sway).map((p, i) => {
    const t = i / ARC_STEPS, u = 1 - t;
    if (i === 0) return { ...p, x: from.x, y: from.y };
    if (i === ARC_STEPS) return { ...p, x: to.x, y: to.y };
    if (!bothVisible || transition === 1) return p;
    const bend = 4 * t * u * bow * flip / span;
    const planarX = from.x + t * dx + bend * dy;
    const planarY = from.y + t * dy - bend * dx;
    return { ...p, x: planarX + (p.x - planarX) * transition, y: planarY + (p.y - planarY) * transition };
  });
  let outer = samples(lift, blend);
  for (let attempt = 0; attempt < 4; attempt++) {
    const minY = Math.min(...outer.filter(p => p.z > -0.25).map(p => p.y));
    if (!Number.isFinite(minY) || minY >= 12) break;
    lift *= 0.72;
    outer = samples(lift, blend);
  }
  if (bothVisible && span < 90 && outer.some((p, i) => i > 0 &&
    (p.x - outer[i - 1].x) * dx + (p.y - outer[i - 1].y) * dy < -1e-6)) {
    outer = samples(0, 0);
  }

  const built = buildVisiblePath(view, outer, { strictLimb });
  if (built.visible.length < 2) return null;
  const revBuilt = buildVisiblePath(view, [...outer].reverse(), { strictLimb });
  const trkBuilt = buildVisiblePath(view, samples(0, 1), { strictLimb: true });
  const midIdx = Math.floor(built.visible.length / 2);
  const apex = built.visible[midIdx];
  return {
    span,
    path: built.d,
    forwardWake: revBuilt.d,
    reverseWake: built.d,
    visible: built.visible,
    track: trkBuilt.d,
    hit: built.d,
    apex,
    limbExits: built.limbExits,
    box: boundsOf(built.visible),
  };
}

// Graceful curve when an endpoint is an external public IP / off-globe target.
function lensShape(from, to) {
  const dx = to.x - from.x, dy = to.y - from.y;
  const length = Math.max(1, Math.hypot(dx, dy));
  const bow = clamp(length * 0.14, 10, 30);
  const flip = dx < 0 || (dx === 0 && dy > 0) ? -1 : 1;
  const nx = flip * dy / length * bow, ny = -flip * dx / length * bow;
  const mx = (from.x + to.x) / 2, my = (from.y + to.y) / 2;
  const ctrlX = mx + 2 * nx, ctrlY = my + 2 * ny;
  const start = `${fixed(from.x)} ${fixed(from.y)}`, end = `${fixed(to.x)} ${fixed(to.y)}`;
  const ctrl = `${fixed(ctrlX)} ${fixed(ctrlY)}`;
  const path = `M${start}Q${ctrl} ${end}`;
  const apex = { x: mx + nx, y: my + ny };
  const visible = [];
  for (let i = 0; i <= 18; i++) {
    const t = i / 18, mt = 1 - t;
    visible.push({
      x: mt * mt * from.x + 2 * mt * t * ctrlX + t * t * to.x,
      y: mt * mt * from.y + 2 * mt * t * ctrlY + t * t * to.y,
    });
  }
  return {
    span: length,
    path,
    forwardWake: `M${end}Q${ctrl} ${start}`,
    reverseWake: path,
    visible,
    track: "",
    hit: path,
    apex,
    limbExits: NO_VALUES,
    box: boundsOf([from, to, apex]),
  };
}

function railMark(apex, kind, { compact = false, paused = false } = {}) {
  if (!apex || !kind) return NO_VALUES;
  const { x, y } = apex;
  const r = compact ? 5.4 : 6.8;
  const d = compact ? 2.15 : 2.75;
  const circle = (radius, className) => createSVGEl("circle", { cx: x, cy: y, r: radius, class: className });
  const at = (dx, dy) => `${fixed(x + dx)} ${fixed(y + dy)}`;
  const glyph = {
    broken: `M${at(-d, -d)}L${at(d, d)}M${at(d, -d)}L${at(-d, d)}`,
    degraded: `M${at(0, -d)}L${at(0, d - 1.6)}`,
    warn: `M${at(0, -d)}L${at(d, d * .75)}L${at(-d, d * .75)}Z`,
    paused: `M${at(-1.35, -d)}L${at(-1.35, d)}M${at(1.35, -d)}L${at(1.35, d)}`,
  };
  const mark = createSVGEl("g", { class: `a-lm-status-mark ${kind}${paused ? " is-paused" : ""}`, "aria-hidden": "true" });
  mark.append(circle(r + 1.15, "a-lm-bed"), circle(r, `a-lm-mark-ring ${kind}`),
    createSVGEl("path", { d: glyph[kind], class: `a-lm-mark ${kind}` }));
  if (kind === "degraded") mark.append(createSVGEl("circle", { cx: x, cy: y + d, r: .8, class: "a-lm-mark-dot" }));
  return [mark];
}

function hopPillElement(apex, text, view, colorClass, hasMark, { alwaysVisible = false, avoidBoxes = null, recordBox = false } = {}) {
  if (!apex || !text) return null;
  const w = Math.max(46, Math.round(visualUnits(text) * 5.8 + 14));
  const h = 19;
  const maxX = Math.max(6, view.width - w - 6);
  const maxY = Math.max(6, view.height - h - 6);
  const centerX = clamp(apex.x - w / 2, 6, maxX);
  const aboveY = hasMark ? apex.y - h - 10 : apex.y - h - 6;
  const belowY = hasMark ? apex.y + 12 : apex.y + 8;

  const candidates = [
    { x: centerX, y: aboveY },
    { x: centerX, y: belowY },
    { x: centerX, y: aboveY - 18 },
    { x: centerX, y: belowY + 18 },
    { x: apex.x + 12, y: apex.y - h / 2 },
    { x: apex.x - w - 12, y: apex.y - h / 2 },
    { x: apex.x + 12, y: belowY },
    { x: apex.x - w - 12, y: belowY },
  ];

  let best = null;
  for (let idx = 0; idx < candidates.length; idx++) {
    const raw = candidates[idx];
    const px = clamp(raw.x, 6, maxX);
    const py = clamp(raw.y, 6, maxY);
    const box = { x1: px - 2, y1: py - 2, x2: px + w + 2, y2: py + h + 2 };
    let score = idx * 6;
    if (Math.abs(px - raw.x) > 4 || Math.abs(py - raw.y) > 4) score += 160;
    if (avoidBoxes?.length) {
      for (const other of avoidBoxes) score += overlapArea(box, other) * 30;
    }
    if (!best || score < best.score) best = { px, py, box, score };
    if (score === idx * 6) break;
  }
  if (!best) return null;
  if (recordBox && avoidBoxes) avoidBoxes.push(best.box);
  const cls = `a-lm-hop-pill ${colorClass}${alwaysVisible ? " is-shown" : ""}`.replace(/\s+/g, " ").trim();
  const g = createSVGEl("g", { class: cls, "aria-hidden": "true" });
  g.append(
    createSVGEl("rect", { x: fixed(best.px), y: fixed(best.py), width: w, height: h, rx: 9.5, class: "a-lm-hop-pill-bg" }),
    createSVGEl("text", { x: fixed(best.px + w / 2), y: fixed(best.py + 13), "text-anchor": "middle", class: "a-lm-hop-pill-text" }, text),
  );
  return g;
}

function motionPace(dir) {
  if (dir?.avgMS == null || dir.avgMS <= 60) return "is-quick";
  if (dir.avgMS <= 160) return "is-steady";
  return "is-slow";
}

function renderConduitLayers({ shape, state, tier = "is-l1", isChainHop = false }) {
  const isL1 = tier === "is-l1";
  const singleWall = ["broken", "idle", "unavailable"].includes(state.kind);
  const classes = `${tier} ${state.tone}${state.kind === "broken" ? " is-broken" : ""}${isChainHop ? " is-chain-hop" : ""}${state.paused ? " is-paused" : ""}`;
  const path = (d, className) => createSVGEl("path", { d, class: className });
  const layers = [];
  if (!singleWall) {
    if (isL1 && shape.track) layers.push(path(shape.track, `a-lm-track ${classes}`));
    layers.push(path(shape.path, `${isL1 ? "a-lm-halo" : "a-lm-conduit-halo"} ${classes}`));
  }
  layers.push(path(shape.path, `${isL1 ? "a-lm-rail" : "a-lm-fleet-rail"} is-conduit-outer ${classes}`));
  if (!singleWall) layers.push(path(shape.path, `a-lm-line-cut ${classes}`));
  return layers;
}

function renderLaserSweepLayers({ shape, hop, state, isL1 = true, staggerSlot = 0, arcGlowId = "" }) {
  if (!state.animated) return NO_VALUES;
  const out = [];
  const glowAttr = arcGlowId ? { filter: `url(#${arcGlowId})` } : {};
  const mode = isL1 ? "is-l1" : "is-ambient";
  if (state.kind === "broken") {
    return [createSVGEl("path", { d: shape.path, class: `a-lm-wave-fault ${mode}`, ...glowAttr })];
  }
  const emit = (wake, dir, reverse) => {
    if (!wake) return;
    const slot = (staggerSlot + (reverse ? 3 : 0)) % STAGGER_SLOTS;
    const classes = `${motionPace(dir)} ${mode} is-stagger-${slot} ${state.tone}${reverse ? " is-rev" : ""}`;
    out.push(
      createSVGEl("path", { d: wake, pathLength: 100, class: `a-lm-wave-glow ${classes}`, ...glowAttr }),
      createSVGEl("path", { d: wake, pathLength: 100, class: `a-lm-wave-band ${classes}` }),
    );
  };
  if (state.forward) emit(shape.forwardWake, hop.forward, false);
  if (state.reverse && (isL1 || !state.forward)) emit(shape.reverseWake, hop.reverse, true);
  return out;
}

function focusState(focusKey) {
  const nodeIndex = focusKey.startsWith("node:") ? Number(focusKey.slice(5)) : -1;
  const hopIndex = focusKey.startsWith("hop:") ? Number(focusKey.slice(4)) : -1;
  return {
    key: focusKey,
    dimHop: (index) => (hopIndex >= 0 && index !== hopIndex) || (nodeIndex >= 0 && index !== nodeIndex && index !== nodeIndex - 1),
    dimNode: (index) => hopIndex >= 0 && index !== hopIndex && index !== hopIndex + 1,
  };
}

// Continuous multi-hop fiber-optic relay comet gliding unbroken across consecutive reachable hops.
function renderChainRelayWaves(scene, hopRecords) {
  const { metricDir = "both", arcGlowId = "" } = scene;
  const glowAttr = arcGlowId ? { filter: `url(#${arcGlowId})` } : {};
  const layer = createSVGEl("g", { class: "a-lm-chain-waves", "aria-hidden": "true", "data-refresh-key": "lm-chain-waves" });

  const emitDirRuns = (isRev) => {
    const runs = [];
    let cur = [];
    for (const rec of hopRecords) {
      const dir = isRev ? rec.hop.reverse : rec.hop.forward;
      const { state, shape } = rec;
      const active = state?.animated && (isRev ? state.reverse : state.forward) && shape?.visible.length >= 2;
      if (cur.length && (!active || cur[0].rec.state.tone !== state.tone)) {
        runs.push(cur);
        cur = [];
      }
      if (active) cur.push({ rec, dir });
    }
    if (cur.length) runs.push(cur);

    for (const run of runs) {
      const d = joinPointPaths(run.map(item => item.rec.shape.visible), !isRev);
      if (!d) continue;
      const avgMS = run.reduce((sum, item) => sum + (item.dir.avgMS || 0), 0) / run.length;
      const pace = avgMS <= 55 ? "is-quick" : avgMS <= 145 ? "is-steady" : "is-slow";
      const toneCls = run[0].rec.state.tone;
      const revCls = isRev ? " is-rev" : "";

      if (!isRev) {
        layer.append(
          createSVGEl("path", {
            d,
            pathLength: 100,
            class: `a-lm-chain-glow ${pace} ${toneCls}`.trim(),
            ...glowAttr,
          }),
        );
      }
      layer.append(
        createSVGEl("path", {
          d,
          pathLength: 100,
          class: `a-lm-chain-beam ${pace} ${toneCls}${revCls}`.trim(),
        }),
      );
      if (!isRev) {
        layer.append(
          createSVGEl("path", {
            d,
            pathLength: 100,
            class: `a-lm-chain-head ${pace} ${toneCls}`.trim(),
          }),
        );
      }
    }
  };

  if (metricDir !== "reverse") emitDirRuns(false);
  if (metricDir !== "forward") emitDirRuns(true);
  return layer;
}

function hopElement(scene, hop, index) {
  const {
    view,
    group,
    spots,
    vectors,
    focus,
    isMultiHop = false,
    useChainWave = false,
    metricDir = "both",
    arcGlowId = "",
  } = scene;
  const from = spots[index], to = spots[index + 1];
  const showFwd = metricDir !== "reverse";
  const showRev = hop.bidirectional && metricDir !== "forward";
  const a = vectors[index], b = vectors[index + 1];
  const shape = a && b ? archShape(view, a, b, from, to, { altitudeScale: isMultiHop ? 0.62 : 1, strictLimb: !(from.on && to.on) })
    : !a && !b || from.on || to.on ? lensShape(from, to) : null;
  if (!shape) return { hop };
  const state = resolveHopLineState({ group, hop, showFwd, showRev, isL1: true });
  const flags = { ready: hop.ready };
  const key = `hop:${index}`;
  const outbound = formatDirBadgeMetric(hop.forward, flags);
  const inbound = hop.bidirectional ? formatDirBadgeMetric(hop.reverse, flags) : "";
  let label = `${hop.from.name} 至 ${hop.to.name}，${outbound}`;
  if (hop.bidirectional) label = `${hop.from.name} 与 ${hop.to.name}，去程 ${outbound}，回程 ${inbound}`;
  const pillText = metricDir === "reverse" && hop.bidirectional
    ? `← ${inbound}`
    : hop.bidirectional && metricDir === "both" && outbound !== inbound
      ? `${outbound} / ${inbound}`
      : outbound;

  const element = createSVGEl("g", {
    class: `${focus.dimHop(index) ? "a-lm-hop is-dim" : "a-lm-hop"}${isMultiHop ? " is-chain-hop" : ""} ${state.tone}${state.paused ? " is-paused" : ""}`,
    tabindex: 0,
    role: "button",
    "aria-pressed": String(focus.key === key),
    "aria-label": label,
    "data-lm-key": key,
    "data-refresh-key": `lm-hop-${index}`,
  });
  element.append(titleElement(label), createSVGEl("rect", { ...shape.box, rx: 6, class: "a-lm-focus" }));
  element.append(...renderConduitLayers({ shape, state, isChainHop: isMultiHop }));
  if (!useChainWave || state.kind === "broken") {
    element.append(...renderLaserSweepLayers({ shape, hop, state, staggerSlot: index, arcGlowId }));
  }
  element.append(...railMark(shape.apex, state.mark, { compact: shape.span < 44, paused: state.paused }));
  const pill = hopPillElement(shape.apex, pillText, view, state.tone, Boolean(state.mark), {
    avoidBoxes: scene.pillAvoidBoxes,
  });
  if (pill) element.append(pill);
  element.append(createSVGEl("path", { d: shape.hit, class: "a-lm-hit is-line" }));
  return { element, hop, shape, state };
}

function pipElement(item, x, y, size = PIP) {
  if (item.kind === "ext") {
    const r = size * 0.56;
    const d = `M${x} ${fixed(y - r)}L${fixed(x + r)} ${y}L${x} ${fixed(y + r)}L${fixed(x - r)} ${y}Z`;
    const g = createSVGEl("g", { class: "a-lm-beacon is-ext" });
    g.append(
      createSVGEl("circle", { cx: x, cy: y, r: fixed(size * 0.72), class: "a-lm-pip-halo is-ext" }),
      createSVGEl("path", { d, class: "a-lm-pip is-ext" }),
      createSVGEl("circle", { cx: x, cy: y, r: 1.25, class: "a-lm-pip-core is-ext" }),
    );
    return g;
  }
  // Treat offline stations calmly as `is-off` (even when `issue` notes "节点离线")
  // so healthy historical green links are never overpowered by jarring red targets.
  let state = "";
  if (!item.online) state = " is-off";
  else if (item.issue) state = " is-bad";
  const g = createSVGEl("g", { class: `a-lm-beacon${state}` });
  g.append(
    createSVGEl("circle", { cx: x, cy: y, r: fixed(size * 0.68), class: `a-lm-pip-halo${state}` }),
    createSVGEl("circle", { cx: x, cy: y, r: fixed(size * 0.42), class: `a-lm-pip is-round${state}` }),
    createSVGEl("circle", { cx: x, cy: y, r: state === " is-off" ? 1.15 : 1.4, class: `a-lm-pip-core${state}` }),
  );
  return g;
}

// Appends a crisp country/region flag and haloed typography cleanly floating over the light sphere.
function appendGlobeFlagAndName(parent, {
  flag,
  text,
  x,
  y,
  flagW,
  flagH,
  flagGap,
  textClass,
  isExt = false,
}) {
  let textX = x;
  if (flag?.flagCode) {
    const fy = y - flagH / 2;
    parent.append(
      createSVGEl("rect", {
        x: fixed(textX - 1),
        y: fixed(fy - 1),
        width: fixed(flagW + 2),
        height: fixed(flagH + 2),
        rx: 2,
        class: "a-lm-bed",
      }),
      createSVGEl("rect", {
        x: fixed(textX),
        y: fixed(fy),
        width: fixed(flagW),
        height: fixed(flagH),
        rx: 1.5,
        class: "a-lm-flag-bg",
      }),
      createSVGEl("image", {
        href: `/api/v1/region-flags/${flag.flagCode.toLowerCase()}`,
        x: fixed(textX),
        y: fixed(fy),
        width: fixed(flagW),
        height: fixed(flagH),
        preserveAspectRatio: "xMidYMid slice",
        class: "a-lm-flag",
      }),
      createSVGEl("rect", {
        x: fixed(textX),
        y: fixed(fy),
        width: fixed(flagW),
        height: fixed(flagH),
        rx: 1.5,
        class: "a-lm-flag-frame",
      }),
    );
    textX += flagW + flagGap;
  }
  parent.append(createSVGEl("text", {
    x: fixed(textX),
    y: fixed(y + 3.8),
    "text-anchor": "start",
    class: isExt ? `${textClass} is-ext` : textClass,
  }, text));
}

function overlapArea(a, b) {
  const ix = Math.max(0, Math.min(a.x2, b.x2) - Math.max(a.x1, b.x1));
  if (ix <= 0) return 0;
  const iy = Math.max(0, Math.min(a.y2, b.y2) - Math.max(a.y1, b.y1));
  return ix * iy;
}

// Computes an outward escape unit vector away from close neighboring pins (< radius px)
// so dense clusters fan their labels outward without colliding with pins or arcs.
function computeClusterOutwardVec(index, spots, radius = 56) {
  const spot = spots[index];
  if (!spot) return { awayVec: null, nearestDist: Infinity, crowded: false };
  let sumX = 0, sumY = 0, count = 0, nearestDist = Infinity;
  for (let j = 0; j < spots.length; j++) {
    if (j === index || !spots[j]) continue;
    const dx = spot.x - spots[j].x, dy = spot.y - spots[j].y;
    const d = Math.hypot(dx, dy);
    if (d < nearestDist) nearestDist = d;
    if (d < radius) {
      const weight = d < 24 ? 2 / Math.max(3, d) : 1 / d;
      sumX += (d > 1e-3 ? dx / d : Math.cos(index * 2.1)) * weight;
      sumY += (d > 1e-3 ? dy / d : Math.sin(index * 2.1)) * weight;
      count++;
    }
  }
  if (!count) return { awayVec: null, nearestDist, crowded: false };
  const len = Math.hypot(sumX, sumY);
  const awayVec = len > 1e-4
    ? { x: sumX / len, y: sumY / len }
    : { x: Math.cos((index * Math.PI * 2) / Math.max(2, count + 1)), y: Math.sin((index * Math.PI * 2) / Math.max(2, count + 1)) };
  return { awayVec, nearestDist, crowded: true };
}

function solveLabelPlacement({
  spot,
  totalW,
  labelH,
  view,
  preferSide,
  occupied,
  skipObstacleIndex = -1,
  pipCount = 0,
  awayVec = null,
  isCrowded = false,
}) {
  const padX = 4;
  const padTop = 8;
  const padBot = 6;
  const halfH = labelH / 2;
  const rightX = spot.x + 11;
  const leftX = spot.x - 11 - totalW;
  const centerX = clamp(spot.x - totalW / 2, padX, Math.max(padX, view.width - totalW - padX));

  const sides = [];
  if (isCrowded && awayVec) {
    const baseAngle = Math.atan2(awayVec.y, awayVec.x);
    for (const dist of [20, 32, 46]) {
      for (const delta of [0, 0.45, -0.45, 0.9, -0.9]) {
        const ang = baseAngle + delta;
        const ux = Math.cos(ang), uy = Math.sin(ang);
        const cx = spot.x + ux * dist;
        const cy = spot.y + uy * dist;
        const x = ux >= 0.25 ? cx : (ux <= -0.25 ? cx - totalW : cx - totalW / 2);
        sides.push({ x, cy });
      }
    }
  }

  const baseSides = preferSide < 0
    ? [
        { x: leftX, cy: spot.y },
        { x: rightX, cy: spot.y },
        { x: centerX, cy: spot.y + 19 },
        { x: centerX, cy: spot.y - 19 },
        { x: leftX, cy: spot.y - 16 },
        { x: leftX, cy: spot.y + 16 },
        { x: rightX, cy: spot.y - 16 },
        { x: rightX, cy: spot.y + 16 },
        { x: centerX, cy: spot.y - 34 },
        { x: centerX, cy: spot.y + 34 },
        { x: leftX - 12, cy: spot.y - 28 },
        { x: rightX + 12, cy: spot.y + 28 },
        { x: leftX - 18, cy: spot.y + 28 },
        { x: rightX + 18, cy: spot.y - 28 },
      ]
    : preferSide > 0
      ? [
          { x: rightX, cy: spot.y },
          { x: leftX, cy: spot.y },
          { x: centerX, cy: spot.y + 19 },
          { x: centerX, cy: spot.y - 19 },
          { x: rightX, cy: spot.y - 16 },
          { x: rightX, cy: spot.y + 16 },
          { x: leftX, cy: spot.y - 16 },
          { x: leftX, cy: spot.y + 16 },
          { x: centerX, cy: spot.y - 34 },
          { x: centerX, cy: spot.y + 34 },
          { x: rightX + 12, cy: spot.y - 28 },
          { x: leftX - 12, cy: spot.y + 28 },
          { x: rightX + 18, cy: spot.y + 28 },
          { x: leftX - 18, cy: spot.y - 28 },
        ]
      : [
          { x: centerX, cy: spot.y + 19 },
          { x: centerX, cy: spot.y - 19 },
          { x: rightX, cy: spot.y },
          { x: leftX, cy: spot.y },
          { x: rightX, cy: spot.y - 16 },
          { x: leftX, cy: spot.y - 16 },
          { x: rightX, cy: spot.y + 16 },
          { x: leftX, cy: spot.y + 16 },
          { x: centerX, cy: spot.y - 34 },
          { x: centerX, cy: spot.y + 34 },
        ];
  sides.push(...baseSides);

  let best = null;
  for (let idx = 0; idx < sides.length; idx++) {
    const raw = sides[idx];
    const x = clamp(raw.x, padX, Math.max(padX, view.width - totalW - padX));
    const cy = clamp(raw.cy, padTop + halfH, Math.max(padTop + halfH, view.height - padBot - halfH));
    const box = { x1: x - 2, y1: cy - halfH - 2, x2: x + totalW + 2, y2: cy + halfH + 2 };
    let score = idx * 3;
    if (Math.abs(x - raw.x) > 4 || Math.abs(cy - raw.cy) > 4) score += 280;
    for (let o = 0; o < occupied.length; o++) {
      if (o === skipObstacleIndex || !occupied[o]) continue;
      const weight = o < pipCount ? 72 : 30;
      score += overlapArea(box, occupied[o]) * weight;
    }
    if (!best || score < best.score) best = { x, cy, box, score };
    if (score === idx * 3) break;
  }
  return best;
}

// Draws a crisp cartographic bent callout pointer with anchor dot when a label fans away (> 13px).
function labelLeaderElement(spot, placement, totalW, labelH) {
  const anchorX = spot.x < placement.x
    ? placement.x - 2
    : spot.x > placement.x + totalW
      ? placement.x + totalW + 2
      : clamp(spot.x, placement.x + 6, placement.x + totalW - 6);
  const anchorY = (spot.x >= placement.x && spot.x <= placement.x + totalW)
    ? (spot.y < placement.cy ? placement.cy - labelH / 2 - 1.5 : placement.cy + labelH / 2 + 1.5)
    : placement.cy;
  const dx = anchorX - spot.x, dy = anchorY - spot.y;
  const dist = Math.hypot(dx, dy);
  if (dist <= 13) return null;
  const ux = dx / dist, uy = dy / dist;
  const sx = spot.x + ux * 5.8, sy = spot.y + uy * 5.8;
  let d = `M${fixed(sx)} ${fixed(sy)}L${fixed(anchorX)} ${fixed(anchorY)}`;
  if (Math.abs(dy) >= 8 && Math.abs(dx) >= 16) {
    const shelf = Math.min(8, Math.abs(dx) * 0.32);
    const elbowX = anchorX + (dx > 0 ? -shelf : shelf);
    d = `M${fixed(sx)} ${fixed(sy)}L${fixed(elbowX)} ${fixed(anchorY)}L${fixed(anchorX)} ${fixed(anchorY)}`;
  }
  const g = createSVGEl("g", { class: "a-lm-leader-wrap", "aria-hidden": "true" });
  g.append(
    createSVGEl("path", { d, class: "a-lm-leader is-callout" }),
    createSVGEl("circle", { cx: fixed(anchorX), cy: fixed(anchorY), r: 1.4, class: "a-lm-leader-dot" }),
  );
  return g;
}

function preferredSide(index, spots) {
  const spot = spots[index];
  const pulls = [spots[index - 1], spots[index + 1]].filter(Boolean).map(other => other.x - spot.x).filter(dx => Math.abs(dx) >= 12);
  const pull = pulls.reduce((sum, dx) => sum + Math.sign(dx), 0);
  if (pull === 0 && pulls.length) return 0;
  return pull > 0 ? -1 : 1;
}

function appendNodeHits(element, spot, placement, labelWidth, labelHeight, nearest, maxRadius) {
  const radius = clamp(nearest / 2, 3, maxRadius);
  element.append(createSVGEl("circle", { cx: spot.x, cy: spot.y, r: radius, class: "a-lm-hit" }));
  if (placement) element.append(createSVGEl("rect", {
    x: placement.x, y: placement.cy - labelHeight / 2, width: labelWidth, height: labelHeight, class: "a-lm-hit",
  }));
}

function nodeElement(scene, item, index, occupied) {
  const { view, spots, flags, focus } = scene;
  const { x, y } = spots[index];
  const key = `node:${index}`;
  const pressed = focus.key === key;
  const flag = flags[index];
  let label = `${item.role} ${item.name}`;
  if (item.issue) label += `，${item.issue}`;
  else if (item.kind !== "ext" && !item.online) label += "，离线";
  const tagH = 17;
  const rawDisplay = view.width < 440 ? shortNodeName(item.name) : item.name;
  const name = clipLabel(rawDisplay, view.width < 440 ? 10 : NAME_UNITS);
  const textW = visualUnits(name) * UNIT_PX;
  const totalW = (flag ? FLAG_W + FLAG_GAP : 0) + textW;
  const prox = computeClusterOutwardVec(index, spots, 56);
  const isTight = prox.nearestDist < 26;
  const placement = solveLabelPlacement({
    spot: spots[index],
    totalW,
    labelH: tagH,
    view,
    preferSide: preferredSide(index, spots),
    occupied,
    skipObstacleIndex: index,
    pipCount: spots.length,
    awayVec: prox.awayVec,
    isCrowded: prox.crowded,
  });
  occupied.push(placement.box);

  const element = createSVGEl("g", {
    class: `a-lm-node${focus.dimNode(index) ? " is-dim" : ""}${isTight ? " is-tight" : ""}`,
    tabindex: 0,
    role: "button",
    "aria-pressed": String(pressed),
    "aria-label": label,
    "data-lm-key": key,
    "data-refresh-key": `lm-node-${index}`,
  });
  element.append(titleElement(label));
  if ((item.kind !== "ext" && item.online && !item.issue) || pressed) {
    element.append(createSVGEl("circle", { cx: x, cy: y, r: isTight ? 4 : 5, class: pressed ? "a-lm-ping is-focus" : "a-lm-ping", "vector-effect": "non-scaling-stroke" }));
  }
  const leader = labelLeaderElement(spots[index], placement, totalW, tagH);
  if (leader) element.append(leader);
  element.append(
    createSVGEl("circle", { cx: x, cy: y, r: isTight ? 4.0 : 4.8, class: "a-lm-bed" }),
    createSVGEl("circle", { cx: x, cy: y, r: isTight ? 7.0 : 8.4, class: "a-lm-ring" }),
    pipElement(item, x, y, isTight ? PIP * 0.82 : PIP),
  );
  appendGlobeFlagAndName(element, {
    flag,
    text: name,
    x: placement.x,
    y: placement.cy,
    flagW: FLAG_W,
    flagH: FLAG_H,
    flagGap: FLAG_GAP,
    textClass: "a-lm-name",
    isExt: item.kind === "ext",
  });
  appendNodeHits(element, spots[index], placement, totalW, tagH, prox.nearestDist, 18);
  return element;
}

export function renderLinkMap(group, {
  width = 880,
  sizeOpts = undefined,
  focusKey = "",
  camera = null,
  metricDir = "both",
  idPrefix = "",
} = {}) {
  const size = linkMapSize(width, sizeOpts);
  const view = makeView(camera || linkMapCamera(group, width, sizeOpts), size);
  const located = locateNodes(group.nodes);
  const vectors = located.map(entry => entry.vector);
  const flags = located.map(entry => entry.flag);
  const spots = place(view, vectors, group.nodes);
  const bd = backdrop(view, idPrefix);
  const isMultiHop = (group.hops?.length || 0) >= 2;
  const focus = focusState(focusKey);
  const useChainWave = isMultiHop && !focus.key;
  const scene = {
    view,
    group,
    vectors,
    flags,
    spots,
    focus,
    isMultiHop,
    useChainWave,
    metricDir,
    arcGlowId: bd.arcGlowId,
  };
  const svg = createSVGEl("svg", {
    class: "a-lm is-pannable",
    viewBox: bd.viewBox,
    role: "group",
    "aria-label": `${group.groupName} 链路图`,
    "data-refresh-key": "lm-svg",
  });
  const visibleSpots = spots.map((spot, i) => spot.on || !vectors[i] ? spot : null);
  const nodeScene = { ...scene, spots: visibleSpots };
  const occupied = visibleSpots.map(s => s && ({ x1: s.x - 10, y1: s.y - 10, x2: s.x + 10, y2: s.y + 10 }));
  const nodes = createSVGEl("g", { "data-refresh-key": "lm-nodes" });
  group.nodes.forEach((item, index) => {
    if (visibleSpots[index]) nodes.append(nodeElement(nodeScene, item, index, occupied));
  });
  scene.pillAvoidBoxes = occupied.filter(Boolean);

  const hops = createSVGEl("g", { "data-refresh-key": "lm-hops" });
  const hopRecords = group.hops.map((hop, index) => hopElement(scene, hop, index));
  for (const { element } of hopRecords) if (element) hops.append(element);
  if (useChainWave) hops.append(renderChainRelayWaves(scene, hopRecords));

  svg.append(bd.defs, bd.globe, hops, nodes);
  return svg;
}

export function extractPublicTargets(groups) {
  const map = new Map();
  for (const group of groups || NO_VALUES) {
    const extNode = (group.nodes || NO_VALUES).find(item => item.kind === "ext");
    if (!extNode) continue;
    const key = extNode.address || extNode.name;
    if (!key) continue;
    const tone = group.overall?.statusBadge?.tone || "";
    const metricText = formatDirBadgeMetric(group.overall?.forward, { ready: group.availability?.ready });
    const entry = map.get(key);
    if (!entry) {
      map.set(key, {
        address: extNode.address || key,
        name: extNode.name || key,
        groupName: group.groupName,
        groupNames: [group.groupName],
        tone,
        metricText,
        group,
      });
    } else {
      entry.groupNames.push(group.groupName);
      if (tone === "bad" || (tone === "warn" && entry.tone !== "bad")) {
        entry.tone = tone;
        entry.metricText = metricText;
        entry.groupName = group.groupName;
        entry.group = group;
      }
    }
  }
  return [...map.values()];
}

function toneRank(tone) {
  if (tone === "bad") return 3;
  if (tone === "warn") return 2;
  return 0;
}

// Panoramic 3D globe showing all visible groups with hover-invariant corridor layout,
// overpass separation, concentric beacons, optical laser sweep, and regional cluster zoom.
export function renderFleetLinkMap(groups, {
  width = 880,
  sizeOpts = undefined,
  focusGroupName = "",
  hoverGroupName = "",
  pinnedNodeID = "",
  camera = null,
  metricDir = "both",
  idPrefix = "fleet",
} = {}) {
  const size = linkMapSize(width, sizeOpts);
  const view = makeView(camera || fleetLinkCamera(groups, width, sizeOpts), size);
  const bd = backdrop(view, idPrefix);
  const svg = createSVGEl("svg", {
    class: "a-lm is-fleet is-pannable",
    viewBox: bd.viewBox,
    role: "group",
    "aria-label": "全球链路延迟 3D 地球全景图",
    "data-refresh-key": "lm-svg",
  });

  const highlightName = hoverGroupName || focusGroupName || "";
  const hasHighlight = Boolean(highlightName || pinnedNodeID);

  const nodeMap = new Map();
  for (const group of groups || NO_VALUES) {
    for (const item of group.nodes || NO_VALUES) {
      if (item.kind === "ext" || !item.agentID) continue;
      let rec = nodeMap.get(item.agentID);
      if (!rec) {
        const { vector, flag } = resolveNodeGeo(item);
        if (!vector) continue;
        const spot = landing(view, vector);
        rec = {
          agentID: item.agentID,
          name: item.name,
          address: item.address,
          online: Boolean(item.online),
          issue: item.issue || "",
          vec: vector,
          flag,
          spot,
          groupNames: new Set(),
          degree: 0,
        };
        nodeMap.set(item.agentID, rec);
      }
      rec.groupNames.add(group.groupName);
      rec.degree++;
      if (item.online) rec.online = true;
      if (item.issue && !rec.issue) rec.issue = item.issue;
    }
  }
  const shapeForHop = ({ fromRec, toRec, isL1, crossesLimb, laneScale, sway = 0 }) => archShape(view, fromRec.vec, toRec.vec, fromRec.spot, toRec.spot, {
    altitudeScale: isL1 ? 1.04 : laneScale,
    strictLimb: crossesLimb,
    sway,
  });

  const pinnedSlotMap = new Map();
  if (pinnedNodeID) {
    let slot = 0;
    for (const g of groups || NO_VALUES) {
      if ((g.nodes || NO_VALUES).some(n => n.agentID === pinnedNodeID)) {
        pinnedSlotMap.set(g.groupName, slot++);
      }
    }
  }

  const groupOrderMap = new Map((groups || NO_VALUES).map((g, idx) => [g.id || g.groupName, idx]));
  const ordered = [...(groups || NO_VALUES)].sort((a, b) => {
    const aHL = a.groupName === highlightName ? 10 : 0;
    const bHL = b.groupName === highlightName ? 10 : 0;
    if (aHL !== bHL) return aHL - bHL;
    return toneRank(a.overall?.statusBadge?.tone) - toneRank(b.overall?.statusBadge?.tone);
  });

  const bgLayer = createSVGEl("g", { "data-refresh-key": "lm-fleet-bg" });
  const fgLayer = createSVGEl("g", { "data-refresh-key": "lm-fleet-fg" });
  const activeNodeIDs = new Set();
  const hoverPillBoxes = [...nodeMap.values()]
    .filter(r => r.spot.on)
    .map(r => ({ x1: r.spot.x - 14, y1: r.spot.y - 12, x2: r.spot.x + 14, y2: r.spot.y + 12 }));
  let ambientBudget = 18;

  const placedApexes = [];
  const inSafeBounds = (pt) => pt && pt.x >= 14 && pt.x <= size.width - 14 && pt.y >= 14 && pt.y <= size.height - 14;
  const minDistToPlaced = (apex, placed) => {
    if (!apex || !placed.length) return Infinity;
    let best = Infinity;
    for (const p of placed) {
      const d = Math.hypot(apex.x - p.x, apex.y - p.y);
      if (d < best) best = d;
    }
    return best;
  };

  // Phase 1: Deterministic, hover-invariant corridor layout across all visible city pairs
  // guarantees 0.00px geometry drift when hovering any corridor (zero pointer flicker).
  const allCorridors = new Map();
  ordered.forEach((group) => {
    const groupIdx = groupOrderMap.get(group.id || group.groupName) ?? 0;
    group.hops.forEach((hop) => {
      const fromRec = nodeMap.get(hop.from?.agentID);
      const toRec = nodeMap.get(hop.to?.agentID);
      if (!fromRec || !toRec || (!fromRec.spot.on && !toRec.spot.on)) return;
      const aID = String(fromRec.agentID || ""), bID = String(toRec.agentID || "");
      const pairKey = aID < bID ? `${aID}::${bID}` : `${bID}::${aID}`;
      const sev = corridorGeometryRank(hop, metricDir);
      const crossesLimb = !fromRec.spot.on || !toRec.spot.on;
      const existing = allCorridors.get(pairKey);
      if (!existing) {
        allCorridors.set(pairKey, {
          pairKey,
          canonA: aID < bID ? fromRec : toRec,
          canonB: aID < bID ? toRec : fromRec,
          crossesLimb,
          sev,
          groupIdx,
        });
      } else if (sev > existing.sev) {
        existing.sev = sev;
      }
    });
  });

  const corridorLayout = new Map();
  const baseAlt = 0.94;
  [...allCorridors.values()]
    .sort((a, b) => a.sev - b.sev || a.pairKey.localeCompare(b.pairKey))
    .forEach((cor) => {
      const base = shapeForHop({
        fromRec: cor.canonA,
        toRec: cor.canonB,
        isL1: false,
        crossesLimb: cor.crossesLimb,
        laneScale: baseAlt,
        sway: 0,
      });
      if (!base || !base.path || !base.apex) {
        corridorLayout.set(cor.pairKey, { laneScale: baseAlt, sway: 0 });
        return;
      }
      const minGap = 16;
      const baseDist = minDistToPlaced(base.apex, placedApexes);
      if (baseDist >= minGap || base.span < 20) {
        placedApexes.push(base.apex);
        corridorLayout.set(cor.pairKey, { laneScale: baseAlt, sway: 0 });
        return;
      }
      let bestParams = { laneScale: baseAlt, sway: 0 };
      let bestApex = base.apex;
      let bestScore = baseDist + (inSafeBounds(base.apex) ? 0 : -40);
      const swayStep = clamp(0.068 + 7 / Math.max(70, base.span), 0.072, 0.145);
      for (const slot of [1, -1, 2, -2, 3, -3]) {
        const params = {
          laneScale: clamp(baseAlt + Math.abs(slot) * 0.12, 0.72, 1.36),
          sway: slot * swayStep,
        };
        const cand = shapeForHop({
          fromRec: cor.canonA,
          toRec: cor.canonB,
          isL1: false,
          crossesLimb: cor.crossesLimb,
          ...params,
        });
        if (!cand || !cand.path || !cand.apex) continue;
        const dist = minDistToPlaced(cand.apex, placedApexes);
        const score = dist + (inSafeBounds(cand.apex) ? 0 : -40);
        if (score > bestScore) {
          bestScore = score;
          bestParams = params;
          bestApex = cand.apex;
        }
        if (dist >= minGap && inSafeBounds(cand.apex)) break;
      }
      placedApexes.push(bestApex);
      corridorLayout.set(cor.pairKey, bestParams);
    });

  const shapeForStableCorridor = ({ fromRec, toRec, crossesLimb, extraSlot = 0 }) => {
    const aID = String(fromRec.agentID || ""), bID = String(toRec.agentID || "");
    const pairKey = aID < bID ? `${aID}::${bID}` : `${bID}::${aID}`;
    const reversed = aID > bID;
    const lay = corridorLayout.get(pairKey) || { laneScale: baseAlt, sway: 0 };
    const dirSign = reversed ? -1 : 1;
    let sway = lay.sway * dirSign;
    let laneScale = lay.laneScale;
    if (extraSlot !== 0) {
      const fanSlot = (extraSlot % 2 === 1 ? 1 : -1) * Math.ceil(extraSlot / 2);
      sway += fanSlot * 0.085;
      laneScale = clamp(laneScale + Math.abs(fanSlot) * 0.09, 0.72, 1.38);
    }
    return shapeForHop({ fromRec, toRec, isL1: false, crossesLimb, laneScale, sway });
  };

  // Phase 2: Partition into deduplicated background corridors and active foreground hops.
  const bgCorridors = new Map();
  const fgEntries = [];

  ordered.forEach((group) => {
    const groupIdx = groupOrderMap.get(group.id || group.groupName) ?? 0;
    const connectsPinned = Boolean(pinnedNodeID && group.nodes.some(n => n.agentID === pinnedNodeID));
    const isL1 = group.groupName === highlightName || connectsPinned;
    const pinnedSlot = connectsPinned ? (pinnedSlotMap.get(group.groupName) ?? null) : null;

    if (isL1) {
      for (const item of group.nodes) {
        if (item.kind !== "ext" && item.agentID) activeNodeIDs.add(item.agentID);
      }
    }

    group.hops.forEach((hop, hopIdx) => {
      const fromRec = nodeMap.get(hop.from?.agentID);
      const toRec = nodeMap.get(hop.to?.agentID);
      if (!fromRec || !toRec || (!fromRec.spot.on && !toRec.spot.on)) return;
      const crossesLimb = !fromRec.spot.on || !toRec.spot.on;

      const showFwd = metricDir !== "reverse";
      const showRev = hop.bidirectional && metricDir !== "forward";
      const state = resolveHopLineState({ group, hop, showFwd, showRev, isL1, pinnedSlot });
      if (isL1) {
        fgEntries.push({ group, hop, hopIdx, fromRec, toRec, crossesLimb, state });
        return;
      }

      const aID = String(fromRec.agentID || ""), bID = String(toRec.agentID || "");
      const pairKey = aID < bID ? `${aID}::${bID}` : `${bID}::${aID}`;
      const { sev } = state;
      const existing = bgCorridors.get(pairKey);
      if (!existing) {
        bgCorridors.set(pairKey, {
          pairKey,
          group,
          groupIdx,
          hop,
          hopIdx,
          fromRec,
          toRec,
          crossesLimb,
          state,
          sev,
          groupNames: new Set([group.groupName]),
        });
      } else {
        existing.groupNames.add(group.groupName);
        if (sev > existing.sev) {
          existing.group = group;
          existing.groupIdx = groupIdx;
          existing.hop = hop;
          existing.hopIdx = hopIdx;
          existing.fromRec = fromRec;
          existing.toRec = toRec;
          existing.crossesLimb = crossesLimb;
          existing.state = state;
          existing.sev = sev;
        }
      }
    });
  });

  // Paint deduplicated background corridors sorted idle -> ok -> warn -> bad.
  const sortedCorridors = [...bgCorridors.values()].sort((a, b) => a.sev - b.sev || a.groupIdx - b.groupIdx);
  sortedCorridors.forEach((rec) => {
    const { group, groupIdx, hop, hopIdx, fromRec, toRec, crossesLimb, state, groupNames } = rec;
    const shape = shapeForStableCorridor({ fromRec, toRec, crossesLimb });
    if (!shape || !shape.path) return;

    const broken = state.kind === "broken";
    const tier = state.sev >= 1.5 ? "is-l2" : "is-l3";
    const bgCol = state.tone;
    const flags = { ready: hop.ready };
    const metricLabel = hop.bidirectional
      ? `去程 ${formatDirBadgeMetric(hop.forward, flags)}，回程 ${formatDirBadgeMetric(hop.reverse, flags)}`
      : formatDirBadgeMetric(hop.forward, flags);
    const sharedPrefix = groupNames.size > 1 ? `[${groupNames.size} 条路由共用 · 代表：${group.groupName}] ` : `${group.groupName} · `;
    const label = `${sharedPrefix}${hop.from.name} ${hop.bidirectional ? "⇄" : "→"} ${hop.to.name}，${metricLabel}`;

    const el = createSVGEl("g", {
      class: `a-lm-fleet-hop ${tier} ${bgCol}${hasHighlight ? " is-dim" : ""}${state.paused ? " is-paused" : ""}`,
      tabindex: !hasHighlight ? 0 : -1,
      role: "button",
      "aria-pressed": String(group.groupName === focusGroupName),
      "aria-label": label,
      "data-lm-group": group.groupName,
      "data-lm-hop": String(hopIdx),
      "data-refresh-key": `lm-fcor-${rec.pairKey}`,
    });
    el.append(titleElement(label));
    el.append(...renderConduitLayers({ shape, state, tier }));
    if (crossesLimb && !hasHighlight) {
      for (const exit of shape.limbExits.slice(0, 1)) {
        el.append(createSVGEl("circle", { cx: fixed(exit.x), cy: fixed(exit.y), r: 2.3, class: `a-lm-limb-exit ${bgCol}` }));
      }
    }
    if (!hasHighlight && state.animated && (broken || (!crossesLimb && ambientBudget > 0))) {
      if (!broken) ambientBudget--;
      el.append(...renderLaserSweepLayers({ shape, hop, state, isL1: false, staggerSlot: groupIdx + hopIdx, arcGlowId: bd.arcGlowId }));
    }
    if (!hasHighlight && state.mark) {
      el.append(...railMark(shape.apex, state.mark, { compact: true, paused: state.paused }));
    }
    el.append(createSVGEl("path", { d: shape.path, class: "a-lm-hit is-line" }));
    bgLayer.append(el);
  });

  // Paint active foreground L1 hops on identical stable corridor geometry.
  const fgPairUsage = new Map();
  fgEntries.forEach((rec) => {
    const { group, hop, hopIdx, fromRec, toRec, crossesLimb, state } = rec;
    const aID = String(fromRec.agentID || ""), bID = String(toRec.agentID || "");
    const pairKey = aID < bID ? `${aID}::${bID}` : `${bID}::${aID}`;
    const extraSlot = fgPairUsage.get(pairKey) || 0;
    fgPairUsage.set(pairKey, extraSlot + 1);
    const shape = shapeForStableCorridor({ fromRec, toRec, crossesLimb, extraSlot });
    if (!shape || !shape.path) return;

    const lineCol = state.tone;
    const flags = { ready: hop.ready };
    const metricLabel = hop.bidirectional
      ? `去程 ${formatDirBadgeMetric(hop.forward, flags)}，回程 ${formatDirBadgeMetric(hop.reverse, flags)}`
      : formatDirBadgeMetric(hop.forward, flags);
    const label = `${group.groupName} · ${hop.from.name} ${hop.bidirectional ? "⇄" : "→"} ${hop.to.name}，${metricLabel}`;

    const el = createSVGEl("g", {
      class: `a-lm-fleet-hop is-l1 ${lineCol}${state.paused ? " is-paused" : ""}`,
      tabindex: 0,
      role: "button",
      "aria-pressed": String(group.groupName === focusGroupName),
      "aria-label": label,
      "data-lm-group": group.groupName,
      "data-lm-hop": String(hopIdx),
      "data-refresh-key": `lm-fhop-${group.id}-${hopIdx}`,
    });
    el.append(titleElement(label));
    el.append(...renderConduitLayers({ shape, state }));
    el.append(...renderLaserSweepLayers({ shape, hop, state, staggerSlot: hopIdx, arcGlowId: bd.arcGlowId }));
    el.append(...railMark(shape.apex, state.mark, { compact: shape.span < 44, paused: state.paused }));
    if (hoverGroupName && group.groupName === hoverGroupName && group.hops.length <= 4) {
      const outText = formatDirBadgeMetric(hop.forward, flags);
      const inText = hop.bidirectional ? formatDirBadgeMetric(hop.reverse, flags) : "";
      const pillText = metricDir === "reverse" && hop.bidirectional
        ? `← ${inText}`
        : hop.bidirectional && metricDir === "both" && outText !== inText
          ? `${outText} / ${inText}`
          : outText;
      const pill = hopPillElement(shape.apex, pillText, size, lineCol, Boolean(state.mark), {
        alwaysVisible: true,
        avoidBoxes: hoverPillBoxes,
        recordBox: true,
      });
      if (pill) el.append(pill);
    }
    el.append(createSVGEl("path", { d: shape.path, class: "a-lm-hit is-line" }));
    fgLayer.append(el);
  });

  const nodesLayer = createSVGEl("g", { "data-refresh-key": "lm-fleet-nodes" });
  const nodeList = [...nodeMap.values()]
    .filter(rec => rec.spot.on)
    .sort((a, b) => {
      const aAct = (a.agentID === pinnedNodeID ? 20 : activeNodeIDs.has(a.agentID) ? 10 : 0);
      const bAct = (b.agentID === pinnedNodeID ? 20 : activeNodeIDs.has(b.agentID) ? 10 : 0);
      if (aAct !== bAct) return aAct - bAct;
      return a.degree - b.degree;
    });

  // Detect tight regional clusters for compact pins,
  // outward radial callout labels, and 1-click `+N` zoom-expand chips.
  const CLUSTER_LINK_PX = 15;
  const CLUSTER_MAX_SPAN_PX = 24;
  // Paint order changes with focus and group sorting; membership must not.
  const clusterNodes = [...nodeList].sort((a, b) => a.agentID < b.agentID ? -1 : a.agentID > b.agentID ? 1 : 0);
  const clusterVisited = new Array(clusterNodes.length).fill(false);
  const clusterDistance = (a, b) => Math.hypot(clusterNodes[a].spot.x - clusterNodes[b].spot.x,
    clusterNodes[a].spot.y - clusterNodes[b].spot.y);
  const tightNodeSet = new Set();
  const tightClusters = [];
  for (let i = 0; i < clusterNodes.length; i++) {
    if (clusterVisited[i]) continue;
    const comp = [i];
    clusterVisited[i] = true;
    for (let cursor = 0; cursor < comp.length; cursor++) {
      const cur = comp[cursor];
      for (let j = 0; j < clusterNodes.length; j++) {
        if (clusterVisited[j] || clusterDistance(cur, j) > CLUSTER_LINK_PX) continue;
        if (comp.every(member => clusterDistance(member, j) <= CLUSTER_MAX_SPAN_PX)) {
          clusterVisited[j] = true;
          comp.push(j);
        }
      }
    }
    if (comp.length >= 2) {
      const members = comp.map(idx => clusterNodes[idx]);
      members.forEach(m => tightNodeSet.add(m.agentID));
      const cx = members.reduce((s, m) => s + m.spot.x, 0) / members.length;
      const cy = members.reduce((s, m) => s + m.spot.y, 0) / members.length;
      const maxR = members.reduce((mx, m) => Math.max(mx, Math.hypot(m.spot.x - cx, m.spot.y - cy)), 0);
      const vecs = members.map(m => m.vec).filter(Boolean);
      const center = unit3(vecs.reduce((sum, v) => mix3(sum, 1, v, 1), [0, 0, 0]));
      let spread = 0.04;
      for (let a = 0; a < vecs.length; a++) {
        for (let b = a + 1; b < vecs.length; b++) {
          spread = Math.max(spread, Math.acos(clamp(dot3(vecs[a], vecs[b]), -1, 1)));
        }
      }
      const spec = center ? `3d:${center[0].toFixed(4)},${center[1].toFixed(4)},${center[2].toFixed(4)},${spread.toFixed(4)}` : "";
      tightClusters.push({
        key: members.map(m => m.agentID).sort().join("+"),
        members,
        cx,
        cy,
        r: clamp(maxR + 11, 15, 34),
        spec,
      });
    }
  }

  const clusterLayer = createSVGEl("g", { "data-refresh-key": "lm-fleet-clusters" });
  const clusterChipsLayer = createSVGEl("g", { "data-refresh-key": "lm-fleet-cluster-chips" });
  const clusterObstacles = [];
  if (!hasHighlight && tightClusters.length) {
    for (const cl of tightClusters) {
      if (!cl.spec) continue;
      const names = cl.members.map(m => shortNodeName(m.name)).join("、");
      const title = `近距区域集群（${names}，共 ${cl.members.length} 站）· 点击平滑放大展开`;
      const ringG = createSVGEl("g", {
        class: "a-lm-cluster-wrap",
        "data-lm-cluster": cl.spec,
        "data-refresh-key": `lm-cluster-ring-${cl.key}`,
      });
      ringG.append(
        titleElement(title),
        createSVGEl("circle", { cx: fixed(cl.cx), cy: fixed(cl.cy), r: fixed(cl.r), class: "a-lm-cluster-zone" }),
      );
      clusterLayer.append(ringG);

      const chipX = clamp(cl.cx + cl.r * 0.72, 16, size.width - 34);
      const chipY = clamp(cl.cy - cl.r * 0.72, 14, size.height - 16);
      const chipW = 24, chipH = 14;
      const chipG = createSVGEl("g", {
        class: "a-lm-cluster-chip",
        tabindex: 0,
        role: "button",
        "aria-label": title,
        "data-lm-cluster": cl.spec,
        "data-refresh-key": `lm-cluster-chip-${cl.key}`,
      });
      chipG.append(
        titleElement(title),
        createSVGEl("rect", {
          x: fixed(chipX - chipW / 2),
          y: fixed(chipY - chipH / 2),
          width: chipW,
          height: chipH,
          rx: 7,
          class: "a-lm-cluster-chip-bg",
        }),
        createSVGEl("text", {
          x: fixed(chipX),
          y: fixed(chipY + 3.4),
          "text-anchor": "middle",
          class: "a-lm-cluster-chip-text",
        }, `+${cl.members.length}`),
      );
      clusterChipsLayer.append(chipG);
      clusterObstacles.push({
        x1: chipX - chipW / 2 - 2,
        y1: chipY - chipH / 2 - 2,
        x2: chipX + chipW / 2 + 2,
        y2: chipY + chipH / 2 + 2,
      });
    }
  }

  const allSpots = nodeList.map(rec => rec.spot);
  const proximity = allSpots.map((_, index) => computeClusterOutwardVec(index, allSpots, 54));
  const occupied = [
    ...nodeList.map(rec => ({
      x1: rec.spot.x - 7.5,
      y1: rec.spot.y - 7.5,
      x2: rec.spot.x + 7.5,
      y2: rec.spot.y + 7.5,
    })),
    ...clusterObstacles,
  ];
  const idleMaxLabels = size.width >= 900 ? 12 : size.width >= 520 ? 9 : 6;
  let idlePlacedCount = 0;
  const labelPlacements = new Map();

  for (let i = nodeList.length - 1; i >= 0; i--) {
    const rec = nodeList[i];
    const isAct = rec.agentID === pinnedNodeID || activeNodeIDs.has(rec.agentID);
    if (hasHighlight && !isAct) continue;
    const isTight = tightNodeSet.has(rec.agentID);
    if (!isAct && idlePlacedCount >= idleMaxLabels) continue;
    const fw = isAct ? FLAG_W : FLEET_FLAG_W;
    const fg = isAct ? FLAG_GAP : FLEET_FLAG_GAP;
    const tagH = isAct ? 17 : 15;
    const short = isAct
      ? clipLabel(size.width < 440 ? shortNodeName(rec.name) : rec.name, NAME_UNITS)
      : clipLabel(shortNodeName(rec.name), 12);
    const textW = visualUnits(short) * (isAct ? UNIT_PX : 6.0);
    const totalW = (rec.flag ? fw + fg : 0) + textW;
    const prox = proximity[i];
    const prefer = prox.awayVec
      ? (prox.awayVec.x < -0.2 ? -1 : prox.awayVec.x > 0.2 ? 1 : 0)
      : (rec.spot.x > size.width * 0.65 ? -1 : 1);
    const solved = solveLabelPlacement({
      spot: rec.spot,
      totalW,
      labelH: tagH,
      view: size,
      preferSide: prefer,
      occupied,
      skipObstacleIndex: i,
      pipCount: nodeList.length,
      awayVec: prox.awayVec,
      isCrowded: prox.crowded,
    });
    const maxScore = isTight ? 90 : 38;
    if (!isAct && solved.score >= maxScore) continue;
    const boxPad = isAct ? 4 : (isTight ? 5 : 9);
    occupied.push({ x1: solved.box.x1 - boxPad, y1: solved.box.y1 - boxPad, x2: solved.box.x2 + boxPad, y2: solved.box.y2 + boxPad });
    labelPlacements.set(rec.agentID, { short, totalW, labelH: tagH, placement: solved, isTight });
    if (!isAct) idlePlacedCount++;
  }

  for (const [index, rec] of nodeList.entries()) {
    const { x, y } = rec.spot;
    const isPinned = rec.agentID === pinnedNodeID;
    const isActive = isPinned || activeNodeIDs.has(rec.agentID);
    const isDim = hasHighlight && !isActive;
    const isTight = tightNodeSet.has(rec.agentID);
    const label = `${rec.name}${rec.issue ? `，${rec.issue}` : (!rec.online ? "，离线" : "")} · 参与 ${rec.groupNames.size} 个监测组`;
    const g = createSVGEl("g", {
      class: `a-lm-node a-lm-fleet-node${isDim ? " is-dim" : ""}${isActive ? " is-active" : ""}${isTight ? " is-tight" : ""}`,
      tabindex: 0,
      role: "button",
      "aria-pressed": String(isPinned),
      "aria-label": label,
      "data-lm-node": rec.agentID,
      "data-refresh-key": `lm-fnode-${rec.agentID}`,
    });
    g.append(titleElement(label));
    if (isPinned || (rec.online && !rec.issue && isActive)) {
      g.append(createSVGEl("circle", { cx: x, cy: y, r: isTight ? 4 : 5, class: isPinned ? "a-lm-ping is-focus" : "a-lm-ping", "vector-effect": "non-scaling-stroke" }));
    }
    const placed = labelPlacements.get(rec.agentID);
    if (placed && (isActive || isTight)) {
      const leader = labelLeaderElement(rec.spot, placed.placement, placed.totalW, placed.labelH);
      if (leader) g.append(leader);
    }
    if (isActive) {
      g.append(
        createSVGEl("circle", { cx: x, cy: y, r: isTight ? 4.0 : 4.7, class: "a-lm-bed" }),
        createSVGEl("circle", { cx: x, cy: y, r: isTight ? 6.8 : 8.2, class: "a-lm-ring" }),
        pipElement({ kind: "agent", online: rec.online, issue: rec.issue }, x, y, isTight ? PIP * 0.82 : PIP),
      );
    } else {
      const fleetState = !rec.online ? " is-off" : (rec.issue ? " is-bad" : " is-on");
      g.append(
        createSVGEl("circle", { cx: x, cy: y, r: isTight ? 3.8 : 4.5, class: "a-lm-bed" }),
        createSVGEl("circle", { cx: x, cy: y, r: isTight ? 4.8 : 5.8, class: `a-lm-fleet-halo${fleetState}` }),
        createSVGEl("circle", { cx: x, cy: y, r: isTight ? 6.2 : 7.4, class: "a-lm-ring" }),
        createSVGEl("circle", { cx: x, cy: y, r: isTight ? 2.65 : 3.15, class: `a-lm-fleet-dot${fleetState}` }),
        createSVGEl("circle", { cx: x, cy: y, r: isTight ? 0.95 : 1.15, class: `a-lm-fleet-core${fleetState}` }),
      );
    }
    if (placed) {
      appendGlobeFlagAndName(g, {
        flag: rec.flag,
        text: placed.short,
        x: placed.placement.x,
        y: placed.placement.cy,
        flagW: isActive ? FLAG_W : FLEET_FLAG_W,
        flagH: isActive ? FLAG_H : FLEET_FLAG_H,
        flagGap: isActive ? FLAG_GAP : FLEET_FLAG_GAP,
        textClass: isActive ? "a-lm-name" : "a-lm-name is-fleet-sub",
      });
    }
    const nearest = proximity[index].nearestDist;
    appendNodeHits(g, rec.spot, placed?.placement, placed?.totalW, placed?.labelH, nearest, 14);
    nodesLayer.append(g);
  }

  svg.append(bd.defs, bd.globe, clusterLayer, bgLayer, fgLayer, nodesLayer, clusterChipsLayer);
  return svg;
}

export function renderLinkTrace(group, metricDir = "both") {
  const primary = metricDir === "reverse" && group.bidirectional ? "reverse" : "forward";
  const directions = group.bidirectional && metricDir === "both" ? [primary, "reverse"] : [primary];
  const samples = [...group.history]
    .sort((a, b) => Date.parse(a.sampled_at) - Date.parse(b.sampled_at))
    .slice(-TRACE_SAMPLES);
  const series = directions.map(dir => samples.map(sample => sample[dir]?.reached ? sample[dir].avg_ms : null));
  if (series.every(values => values.filter(isNumber).length < 2)) return null;
  const values = series.flat().filter(isNumber);
  const low = Math.min(...values), high = Math.max(...values);
  const spread = Math.max(high - low, high * 0.1, 1);
  const min = Math.max(0, low - spread), max = high + spread * 0.25;
  const count = samples.length;
  const width = 248, base = 48, inset = 3;
  const svg = createSVGEl("svg", { class: "a-topo-trace", viewBox: `0 0 ${width} ${base}`, "aria-hidden": "true" });
  svg.append(createSVGEl("line", { x1: 0, y1: base - 0.5, x2: width, y2: base - 0.5, class: "a-con-trace-base" }));

  const paths = [], fills = [];
  const primaryHasSamples = series[0].some(isNumber);
  let latest;
  series.forEach((samples, directionIndex) => {
    let points = [];
    const appendSegment = () => {
      if (points.length > 1) {
        const d = monotonePath(points, inset, base);
        if (!directionIndex) fills.push(createSVGEl("path", {
          d: `${d} L${points.at(-1)[0]} ${base} L${points[0][0]} ${base} Z`, class: "a-topo-trace-wash",
        }));
        paths.push(createSVGEl("path", {
          d, class: directionIndex ? "a-con-trace-line a-topo-trace-return" : "a-con-trace-line",
          "vector-effect": "non-scaling-stroke",
        }));
      }
      points = [];
    };
    samples.forEach((value, index) => {
      if (!isNumber(value)) { appendSegment(); return; }
      const x = inset + index / (count - 1) * (width - 2 * inset);
      const y = base - inset - (value - min) / (max - min) * (base - 2 * inset);
      points.push([x, y]);
      if (!directionIndex || !primaryHasSamples) latest = points.at(-1);
    });
    appendSegment();
  });
  svg.append(...fills, ...paths);
  svg.append(createSVGEl("circle", { cx: latest[0], cy: latest[1], r: 2.25, class: "a-topo-trace-point", "vector-effect": "non-scaling-stroke" }));
  return { svg, count };
}
