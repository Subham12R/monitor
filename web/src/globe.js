import land from "./land.js";
// NASA Earth Observatory, Blue Marble Next Generation, August 2004.
// https://science.nasa.gov/earth/earth-observatory/blue-marble-next-generation/base-topography/
import earth from "./earth.jpg";

// Sample a rotating sphere through a fixed screen-space halftone grid.
function globe(canvas) {
  const ctx = canvas?.getContext("2d");
  if (!ctx) return;
  const map = document.createElement("canvas");
  map.width = 1440;
  map.height = 720;
  const atlas = map.getContext("2d");
  atlas.fill(new Path2D(land), "evenodd");
  const mask = atlas.getImageData(0, 0, map.width, map.height).data;
  const texture = new Image();
  let colors;
  texture.onload = () => {
    atlas.drawImage(texture, 0, 0, map.width, map.height);
    colors = atlas.getImageData(0, 0, map.width, map.height).data;
    draw();
    canvas.classList.add("textured");
  };
  texture.src = earth;
  const reduced = matchMedia("(prefers-reduced-motion: reduce)");
  const bayer = [0, 8, 2, 10, 12, 4, 14, 6, 3, 11, 1, 9, 15, 7, 13, 5];
  const rad = Math.PI / 180;
  const tilt = -21 * rad, sin = Math.sin(tilt), cos = Math.cos(tilt);
  let pixels, frame, surface, visible = false, raf, last = 0, elapsed = 0;

  function resize() {
    const w = canvas.width = Math.round(canvas.clientWidth / 2);
    const h = canvas.height = Math.round(canvas.clientHeight / 2);
    if (!w || !h) return;
    const top = 9;
    const radius = Math.max(h, w * 0.54);
    frame = ctx.createImageData(w, h);
    surface = new Uint8Array(w*h);
    pixels = [];
    // Inverse orthographic projection. Only the longitude changes during rotation.
    for (let y = top + 1; y < h; y++) for (let x = 0; x < w; x++) {
      const u = (x - w / 2) / radius, v = 1 - (y - top) / radius;
      const z = Math.sqrt(1 - u*u - v*v);
      if (!Number.isFinite(z)) continue;
      const lat = Math.asin(v*cos + z*sin) / rad;
      const lon = Math.atan2(u, z*cos - v*sin) / rad;

      const threshold = (bayer[(y%4)*4 + x%4] + 0.5) / 16;
      const north = Math.abs(lat - Math.round(lat/15)*15);
      // Screen distance to a projected grid line, in canvas pixels.
      const scale = radius * rad;
      const east = Math.sin(lon*rad)*sin;
      pixels.push({
        offset: (y*w+x)*4, row: Math.floor((90-lat)*4)*1440, col: (180+lon)*4,
        parallel: north * scale * z / Math.hypot(Math.cos(lon*rad), east),
        meridianScale: scale * Math.cos(lat*rad) * z / Math.sqrt(1 - Math.sin(lon*rad)**2 * cos**2),
        rim: (1 - Math.hypot(u,v)) * radius,
        threshold,
      });
    }
    draw();
  }

  function draw() {
    if (!frame) return;
    const center = 39 + elapsed / 200;
    const shift = (center*4) % 1440;
    // Classify the visible surface first, then draw only its boundaries.
    const w = frame.width;
    for (const p of pixels) {
      const k = p.row + Math.floor((p.col + shift) % 1440);
      surface[p.offset/4] = mask[k*4+3] > 127 ? 1 : 0;
    }
    for (const p of pixels) {
      const longitude = (p.col + shift) % 1440;
      const k = (p.row + Math.floor(longitude))*4 + 3;
      const j = p.offset;
      const i = j/4;
      const shore = surface[i] && (!surface[i-1] || !surface[i+1] || !surface[i-w] ||
        (i+w < surface.length && !surface[i+w]));
      const meridian = Math.abs(longitude - Math.round(longitude/60)*60) * p.meridianScale / 4;
      const grid = Math.max(0, 1 - Math.min(p.parallel, meridian));
      const rim = Math.max(0, 1 - p.rim);
      if (!shore && !grid && !rim) {
        frame.data[j+3] = 0;
        continue;
      }
      const terrain = shore && colors && colors[k-1] <= colors[k-2]*1.3;
      frame.data[j]   = shore ? (terrain ? 95 + colors[k-3] : 155) : 82 + 52*rim;
      frame.data[j+1] = shore ? (terrain ? 147 + colors[k-2]*0.65 : 210) : 164 + 46*rim;
      frame.data[j+2] = shore ? (terrain ? 91 + colors[k-1]*0.7 : 154) : 244;
      frame.data[j+3] = shore ? 239 : Math.max(grid*(86 + 60*p.threshold), rim*236);
    }
    ctx.putImageData(frame, 0, 0);
  }

  function tick(now) {
    if (!last) last = now;
    if (now-last >= 40) {
      elapsed += Math.min(100, now-last);
      last = now;
      draw();
    }
    raf = requestAnimationFrame(tick);
  }
  function play() {
    cancelAnimationFrame(raf);
    last = 0;
    if (visible && !document.hidden && !reduced.matches) raf = requestAnimationFrame(tick);
  }
  new ResizeObserver(resize).observe(canvas);
  new IntersectionObserver(([entry]) => { visible = entry.isIntersecting; play(); }).observe(canvas);
  reduced.addEventListener("change", play);
  document.addEventListener("visibilitychange", play);
}

globe(document.getElementById("globe"));
