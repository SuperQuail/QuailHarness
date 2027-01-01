#!/usr/bin/env node
'use strict';

// Prepares a build-private copy of the locked Wails module with only the
// Windows HTTP User-Agent suffix line removed, plus an alternate go.mod
// (-modfile) pointing at that copy. Real module cache and source go.mod are
// never modified. --user-agent in internal/native still sets navigator.userAgent.
//
// Go forbids -overlay replacements beneath GOMODCACHE, so a module replacement
// via -modfile is used instead; it composes with the dist-embed -overlay.
//
// Usage: node scripts/wails-user-agent-patch.cjs <fresh-work-dir>

const fs = require('node:fs');
const path = require('node:path');
const { execFileSync } = require('node:child_process');

const WAILS_MODULE = 'github.com/wailsapp/wails/v3';
const TARGET_FILE = path.join('pkg', 'application', 'webview_window_windows.go');
const APPEND_LINE = '\t\tuseragent = strings.Join([]string{useragent, assetserver.WailsUserAgentValue}, " ")';

function prepare(workDir) {
  const workAbs = path.resolve(workDir);
  const raw = execFileSync('go', ['list', '-m', '-json', WAILS_MODULE], {
    encoding: 'utf8',
    env: { ...process.env, GOPROXY: 'off', GOTOOLCHAIN: 'local' },
  });
  const mod = JSON.parse(raw);
  if (mod.Path !== WAILS_MODULE || !mod.Version || !mod.Dir) {
    throw new Error('无法定位 Wails 模块目录: ' + raw);
  }

  const modCopy = path.join(workAbs, 'wails-module');
  fs.cpSync(mod.Dir, modCopy, { recursive: true, errorOnExist: true, force: false });

  const sourcePath = path.join(modCopy, TARGET_FILE);
  const original = fs.readFileSync(sourcePath, 'utf8');
  const lines = original.split('\n');
  const hits = [];
  for (let i = 0; i < lines.length; i++) {
    if (lines[i].replace(/\r$/, '') === APPEND_LINE) hits.push(i);
  }
  if (hits.length !== 1 || original.split('assetserver.WailsUserAgentValue').length !== 2) {
    throw new Error(`Wails UA 追加行定位失败（匹配 ${hits.length} 处），拒绝修改`);
  }
  const at = hits[0];
  const prev = lines[at - 1] || '';
  const next = lines[at + 1] || '';
  if (!prev.includes('reqHeaders.GetHeader(assetserver.HeaderUserAgent)') ||
      !next.includes('err = reqHeaders.SetHeader(assetserver.HeaderUserAgent, useragent)')) {
    throw new Error('Wails processRequest 上下文不符合预期，拒绝修改');
  }

  const patched = lines.slice(0, at).concat(lines.slice(at + 1)).join('\n');
  fs.rmSync(sourcePath);
  fs.writeFileSync(sourcePath, patched, { mode: 0o644 });

  const modFile = path.join(workAbs, 'qh-build.mod');
  const repoRoot = path.resolve(__dirname, '..');
  fs.copyFileSync(path.join(repoRoot, 'go.mod'), modFile, fs.constants.COPYFILE_EXCL);
  fs.copyFileSync(path.join(repoRoot, 'go.sum'), modFile.slice(0, -4) + '.sum', fs.constants.COPYFILE_EXCL);
  execFileSync('go', [
    'mod', 'edit',
    '-modfile=' + modFile,
    '-replace=' + WAILS_MODULE + '=' + modCopy.replace(/\\/g, '/'),
  ], { stdio: 'inherit' });

  process.stderr.write(`已准备 Wails ${mod.Version} 构建私有副本（仅去掉 HTTP UA 后缀追加行）：${modFile}\n`);
}

if (require.main === module) {
  const [workDir] = process.argv.slice(2);
  if (!workDir) {
    process.stderr.write('用法: node scripts/wails-user-agent-patch.cjs <fresh-work-dir>\n');
    process.exit(2);
  }
  prepare(workDir);
}
