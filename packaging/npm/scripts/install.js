#!/usr/bin/env node
// postinstall: download the milk release binary for this platform from the
// official GitHub release, verify it against the published .sha256 sidecar,
// and place it in ../libexec/. No third-party downloads — the artifact is the
// same one install.sh fetches.
//
// Environment:
//   MILK_NPM_BASE_URL  override the download base (mirror or local testing);
//                      the file "$BASE/<asset>" and "$BASE/<asset>.sha256"
//                      must be reachable. Default:
//                      https://github.com/scoutme/milk/releases/download/<tag>
'use strict';

const { createHash } = require('node:crypto');
const { chmodSync, mkdirSync, unlinkSync, writeFileSync } = require('node:fs');
const { join } = require('node:path');

const pkg = require('../package.json');

const RELEASE_TAG = (pkg.milk && pkg.milk.releaseTag) || 'v' + pkg.version;
const DEFAULT_BASE =
  'https://github.com/scoutme/milk/releases/download/' + RELEASE_TAG;

// Asset names match the GitHub release assets produced by the release
// workflow (one per supported platform).
const PLATFORM_ASSETS = {
  'linux-x64': 'milk-linux-amd64',
  'linux-arm64': 'milk-linux-arm64',
  'darwin-x64': 'milk-darwin-amd64',
  'darwin-arm64': 'milk-darwin-arm64',
  'win32-x64': 'milk-windows-amd64.exe',
};

function die(msg) {
  console.error('milkai: ' + msg);
  process.exit(1);
}

async function fetchBytes(url) {
  const resp = await fetch(url, { redirect: 'follow' });
  if (!resp.ok) {
    throw new Error('HTTP ' + resp.status + ' for ' + url);
  }
  return Buffer.from(await resp.arrayBuffer());
}

async function main() {
  const key = process.platform + '-' + process.arch;
  const asset = PLATFORM_ASSETS[key];
  if (!asset) {
    die(
      'unsupported platform ' +
        key +
        '. Supported: ' +
        Object.keys(PLATFORM_ASSETS).join(', ') +
        '.'
    );
  }

  const base = (process.env.MILK_NPM_BASE_URL || DEFAULT_BASE).replace(/\/$/, '');
  const url = base + '/' + asset;

  let body, shaText;
  try {
    body = await fetchBytes(url);
    shaText = (await fetchBytes(url + '.sha256')).toString('utf8');
  } catch (err) {
    die(
      'could not download ' + url + ' (' + err.message + ').\n' +
        'If this machine cannot reach GitHub, install milk via install.sh or\n' +
        'set MILK_NPM_BASE_URL to a mirror that serves the release assets.'
    );
  }

  // The .sha256 sidecar is `sha256sum` format: "<hex>  <filename>".
  const want = (shaText.trim().split(/\s+/)[0] || '').toLowerCase();
  const got = createHash('sha256').update(body).digest('hex');
  if (!want || want.length !== 64) {
    die('malformed .sha256 sidecar for ' + asset + ': ' + JSON.stringify(shaText.slice(0, 80)));
  }
  if (got !== want) {
    die(
      'checksum mismatch for ' + asset + ':\n  expected ' + want + '\n  got      ' + got
    );
  }

  const exe = process.platform === 'win32' ? 'milk.exe' : 'milk';
  const outDir = join(__dirname, '..', 'libexec');
  const outPath = join(outDir, exe);
  mkdirSync(outDir, { recursive: true });
  writeFileSync(outPath, body);
  if (process.platform !== 'win32') {
    chmodSync(outPath, 0o755);
  }
  // Install-channel stamp (issue #508): /update reads "<binary>.channel" and
  // routes updates to npm instead of replacing a file npm owns.
  writeFileSync(outPath + '.channel', 'channel: npm\n');
  // Best-effort temp cleanup for any earlier partial install.
  try {
    unlinkSync(outPath + '.download');
  } catch {}
  console.log('milkai: installed milk ' + RELEASE_TAG + ' (' + key + ', sha256 verified)');
}

main().catch((err) => die(err.stack || String(err)));
