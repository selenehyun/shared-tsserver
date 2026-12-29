'use strict';

const assert = require('node:assert/strict');
const { spawnSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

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
  const run = () => spawnSync(process.execPath, [launcher], {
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
} finally {
  fs.rmSync(temp, { recursive: true, force: true });
}
