import land from "./land.js";

const rad = Math.PI / 180;

// Keep approximately equal dot spacing at all latitudes. Test the geographic
// mask once so the same points travel around the sphere on every frame.
function continents() {
  const map = document.createElement("canvas");
  map.width = 1440;
  map.height = 720;
  const atlas = map.getContext("2d");
  atlas.fill(new Path2D(land), "evenodd");
  const mask = atlas.getImageData(0, 0, map.width, map.height).data;
  const points = [];
  for (let row = 0; row < 120; row++) {
    const lat = (row + 0.5) / 120 * Math.PI - Math.PI / 2;
    const radius = Math.cos(lat);
    const count = Math.round(240 * radius);
    for (let col = 0; col < count; col++) {
      const u = (col + (row % 2) / 2) / count;
      const index = Math.floor(360 - lat / rad * 4) * 1440 + Math.floor(u * 1440);
      if (mask[index * 4 + 3] < 128) continue;
      const lon = (u - 0.5) * 2 * Math.PI;
      points.push([radius * Math.sin(lon), Math.sin(lat), radius * Math.cos(lon)]);
    }
  }
  return points;
}

function globe(canvas) {
  const ctx = canvas?.getContext("2d");
  if (!ctx) return;
  const dots = continents();
  const reduced = matchMedia("(prefers-reduced-motion: reduce)");
  let visible = false, raf, last = 0, elapsed = 0;
  const tilt = 12 * rad;
  const sin = Math.sin(tilt), cos = Math.cos(tilt);

  function draw() {
    const size = canvas.clientWidth;
    if (!size) return;
    const radius = size * 0.45;
    const angle = 129 * rad + elapsed * Math.PI / 51000;
    const ca = Math.cos(angle), sa = Math.sin(angle);
    const ink = getComputedStyle(canvas).color;
    ctx.clearRect(0, 0, size, size);
    ctx.save();
    ctx.translate(size / 2, size / 2);
    ctx.rotate(-0.09);
    ctx.strokeStyle = ctx.fillStyle = ink;
    ctx.lineWidth = 0.8;
    ctx.globalAlpha = 0.55;
    ctx.beginPath();
    ctx.arc(0, 0, radius, 0, Math.PI * 2);
    ctx.stroke();

    // Draw only the front-facing portions of the parallels and meridians.
    ctx.globalAlpha = 0.16;
    ctx.lineWidth = 0.65;
    ctx.beginPath();
    function line(lat, lon, dLat, dLon, count) {
      let pen = false;
      for (let i = 0; i <= count; i++, lat += dLat, lon += dLon) {
        const y = Math.sin(lat), z = Math.cos(lat) * Math.cos(lon);
        if (z * cos + y * sin < 0) { pen = false; continue; }
        const px = radius * Math.cos(lat) * Math.sin(lon);
        const py = radius * (z * sin - y * cos);
        if (pen) ctx.lineTo(px, py);
        else ctx.moveTo(px, py);
        pen = true;
      }
    }
    for (let lat = -60; lat <= 60; lat += 30) line(lat * rad, 0, 0, rad, 360);
    for (let lon = 0; lon < 360; lon += 30) line(-Math.PI/2, lon * rad - angle, rad, 0, 180);
    ctx.stroke();

    ctx.globalAlpha = 0.88;
    ctx.beginPath();
    for (const [x, y, z] of dots) {
      const depth = z * ca + x * sa;
      const face = depth * cos + y * sin;
      if (face <= 0) continue;
      const px = radius * (x * ca - z * sa);
      const py = radius * (depth * sin - y * cos);
      const r = radius * (0.0031 + 0.0036 * face);
      ctx.moveTo(px + r, py);
      ctx.arc(px, py, r, 0, Math.PI * 2);
    }
    ctx.fill();
    ctx.restore();
  }

  function resize() {
    const ratio = Math.min(3, window.devicePixelRatio || 1);
    canvas.width = canvas.height = Math.round(canvas.clientWidth * ratio);
    ctx.setTransform(ratio, 0, 0, ratio, 0, 0);
    draw();
  }
  function tick(now) {
    if (!last) last = now;
    if (now - last >= 30) {
      elapsed += Math.min(100, now - last);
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
  new MutationObserver(draw).observe(document.documentElement, { attributeFilter: ["data-theme"] });
  new IntersectionObserver(([entry]) => { visible = entry.isIntersecting; play(); }).observe(canvas);
  reduced.addEventListener("change", play);
  document.addEventListener("visibilitychange", play);
}

globe(document.getElementById("globe"));
