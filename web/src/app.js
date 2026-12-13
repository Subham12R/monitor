// Source for web/app.js: bundled with ui-sdk by web/build (npm run build).
import "@ui-sdk/web/dialog"
import "@ui-sdk/web/command"
import "@ui-sdk/web/switch"
import "@ui-sdk/web/popover"
import "@ui-sdk/web/tooltip"
import "@ui-sdk/web/select"
import "@ui-sdk/web/segmented-control"
import { toast as showToast } from "@ui-sdk/web/toast"
import { formatShortcut, registerShortcut } from "@ui-sdk/web"
import "./globe.js"
import sprite from "./icons.svg"

(() => {
  const POLL_MS = 15000;
  const HISTORY_TTL = 60 * 1000;
  const SVGNS = "http://www.w3.org/2000/svg";
  const $ = (id) => document.getElementById(id);
  const store = {
    get: (k, d) => { try { const v = localStorage.getItem(k); return v == null ? d : JSON.parse(v); } catch { return d; } },
    set: (k, v) => { try { localStorage.setItem(k, JSON.stringify(v)); } catch { /* private mode */ } },
  };

  // Rune glass icons, from our own bundle (not markup from the network).
  const spriteDoc = new DOMParser().parseFromString(sprite, "image/svg+xml");
  document.body.prepend(document.importNode(spriteDoc.documentElement, true));

  const openGroups = new Set();
  const closedGroups = new Set();         // groups the user collapsed by hand
  const history = new Map();              // "id|metric|range" -> {at, data}
  let detailState = null;                 // {id, metric, range}
  let data = null;
  let lastOk = 0;
  let imageUpdateMap = new Map();
  let softwareTab = "runtimes";
  let pkgScope = "upgradable";
  let pkgQuery = "";
  let allPackagesCache = { checked: -1, list: null, loading: false, error: false };
  let checkInFlight = false;
  let wasPendingCheck = false;
  let checkDoneUntil = 0;
  let checkErrorUntil = 0;
  let checkStartedAt = 0;
  let checkTimer = null;
  let fastPollTimer = null;
  let markReadFlashUntil = 0;
  const csrfToken = document.querySelector('meta[name="csrf-token"]')?.content || "";
  const page = document.querySelector(".page");
  const reducedMotion = matchMedia("(prefers-reduced-motion: reduce)");
  function reveal(el, delay = 0) {
    if (!el || reducedMotion.matches) return;
    el.animate([{ opacity: 0, transform: "translateY(4px)" }, { opacity: 1, transform: "translateY(0)" }],
      { duration: 280, delay, easing: "ease-out", fill: "backwards" });
  }

  // ---------- DOM helpers (no innerHTML: names come from containers and config) ----------
  function build(ns, tag, attrs, children) {
    const el = ns ? document.createElementNS(ns, tag) : document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (v == null || v === false) continue;
      if (k === "class") el.setAttribute("class", v);
      else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
      else el.setAttribute(k, v === true ? "" : String(v));
    }
    for (const c of children.flat(Infinity)) {
      if (c == null || c === false) continue;
      el.append(c instanceof Node ? c : document.createTextNode(String(c)));
    }
    return el;
  }
  const h = (tag, attrs, ...kids) => build(null, tag, attrs, kids);
  const s = (tag, attrs, ...kids) => build(SVGNS, tag, attrs, kids);
  const activate = (fn) => ({
    role: "button", tabindex: "0", onclick: fn,
    onkeydown: (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); fn(e); } },
  });

  // ---------- formatting ----------
  const num = (v, d = 0) => (v == null || Number.isNaN(v) ? "–" : Number(v).toFixed(d));
  const pct = (v, d = 0) => (v == null ? "–" : `${num(v, d)}%`);
  function mb(v) {
    if (v == null) return "–";
    return v >= 1024 ? `${num(v / 1024, 1)} GB` : `${num(v, v < 10 ? 1 : 0)} MB`;
  }
  function bytes(v) {
    if (v == null) return "–";
    const u = ["B", "KB", "MB", "GB"];
    let i = 0;
    while (v >= 1024 && i < u.length - 1) { v /= 1024; i++; }
    return `${num(v, v < 10 && i ? 1 : 0)} ${u[i]}`;
  }
  const rate = (v) => (v == null ? "–" : `${bytes(v)}/s`);
  function dur(sec) {
    if (sec == null) return "–";
    sec = Math.max(0, Math.round(sec));
    const d = Math.floor(sec / 86400), hr = Math.floor((sec % 86400) / 3600), m = Math.floor((sec % 3600) / 60);
    if (d) return `${d}d ${hr}h`;
    if (hr) return `${hr}h ${m}m`;
    if (m) return `${m}m`;
    return `${sec}s`;
  }
  function clock(ts, withSeconds) {
    const d = new Date(ts * 1000);
    const opts = { hour: "2-digit", minute: "2-digit" };
    if (withSeconds) opts.second = "2-digit";
    const t = d.toLocaleTimeString([], opts);
    return d.toDateString() === new Date().toDateString() ? t
      : `${d.toLocaleDateString([], { month: "short", day: "numeric" })}, ${t}`;
  }
  function ago(ts) {
    const s = Date.now() / 1000 - ts;
    if (s < 60) return "just now";
    if (s < 3600) return `${Math.floor(s / 60)} min ago`;
    if (s < 86400) return `${Math.floor(s / 3600)} h ago`;
    return clock(ts);
  }
  const dayLabel = (ts) => new Date(ts * 1000).toLocaleDateString([], { weekday: "short", month: "short", day: "numeric" });
  const shortDate = (iso) => (iso ? new Date(iso).toLocaleDateString([], { year: "numeric", month: "short", day: "numeric" }) : "–");
  function uptimeText(u) {
    if (u == null) return "no data";
    if (u >= 99.995) return "100% uptime";
    return `${u >= 99 ? num(u, 2) : num(u, 1)}% uptime`;
  }
  const LEVEL_WORD = { green: "Operational", yellow: "Degraded", red: "Down", "": "Unknown" };

  // ---------- metrics: label, unit, formatter ----------
  const ms = (v) => (v == null ? "–" : `${num(v, v < 10 ? 1 : 0)} ms`);
  const plain = (d = 0) => (v) => num(v, d);
  const METRICS = {
    latency_ms: ["Latency", "ms", ms], dns_ms: ["DNS lookup", "ms", ms], connect_ms: ["TCP connect", "ms", ms],
    tls_ms: ["TLS handshake", "ms", ms], ttfb_ms: ["Time to first byte", "ms", ms], handshake_ms: ["Handshake", "ms", ms],
    code: ["Status code", "", plain()], bytes: ["Response size", "bytes", bytes],
    rps: ["Requests / s", "req/s", plain(1)], requests: ["Requests (total)", "", plain()],
    active: ["Active connections", "", plain()], reading: ["Reading", "", plain()], writing: ["Writing", "", plain()], waiting: ["Waiting", "", plain()],
    cpu_pct: ["CPU", "%", (v) => pct(v, 1)], mem_mb: ["Memory", "MB", mb], mem_pct: ["Memory of limit", "%", (v) => pct(v, 1)],
    mem_limit_mb: ["Memory ceiling", "MB", mb], pids: ["PIDs", "", plain()],
    disk_read_bps: ["Disk read", "B/s", rate], disk_write_bps: ["Disk write", "B/s", rate],
    restarts: ["Restarts", "", plain()], connections: ["Connections", "", plain()], clients: ["Clients", "", plain()],
    rooms: ["Rooms", "", plain()], participants: ["Participants", "", plain()], packet_loss: ["Packet loss", "%", (v) => pct(v, 2)],
    jitter: ["Jitter", "µs", plain()], days_left: ["Certificate days left", "days", plain()], cert_days: ["Certificate days left", "days", plain()],
    cpu: ["CPU", "%", (v) => pct(v, 1)], ram: ["RAM", "%", (v) => pct(v, 1)], disk: ["Disk", "%", (v) => pct(v, 1)],
    load1: ["Load 1 min", "", plain(2)], load5: ["Load 5 min", "", plain(2)], load15: ["Load 15 min", "", plain(2)],
    net_in_bps: ["Network in", "B/s", rate], net_out_bps: ["Network out", "B/s", rate], disk_free_gb: ["Disk free", "GB", plain(1)],
  };
  const PRIMARY = { host: "cpu", docker: "cpu_pct", http: "latency_ms", pm2: "mem_mb", postgres: "latency_ms", mongo: "latency_ms",
    redis: "latency_ms", nginx: "active", livekit: "participants", tls: "days_left" };
  const fmtMetric = (k, v) => (METRICS[k] ? METRICS[k][2](v) : num(v, 2));
  const chartable = (c) => Object.keys(METRICS).filter((k) => c.metrics && c.metrics[k] != null);

  // ---------- key metric per kind ----------
  function keyMetric(c) {
    const m = c.metrics || {}, i = c.info || {};
    switch (c.kind) {
      case "http": return m.latency_ms != null ? `${ms(m.latency_ms)}${m.code ? ` · ${num(m.code)}` : ""}` : "";
      case "docker":
        if (i.state && i.state !== "running") return i.state;
        return "";
      case "pm2":
        if (i.status && i.status !== "online") return i.status;
        return `CPU ${pct(m.cpu_pct)} · ${mb(m.mem_mb)}`;
      case "postgres": case "mongo":
        return m.latency_ms != null ? `${ms(m.latency_ms)} · ${num(m.connections)}${m.max_connections ? `/${num(m.max_connections)}` : ""} conns` : "";
      case "redis": return m.latency_ms != null ? `${ms(m.latency_ms)} · ${num(m.clients)} clients · ${mb(m.mem_mb)}` : "";
      case "nginx": return `${num(m.active)} active · ${num(m.rps, 1)} req/s`;
      case "livekit": return `${num(m.rooms)} rooms · ${num(m.participants)} participants${m.packet_loss != null ? ` · ${num(m.packet_loss, 1)}% loss` : ""}`;
      default: return "";
    }
  }

  // ---------- tooltip ----------
  const tip = $("tip");
  function showTip(e, lines) {
    tip.replaceChildren(...lines.map((l, i) => h("div", { class: i === 0 ? "tip-title" : "" }, l)));
    tip.hidden = false;
    const r = e.currentTarget.getBoundingClientRect();
    const tw = tip.offsetWidth, th = tip.offsetHeight;
    let x = r.left + r.width / 2 - tw / 2;
    x = Math.max(8, Math.min(x, window.innerWidth - tw - 8));
    let y = r.top - th - 8;
    if (y < 8) y = r.bottom + 8;
    tip.style.left = `${x}px`;
    tip.style.top = `${y}px`;
  }
  const hideTip = () => { tip.hidden = true; };

  // ---------- small pieces ----------
  const icon = (name, cls = "") => s("svg", { class: `ic ${cls}`.trim(), "aria-hidden": "true" }, s("use", { href: `#i-${name}` }));
  const LEVEL_ICON = { green: "ok", yellow: "warn", red: "down" };
  const statusIcon = (level) => s("svg", { class: `ic sicon st lvl-${level || "none"}`, role: "img", "aria-label": LEVEL_WORD[level || ""] },
    s("use", { href: `#i-${LEVEL_ICON[level] || "unknown"}` }));
  const KIND_ICON = { host: "server", docker: "box", http: "globe", pm2: "console", postgres: "server", mongo: "server",
    redis: "zap", nginx: "cloud", livekit: "video", tls: "shield", version: "code" };
  // Real product logos (sprite symbols #b-*) where a check is about a specific product.
  const logo = (name, cls = "") => s("svg", { class: `ic logo ${cls}`.trim(), "aria-hidden": "true" }, s("use", { href: `#b-${name}` }));
  const KIND_BRAND = { docker: "docker", pm2: "pm2", postgres: "postgres", redis: "redis", mongo: "mongo", nginx: "nginx", livekit: "livekit" };
  const KIND_LABEL = { host: "Server", docker: "Docker", http: "HTTP", pm2: "PM2", postgres: "PostgreSQL", redis: "Redis",
    mongo: "MongoDB", nginx: "NGINX", livekit: "LiveKit", tls: "TLS", version: "Version" };
  const kindIcon = (kind) => (KIND_BRAND[kind] ? logo(KIND_BRAND[kind]) : icon(KIND_ICON[kind] || "info"));
  const VERSION_BRAND = { node: "node", python: "python", go: "go", pm2: "pm2", nginx: "nginx", bun: "bun", java: "java", php: "php", docker: "docker" };
  const VERSION_LABEL = { node: "Node.js", python: "Python", go: "Go", pm2: "PM2", nginx: "NGINX", bun: "Bun", java: "Java", php: "PHP", docker: "Docker Engine" };
  const OS_BRAND = { ubuntu: "ubuntu", debian: "debian", macos: "macos", alpine: "alpine" };
  const OS_LABEL = { ubuntu: "Ubuntu", debian: "Debian", macos: "macOS", alpine: "Alpine Linux", centos: "CentOS", rocky: "Rocky Linux",
    almalinux: "AlmaLinux", fedora: "Fedora", amazon: "Amazon Linux", rhel: "Red Hat Enterprise Linux" };

  function pqBadge(info) {
    if (!info || !info.post_quantum) return null;
    return info.post_quantum === "yes"
      ? h("span", { class: "chip chip-pq", title: `Post-quantum key exchange: ${info.key_exchange}` }, s("svg", { viewBox: "0 0 24 24", "aria-hidden": "true", fill: "none", stroke: "currentColor", "stroke-width": 1.6 },
          [0,60,120].map(angle => s("ellipse", { cx: 12, cy: 12, rx: 10.7, ry: 4, transform: `rotate(${angle} 12 12)` })),
          s("circle", { cx: 12, cy: 12, r: 1.25, fill: "currentColor" })),
        "Post-quantum encrypted")
      : h("span", { class: "chip", title: `Classical key exchange: ${info.key_exchange}` }, icon("shield-off"), "no PQ");
  }

  function dayBars(days) {
    return h("div", { class: "bars", role: "img", "aria-label": "Daily status for the last 90 days" },
      (days || []).map((d) => {
        const lines = [dayLabel(d.day)];
        if (!d.total) lines.push("No data");
        else {
          lines.push(`${num(d.uptime, d.uptime >= 99.995 ? 0 : 2)}% uptime`);
          if (d.red) lines.push(`Down ~${dur(d.red * 15)}`);       // one poll = 15 s
          if (d.yellow) lines.push(`Degraded ~${dur(d.yellow * 15)}`);
          if (!d.red && !d.yellow) lines.push("No incidents");
        }
        return h("span", {
          class: `bar lvl-${d.level || "none"}`, tabindex: "0",
          onmouseenter: (e) => showTip(e, lines), onmouseleave: hideTip, onfocus: (e) => showTip(e, lines), onblur: hideTip,
        });
      }));
  }

  function sparkline(points, w = 120, ht = 28) {
    const vals = (points || []).map((p) => p.v).filter((v) => v != null);
    if (vals.length < 2) return h("span", { class: "spark spark-empty" });
    let lo = Math.min(...vals), hi = Math.max(...vals);
    if (hi === lo) { hi += 1; lo = Math.max(0, lo - 1); }
    const n = points.length;
    let d = "", pen = false;
    points.forEach((p, i) => {
      if (p.v == null) { pen = false; return; }
      const x = (i / (n - 1)) * w;
      const y = ht - 2 - ((p.v - lo) / (hi - lo)) * (ht - 4);
      d += `${pen ? "L" : "M"}${x.toFixed(1)},${y.toFixed(1)}`;
      pen = true;
    });
    return s("svg", { class: "spark", viewBox: `0 0 ${w} ${ht}`, preserveAspectRatio: "none", "aria-hidden": "true" }, s("path", { d }));
  }

  function chart(points, metric, range) {
    const W = 720, H = 180, PL = 52, PB = 22, PT = 8;
    const vals = points.map((p) => p.v).filter((v) => v != null);
    if (!vals.length) return h("p", { class: "muted chart-empty" }, "No data in this range yet.");
    let hi = Math.max(...vals), lo = Math.min(0, ...vals);
    if (hi === lo) hi = lo + 1;
    const n = points.length, cw = (W - PL) / n;
    const X = (i) => PL + i * cw + cw / 2;
    const Y = (v) => PT + (H - PT - PB) * (1 - (v - lo) / (hi - lo));
    const kids = [];
    points.forEach((p, i) => {
      if (p.l === "red" || p.l === "yellow")
        kids.push(s("rect", { class: `band lvl-${p.l}`, x: PL + i * cw, y: PT, width: cw + 0.5, height: H - PT - PB }));
    });
    [hi, (hi + lo) / 2, lo].forEach((v) => {
      kids.push(s("line", { class: "grid", x1: PL, x2: W, y1: Y(v), y2: Y(v) }));
      kids.push(s("text", { class: "axis", x: PL - 6, y: Y(v) + 4, "text-anchor": "end" }, fmtMetric(metric, v)));
    });
    // x labels: days for 7d, hours otherwise
    const every = range === "7d" ? 24 : range === "24h" ? 36 : 10;
    points.forEach((p, i) => {
      const dt = new Date(p.t * 1000);
      const mark = range === "7d" ? dt.getHours() === 0 : i % every === 0 && i > 0;
      if (!mark) return;
      kids.push(s("line", { class: "grid grid-day", x1: X(i), x2: X(i), y1: PT, y2: H - PB }));
      if (X(i) < W - 30) kids.push(s("text", { class: "axis", x: X(i) + 3, y: H - 6 },
        range === "7d" ? dt.toLocaleDateString([], { weekday: "short" }) : dt.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })));
    });
    let d = "", pen = false;
    points.forEach((p, i) => {
      if (p.v == null) { pen = false; return; }
      d += `${pen ? "L" : "M"}${X(i).toFixed(1)},${Y(p.v).toFixed(1)}`;
      pen = true;
    });
    kids.push(s("path", { class: "chart-line", d }));
    points.forEach((p, i) => {
      const prev = points[i - 1], next = points[i + 1];
      if (p.v != null && (!prev || prev.v == null) && (!next || next.v == null))
        kids.push(s("circle", { class: "chart-dot", cx: X(i), cy: Y(p.v), r: 2.5 }));
    });
    // hover readout
    const hover = s("g", { class: "hover" });
    const svg = s("svg", { viewBox: `0 0 ${W} ${H}`, role: "img", "aria-label": `${(METRICS[metric] || [metric])[0]} over ${range}` }, kids, hover);
    svg.addEventListener("mousemove", (e) => {
      const r = svg.getBoundingClientRect();
      const x = ((e.clientX - r.left) / r.width) * W;
      const i = Math.max(0, Math.min(n - 1, Math.floor((x - PL) / cw)));
      const p = points[i];
      hover.replaceChildren();
      if (!p || p.v == null) return;
      hover.append(s("line", { class: "hover-line", x1: X(i), x2: X(i), y1: PT, y2: H - PB }), s("circle", { class: "chart-dot", cx: X(i), cy: Y(p.v), r: 3.5 }));
      const label = `${fmtMetric(metric, p.v)} · ${clock(p.t)}`;
      const tx = Math.min(Math.max(X(i), PL + 70), W - 70);
      hover.append(s("text", { class: "hover-text", x: tx, y: PT + 12, "text-anchor": "middle" }, label));
    });
    svg.addEventListener("mouseleave", () => hover.replaceChildren());
    return h("figure", { class: "chart" }, svg);
  }

  // ---------- detail panel: every metric, 1h / 24h / 7d ----------
  function openDetail(c) {
    if (detailState && detailState.id === c.id) detailState = null;
    else detailState = { id: c.id, metric: PRIMARY[c.kind] && c.metrics[PRIMARY[c.kind]] != null ? PRIMARY[c.kind] : chartable(c)[0] || "", range: "24h" };
    render();
    if (detailState) reveal(document.querySelector(".detail"));
  }

  function waterfall(m) {
    const parts = [["dns_ms", "DNS"], ["connect_ms", "Connect"], ["tls_ms", "TLS"], ["ttfb_ms", "Server"]].filter(([k]) => m[k] != null);
    if (!parts.length || !m.latency_ms) return null;
    const total = m.latency_ms;
    const used = parts.reduce((a, [k]) => a + m[k], 0);
    const rest = Math.max(0, total - used);
    const segs = [...parts.map(([k, l]) => [l, m[k]]), ["Download", rest]];
    return h("div", { class: "waterfall" },
      h("div", { class: "wf-bar" }, segs.map(([l, v], i) => {
        const seg = h("span", { class: `wf-seg wf-${i}`, title: `${l}: ${ms(v)}` });
        seg.style.flexGrow = String(Math.max(v, total * 0.01));
        return seg;
      })),
      h("div", { class: "wf-legend" }, segs.map(([l, v], i) => h("span", {}, h("i", { class: `wf-seg wf-${i}` }), `${l} ${ms(v)}`))));
  }

  function detail(c) {
    const st = detailState;
    const key = `${c.id}|${st.metric}|${st.range}`;
    const cached = history.get(key);
    const box = h("div", { class: "detail", onclick: (e) => e.stopPropagation() });
    const metrics = chartable(c);

    // The controls are ui-sdk elements; reuse them across polls so focus and the
    // sliding indicator survive the 15 s re-render. Only the live values change.
    const barKey = `${c.id}|${metrics.join(",")}`;
    if (st.barKey !== barKey) {
      st.barKey = barKey;
      st.bar = h("div", { class: "detail-bar" },
        h("ui-segmented-control", { class: "seg", "aria-label": "Time range", "default-value": st.range,
          onvaluechange: (e) => { if (e.detail.value) { st.range = e.detail.value; render(); } } },
          h("ui-segmented-control-indicator", { class: "seg-indicator" }),
          ["1h", "24h", "7d"].map((r) => h("ui-segmented-control-item", { class: "seg-item", value: r }, r))),
        h("ui-segmented-control", { class: "metric-chips", "aria-label": "Metric", "default-value": st.metric,
          onvaluechange: (e) => { if (e.detail.value) { st.metric = e.detail.value; render(); } } },
          metrics.map((k) => h("ui-segmented-control-item", { class: "mchip", value: k },
            METRICS[k][0], h("b", { "data-metric": k }, fmtMetric(k, c.metrics[k]))))));
    } else {
      for (const b of st.bar.querySelectorAll("b[data-metric]")) b.textContent = fmtMetric(b.dataset.metric, c.metrics[b.dataset.metric]);
    }
    box.append(st.bar);

    if (cached) {
      const stt = cached.data.stats || {};
      box.append(h("div", { class: "stats" },
        [["Availability", stt.availability != null ? pct(stt.availability, stt.availability >= 99.995 ? 0 : 2) : "–"],
          ["Min", fmtMetric(st.metric, stt.min)], ["Avg", fmtMetric(st.metric, stt.avg)], ["p50", fmtMetric(st.metric, stt.p50)],
          ["p95", fmtMetric(st.metric, stt.p95)], ["Max", fmtMetric(st.metric, stt.max)]]
          .map(([l, v]) => h("div", { class: "stat" }, h("span", { class: "muted" }, l), h("strong", {}, v)))));
      box.append(chart(cached.data.points || [], st.metric, st.range));
    } else {
      box.append(h("div", { class: "skeleton chart-skeleton", role: "status" },
        h("span", { class: "sr-only" }, "Loading history…"), h("i"), h("i"), h("i")));
    }
    if (c.kind === "http") box.append(waterfall(c.metrics || {}));

    const facts = Object.entries(c.info || {}).filter(([k]) => !["project"].includes(k));
    if (facts.length) box.append(h("dl", { class: "facts" }, facts.map(([k, v]) => [h("dt", {}, k.replace(/_/g, " ")), h("dd", {}, v)])));

    if (!cached || Date.now() - cached.at > HISTORY_TTL) {
      const q = new URLSearchParams({ target: c.id, metric: st.metric, range: st.range });
      fetch(`/api/history?${q}`, { credentials: "same-origin", redirect: "manual" })
        .then((r) => (r.ok ? r.json() : Promise.reject(r.status)))
        .then((j) => {
          const first = !history.has(key);
          history.set(key, { at: Date.now(), data: j });
          if (detailState === st && key === `${st.id}|${st.metric}|${st.range}`) {
            render();
            if (first) reveal(document.querySelector(".detail .chart"));
          }
        })
        .catch(() => {
          box.querySelector(".chart-skeleton")?.replaceWith(h("p", { class: "muted chart-empty" }, "History unavailable. Retrying on the next refresh."));
        });
    }
    return box;
  }

  function containerUsage(m) {
    const cell = (label, value, hint) => h("span", { title: hint }, label, h("b", {}, value));
    const pair = (a, b) => `${rate(a)} / ${rate(b)}`;
    return h("div", { class: "container-usage" },
      cell("CPU", pct(m.cpu_pct, 1), "100% equals one CPU core"),
      cell("Memory", [mb(m.mem_mb), m.mem_limit_mb != null ? ` / ${mb(m.mem_limit_mb)}` : ""],
        "Working set / Docker memory limit (host memory if unlimited)"),
      cell("Network in / out", pair(m.net_in_bps, m.net_out_bps), "Received / sent per second"),
      cell("Disk read / write", pair(m.disk_read_bps, m.disk_write_bps), "Block device reads / writes per second"),
      cell("PIDs", num(m.pids), "Processes and threads"));
  }

  function component(c) {
    const open = detailState && detailState.id === c.id;
    const usage = c.kind === "docker" && c.info?.state === "running";
    const restarts = c.metrics && c.metrics.restarts;
    const imgUpd = c.kind === "docker" ? imageUpdateMap.get(c.name) : null;
    return h("div", { class: `comp${open ? " open" : ""}`, "data-id": c.id },
      h("div", { class: "comp-row", "aria-expanded": String(open), ...activate(() => openDetail(c)) },
        h("div", { class: "comp-main" },
          statusIcon(c.level),
          h("span", { class: "comp-name", title: c.name }, c.name),
          h("span", { class: "comp-kind" }, kindIcon(c.kind), KIND_LABEL[c.kind] || c.kind),
          imgUpd?.status === "Tag changed"
            ? h("span", { class: "chip chip-blue", title: imgUpd.update_digest ? `New digest: ${imgUpd.update_digest}` : "Registry tag digest changed" }, "Update available")
            : null,
          restarts ? h("span", { class: "chip", title: "Restart count" }, icon("history"), num(restarts)) : null,
          pqBadge(c.info),
          usage ? null : h("span", { class: "comp-metric" }, keyMetric(c)),
          sparkline(c.spark),
          h("span", { class: "uptime" }, uptimeText(c.uptime))),
        usage ? containerUsage(c.metrics || {}) : null,
        c.level !== "green" && c.reason
          ? h("div", { class: `comp-reason lvl-${c.level}` }, `${LEVEL_WORD[c.level]} since ${clock(c.since)} · ${c.reason}`) : null,
        dayBars(c.days)),
      open ? detail(c) : null);
  }

  function groupRow(g) {
    const open = openGroups.has(g.name);
    const toggle = () => {
      if (open) { openGroups.delete(g.name); closedGroups.add(g.name); }
      else { openGroups.add(g.name); closedGroups.delete(g.name); }
      render();
    };
    const n = g.components.length;
    const bad = g.components.filter((c) => c.level !== "green").length;
    const kinds = new Set(g.components.map((c) => c.kind));
    const groupLogo = kinds.size === 1 ? KIND_BRAND[[...kinds][0]] : null;
    return h("div", { class: `group${open ? " open" : ""}` },
      h("div", { class: "group-row" },
        h("div", { class: "group-head" },
          statusIcon(g.level),
          groupLogo ? logo(groupLogo, "group-logo") : null,
          h("span", { class: "group-name" }, g.name),
          h("button", { class: "linkish", type: "button", "aria-expanded": String(open), onclick: toggle },
            `${n} ${n === 1 ? "service" : "services"}`, bad ? ` · ${bad} need${bad === 1 ? "s" : ""} attention` : "", h("span", { class: "chev", "aria-hidden": "true" })),
          h("span", { class: "uptime" }, uptimeText(g.uptime))),
        dayBars(g.days)),
      open ? h("div", { class: "comps" }, g.components.map(component)) : null);
  }

  function gauge(label, value, max, text, level) {
    const r = 34, c = 2 * Math.PI * r;
    const frac = value == null ? 0 : Math.max(0, Math.min(1, value / max));
    return h("div", { class: "gauge" },
      h("div", { class: "gauge-ring" },
        s("svg", { viewBox: "0 0 80 80", "aria-hidden": "true" },
          s("circle", { class: "ring-bg", cx: 40, cy: 40, r }),
          s("circle", { class: `ring-fg lvl-${level}`, cx: 40, cy: 40, r, "stroke-dasharray": `${(frac * c).toFixed(1)} ${c.toFixed(1)}`, transform: "rotate(-90 40 40)" })),
        h("span", { class: "gauge-val" }, text)),
      h("span", { class: "gauge-label" }, label));
  }
  const lvl = (v, y, r) => (v == null ? "none" : v > r ? "red" : v > y ? "yellow" : "green");

  function renderHost(host) {
    const el = $("host");
    if (!host) { el.replaceChildren(h("p", { class: "muted pad" }, "Host metrics are turned off.")); return; }
    const m = host.metrics || {};
    const cores = m.cores || 1;
    const open = detailState && detailState.id === host.id;
    const upd = data?.updates;
    el.dataset.id = host.id;
    el.replaceChildren(
      h("div", { class: "panel-head" },
        h("h2", {}, statusIcon(host.level), "Server"),
        h("span", { class: "muted" }, host.level === "green" ? "Healthy" : host.reason),
        h("button", { class: "btn btn-small", type: "button", "aria-expanded": String(open), onclick: () => openDetail(host) }, icon("history"), open ? "Hide history" : "History")),
      h("div", { class: "host-body" },
        h("div", { class: "gauges" },
          gauge("CPU", m.cpu, 100, pct(m.cpu), lvl(m.cpu, 90, 101)),
          gauge("RAM", m.ram, 100, pct(m.ram), lvl(m.ram, 85, 95)),
          gauge("Disk", m.disk, 100, pct(m.disk), lvl(m.disk, 80, 90)),
          gauge("Load", m.load1, cores * 2, num(m.load1, 2), lvl(m.load5 / cores, 1.5, 99))),
        h("dl", { class: "host-facts" },
          h("dt", {}, icon("clock"), "Uptime"), h("dd", {}, dur(m.uptime_s)),
          h("dt", {}, icon("wifi"), "Network in / out"), h("dd", {}, `${rate(m.net_in_bps)} / ${rate(m.net_out_bps)}`),
          h("dt", {}, icon("zap"), "Load 1 / 5 / 15"), h("dd", {}, `${num(m.load1, 2)} / ${num(m.load5, 2)} / ${num(m.load15, 2)} on ${num(cores)} cores`),
          h("dt", {}, icon("disk"), "Disk free"), h("dd", {}, m.disk_free_gb != null ? `${num(m.disk_free_gb, 1)} GB` : "–"),
          upd?.available && upd.kernel
            ? [h("dt", {}, icon("server"), "Kernel"), h("dd", {}, upd.kernel, upd.reboot ? h("span", { class: "chip chip-yellow chip-inline" }, "Reboot required") : null)]
            : null,
          h("dt", {}, icon("chart"), "CPU, last 24 h"), h("dd", {}, sparkline(host.spark, 140, 24)))),
      ...(open ? [detail(host)] : []));
  }

  function renderReboot(u) {
    const el = $("reboot-banner");
    if (!u || !u.reboot) {
      el.hidden = true;
      el.replaceChildren();
      return;
    }
    const reasons = u.reasons || [];
    el.hidden = false;
    el.replaceChildren(
      statusIcon("yellow"),
      h("div", { class: "reboot-text" },
        h("div", { class: "reboot-title" },
          h("strong", {}, "Ubuntu reboot required"),
          u.kernel ? h("span", { class: "chip" }, `Kernel ${u.kernel}`) : null,
          ...reasons.slice(0, 5).map((r) => h("span", { class: "chip chip-yellow" }, r)),
          reasons.length > 5 ? h("span", { class: "muted" }, `+${reasons.length - 5} more`) : null),
        h("div", { class: "muted reboot-sub" }, "Manual reboot needed — updates and restarts are never run automatically.")));
  }

  function renderCerts(list) {
    const el = $("certs");
    if (!list.length) { el.replaceChildren(h("p", { class: "muted pad" }, "No domains to check yet. Add them under tls.domains in monitor.yaml.")); return; }
    el.replaceChildren(...list.map((c) => {
      const i = c.info || {}, m = c.metrics || {};
      const open = detailState && detailState.id === c.id;
      return h("div", { class: `cert${open ? " open" : ""}`, "data-id": c.id },
        h("div", { class: "cert-row", "aria-expanded": String(open), ...activate(() => openDetail(c)) },
          statusIcon(c.level),
          h("span", { class: "cert-name" }, c.name),
          pqBadge(i),
          i.tls_version ? h("span", { class: "chip" }, i.tls_version) : null,
          h("span", { class: "cert-meta muted" },
            c.level === "red" && !m.days_left ? c.reason : `${i.issuer || ""}${i.key ? ` · ${i.key}` : ""}`),
          h("span", { class: `cert-days lvl-${c.level}` }, m.days_left != null ? `${num(m.days_left)} days left` : "–")),
        open ? detail(c) : null);
    }));
  }

  async function loadAllPackages() {
    const checked = data?.updates?.checked || 0;
    if (allPackagesCache.loading) return;
    if (allPackagesCache.list && allPackagesCache.checked === checked) return;
    allPackagesCache.loading = true;
    allPackagesCache.error = false;
    if (data) renderVersions(data);
    try {
      const res = await fetch("/api/packages", { credentials: "same-origin", redirect: "manual", headers: { Accept: "application/json" } });
      if (res.type === "opaqueredirect" || res.status === 401) { location.href = "/login"; return; }
      if (!res.ok) throw new Error(String(res.status));
      const j = await res.json();
      allPackagesCache = { checked: j.checked || checked, list: j.packages || [], loading: false, error: false };
    } catch {
      allPackagesCache.loading = false;
      allPackagesCache.error = true;
    }
    if (data) renderVersions(data);
  }

  function switchSoftwareTab(tab) {
    if (!tab) return;
    softwareTab = tab;
    const tabs = $("software-tabs");
    if (tabs && tabs.value !== tab) tabs.value = tab;
    if (softwareTab === "packages" && pkgScope === "all") loadAllPackages();
    if (data) renderVersions(data);
  }

  function scheduleHeaderReset(ms) {
    if (checkTimer) clearTimeout(checkTimer);
    checkTimer = setTimeout(() => {
      checkTimer = null;
      if (data) renderUpdatesHeader(data.updates);
    }, ms);
  }

  function setFastPoll(active) {
    if (active && !fastPollTimer) {
      fastPollTimer = setInterval(() => {
        if (!document.hidden) refresh();
      }, 5000);
    } else if (!active && fastPollTimer) {
      clearInterval(fastPollTimer);
      fastPollTimer = null;
    }
  }

  function renderUpdatesHeader(u) {
    const meta = $("updates-meta");
    if (u && u.available && u.checked) {
      meta.textContent = `Checked ${ago(u.checked)}`;
      const parts = [`Host scan: ${clock(u.checked, true)}`];
      if (u.indexes) parts.push(`APT indexes: ${clock(u.indexes, true)}`);
      if (u.errors && u.errors.length) parts.push(`Scan errors: ${u.errors.join(", ")}`);
      meta.title = parts.join(" · ");
    } else {
      meta.textContent = "Ubuntu APT and endoflife.date";
      meta.removeAttribute("title");
    }

    if (wasPendingCheck && u && !u.pending_check) {
      checkDoneUntil = Date.now() + 3500;
      scheduleHeaderReset(3600);
      showToast({ title: "Software & image check complete", type: "success", duration: 4000 });
    }
    wasPendingCheck = Boolean(u?.pending_check);
    setFastPoll(Boolean(u?.pending_check));

    const nowMs = Date.now();
    let btnState = "idle";
    let btnLabel = "Check now";
    if (checkInFlight) {
      btnState = "requesting";
      btnLabel = "Requesting…";
    } else if (u?.pending_check) {
      btnState = "pending";
      btnLabel = "Scanning…";
    } else if (nowMs < checkDoneUntil) {
      btnState = "done";
      btnLabel = "Checked";
    } else if (nowMs < checkErrorUntil) {
      btnState = "error";
      btnLabel = "Try again";
    }

    const btn = $("check-now");
    btn.disabled = btnState === "requesting" || btnState === "pending";
    btn.dataset.state = btnState;
    btn.setAttribute("aria-busy", String(btnState === "requesting" || btnState === "pending"));
    $("check-now-label").textContent = btnLabel;

    const prog = $("check-progress");
    const progText = $("check-progress-text");
    if (btnState === "requesting" || btnState === "pending") {
      prog.hidden = false;
      if (btnState === "requesting") {
        progText.textContent = "Requesting fresh scan…";
      } else {
        const secs = checkStartedAt ? Math.max(1, Math.round((nowMs - checkStartedAt) / 1000)) : 0;
        progText.textContent = secs > 0
          ? `Scanning packages & container digests on host (${secs}s) — usually completes within a minute…`
          : "Scanning packages & container digests on host — usually completes within a minute…";
      }
    } else {
      prog.hidden = true;
      progText.textContent = "";
    }

    const setBadge = (id, count, sec) => {
      const b = $(id);
      if (!count) { b.hidden = true; b.textContent = ""; b.className = "tab-badge"; return; }
      b.hidden = false;
      b.textContent = String(count);
      b.className = sec ? "tab-badge sec" : "tab-badge";
    };
    setBadge("tab-badge-packages", u?.available ? u.packages_upgradable : 0, (u?.packages_security || 0) > 0);
    setBadge("tab-badge-images", u?.available ? u.images_changed : 0, false);
    setBadge("tab-badge-history", u?.available ? (u.history || []).length : 0, false);

    const sumEl = $("updates-summary");
    if (!u || !u.available) { sumEl.replaceChildren(); return; }
    const chips = [];
    const chipBtn = (cls, label, tab, title) => h("button", {
      type: "button",
      class: `chip chip-btn ${cls}`.trim(),
      title: title || `Open ${tab}`,
      onclick: () => switchSoftwareTab(tab),
    }, label);
    if (u.packages_security > 0) chips.push(chipBtn("chip-red", `${u.packages_security} security`, "packages", "View security updates"));
    const regular = Math.max(0, (u.packages_upgradable || 0) - (u.packages_security || 0));
    if (regular > 0) chips.push(chipBtn("chip-blue", `${regular} ${regular === 1 ? "package" : "packages"}`, "packages", "View upgradable packages"));
    if (u.packages_held > 0) chips.push(chipBtn("", `${u.packages_held} held`, "packages", "View held packages"));
    if (u.images_changed > 0) chips.push(chipBtn("chip-blue", `${u.images_changed} ${u.images_changed === 1 ? "image" : "images"}`, "images", "View changed Docker images"));
    if (u.images_unavailable > 0) chips.push(chipBtn("chip-yellow", `${u.images_unavailable} unverified`, "images", "View unverified container images"));
    if (!chips.length) chips.push(h("span", { class: "chip chip-green" }, "Up to date"));
    sumEl.replaceChildren(...chips);
  }

  async function triggerUpdateCheck() {
    if (checkInFlight) return;
    checkInFlight = true;
    checkStartedAt = Date.now();
    checkDoneUntil = 0;
    checkErrorUntil = 0;
    if (data) renderUpdatesHeader(data.updates);
    try {
      const res = await fetch("/api/updates/check", {
        method: "POST",
        credentials: "same-origin",
        redirect: "manual",
        headers: { "X-CSRF-Token": csrfToken, Accept: "application/json" },
      });
      if (res.type === "opaqueredirect" || res.status === 401) { location.href = "/login"; return; }
      const body = await res.json().catch(() => ({}));
      if (res.status === 429) {
        checkErrorUntil = Date.now() + 2500;
        scheduleHeaderReset(2600);
        showToast({ title: "Check already requested", description: body.error || "Wait a few seconds before checking again.", type: "warning", duration: 5000 });
        return;
      }
      if (!res.ok) throw new Error(body.error || String(res.status));
      if (!body.queued) {
        checkDoneUntil = Date.now() + 3500;
        scheduleHeaderReset(3600);
      }
      showToast({
        title: body.queued ? "Update check requested" : "Runtimes refreshed",
        description: body.queued ? "Host package and image scan runs within a minute." : "Runtime versions and EOL data refreshed.",
        type: "info",
        duration: 5000,
      });
      await refresh();
    } catch (err) {
      checkErrorUntil = Date.now() + 2500;
      scheduleHeaderReset(2600);
      showToast({ title: "Update check failed", description: err.message || "Could not request check.", type: "error", duration: 6000 });
    } finally {
      checkInFlight = false;
      if (data) renderUpdatesHeader(data.updates);
    }
  }

  function setupSoftware() {
    $("software-tabs").addEventListener("valuechange", (e) => {
      if (!e.detail.value) { e.preventDefault(); return; }
      softwareTab = e.detail.value;
      if (softwareTab === "packages" && pkgScope === "all") loadAllPackages();
      if (data) renderVersions(data);
    });
    $("pkg-scope").addEventListener("valuechange", (e) => {
      if (!e.detail.value) { e.preventDefault(); return; }
      pkgScope = e.detail.value;
      if (pkgScope === "all") loadAllPackages();
      if (data) renderVersions(data);
    });
    $("pkg-search").addEventListener("input", (e) => {
      pkgQuery = e.target.value.trim().toLowerCase();
      if (pkgScope === "all" && !allPackagesCache.list) loadAllPackages();
      if (data) renderVersions(data);
    });
    $("check-now").addEventListener("click", triggerUpdateCheck);
  }

  function renderRuntimesTable(el, d) {
    const rows = [...(d.versions || [])];
    // database server versions come from their own checks
    for (const g of d.groups || []) for (const c of g.components)
      if (["postgres", "redis", "mongo"].includes(c.kind) && c.info && c.info.version)
        rows.push({ id: `${c.id}#v`, name: c.name, db: c.kind, info: c.info, metrics: c.metrics,
          level: c.metrics && c.metrics.eol_days != null && c.metrics.eol_days < 60 ? "yellow" : "green" });
    if (!rows.length) { el.replaceChildren(h("p", { class: "muted pad" }, "No runtimes found on this machine.")); return; }
    el.replaceChildren(h("table", { class: "vtable" },
      h("thead", {}, h("tr", {}, ["Software", "Installed", "Latest release", "End of life", "Status"].map((t) => h("th", {}, t)))),
      h("tbody", {}, rows.map((v) => {
        const i = v.info || {}, m = v.metrics || {};
        let status;
        if (m.eol_days != null && m.eol_days < 0) status = h("span", { class: "chip chip-red" }, "End of life");
        else if (m.eol_days != null && m.eol_days < 60) status = h("span", { class: "chip chip-yellow" }, `EOL in ${num(m.eol_days)} d`);
        else if (i.update) status = h("span", { class: "chip chip-blue" }, `Update → ${i.update}`);
        else if (i.source === "Ubuntu APT") status = h("span", { class: "chip chip-green", title: "Matches the candidate in the host’s local APT cache" }, "APT current");
        else if (i.latest) status = h("span", { class: "chip chip-green" }, "Up to date");
        else status = h("span", { class: "muted" }, i.eol && i.eol.startsWith("checking") ? "Checking…" : i.eol || "–");
        let name, brand;
        if (v.db) { name = h("span", {}, KIND_LABEL[v.db], h("span", { class: "muted" }, ` · ${v.name}`)); brand = KIND_BRAND[v.db]; }
        else if (v.name === "os") { name = OS_LABEL[i.platform] || i.platform || "Operating system"; brand = OS_BRAND[i.platform] || "linux"; }
        else { name = VERSION_LABEL[v.name] || v.name; brand = VERSION_BRAND[v.name]; }
        return h("tr", { title: i.command || (i.kernel ? `Kernel ${i.kernel} · ${i.arch || ""}` : "") },
          h("td", {}, h("span", { class: "sw" }, statusIcon(v.level), brand ? logo(brand) : icon("code"), name,
            i.lts === "yes" ? h("span", { class: "chip chip-lts" }, "LTS") : null)),
          h("td", { class: "mono" }, i.version || "–"),
          h("td", { class: "mono" }, i.latest || "–"),
          h("td", {}, i.eol && /^\d{4}-/.test(i.eol) ? shortDate(i.eol) : i.eol || "–"),
          h("td", {}, status));
      }))));
  }

  function renderPackagesTable(el, u) {
    const counts = $("pkg-counts");
    if (!u || !u.available) {
      counts.textContent = "";
      el.replaceChildren(h("p", { class: "muted pad" }, "Host package inventory is not available yet. Run deploy/host-snapshot.sh on the host to collect APT packages."));
      return;
    }
    const countParts = [`${u.packages_total} installed`, `${u.packages_upgradable} upgradable`];
    if (u.packages_security > 0) countParts.push(`${u.packages_security} security`);
    counts.textContent = countParts.join(" · ");

    if (pkgScope === "all" && allPackagesCache.checked !== u.checked && !allPackagesCache.loading && !allPackagesCache.error) {
      loadAllPackages();
    }
    if (pkgScope === "all" && allPackagesCache.loading && !allPackagesCache.list) {
      el.replaceChildren(h("p", { class: "muted pad" }, "Loading installed packages…"));
      return;
    }
    if (pkgScope === "all" && allPackagesCache.error && !allPackagesCache.list) {
      el.replaceChildren(h("p", { class: "muted pad" }, "Could not load full package list. Showing upgradable packages instead."));
    }
    const source = pkgScope === "all" && allPackagesCache.list ? allPackagesCache.list : (u.packages || []);
    const filtered = pkgQuery
      ? source.filter((p) => p.name.toLowerCase().includes(pkgQuery) || (p.version || "").toLowerCase().includes(pkgQuery) || (p.update || "").toLowerCase().includes(pkgQuery))
      : source;
    if (!filtered.length) {
      if (pkgQuery) {
        el.replaceChildren(h("div", { class: "empty-row pad" },
          h("span", { class: "muted" }, `No packages match "${pkgQuery}".`),
          h("button", {
            type: "button",
            class: "btn btn-small",
            onclick: () => {
              pkgQuery = "";
              $("pkg-search").value = "";
              renderVersions(data);
              $("pkg-search").focus();
            },
          }, "Clear filter")));
        return;
      }
      const msg = pkgScope === "upgradable"
        ? `All ${u.packages_total} installed APT packages are up to date.`
        : "No installed APT packages reported.";
      el.replaceChildren(h("p", { class: "muted pad" }, msg));
      return;
    }
    const LIMIT = 120;
    const shown = filtered.slice(0, LIMIT);
    el.replaceChildren(
      h("table", { class: "vtable pkg-table" },
        h("thead", {}, h("tr", {}, ["Package", "Installed", "Available", "Status"].map((t) => h("th", {}, t)))),
        h("tbody", {}, shown.map((p) => {
          let chip;
          if (p.security) chip = h("span", { class: "chip chip-red" }, "Security");
          else if (p.held) chip = h("span", { class: "chip chip-yellow" }, "Held");
          else if (p.update) chip = h("span", { class: "chip chip-blue" }, "Update");
          else chip = h("span", { class: "chip chip-green" }, "Current");
          return h("tr", {},
            h("td", {}, h("span", { class: "sw" }, statusIcon(p.security ? "yellow" : "green"), h("span", { class: "mono" }, p.name))),
            h("td", { class: "mono" }, p.version || "–"),
            h("td", { class: "mono" }, p.update || "–"),
            h("td", {}, chip));
        }))),
      ...(filtered.length > LIMIT
        ? [h("div", { class: "table-foot muted" }, `Showing ${LIMIT} of ${filtered.length} packages — type to filter.`)]
        : []));
  }

  function renderImagesTable(el, u) {
    if (!u || !u.available) {
      el.replaceChildren(h("p", { class: "muted pad" }, "Docker image status is not available yet. Run deploy/host-snapshot.sh on the host to inspect deployed images."));
      return;
    }
    const list = u.images || [];
    if (!list.length) {
      el.replaceChildren(h("p", { class: "muted pad" }, "No running containers found in the host snapshot."));
      return;
    }
    el.replaceChildren(h("table", { class: "vtable img-table" },
      h("thead", {}, h("tr", {}, ["Container", "Image", "Running", "Status", "Checked"].map((t) => h("th", {}, t)))),
      h("tbody", {}, list.map((im) => {
        let lvl = "green", chip;
        if (im.status === "Tag changed") {
          lvl = "yellow";
          chip = h("span", { class: "chip chip-blue", title: im.update_digest ? `New digest: ${im.update_digest}` : "Registry tag digest changed" },
            im.update ? `Update → ${im.update}` : "Tag changed");
        } else if (im.status === "Current") {
          chip = h("span", { class: "chip chip-green" }, "Current");
        } else if (im.status === "Unavailable") {
          lvl = "yellow";
          chip = h("span", { class: "chip chip-yellow", title: "Registry lookup failed (private image or rate limit) — retries every hour" }, "Unavailable");
        } else {
          chip = h("span", { class: "chip" }, im.status || "–");
        }
        return h("tr", {},
          h("td", {}, h("span", { class: "sw" }, statusIcon(lvl), logo("docker"), im.container)),
          h("td", { class: "mono" }, im.ref || "–"),
          h("td", { class: "mono" }, im.version || "–"),
          h("td", {}, chip),
          h("td", { class: "muted", title: im.checked ? clock(im.checked, true) : undefined }, im.checked ? ago(im.checked) : "–"));
      }))));
  }

  function renderHistoryTable(el, u) {
    if (!u || !u.available) {
      el.replaceChildren(h("p", { class: "muted pad" }, "Update history is not available yet."));
      return;
    }
    const list = u.history || [];
    if (!list.length) {
      el.replaceChildren(h("p", { class: "muted pad" }, "No package, image or runtime changes recorded yet."));
      return;
    }
    el.replaceChildren(h("table", { class: "vtable hist-table" },
      h("thead", {}, h("tr", {}, ["When", "Type", "Name", "Change"].map((t) => h("th", {}, t)))),
      h("tbody", {}, list.map((ev) => {
        let actionChip, detail;
        if (!ev.old && ev.new) {
          actionChip = h("span", { class: "chip chip-green" }, "Installed");
          detail = ev.new;
        } else if (ev.old && !ev.new) {
          actionChip = h("span", { class: "chip chip-red" }, "Removed");
          detail = ev.old;
        } else {
          actionChip = h("span", { class: "chip chip-blue" }, "Updated");
          detail = `${ev.old} → ${ev.new}`;
        }
        return h("tr", {},
          h("td", { class: "muted", title: clock(ev.ts, true) }, ago(ev.ts)),
          h("td", {}, h("span", { class: "sw" }, actionChip, h("span", { class: "chip" }, ev.group))),
          h("td", { class: "mono" }, ev.name),
          h("td", { class: "mono" }, detail));
      }))));
  }

  function renderVersions(d) {
    const u = d.updates;
    renderUpdatesHeader(u);
    $("pkg-toolbar").hidden = softwareTab !== "packages";
    const el = $("versions");
    switch (softwareTab) {
      case "packages": renderPackagesTable(el, u); break;
      case "images": renderImagesTable(el, u); break;
      case "history": renderHistoryTable(el, u); break;
      default: renderRuntimesTable(el, d); break;
    }
  }

  function renderBanner(d) {
    const o = d.overall;
    const b = $("banner");
    b.className = `banner lvl-${o.level || "unknown"}`;
    let title, sub;
    if (!o.total) { title = "Checking your services…"; sub = "First results arrive within 15 seconds."; }
    else if (o.level === "green") { title = "All systems operational"; sub = `All ${o.total} checks are healthy.`; }
    else {
      const parts = [];
      if (o.red) parts.push(`${o.red} down`);
      if (o.yellow) parts.push(`${o.yellow} degraded`);
      parts.push(`${o.total - o.issues} healthy`);
      title = o.red ? `${o.red} ${o.red === 1 ? "service is" : "services are"} down` : `${o.yellow} ${o.yellow === 1 ? "service is" : "services are"} degraded`;
      sub = `${parts.join(" · ")}.`;
    }
    $("banner-title").textContent = title;
    $("banner-icon").setAttribute("href", `#i-${o.total ? LEVEL_ICON[o.level] || "unknown" : "unknown"}`);
    $("banner-sub").textContent = o.total ? `${sub} Updated ${d.polled ? clock(d.polled, true) : "–"}, refreshing every 15 s.` : sub;
    document.title = o.level === "green" ? "Monitor · operational" : o.total ? `(${o.issues}) Monitor` : "Monitor";
  }

  function renderIncidents(list) {
    const el = $("incidents");
    if (!list || !list.length) { el.replaceChildren(h("li", { class: "muted empty" }, "No incidents in the last 7 days.")); return; }
    el.replaceChildren(...list.map((i) =>
      h("li", { class: "incident", title: i.reason },
        statusIcon(i.ended ? "green" : i.level),
        h("span", { class: "inc-text" },
          h("strong", {}, i.name), ` went ${i.level}, ${clock(i.started)}`,
          i.ended ? `, recovered ${clock(i.ended)} (${dur(i.ended - i.started)})` : " · ongoing"),
        i.reason ? h("span", { class: "inc-reason" }, i.reason) : null)));
  }

  function renderFooter(d) {
    $("footer").textContent = `Monitor ${d.version} · running since ${clock(d.deployed)}`;
  }

  // ---------- activity & notifications ----------
  const EVENT_ICON = { down: "down", recovery: "ok", degraded: "warn", restart: "history", deploy: "send", appeared: "sparkle",
    gone: "trash", login: "fingerprint", lockout: "lock", update: "sparkle", reboot: "alert" };
  const TOAST_TYPE = { down: "error", lockout: "error", recovery: "success", degraded: "warning", restart: "warning", update: "info", reboot: "warning" };
  const PROBLEM_KINDS = new Set(["down", "recovery", "lockout", "login", "reboot"]);
  let seen = store.get("monitor-seen", 0);
  let notified = store.get("monitor-notified", null);

  function renderActivity(list) {
    const unread = list.filter((e) => e.id > seen).length;
    const badge = $("bell-count");
    badge.hidden = unread === 0;
    badge.textContent = unread > 99 ? "99+" : String(unread);
    $("bell").setAttribute("aria-label", `Activity, ${unread} unread`);
    const markBtn = $("mark-read");
    if (markBtn) {
      const flashing = Date.now() < markReadFlashUntil;
      markBtn.disabled = unread === 0 && !flashing;
      markBtn.replaceChildren(icon("checks"), flashing ? " All read" : " Mark all read");
    }
    $("activity-list").replaceChildren(...(list.length ? list.map((e) =>
      h("li", { class: `ev ev-${e.kind}${e.id > seen ? " unread" : ""}` },
        h("span", { class: "ev-icon" }, icon(EVENT_ICON[e.kind] || "info")),
        h("span", { class: "ev-text" }, e.message),
        h("time", { class: "muted", datetime: new Date(e.ts * 1000).toISOString(), title: clock(e.ts, true) }, ago(e.ts))))
      : [h("li", { class: "muted empty" }, "No activity yet. Outages, recoveries, deploys and sign-ins show up here.")]));
  }

  // "flaky-cron is down: status waiting restart" -> title "flaky-cron is down",
  // description "Status waiting restart · 05:04:38", plus a View action that jumps to it.
  function toast(e) {
    const msg = e.message || "";
    const cut = msg.indexOf(": ");
    const title = cut > 0 ? msg.slice(0, cut) : msg;
    let detail = cut > 0 ? msg.slice(cut + 2) : "";
    if (detail) detail = detail[0].toUpperCase() + detail.slice(1);
    const when = e.ts ? clock(e.ts, true) : "";
    const target = e.target && allTargets().some(({ c }) => c.id === e.target) ? e.target : null;
    const problem = e.kind === "down" || e.kind === "lockout";
    showToast({
      title,
      description: [detail, when].filter(Boolean).join(" · ") || undefined,
      type: TOAST_TYPE[e.kind] || (e.kind === "summary" ? "default" : "info"),
      duration: problem ? 12000 : 6000,
      action: target ? { label: "View", onAction: () => jumpTo(target) }
        : e.kind === "summary" ? { label: "Open", onAction: () => { $("activity").open = true; } } : undefined,
    });
  }

  function notifyNew(list) {
    const maxId = list.reduce((a, e) => Math.max(a, e.id), 0);
    if (notified == null) { notified = maxId; store.set("monitor-notified", notified); return; } // no flood on first visit
    const filter = store.get("monitor-notify-filter", "problems");
    const fresh = list.filter((e) => e.id > notified).reverse();
    notified = Math.max(notified, maxId);
    store.set("monitor-notified", notified);
    if (filter === "none") return;
    const wanted = fresh.filter((e) => filter === "all" || PROBLEM_KINDS.has(e.kind));
    // A burst (e.g. after the page was asleep) collapses into one summary instead of a wall of toasts.
    const MAX = 3;
    if (wanted.length > MAX) {
      const extra = wanted.length - (MAX - 1);
      toast({ kind: "summary", message: `${extra} more events. Open the bell to see them all.` });
    }
    for (const e of wanted.slice(-(wanted.length > MAX ? MAX - 1 : MAX))) {
      toast(e);
      if (store.get("monitor-desktop", false) && "Notification" in window && Notification.permission === "granted") {
        try { new Notification(`Monitor · ${e.kind}`, { body: e.message, tag: `monitor-${e.id}` }); } catch { /* some browsers need a service worker */ }
      }
    }
  }

  function setupActivity() {
    // ui-popover handles opening, dismissal, focus and placement.
    $("mark-read").addEventListener("click", () => {
      seen = (data && data.activity && data.activity[0] && data.activity[0].id) || seen;
      store.set("monitor-seen", seen);
      markReadFlashUntil = Date.now() + 1500;
      renderActivity((data && data.activity) || []);
      setTimeout(() => { if (data) renderActivity(data.activity || []); }, 1550);
    });
    const desk = $("desktop");
    const canNotify = "Notification" in window;
    desk.checked = store.get("monitor-desktop", false) && canNotify && Notification.permission === "granted";
    desk.disabled = !canNotify;
    desk.addEventListener("checkedchange", (e) => {
      if (e.detail.value && Notification.permission !== "granted") {
        e.preventDefault(); // turn on only once the browser grants permission
        Notification.requestPermission().then((p) => {
          if (p === "granted") { desk.checked = true; store.set("monitor-desktop", true); }
        });
        return;
      }
      store.set("monitor-desktop", e.detail.value);
    });
    const filter = $("notify-filter");
    const applyFilter = (v) => $("bell-icon").setAttribute("href", v === "none" ? "#i-bell-off" : "#i-bell");
    filter.value = store.get("monitor-notify-filter", "problems");
    applyFilter(filter.value);
    filter.addEventListener("valuechange", (e) => {
      if (!e.detail.value) { e.preventDefault(); return; } // always keep one choice
      store.set("monitor-notify-filter", e.detail.value);
      applyFilter(e.detail.value);
    });
  }

  // ---------- command palette (ui-command in a ui-dialog, ⌘K / Ctrl+K) ----------
  function allTargets() {
    if (!data) return [];
    const out = [];
    if (data.host) out.push({ c: data.host, group: "Host" });
    for (const g of data.groups || []) for (const c of g.components) out.push({ c, group: g.name });
    for (const c of data.tls || []) out.push({ c, group: "Certificates" });
    return out;
  }

  const ACTIONS = [
    { value: "act:theme", label: "Switch light / dark theme", icon: "moon", run: () => setTheme(document.documentElement.dataset.theme === "dark" ? "light" : "dark") },
    { value: "act:check", label: "Check for updates now", icon: "history", run: triggerUpdateCheck },
    { value: "act:activity", label: "Open activity", icon: "bell", run: () => { $("activity").open = true; } },
    { value: "act:read", label: "Mark all activity read", icon: "checks", run: () => $("mark-read").click() },
    { value: "act:expand", label: "Expand all groups", icon: "eye", run: () => { (data.groups || []).forEach((g) => { openGroups.add(g.name); closedGroups.delete(g.name); }); render(); } },
    { value: "act:collapse", label: "Collapse all groups", icon: "sliders", run: () => { (data.groups || []).forEach((g) => { openGroups.delete(g.name); closedGroups.add(g.name); }); detailState = null; render(); } },
    { value: "act:top", label: "Back to top", icon: "chart", run: () => window.scrollTo({ top: 0, behavior: "smooth" }) },
  ];

  function fillCommands() {
    const item = (value, label, iconEl, meta, keywords) =>
      h("ui-command-item", { class: "cmd-item", value, label, keywords: keywords.filter(Boolean).join(",") },
        h("ui-command-item-icon", { class: "cmd-icon" }, iconEl),
        h("span", { class: "cmd-label" }, label),
        meta ? h("span", { class: "cmd-meta" }, meta) : null);
    const group = (label, items) => items.length
      ? h("ui-command-group", { class: "cmd-group" }, h("ui-command-group-label", { class: "cmd-group-label" }, label), items) : null;
    const targets = allTargets();
    const problems = targets.filter(({ c }) => c.level === "red" || c.level === "yellow");
    const toItem = ({ c, group: g }) => item(`go:${c.id}`, c.name, statusIcon(c.level),
      `${g} · ${KIND_LABEL[c.kind] || c.kind}${c.level !== "green" && c.reason ? ` · ${c.reason}` : ""}`, [c.kind, KIND_LABEL[c.kind], g, LEVEL_WORD[c.level || ""], c.id]);
    $("command-list").replaceChildren(...[
      group("Needs attention", problems.map(toItem)),
      group("Services", targets.filter((t) => t.c.kind !== "tls" && !problems.includes(t)).map(toItem)),
      group("Certificates", targets.filter((t) => t.c.kind === "tls" && !problems.includes(t)).map(toItem)),
      group("Actions", ACTIONS.map((a) => item(a.value, a.label, icon(a.icon), null, []))),
    ].filter(Boolean));
  }

  function jumpTo(id) {
    const t = allTargets().find(({ c }) => c.id === id);
    if (!t) return;
    const g = (data.groups || []).find((gr) => gr.components.some((c) => c.id === id));
    if (g) { openGroups.add(g.name); closedGroups.delete(g.name); }
    if (!detailState || detailState.id !== id) openDetail(t.c); else render();
    requestAnimationFrame(() => {
      const el = document.querySelector(`[data-id="${CSS.escape(id)}"]`);
      if (!el) return;
      el.scrollIntoView({ block: "center", behavior: "smooth" });
      el.classList.add("flash");
      setTimeout(() => el.classList.remove("flash"), 1600);
    });
  }

  // Shortcut hint as separate keycaps: ⌘ K on Apple platforms, Ctrl K elsewhere.
  function keycaps(shortcut) {
    const text = formatShortcut(shortcut).replace(/[\u2066-\u2069]/g, "");
    const parts = text.includes("+") ? text.split("+") : [...text];
    return parts.filter(Boolean).map((k) => h("kbd", { class: "key" }, k));
  }

  function setupPalette() {
    const palette = $("palette");
    $("search-keys").replaceChildren(...keycaps("mod+k"));
    palette.addEventListener("openchange", (e) => { if (e.detail.value) fillCommands(); });
    // "/" also opens search (outside text fields), like most dashboards.
    registerShortcut("/", () => { if (!palette.open) { fillCommands(); palette.open = true; } }, { description: "Search" });
    $("command").addEventListener("action", (e) => {
      const v = e.detail.value || "";
      palette.open = false;
      const a = ACTIONS.find((x) => x.value === v);
      if (a) a.run();
      else if (v.startsWith("go:")) jumpTo(v.slice(3));
    });
  }

  // ---------- main render & poll ----------
  function render() {
    if (!data) return;
    hideTip();
    imageUpdateMap = new Map((data.updates?.images || []).map((im) => [im.container, im]));
    renderBanner(data);
    renderReboot(data.updates);
    renderHost(data.host);
    for (const g of data.groups || []) if (g.level !== "green" && !closedGroups.has(g.name)) openGroups.add(g.name);
    $("groups").replaceChildren(...((data.groups || []).length ? data.groups.map(groupRow) : [h("p", { class: "muted pad" }, "Nothing to watch yet. Add services to monitor.yaml.")]));
    renderCerts(data.tls || []);
    renderVersions(data);
    renderIncidents(data.incidents);
    renderActivity(data.activity || []);
    renderFooter(data);
  }

  async function refresh() {
    try {
      const res = await fetch("/api/status", { credentials: "same-origin", redirect: "manual", headers: { Accept: "application/json" } });
      if (res.type === "opaqueredirect" || res.status === 401) { location.href = "/login"; return; }
      if (!res.ok) throw new Error(String(res.status));
      data = await res.json();
      render();
      if (!lastOk) {
        page.removeAttribute("aria-busy");
        page.querySelectorAll(".banner, .panel, .footer").forEach((el, i) => reveal(el, i * 35));
      }
      lastOk = Date.now();
      notifyNew(data.activity || []);
    } catch (e) {
      if (Date.now() - lastOk > POLL_MS * 2) {
        if (!lastOk) {
          page.removeAttribute("aria-busy");
          page.querySelectorAll(".skeleton").forEach(el => el.remove());
        }
        $("banner").className = "banner lvl-unknown";
        $("banner-title").textContent = "Connection lost";
        $("banner-sub").textContent = "Can't reach Monitor, so the data below may be stale. Retrying every 15 s.";
      }
    }
  }

  // ---------- theme ----------
  const themeSwitch = $("theme");
  function setTheme(t) {
    document.documentElement.dataset.theme = t;
    themeSwitch.checked = t === "dark"; // setting the property fires no event
    store.set("monitor-theme", t);
  }
  setTheme(store.get("monitor-theme", "dark"));
  themeSwitch.addEventListener("checkedchange", (e) => setTheme(e.detail.value ? "dark" : "light"));

  setupActivity();
  setupSoftware();
  setupPalette();
  window.addEventListener("scroll", hideTip, { passive: true });
  document.addEventListener("visibilitychange", () => { if (!document.hidden) refresh(); });
  refresh();
  setInterval(() => { if (!document.hidden) refresh(); }, POLL_MS);
})();
