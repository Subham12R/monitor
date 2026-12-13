// Builds the dashboard's browser assets:
//   web/src/icons.svg  a sprite of the Rune glass icons and the brand logos the UI uses (bundled into app.js)
//   web/app.js         web/src/app.js + the ui-sdk components it imports, as one file
// Both outputs are committed and embedded by Go, so `go build` never needs Node.
// Run `npm run build` here after changing web/src or the icon list below.
import { writeFileSync } from "node:fs"
import { fileURLToPath } from "node:url"
import { dirname, join } from "node:path"
import { build } from "esbuild"
import { getIconById } from "runeicons"
import * as simpleIcons from "simple-icons"

const here = dirname(fileURLToPath(import.meta.url))
const web = join(here, "..")

// Sprite name -> Rune glass icon id.
const ICONS = {
  logo: "glass-chart-5-2",
  moon: "glass-moon-2",
  sun: "glass-sunrise-2",
  bell: "glass-bell-2-2",
  "bell-off": "glass-bell-off-2",
  lock: "glass-lock-1",
  search: "glass-magnifying-glass-2",
  history: "glass-history-2",
  chart: "glass-chart-4-2",
  server: "glass-server",
  shield: "glass-shield-check-1",
  "shield-off": "glass-shield-crossed-1",
  code: "glass-code",
  console: "glass-console",
  box: "glass-archive",
  globe: "glass-earth-2",
  zap: "glass-zap-2",
  cloud: "glass-cloud-2",
  video: "glass-video-2",
  clock: "glass-clock-1",
  wifi: "glass-wifi-weak-2",
  disk: "glass-floppy-disk-save",
  send: "glass-send",
  sparkle: "glass-sparkle-3-2",
  trash: "glass-trash-can-simple",
  fingerprint: "glass-finger-print-1-1",
  checks: "glass-square-check-2",
  sliders: "glass-settings-slider-hor-4",
  alert: "glass-exclamation-triangle-1",
  info: "glass-circle-info-1",
  unknown: "glass-circle-dots-center-1-2",
  eye: "glass-eye-open-1",
}

// Status icons: the same glass, with the frosted body tinted.
const STATUS = {
  ok: ["glass-circle-check-1", "#7BE3B0", "#2F9E6E"],
  warn: ["glass-exclamation-triangle-1", "#FFD580", "#D99A1E"],
  down: ["glass-circle-x-1", "#FF9A92", "#D64541"],
}

function symbol(name, iconId, tint) {
  const icon = getIconById(iconId)
  const v = icon?.variants.glass
  if (!v) throw new Error(`no glass variant for ${iconId}`)
  let markup = v.markup
    .replaceAll("\r\n", "\n") // committed output must match a rebuild on any OS (CI diffs it)
    // CSP: style-src 'self' blocks inline style attributes; mask-type is also a presentation attribute.
    .replaceAll('style="mask-type:alpha"', 'mask-type="alpha"')
    // Ids are prefixed with the icon id; make them unique per sprite symbol (a tinted copy reuses the icon).
    .replaceAll(`${iconId}--`, `i-${name}--`)
  if (/\sstyle=|<style|<script|\son[a-z]+=/i.test(markup)) throw new Error(`${iconId}: unexpected inline style or script`)
  if (tint) {
    const [light, dark] = tint
    markup = markup
      .replaceAll(/stop-color="#E3E3E[35]" stop-opacity="0\.6"/g, `stop-color="${light}" stop-opacity="0.9"`)
      .replaceAll('stop-color="#BBBBC0" stop-opacity="0.6"', `stop-color="${dark}" stop-opacity="0.9"`)
  }
  return `<symbol id="i-${name}" viewBox="${v.viewBox}">${markup}</symbol>`
}

// Real product logos (Simple Icons, CC0) for service kinds and runtimes: sprite name -> slug.
// Trademarks belong to their owners; they're used here only to label what's running.
const BRANDS = {
  docker: "docker", node: "nodedotjs", python: "python", go: "go", pm2: "pm2", nginx: "nginx",
  bun: "bun", java: "openjdk", php: "php", postgres: "postgresql", redis: "redis", mongo: "mongodb",
  livekit: "livekit", ubuntu: "ubuntu", debian: "debian", macos: "apple", alpine: "alpinelinux",
  linux: "linux", cloudflare: "cloudflare",
}

// Relative luminance of a hex colour (WCAG).
function luminance(hex) {
  const [r, g, b] = [0, 2, 4].map((i) => {
    const c = parseInt(hex.slice(i, i + 2), 16) / 255
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

function brand(name, slug) {
  const icon = simpleIcons[`si${slug[0].toUpperCase()}${slug.slice(1)}`]
  if (!icon) throw new Error(`simple-icons has no ${slug}`)
  // Near-black or near-white brand colours vanish on one of the two themes: use the text colour.
  const L = luminance(icon.hex)
  const fill = L < 0.06 || L > 0.85 ? "currentColor" : `#${icon.hex}`
  return `<symbol id="b-${name}" viewBox="0 0 24 24"><title>${icon.title}</title><path fill="${fill}" d="${icon.path}"/></symbol>`
}

const symbols = [
  ...Object.entries(ICONS).map(([name, id]) => symbol(name, id)),
  ...Object.entries(STATUS).map(([name, [id, ...tint]]) => symbol(name, id, tint)),
  ...Object.entries(BRANDS).map(([name, slug]) => brand(name, slug)),
]
const sprite = `<svg xmlns="http://www.w3.org/2000/svg" class="sprite" aria-hidden="true" focusable="false">${symbols.join("")}</svg>`
writeFileSync(join(web, "src", "icons.svg"), sprite)
// The login page can't load app.js before sign-in, so it gets the logo as a file.
// (Loaded through <img>, the SVG's own inline styles aren't subject to the page's CSP.)
const logo = getIconById(ICONS.logo).variants.glass
writeFileSync(join(web, "logo.svg"), `<svg xmlns="http://www.w3.org/2000/svg" viewBox="${logo.viewBox}">${logo.markup.replaceAll("\r\n", "\n")}</svg>`)
console.log(`icons.svg: ${Object.keys(ICONS).length + Object.keys(STATUS).length} glass icons + ${Object.keys(BRANDS).length} logos, ${(sprite.length / 1024).toFixed(0)} KB`)

const result = await build({
  entryPoints: [join(web, "src", "app.js")],
  outfile: join(web, "app.js"),
  bundle: true,
  format: "iife",
  target: "es2022",
  minify: true,
  legalComments: "eof",
  loader: { ".svg": "text", ".jpg": "dataurl" },
  nodePaths: [join(here, "node_modules")],
  define: { "process.env.NODE_ENV": '"production"' },
  metafile: true,
})
const out = Object.values(result.metafile.outputs)[0]
console.log(`app.js: ${(out.bytes / 1024).toFixed(0)} KB`)
