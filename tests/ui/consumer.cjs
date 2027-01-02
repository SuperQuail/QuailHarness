const { execFileSync } = require('node:child_process')
const fs = require('node:fs'),
  path = require('node:path'),
  assert = require('node:assert/strict')
const { chromium } = require('playwright-core')
const scratch = path.resolve(__dirname, '../../build/ui')
fs.mkdirSync(scratch, { recursive: true })
const cwd = fs.mkdtempSync(path.join(scratch, 'consumer-'))
process.on('exit', () => {
  if (path.dirname(cwd) === scratch && /^consumer-[\w-]+$/.test(path.basename(cwd))) {
    fs.rmSync(cwd, { recursive: true, force: true })
  }
})
const npm = (args) =>
  execFileSync(
    process.execPath,
    [
      process.env.npm_execpath ||
        path.join(path.dirname(process.execPath), 'node_modules/npm/bin/npm-cli.js'),
      ...args,
    ],
    { cwd, encoding: 'utf8' },
  )
const tar = npm(['pack', path.resolve(__dirname, '../../packages/ui'), '--silent', '--offline']).trim()
fs.writeFileSync(
  path.join(cwd, 'package.json'),
  JSON.stringify({
    name: 'foreign-app',
    private: true,
    type: 'module',
    dependencies: { react: '19.3.1', 'react-dom': '19.3.1', '@quail/ui': 'file:' + tar },
  }),
)
npm(['install', '--offline', '--ignore-scripts', '--no-audit', '--no-fund'])
const write = (file, s) => fs.writeFileSync(path.join(cwd, file), s)
write(
  'index.html',
  '<!doctype html><meta charset=utf-8><button id=host>native</button><div id=root></div><script type=module src="/main.tsx"></script>',
)
write(
  'main.tsx',
  `import React from 'react'
import {createRoot} from 'react-dom/client'
import {Button, type ButtonProps} from '@quail/ui'
import '@quail/ui/styles.css'
const ref=React.createRef<HTMLButtonElement>()
const props:ButtonProps={variant:'primary',onClick:()=>ref.current?.setAttribute('data-hit','yes')}
createRoot(document.querySelector('#root')!).render(<><Button ref={ref} {...props}>Sample</Button><Button disabled>Disabled</Button></>)`,
)
async function run() {
  const vite = await import('vite')
  const test = async () => {
    execFileSync(
      process.execPath,
      [
        require.resolve('typescript/bin/tsc'),
        '--noEmit',
        '--strict',
        '--jsx',
        'react-jsx',
        '--moduleResolution',
        'bundler',
        '--module',
        'esnext',
        '--target',
        'es2022',
        '--skipLibCheck',
        'main.tsx',
      ],
      { cwd, stdio: 'inherit' },
    )
    const out = await vite.build({
      root: cwd,
      configFile: false,
      base: './',
      logLevel: 'error',
      build: { rollupOptions: { output: { format: 'iife' } } },
    })
    return (Array.isArray(out) ? out[0] : out).output.find((a) => a.type === 'chunk')
  }
  const chunk = await test()
  const included = Object.keys(chunk.modules).filter((x) => x.includes('@quail/ui'))
  assert(!included.some((x) => /Advanced|DataTable|Pickers|Upload|Tree/.test(x)))
  const b = await chromium.launch({ channel: 'chrome' })
  try {
    const p = await b.newPage()
    p.setDefaultTimeout(4000)
    const server = await vite.preview({
      root: cwd,
      configFile: false,
      preview: { host: '127.0.0.1', port: 0 },
    })
    const load = async () => {
      await p.goto(server.resolvedUrls.local[0])
    }
    await load()
    await p.click('.q-button:enabled')
    assert.equal(await p.getAttribute('.q-button:enabled', 'data-hit'), 'yes')
    assert.equal(await p.locator('.q-button:enabled').evaluate((el) => el.offsetHeight), 34)
    assert.equal(await p.locator('.q-button:disabled').count(), 1)
    assert.notEqual(await p.locator('#host').evaluate((el) => el.offsetHeight), 34)
    console.log('Standalone Button OK', included)
    await server.close()
    write(
      'main.tsx',
      `import React from 'react'
import {createRoot} from 'react-dom/client'
import {ThemeProvider,Select,Dialog} from '@quail/ui'
import '@quail/ui/styles.css'
function App(){
 const [calls,change]=React.useState(0)
 return <ThemeProvider mode="light"><ThemeProvider mode="dark">
 <Dialog title="Local theme"><Select.Root defaultValue="a" onValueChange={()=>change(n=>n+1)}>
 <Select.Trigger/><Select.Content><Select.Search/>
 <Select.Item value="a">Alpha</Select.Item><Select.Item value="b">Beta</Select.Item>
 </Select.Content></Select.Root><output>{calls}</output></Dialog></ThemeProvider></ThemeProvider>
}
createRoot(document.querySelector('#root')!).render(<App/>)`,
    )
    await test()
    const layered = await vite.preview({
      root: cwd,
      configFile: false,
      preview: { host: '127.0.0.1', port: 0 },
    })
    await p.goto(layered.resolvedUrls.local[0])
    await p.click('.q-select')
    const panel = p.locator('[role=menu]')
    assert.equal(await panel.evaluate((el) => getComputedStyle(el).colorScheme), 'dark')
    await p.keyboard.press('Escape')
    assert.equal(await p.locator('dialog[open]').count(), 1)
    assert.equal(await p.evaluate(() => document.activeElement.classList.contains('q-select')), true)
    await p.click('.q-select')
    await p.fill('[type=search]', 'Beta')
    await p.keyboard.press('Enter')
    assert.equal(await p.innerText('output'), '1')
    assert.equal(await p.innerText('.q-select'), 'Beta')
    await p.keyboard.press('Escape')
    assert.equal(await p.locator('dialog[open]').count(), 0)
    await layered.close()
    console.log('Nested dark dialog, trigger focus and single callback OK')
  } finally {
    await b.close()
  }
}
run().catch((e) => {
  console.error(e)
  process.exit(1)
})
