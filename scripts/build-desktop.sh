#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
export GOPROXY=off GOTOOLCHAIN=local QUAIL_LIVE_MAGPIE=0 npm_config_offline=true
out=build/bin/QuailHarness.exe
fail() { printf '%s\n' "$*" >&2; exit 1; }
check_output() {
  local dir
  for dir in build build/bin; do
    [[ ! -L $dir ]] || fail "拒绝链接目录 $dir"
  done
  [[ ! -L $out ]] || fail "拒绝覆盖链接 $out"
  [[ -e $out ]] || return 0
  [[ -f $out ]] || fail "目标不是普通文件 $out"
  # Open without truncation and deny sharing to detect a running or locked EXE.
  QH_DESKTOP_OUT="$out" powershell.exe -NoProfile -NonInteractive -Command '
    try { [IO.File]::Open($env:QH_DESKTOP_OUT, "Open", "ReadWrite", "None").Dispose() }
    catch {
      if (($_.Exception.GetBaseException().HResult -band 0xffff) -in 32, 33) { exit 2 }
      exit 1
    }
  ' || {
    [[ $? != 2 ]] || fail "$out 正在被使用，请关闭占用它的程序后重试。旧版已保留。"
    fail "无法写入 $out，请检查文件权限。旧版已保留。"
  }
}
for dir in cmd cmd/qhdesktop cmd/qhdesktop/dist-embed dist packages/ui/dist apps/playground/dist; do
  [[ ! -L $dir ]] || fail "拒绝链接目录 $dir"
done
[[ $(go env GOOS) == windows ]] || fail '需要 Windows Go 目标'
check_output
# Vite clears its output directory. Build in a private copy so existing dist
# trees (including the UI and playground outputs) stay untouched.
# Keep any interrupted build's private module copy out of Go's ./... search.
work=$(mktemp -d ./.build-desktop.XXXXXXXX)
trap 'rm -rf -- "$work"' EXIT
trap 'exit 1' INT TERM HUP
cp -R -- package.json package-lock.json tsconfig.json vite.config.ts index.html settings.html src "$work/"
# The settings UI imports the same role prompts as the Go workbench.
mkdir -p -- "$work/app/workbench"
cp -- app/workbench/role_prompts.json "$work/app/workbench/"
for pkg in packages/ui apps/playground; do
  mkdir -p -- "$work/$pkg"
  for file in "$pkg"/*; do
    case ${file##*/} in dist|node_modules) continue ;; esac
    cp -R -- "$file" "$work/$pkg/"
  done
done
(
  cd -- "$work"
  if [[ -d ../node_modules ]]; then
    mkdir -p node_modules/@quail
    node -e "require('node:fs').symlinkSync(require('node:path').resolve('packages/ui'), 'node_modules/@quail/ui', 'junction')"
    export PATH="$PWD/../node_modules/.bin:$PATH"
  else
    npm ci --offline --no-audit --no-fund --ignore-scripts
  fi
  npm run build
)
# Keep the Linux helpers inside the desktop executable. Never publish them
# separately or look up an executable in a user-selected workspace.
for arch in amd64 arm64; do
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -buildvcs=false -ldflags '-s -w' \
    -o "$work/dist/runners/linux-$arch/qh-runner" ./cmd/qh-runner
done
# Resolve go:embed against this build only. Concurrent builds and any old
# dist-embed directory can coexist without writing into the source tree.
node -e '
  const fs = require("node:fs")
  const { resolve } = require("node:path")
  const work = process.argv[1]
  const Replace = {}
  for (const name of ["index.html", "app.js", "app.css", "runners/linux-amd64/qh-runner", "runners/linux-arm64/qh-runner"]) {
    const src = resolve(work, "dist", name)
    const stat = fs.lstatSync(src)
    if (!stat.isFile() || !stat.size) throw Error("无效构建文件 " + name)
    Replace[resolve("cmd/qhdesktop/dist-embed", name)] = src
  }
  fs.writeFileSync(resolve(work, "embed.json"), JSON.stringify({ Replace }), { flag: "wx" })
' "$work"
# Strip only Wails' HTTP User-Agent suffix using a private module copy (-modfile),
# since Go rejects -overlay replacements beneath GOMODCACHE. Keeps dist-embed overlay.
node scripts/wails-user-agent-patch.cjs "$work"
version=${QEGG_VERSION:-$(node -p 'require("./package.json").version')}
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[a-zA-Z0-9.-]+)?$ ]] || fail '无效的桌面版本'
go build -modfile="$work/qh-build.mod" -overlay="$work/embed.json" -tags desktop_embed,production -ldflags "-s -w -H windowsgui -X main.desktopVersion=$version" -o "$work/desktop.exe" ./cmd/qhdesktop
go run ./scripts/desktop-resource "$work/desktop.exe" "$work/QuailHarness.exe" internal/native/taskbar.ico "$version"
[[ -s $work/QuailHarness.exe ]] || fail '桌面构建没有生成有效的 EXE'
node -e '
  const fs = require("node:fs")
  const dir = process.argv[1]
  const exe = fs.readFileSync(dir + "/QuailHarness.exe")
  for (const [arch, machine] of [["amd64", 62], ["arm64", 183]]) {
    const runner = fs.readFileSync(dir + "/dist/runners/linux-" + arch + "/qh-runner")
    if (runner.readUInt32BE(0) !== 0x7f454c46 || runner.readUInt16LE(18) !== machine || !exe.includes(runner))
      throw Error("桌面程序未正确内嵌 Linux Runner " + arch)
  }
' "$work"
powershell.exe -NoProfile -NonInteractive -ExecutionPolicy RemoteSigned -File scripts/check-desktop-icon.ps1 \
  -Executable "$work/QuailHarness.exe"
# The old program may have been opened during the build. Never unlink it first.
check_output
mkdir -p -- build/bin
node -e 'require("node:fs").renameSync(process.argv[1], process.argv[2])' "$work/QuailHarness.exe" "$out" ||
  fail "无法发布 $out，请检查文件占用和目录权限后重试。"
printf '构建完成 %s\n' "$out"
