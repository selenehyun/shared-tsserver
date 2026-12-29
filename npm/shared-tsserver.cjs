#!/usr/bin/env node
'use strict';

const fs = require('node:fs');
const path = require('node:path');
const os = require('node:os');
const { spawn } = require('node:child_process');

const { platform, arch } = process;
if (!['darwin', 'linux'].includes(platform) || !['arm64', 'x64'].includes(arch)) {
  console.error(`shared-tsserver does not support ${platform}/${arch}.`);
  process.exit(1);
}

const name = `shared-tsserver-${platform}-${arch}`;
const version = require('../package.json').version;
const root = path.dirname(__dirname);
const nested = path.join(root, 'node_modules', name);
const sibling = path.join(path.dirname(root), name);
let binary;
try {
  const selected = fs.existsSync(nested) ? nested : sibling;
  if (selected === sibling && path.basename(path.dirname(root)) !== 'node_modules') {
    throw new Error('No installation directory');
  }
  const manifest = path.join(selected, 'package.json');
  binary = path.join(selected, 'bin/shared-tsserver');
  if (fs.realpathSync(manifest) !== manifest || fs.realpathSync(binary) !== binary) {
    throw new Error('Package outside its installation');
  }
  const metadata = JSON.parse(fs.readFileSync(manifest, 'utf8'));
  if (metadata.name !== name || metadata.version !== version) {
    throw new Error('Wrong native package');
  }
} catch {
  console.error(`shared-tsserver: reinstall with optional dependencies enabled (${platform}/${arch}).`);
  process.exit(1);
}

const args = process.argv.slice(2);
if (process.execve) process.execve(binary, [binary, ...args], process.env);

const child = spawn(binary, args, { stdio: 'inherit' });
const handlers = new Map();
for (const signal of ['SIGHUP', 'SIGINT', 'SIGQUIT', 'SIGTERM', 'SIGUSR1', 'SIGUSR2']) {
  const forward = () => child.kill(signal);
  handlers.set(signal, forward);
  process.on(signal, forward);
}
child.on('error', error => {
  console.error(`shared-tsserver: ${error.message}`);
  process.exitCode = 1;
});
child.on('exit', (code, signal) => {
  for (const [name, forward] of handlers) process.off(name, forward);
  if (signal) {
    process.exitCode = 128 + os.constants.signals[signal];
    process.kill(process.pid, signal);
  } else {
    process.exitCode = code;
  }
});
