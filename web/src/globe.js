import land from "./land.js";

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
  const reduced = matchMedia("(prefers-reduced-motion: reduce)");
  const bayer = [0, 8, 2, 10, 12, 4, 14, 6, 3, 11, 1, 9, 15, 7, 13, 5];
  const rad = Math.PI / 180;
  const tilt = -13 * rad, sin = Math.sin(tilt), cos = Math.cos(tilt);
  // Decorative signal beacons, independent of the actual service locations.
  const sites = [[-122,38],[-74,41],[-46,-23],[-1,52],[28,41],[77,29],[104,1],[139,36],[151,-34]];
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
    for (let y = top; y < h; y++) for (let x = 0; x < w; x++) {
      const u = (x - w / 2) / radius, v = 1 - (y - top) / radius;
      const z = Math.sqrt(1 - u*u - v*v);
      if (!Number.isFinite(z)) continue;
      const lat = Math.asin(v*cos + z*sin) / rad;
      const lon = Math.atan2(u, z*cos - v*sin) / rad;
      const light = Math.max(0, 0.68 + 0.42*u - 0.27*z);
      const threshold = (bayer[(y%4)*4 + x%4] + 0.5) / 16;
      const rim = Math.max(0, 1 - z*5);
      const ocean = threshold < Math.min(0.85, light + 0.18) ? [14, 68+light*96, 154+light*112, 220] : [0,0,0,0];
      const ground = threshold < Math.min(0.91, light + 0.34) ? [45+light*157, 133+light*112, 255, 255] : [0,0,0,0];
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
      frame.data.set(mask[index*4+3] > 127 ? p.ground : p.ocean, p.offset);
    }
    ctx.putImageData(frame, 0, 0);
    sites.forEach(([lon,lat], i) => {
      const a = (lon-center)*rad, b = lat*rad;
      const z = Math.cos(a)*Math.cos(b);
      if (z*cos + Math.sin(b)*sin < 0.12) return;
      const x = Math.round(canvas.width/2 + radius*Math.sin(a)*Math.cos(b));
      const y = Math.round(top + radius*(1 - Math.sin(b)*cos + z*sin));
      if (y > canvas.height+10) return;
      const phase = (elapsed / 2600 + i * 0.37) % 1;
      ctx.strokeStyle = `rgba(255,255,255,${1-phase})`;
      ctx.beginPath();
      ctx.arc(x, y, 3 + 10*phase, 0, 2*Math.PI);
      ctx.stroke();
      ctx.fillStyle = "#063279";
      ctx.fillRect(x-2,y-2,5,5);
      ctx.fillStyle = "#fff";
      ctx.fillRect(x-1,y-1,3,3);
    });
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
