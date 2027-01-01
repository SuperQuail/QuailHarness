import {createServer} from 'vite'
import {chromium} from 'playwright-core'
import assert from 'node:assert/strict'
const server=await createServer({server:{port:0,host:'127.0.0.1',open:false}})
const failures=[],warnings=[]
server.middlewares.use((req,res,next)=>{res.on('finish',()=>{if(res.statusCode>=400)failures.push([req.url,res.statusCode])});next()})
await server.listen()
const b=await chromium.launch({channel:'chrome'})
try{
 const ctx=await b.newContext({viewport:{width:1340,height:830}})
 ctx.on('page',p=>{p.setDefaultTimeout(5500);p.on('console',m=>{if(['warning','error'].includes(m.type()))warnings.push([m.type(),m.location().url,m.text().slice(0,160)])});p.on('pageerror',err=>warnings.push(err.message))})
 const p=await ctx.newPage();await p.goto(server.resolvedUrls.local[0]);await p.waitForSelector('#entry');
 assert.equal(await p.locator('script[src="/src/main.tsx"]').count(),1);assert.equal(await p.locator('[src*="dist/"]').count(),0)
 const started=p.waitForEvent('popup');await p.click('#settingsButton');const s=await started
 await s.waitForSelector('[data-sec=agent]');await s.click('[data-sec=agent]');await s.click('#newRole');await s.fill('#roleName','预览');await s.fill('#prompt','检查预览');await s.click('#editor button[type=submit]')
 await s.click('[data-sec=model]');await s.click('[data-act=new-model]');await s.fill('#qm-request','test-id');await s.click('#qm-model-form button[type=submit]');await s.click('[data-sec=voice]');await s.waitForSelector('#asrAdapter');assert.ok(await s.isDisabled('#asrAdapter'))
 await s.click('[data-sec=platform]');await s.click('#channel-qq [role=switch]');await s.click('#channel-qq .validate');await s.click('#channel-qq .cancel');await s.click('[data-sec=general]');await s.click('[data-v="15"]');await p.waitForFunction(()=>getComputedStyle(document.querySelector('#conversation')).fontSize==='15px')
 console.log('dev 双窗、模型、Agent、语音、渠道',await s.title(), '启动资源失败项',failures,'警告',warnings)
}finally{await b.close();await server.close()}
