#!/usr/bin/env node
'use strict';

/**
 * Postinstall: fetch the prebuilt VigilAgent MCP binary for this platform
 * into vendor/<os>-<arch>/vigilagent-mcp(.exe).
 *
 * Download sources, in order:
 *   1. $VIGILAGENT_MCP_BINARY   — explicit path (already built)
 *   2. GitHub Releases           — aniket2348823/Pre-Code releases
 *   3. (fallback)                — leave a helpful message; never fail install
 *
 * The download URL resolves to the latest release by default; pin a specific
 * version with VIGILAGENT_MCP_VERSION (e.g. "v0.0.1"). Override the source
 * repository with VIGILAGENT_MCP_REPO ("<owner>/<name>") — useful for forks
 * and for the day the project moves to its own org.
 */

const fs = require('fs');
const path = require('path');
const https = require('https');

const REPO = process.env.VIGILAGENT_MCP_REPO || 'aniket2348823/Pre-Code';

// release.yml stamps this package's version from the git tag, so package.json
// version N corresponds to release tag vN. Prefer the matching tag so that
// `npx vigilagent-mcp@0.0.1` gets the 0.0.1 binary rather than whatever is
// newest, and fall back to `latest` when that tag has no asset for this
// platform (or does not exist yet, as on a first publish).
function versionCandidates() {
  if (process.env.VIGILAGENT_MCP_VERSION) {
    return [process.env.VIGILAGENT_MCP_VERSION];
  }
  const out = [];
  try {
    const own = require('../package.json').version;
    if (own) out.push(`v${own}`);
  } catch (_) { /* fall through to latest */ }
  out.push('latest');
  return out;
}

function log(msg) {
  console.error(`[vigilagent-mcp] ${msg}`);
}

function triple() {
  const osMap = { darwin: 'darwin', linux: 'linux', win32: 'windows' };
  const archMap = { x64: 'amd64', arm64: 'arm64' };
  const osName = osMap[process.platform];
  const arch = archMap[process.arch];
  if (!osName || !arch) {
    throw new Error(`unsupported platform/arch: ${process.platform}/${process.arch}`);
  }
  return `${osName}-${arch}`;
}

// assetURL maps a version to one of GitHub's two release-asset routes. The
// floating route only accepts the literal `latest`; a real tag must use
// `releases/download/<tag>/<asset>`. Interpolating a tag into the `latest`
// slot 404s, which is why this is a branch and not one template.
function assetURL(version, assetName) {
  const assetPath = version === 'latest'
    ? `releases/latest/download/${assetName}`
    : `releases/download/${version}/${assetName}`;
  return `https://github.com/${REPO}/${assetPath}`;
}

const TIMEOUT_MS = 60000;

function fetch(url, redirectsLeft) {
  return new Promise((resolve, reject) => {
    const req = https.get(url, { headers: { 'User-Agent': 'vigilagent-mcp-installer' } }, (res) => {
      if (res.statusCode >= 300 && res.statusCode < 400 && res.headers.location && redirectsLeft > 0) {
        res.resume(); // drain
        resolve(fetch(res.headers.location, redirectsLeft - 1));
        return;
      }
      if (res.statusCode !== 200) {
        res.resume();
        reject(new Error(`HTTP ${res.statusCode}`));
        return;
      }
      resolve(res);
    });
    // Without this a stalled socket hangs `npm install` indefinitely.
    req.setTimeout(TIMEOUT_MS, () => req.destroy(new Error(`timed out after ${TIMEOUT_MS}ms`)));
    req.on('error', reject);
  });
}

async function main() {
  if (process.env.VIGILAGENT_MCP_BINARY) {
    log('VIGILAGENT_MCP_BINARY set; skipping prebuilt download.');
    return;
  }

  const t = triple();
  const exe = process.platform === 'win32' ? '.exe' : '';
  const dir = path.join(__dirname, '..', 'vendor', t);
  const dest = path.join(dir, `vigilagent-mcp${exe}`);

  if (fs.existsSync(dest)) {
    log(`Binary already present: ${dest}`);
    return;
  }

  fs.mkdirSync(dir, { recursive: true });

  // GitHub serves release assets from two distinct routes: the floating
  // `releases/latest/download/<asset>` and the pinned
  // `releases/download/<tag>/<asset>`. Interpolating a tag into the `latest`
  // slot 404s, so branch on which one we want.
  const assetName = `vigilagent-mcp-${t}${exe}`;
  const assetPath = VERSION === 'latest'
    ? `releases/latest/download/${assetName}`
    : `releases/download/${VERSION}/${assetName}`;
  const url = `https://github.com/${REPO}/${assetPath}`;
  try {
    log(`Downloading ${url}`);
    const res = await fetch(url, 3);
    const tmp = dest + '.tmp';
    await new Promise((resolve, reject) => {
      const out = fs.createWriteStream(tmp);
      res.on('error', reject); // a mid-transfer socket drop must reject, not hang
      res.pipe(out);
      out.on('finish', resolve);
      out.on('error', reject);
    });
    fs.renameSync(tmp, dest);
    if (process.platform !== 'win32') {
      try { fs.chmodSync(dest, 0o755); } catch (_) { /* ignore */ }
    }
    log(`Installed binary: ${dest}`);
  } catch (err) {
    try { fs.unlinkSync(dest + '.tmp'); } catch (_) { /* ignore */ }
    log(`Could not download the prebuilt binary (${err.message}).`);
    log(`Tried: ${url}`);
    log(`Cause is usually one of: no release published for ${VERSION} yet, no asset`);
    log(`built for ${t}, or a wrong source repo (override with VIGILAGENT_MCP_REPO).`);
    log('Otherwise build from source (see README) and set VIGILAGENT_MCP_BINARY.');
  }
}

main().catch(() => process.exit(0)); // never fail `npm install`
