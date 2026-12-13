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
  };
  texture.src = earth;
  const reduced = matchMedia("(prefers-reduced-motion: reduce)");
  const bayer = [0, 8, 2, 10, 12, 4, 14, 6, 3, 11, 1, 9, 15, 7, 13, 5];
  const rad = Math.PI / 180;
  const tilt = -21 * rad, sin = Math.sin(tilt), cos = Math.cos(tilt);
  let pixels, frame, radius, top, visible = false, raf, last = 0, elapsed = 0;

  function resize() {
    const w = canvas.width = Math.round(canvas.clientWidth / 2);
    const h = canvas.height = Math.round(canvas.clientHeight / 2);
    if (!w || !h) return;
    top = 9;
    radius = Math.max(h, w * 0.54);
    frame = ctx.createImageData(w, h);
    pixels = [];
    // Inverse orthographic projection. Only the longitude changes during rotation.
    for (let y = top + 1; y < h; y++) for (let x = 0; x < w; x++) {
      const u = (x - w / 2) / radius, v = 1 - (y - top) / radius;
      const z = Math.sqrt(1 - u*u - v*v);
      if (!Number.isFinite(z)) continue;
      const lat = Math.asin(v*cos + z*sin) / rad;
      const lon = Math.atan2(u, z*cos - v*sin) / rad;
      const light = Math.max(0, 0.68 + 0.42*u - 0.27*z);
      const threshold = (bayer[(y%4)*4 + x%4] + 0.5) / 16;
      const rim = Math.max(0, 1 - z*5);
      const ocean = threshold < Math.min(0.85, light + 0.18) ? [14, 68+light*96, 154+light*112, 220] : [0,0,0,0];
      const ground = threshold < Math.min(0.91, light + 0.4) ? 0.9 + light*0.6 : 0;
      const edge = [124,205,255,215];
      pixels.push({offset: (y*w+x)*4, row: Math.floor((90-lat)*4)*1440,
        col: Math.floor((180+lon)*4), ocean: threshold < rim ? edge : ocean, ground});
    }
    draw();
  }

  function draw() {
    if (!frame) return;
    const center = 39 + elapsed / 200;
    const shift = Math.floor(center*4) % 1440;
    for (const p of pixels) {
      const index = p.row + (p.col + shift) % 1440;
      const k = index*4, j = p.offset;
      if (mask[k+3] <= 127) {
        frame.data.set(p.ocean, j);
      } else if (!p.ground) {
        frame.data[j+3] = 0;
      } else {
        // The coastline mask is finer than the texture. Avoid blue fringes on land.
        const coast = !colors || colors[k+2] > colors[k+1] * 1.3;
        frame.data[j] = (coast ? 95 : colors[k]) * p.ground + 12;
        frame.data[j+1] = (coast ? 136 : colors[k+1]) * p.ground + 23;
        frame.data[j+2] = (coast ? 76 : colors[k+2]) * p.ground + 16;
        frame.data[j+3] = 255;
      }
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
