'use strict';
// Runs a command with the packed packages of a folder as its npm registry, on this computer only.
const { spawn } = require('node:child_process');
const { createHash } = require('node:crypto');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');

const [dir, command, ...args] = process.argv.slice(2);
const packages = path.join(dir, 'packages');
const names = new Set(fs.readdirSync(packages));
const server = http.createServer((request, response) => {
  const [, name, file] = request.url.split('/');
  if (!names.has(name)) return response.writeHead(404).end('{}');
  const manifest = JSON.parse(fs.readFileSync(path.join(packages, name, 'package.json'), 'utf8'));
  const { version } = manifest;
  const packed = `${name}-${version}.tgz`;
  const bytes = fs.readFileSync(path.join(dir, packed));
  if (file === packed) return response.end(bytes);
  const integrity = 'sha512-' + createHash('sha512').update(bytes).digest('base64');
  const tarball = `http://${request.headers.host}/${name}/${packed}`;
  response.setHeader('content-type', 'application/json');
  response.end(JSON.stringify({
    name, 'dist-tags': { latest: version }, time: { [version]: '2020-01-01T00:00:00.000Z' },
    versions: { [version]: { ...manifest, dist: { integrity, tarball } } },
  }));
});
server.listen(0, '127.0.0.1', () => {
  const registry = `http://127.0.0.1:${server.address().port}/`;
  const env = { ...process.env, npm_config_registry: registry, pnpm_config_registry: registry };
  spawn(command, args, { stdio: 'inherit', env }).on('exit', (code) => process.exit(code ?? 1));
});
