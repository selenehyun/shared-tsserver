'use strict';

const assert = require('node:assert/strict');
const { execFileSync, spawnSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

process.umask(0o022);
const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'tsd-npm-'));
try {
  const name = `shared-tsserver-${process.platform}-${process.arch}`;
  const main = path.join(temp, 'node_modules/shared-tsserver');
  const launcher = path.join(main, 'bin/shared-tsserver.cjs');
  const write = (file, text, mode) => {
    fs.mkdirSync(path.dirname(file), { recursive: true });
    fs.writeFileSync(file, text, { mode });
  };
  const native = (where, version) => {
    const dest = path.join(where, name);
    write(path.join(dest, 'package.json'), JSON.stringify({ name, version }));
    write(path.join(dest, 'bin/shared-tsserver'), '#!/bin/sh\necho launched\n', 0o755);
  };
  write(launcher, fs.readFileSync(path.join(__dirname, '../npm/shared-tsserver.cjs')));
  write(path.join(main, 'package.json'), '{"version":"1.2.3"}');
  const other = path.join(temp, 'other');
  native(other, '1.2.3');
  const run = (...flags) => spawnSync(process.execPath, [...flags, launcher], {
    encoding: 'utf8', env: { ...process.env, NODE_PATH: other },
  });
  const reject = () => {
    const result = run();
    assert.equal(result.status, 1);
    assert.equal(result.stdout, '');
    assert.equal(result.stderr, `shared-tsserver: reinstall with optional dependencies enabled (${process.platform}/${process.arch}).\n`);
  };
  reject();
  native(path.join(temp, 'node_modules'), '1.2.2');
  reject();
  native(path.join(temp, 'node_modules'), '1.2.3');
  const result = run();
  assert.equal(result.status, 0);
  assert.equal(result.stdout, 'launched\n');

  // As pnpm places it: a link to the package in its store.
  const place = path.join(temp, 'node_modules', name);
  const link = (to) => {
    fs.rmSync(place, { recursive: true, force: true });
    fs.symlinkSync(to, place);
  };
  const store = path.join(temp, `store/${name}@1.2.3/node_modules`);
  native(store, '1.2.3');
  link(path.join(store, name));
  assert.equal(run().stdout, 'launched\n');

  // The link's target must be as closed as the installation.
  const linked = path.join(store, name);
  const files = ['bin/shared-tsserver', 'package.json'].map(file => path.join(linked, file));
  const folders = [path.join(linked, 'bin'), linked, store, path.dirname(store), path.join(temp, 'store')];
  const refuses = (at) => {
    const result = run();
    assert.equal(result.status, 1);
    assert.equal(result.stderr, `shared-tsserver: check the folder and the file before starting it: ${fs.realpathSync(at)}\n`);
  };
  const starts = () => assert.equal(run().stdout, 'launched\n');
  const change = (at, bits, check) => {
    const { mode } = fs.statSync(at);
    fs.chmodSync(at, mode | bits);
    check(at);
    fs.chmodSync(at, mode);
  };
  for (const at of [...folders, ...files]) {
    change(at, 0o020, refuses);
    change(at, 0o002, refuses);
  }
  // As umask 002 leaves them: the group that can write to the launcher's folder can write to these too.
  change(main, 0o020, () => {
    for (const at of [...folders, ...files]) {
      change(at, 0o020, starts);
      change(at, 0o002, refuses);
    }
    const { gid } = fs.statSync(main);
    const other = process.getgroups().find(group => group !== gid);
    if (other !== undefined) {
      for (const at of [linked, files[0]]) {
        fs.chownSync(at, process.getuid(), other);
        change(at, 0o020, refuses);
        fs.chownSync(at, process.getuid(), gid);
      }
    }
  });
  // Without search permission the group cannot change what is in the launcher's folder.
  fs.chmodSync(main, 0o764);
  for (const at of [linked, files[0]]) change(at, 0o020, refuses);
  fs.chmodSync(main, 0o755);
  if (process.platform === 'darwin') {
    execFileSync('/bin/chmod', ['+a', 'everyone allow add_file', linked]);
    refuses(files[0]);
    execFileSync('/bin/chmod', ['-N', linked]);
  }
  starts();

  native(store, '1.2.2');
  reject();
  native(store, '1.2.3');
  const binary = path.join(store, name, 'bin/shared-tsserver');
  fs.rmSync(binary);
  fs.symlinkSync(path.join(other, name, 'bin/shared-tsserver'), binary);
  reject();
  // A linked source folder is not an installation.
  link(path.join(other, name));
  reject();
  link(path.join(temp, 'missing'));
  reject();

  const pnp = path.join(temp, 'pnp.cjs');
  write(pnp, "Object.defineProperty(process.versions, 'pnp', { value: '3' })");
  const refused = run('--require', pnp);
  assert.equal(refused.status, 1);
  assert.match(refused.stderr, /Plug'n'Play/);
} finally {
  fs.rmSync(temp, { recursive: true, force: true });
}
