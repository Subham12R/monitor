import land from "./land.js";

const rad = Math.PI / 180;

// Keep approximately equal dot spacing at all latitudes. Test the geographic
// mask once so the same points travel around the sphere on every frame.
function continents(rows) {
  const map = document.createElement("canvas");
  map.width = 1440;
  map.height = 720;
  const atlas = map.getContext("2d");
  atlas.fill(new Path2D(land), "evenodd");
  const mask = atlas.getImageData(0, 0, map.width, map.height).data;
  const points = [];
  for (let row = 0; row < rows; row++) {
    const lat = (row + 0.5) / rows * Math.PI - Math.PI / 2;
    const radius = Math.cos(lat);
    const count = Math.round(2 * rows * radius);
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
  let dots = [], width, height, radius, rows;
  const reduced = matchMedia("(prefers-reduced-motion: reduce)");
  let visible = false, raf, last = 0, elapsed = 0;
  const tilt = -19 * rad;
  const sin = Math.sin(tilt), cos = Math.cos(tilt);

  function draw() {
    if (!width || !height) return;
    const angle = 35 * rad + elapsed * Math.PI / 72000;
    const ca = Math.cos(angle), sa = Math.sin(angle);
    const ink = getComputedStyle(canvas).color;
    ctx.clearRect(0, 0, width, height);
    ctx.save();
    ctx.translate(width / 2, radius + 18);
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
    for (let lat = -60; lat <= 60; lat += 15) line(lat * rad, 0, 0, rad, 360);
    for (let lon = 0; lon < 360; lon += 15) line(-Math.PI/2, lon * rad - angle, rad, 0, 180);
    ctx.stroke();

    ctx.globalAlpha = 0.88;
    ctx.beginPath();
    for (const [x, y, z] of dots) {
      const depth = z * ca + x * sa;
      const face = depth * cos + y * sin;
      if (face <= 0) continue;
      const px = radius * (x * ca - z * sa);
      const py = radius * (depth * sin - y * cos);
      if (py + radius + 18 > height + 2) continue;
      const r = 0.62 + 0.69 * face;
      ctx.moveTo(px + r, py);
      ctx.arc(px, py, r, 0, Math.PI * 2);
    }
    ctx.fill();
    ctx.restore();
  }

  function resize() {
    const ratio = Math.min(3, window.devicePixelRatio || 1);
    width = canvas.clientWidth;
    height = canvas.clientHeight;
    radius = Math.max(height, width * 0.54);
    const density = Math.max(90, Math.round(radius / 16) * 10);
    if (density !== rows) {
      rows = density;
      dots = continents(rows);
    }
    canvas.width = Math.round(width * ratio);
    canvas.height = Math.round(height * ratio);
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
