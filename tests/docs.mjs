import { globSync, readFileSync, readdirSync } from 'node:fs'
import { join, posix } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = fileURLToPath(new URL('../', import.meta.url))
const pages = new Map()
const links = []
const errors = []
const files = globSync(['*.md', '.changes/*.md', '{docs,app,apps,cmd,core,internal,packages,runner,scripts,tests}/**/*.md'], {
  cwd: root,
  exclude: ['**/node_modules/**', '**/dist/**', '**/build/**'],
})

// These documents use ATX headings, explicit anchors and inline links.
for (const file of files) {
  const name = file.replaceAll('\\', '/')
  const anchors = new Set()
  pages.set(name, anchors)
  let fence
  const lines = readFileSync(join(root, file), 'utf8').split(/\r?\n/)
  for (const [index, line] of lines.entries()) {
    if (fence) {
      if (line.trim().startsWith(fence)) fence = undefined
      continue
    }
    fence = line.match(/^ {0,3}(`{3,}|~{3,})/)?.[1]
    if (fence) continue
    const title = line.match(/^#{1,6}\s+(.+)$/)?.[1]
    if (title) {
      const slug = title.trim().toLowerCase().replace(/[^\p{L}\p{M}\p{N}_ -]/gu, '').replaceAll(' ', '-')
      let id = slug
      for (let i = 1; anchors.has(id); i++) id = slug + '-' + i
      anchors.add(id)
    }
    for (const [, id] of line.matchAll(/<a\s+id="([^"]+)"/g)) anchors.add(id)
    for (const [, url] of line.matchAll(/\]\(([^\s)]+)\)/g)) {
      if (!/^(?:https?:|mailto:|\/\/)/i.test(url)) links.push({ name, line: index + 1, url })
    }
  }
  if (fence) errors.push(name + ' 未闭合的代码块')
}

// Match case on Windows too, since GitHub paths are case-sensitive.
const paths = new Set(['.'])
function exists(file) {
  if (paths.has(file)) return true
  const dir = posix.dirname(file)
  if (file === '..' || posix.isAbsolute(file) || !exists(dir)) return false
  if (!readdirSync(join(root, dir)).includes(posix.basename(file))) return false
  paths.add(file)
  return true
}

// Keep every guide one click from the index, even if an old test record links to it.
const index = 'docs/README.md'
const listed = new Set()
if (!pages.has(index)) errors.push('缺少文档目录 ' + index)
for (const { name, line, url } of links) {
  const [path, id] = decodeURIComponent(url).split('#')
  const dest = path ? posix.join(posix.dirname(name), path).replace(/\/$/, '') : name
  if (!exists(dest) || (id && pages.has(dest) && !pages.get(dest).has(id))) {
    errors.push(name + ':' + line + ' 无效链接 ' + url)
  }
  if (name === index) listed.add(dest)
}
for (const name of pages.keys()) {
  if (name.startsWith('docs/') && name !== index && !listed.has(name)) {
    errors.push(index + ' 缺少指向 ' + name + ' 的链接')
  }
}
if (errors.length) {
  console.error(errors.join('\n'))
  process.exitCode = 1
} else {
  console.log('已检查 %d 份 Markdown、%d 个本地链接和文档目录。', pages.size, links.length)
}
