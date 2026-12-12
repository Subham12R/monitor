module.exports = {
  apps: [
    { name: "cycoder-api", script: "./apps.cjs", args: "api", env: { PORT: 4001 } },
    { name: "orge-api", script: "./apps.cjs", args: "api", env: { PORT: 4002 } },
    { name: "queue-worker", script: "./apps.cjs", args: "worker" },
    { name: "flaky-cron", script: "./apps.cjs", args: "flaky", restart_delay: 3000 },
    { name: "report-builder", script: "./apps.cjs", args: "worker" }, // stopped by dev/up.sh to show red
  ],
};
