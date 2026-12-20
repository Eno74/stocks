// Third-party notices of the web bundle. Plain JS (types in notices.d.mts) so that
// scripts/third-party-notices.mjs can import it without a TypeScript step.
import { readdirSync, readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

export const noticesFileName = 'THIRD_PARTY_NOTICES.txt';

const webDir = dirname(fileURLToPath(import.meta.url));
const nodeModules = join(webDir, 'node_modules');
const licenseFile = /^(licen[cs]e|copying|notice|patents)([.-].*)?$/i;
const rule = '='.repeat(78);

/** Build tools whose runtime helpers, not their whole package, end up in the bundle. */
const virtualOwners = [
  ['\0vite/', 'vite'],
  ['\0rolldown/', 'rolldown'],
];

/**
 * Package directory name (`react`, `@scope/name`) of a bundled module id, or null for app code.
 * @param {string} id
 * @returns {string | null}
 */
function owningPackage(id) {
  for (const [prefix, owner] of virtualOwners) if (id.startsWith(prefix)) return owner;
  const path = id.replaceAll('\\', '/');
  const at = path.lastIndexOf('/node_modules/');
  if (at < 0) return null;
  const parts = path.slice(at + '/node_modules/'.length).split('/');
  return parts[0]?.startsWith('@') ? `${parts[0]}/${parts[1]}` : (parts[0] ?? null);
}

/**
 * One bundled package: name, version, declared license, source and every license file in full.
 * Packages that list their own bundled dependencies after a "# Licenses of bundled dependencies"
 * heading (vite) keep only their own part: those dependencies are not in this bundle.
 * @param {string} name
 * @returns {import('./notices.d.mts').PackageNotice}
 */
function packageNotice(name) {
  const dir = join(nodeModules, name);
  const manifest = JSON.parse(readFileSync(join(dir, 'package.json'), 'utf8'));
  const repository = typeof manifest.repository === 'string' ? manifest.repository : manifest.repository?.url;
  const files = readdirSync(dir).filter((file) => licenseFile.test(file)).sort();
  if (files.length === 0) throw new Error(`${name}: no license file`);
  const texts = files.map((file) => {
    const text = readFileSync(join(dir, file), 'utf8').split('\n# Licenses of bundled dependencies')[0];
    return `--- ${file} ---\n${text.trim()}\n`;
  });
  return {
    name,
    version: manifest.version,
    license: manifest.license ?? 'see license file',
    source: repository ?? manifest.homepage ?? `https://www.npmjs.com/package/${name}`,
    texts,
  };
}

/**
 * Every npm package with code in the given bundled module ids, sorted by name.
 * @param {Iterable<string>} moduleIds
 */
export function bundledPackages(moduleIds) {
  const names = new Set();
  for (const id of moduleIds) {
    const name = owningPackage(id);
    if (name !== null) names.add(name);
  }
  return [...names].sort().map((name) => packageNotice(name));
}

/** Fonts kept in the repository (not npm packages): the prefix of their built files and their license. */
const fonts = [
  {
    prefix: 'StocksSansKR-',
    name: 'Stocks Sans KR (IBM Plex Sans KR, cut down and renamed)',
    version: '1.001',
    license: 'OFL-1.1',
    source: 'https://github.com/IBM/plex',
    licenseFile: 'src/assets/fonts/OFL.txt',
  },
];

/**
 * Every font whose files are among the given bundle file names.
 * @param {Iterable<string>} fileNames
 * @returns {import('./notices.d.mts').PackageNotice[]}
 */
export function bundledFonts(fileNames) {
  const names = [...fileNames].map((file) => file.slice(file.lastIndexOf('/') + 1));
  return fonts
    .filter((font) => names.some((name) => name.startsWith(font.prefix)))
    .map(({ name, version, license, source, licenseFile }) => {
      const text = readFileSync(join(webDir, licenseFile), 'utf8').trim();
      return { name, version, license, source, texts: [`--- ${licenseFile.slice(licenseFile.lastIndexOf('/') + 1)} ---\n${text}\n`] };
    });
}

/**
 * Notice blocks of the given packages, separated by rules.
 * @param {import('./notices.d.mts').PackageNotice[]} packages
 */
export function formatNotices(packages) {
  return packages
    .map((p) => [`${p.name} ${p.version}`.trim(), `License: ${p.license}`, `Source: ${p.source}`, '', ...p.texts].join('\n'))
    .join(`\n${rule}\n\n`);
}

/**
 * Emits THIRD_PARTY_NOTICES.txt next to the bundle: minification drops the packages' license comments.
 * @returns {import('vite').Plugin}
 */
export function thirdPartyNotices() {
  return {
    name: 'third-party-notices',
    apply: 'build',
    generateBundle(_options, bundle) {
      const ids = Object.values(bundle).flatMap((item) => (item.type === 'chunk' ? item.moduleIds : []));
      const header = [
        'Third-party software bundled into this web app.',
        'The app itself is MIT licensed; see LICENSE in https://github.com/Eno74/stocks.',
        '',
        rule,
        '',
      ].join('\n');
      const source = header + formatNotices([...bundledPackages(ids), ...bundledFonts(Object.keys(bundle))]);
      this.emitFile({ type: 'asset', fileName: noticesFileName, source });
    },
  };
}
