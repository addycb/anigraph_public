#!/usr/bin/env node
// Fails when a CSS custom property is referenced but defined nowhere in src/.
// Guards against phantom tokens — e.g. var(--color-background) when the real
// token is --color-bg — which silently resolve to nothing at runtime and only
// show up as invisible backgrounds/borders in the browser.
import { readdirSync, readFileSync } from 'node:fs';
import { join, relative } from 'node:path';
import { fileURLToPath } from 'node:url';

const SRC = fileURLToPath(new URL('../src', import.meta.url));
// Vuetify defines --v-* custom properties at runtime.
const IGNORED_PREFIXES = ['--v-'];

const files = [];
const walk = dir => {
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) walk(path);
    else if (/\.(vue|css|ts)$/.test(entry.name)) files.push(path);
  }
};
walk(SRC);

const defined = new Set();
const used = new Map(); // name -> ["file:line", ...]

for (const file of files) {
  const text = readFileSync(file, 'utf8');
  // Definitions: `--name:` at a declaration position. Only .vue/.css can
  // define custom properties (stylesheets, <style> blocks, :style bindings);
  // matching inside .ts would false-match plain object keys.
  if (/\.(vue|css)$/.test(file)) {
    for (const m of text.matchAll(/(?:^|[{;\s"'`(])(--[a-zA-Z0-9_-]+)\s*:/g)) {
      defined.add(m[1]);
    }
  }
  text.split('\n').forEach((lineText, i) => {
    for (const m of lineText.matchAll(/var\(\s*(--[a-zA-Z0-9_-]+)/g)) {
      const name = m[1];
      if (IGNORED_PREFIXES.some(p => name.startsWith(p))) continue;
      if (!used.has(name)) used.set(name, []);
      used.get(name).push(`${relative(process.cwd(), file)}:${i + 1}`);
    }
  });
}

const unknown = [...used.keys()].filter(name => !defined.has(name)).sort();
if (unknown.length === 0) {
  console.log(`check-tokens: ${used.size} custom properties referenced, all defined.`);
  process.exit(0);
}

console.error('check-tokens: references to undefined CSS custom properties:\n');
for (const name of unknown) {
  console.error(`  ${name}`);
  for (const loc of used.get(name)) console.error(`    ${loc}`);
}
console.error('\nDefine the token (src/assets/tokens.css) or fix the reference.');
process.exit(1);
