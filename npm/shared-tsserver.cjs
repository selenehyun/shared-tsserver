#!/usr/bin/env node
'use strict';

const fs = require('node:fs');
const path = require('node:path');
const os = require('node:os');
const { execFileSync, spawn } = require('node:child_process');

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
/** Where a link leads, nobody may write who cannot write to this installation: from the files up to the first folder that holds both. */
function checkTarget(...files) {
  const own = fs.statSync(root);
  const paths = new Set();
  for (let at of files) {
    for (; at !== path.dirname(at) && !root.startsWith(at + path.sep); at = path.dirname(at)) paths.add(at);
  }
  const refuse = at => { throw Object.assign(new Error('Untrusted path'), { refused: at }); };
  for (const at of paths) {
    const info = fs.lstatSync(at);
    const sameGroup = (own.mode & 0o030) === 0o030 && info.gid === own.gid;
    if (![0, process.getuid()].includes(info.uid) || info.mode & (sameGroup ? 0o002 : 0o022)) refuse(at);
  }
  if (platform === 'darwin') {
    const rights = execFileSync('/bin/ls', ['-lde', ...paths], { encoding: 'utf8', env: { ...process.env, LC_ALL: 'C' } });
    if (/^\s*\d+:.*\ballow\b.*\b(?:write|append|delete|add_file|add_subdirectory|delete_child|writeattr|writeextattr|writesecurity|chown)\b/m.test(rights)) refuse(files[0]);
  }
}

let binary;
try {
  const place = fs.existsSync(nested) ? nested : sibling;
  if (place === sibling && path.basename(path.dirname(root)) !== 'node_modules') {
    throw new Error('No installation directory');
  }
  // pnpm links the package from its store. A linked source folder is not an installation.
  const selected = fs.realpathSync(place);
  if (!selected.endsWith(path.join(path.sep, 'node_modules', name))) {
    throw new Error('Package outside its installation');
  }
  const manifest = path.join(selected, 'package.json');
  binary = path.join(selected, 'bin/shared-tsserver');
  if (fs.realpathSync(manifest) !== manifest || fs.realpathSync(binary) !== binary) {
    throw new Error('File outside its package');
  }
  if (selected !== place) checkTarget(binary, manifest);
  const metadata = JSON.parse(fs.readFileSync(manifest, 'utf8'));
  if (metadata.name !== name || metadata.version !== version) {
    throw new Error('Wrong native package');
  }
} catch (error) {
  console.error(error.refused ? `shared-tsserver: check the folder and the file before starting it: ${error.refused}` : process.versions.pnp
    ? "shared-tsserver: Yarn Plug'n'Play is not supported. Set nodeLinker: node-modules, or run npm install -g shared-tsserver."
    : `shared-tsserver: reinstall with optional dependencies enabled (${platform}/${arch}).`);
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
