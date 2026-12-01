#!/usr/bin/env node
// milk launcher shim: executes the platform binary downloaded at install
// time by scripts/install.js. Kept minimal on purpose — the real program is
// the Go binary in ../libexec.
'use strict';

const { spawnSync } = require('node:child_process');
const { existsSync } = require('node:fs');
const { join } = require('node:path');

const exe = process.platform === 'win32' ? 'milk.exe' : 'milk';
const binPath = join(__dirname, '..', 'libexec', exe);

if (!existsSync(binPath)) {
  console.error(
    'milkai: the milk binary is not installed (postinstall did not run or failed).\n' +
      'Reinstall with: npm rebuild milkai  (or reinstall the package).'
  );
  process.exit(1);
}

const res = spawnSync(binPath, process.argv.slice(2), { stdio: 'inherit' });
if (res.error) {
  console.error('milkai: failed to run ' + binPath + ': ' + res.error.message);
  process.exit(1);
}
if (res.signal) {
  // Re-raise the signal so callers see milk's real fate (Ctrl-C, kill, …).
  process.kill(process.pid, res.signal);
  process.exit(128);
}
process.exit(res.status === null ? 1 : res.status);
