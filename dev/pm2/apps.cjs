// Tiny mock apps for PM2. Run with: node apps.cjs <mode>
//   api    HTTP server on PORT with /health
//   worker logs a heartbeat every 5 s
//   flaky  crashes after 25 s (PM2 restarts it, so restarts climb)
const http = require("node:http");
const mode = process.argv[2] || "api";

if (mode === "api") {
  const port = Number(process.env.PORT || 4001);
  http.createServer((req, res) => {
    if (req.url === "/health") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify({ ok: true, uptime: process.uptime() }));
      return;
    }
    res.writeHead(200);
    res.end("mock api\n");
  }).listen(port, "127.0.0.1", () => console.log(`api on ${port}`));
} else if (mode === "worker") {
  setInterval(() => console.log("worker heartbeat", new Date().toISOString()), 5000);
} else if (mode === "flaky") {
  console.log("flaky started");
  setTimeout(() => { throw new Error("flaky crashed"); }, 25000);
  setInterval(() => {}, 1000);
}
