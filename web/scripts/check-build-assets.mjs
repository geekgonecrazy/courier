// Fails the build if any asset reachable from index.html is missing from
// build/. Why this matters: `make web` copies build/ into webfs/dist where
// it's EMBEDDED into the server binary. A partial dist deploys fine but
// breaks silently — missing chunks 404 at runtime, and worse, the new
// service worker's precache install fails on the 404, so it never activates
// and every installed PWA is stuck on the old version.
//
// Walks the real module graph: index.html → entry chunks → nodes → chunks,
// following relative imports and CSS/manifest references.
import { readFileSync, existsSync } from 'node:fs';
import { join, dirname, normalize } from 'node:path';

const root = 'build';
const seen = new Set();
const queue = ['index.html', 'service-worker.js', 'manifest.webmanifest'];

// String literals that name another build asset, e.g. from"../chunks/x.js",
// import("./nodes/3.js"), src="/_app/immutable/...". Only relative or
// root-absolute refs that end in a known asset extension are followed.
const REF_RE = /"(\.{1,2}\/[A-Za-z0-9._/-]+\.(?:js|css|webmanifest))"|(?:src|href)="(\/[A-Za-z0-9._/-]+\.(?:js|css|png|svg|webp|ico|webmanifest))"|url\(\s*["']?(\.[A-Za-z0-9._/-]+\.(?:css|woff2?|png|svg))["']?\s*\)/g;

function resolve(fromRel, ref) {
  if (ref.startsWith('/')) return ref.slice(1);
  const parts = normalize(join(dirname(fromRel), ref));
  return parts.replace(/\\/g, '/').replace(/^\.\//, '');
}

let missing = [];
while (queue.length) {
  const rel = queue.pop();
  if (seen.has(rel)) continue;
  seen.add(rel);
  const path = join(root, rel);
  if (!existsSync(path)) {
    missing.push(rel);
    continue;
  }
  if (rel.endsWith('.js') || rel.endsWith('.css') || rel.endsWith('.html')) {
    const content = readFileSync(path, 'utf8');
    for (const m of content.matchAll(REF_RE)) {
      const ref = m[1] ?? m[2] ?? m[3];
      if (ref) queue.push(resolve(rel, ref));
    }
  } else if (rel.endsWith('.webmanifest')) {
    try {
      const manifest = JSON.parse(readFileSync(path, 'utf8'));
      for (const icon of manifest.icons ?? []) {
        if (icon.src?.startsWith('/')) queue.push(icon.src.slice(1));
      }
    } catch {
      // malformed manifest isn't a missing asset
    }
  }
}

if (missing.length) {
  console.error(`web build incomplete — ${missing.length} referenced asset(s) missing:`);
  for (const m of missing.slice(0, 20)) console.error(`  ${m}`);
  process.exit(1);
}
console.log(`web build ok — ${seen.size} assets checked`);
