const {chromium}=require('playwright-core');const {pathToFileURL}=require('url');const {resolve}=require('path');const assert=require('node:assert/strict');
;(async()=>{
const b=await chromium.launch({channel:'chrome'});const ctx=await b.newContext({offline:true,viewport:{width:1440,height:860}});const errors=[];ctx.on('page',p=>{p.setDefaultTimeout(3500);p.on('pageerror',e=>errors.push(e.message));p.on('dialog',d=>d.dismiss())})
try{
const p=await ctx.newPage();await p.goto(pathToFileURL(resolve(process.argv[2] || 'index.html')).href);await p.waitForSelector('#entry');await p.locator('#model').focus();await p.keyboard.press('ArrowDown');await p.waitForSelector('[role=menu]');await p.keyboard.press('ArrowDown');await p.keyboard.press('Enter');assert.equal(await p.innerText('#model'),'GPT-5 mini');await p.click('#rights');
await p.keyboard.press('Escape')
assert.equal(await p.getAttribute('#rights','title'),'工作区读写')
await p.click('#rights')
await p.locator('[role=menu] [data-value="完全权限"]').press('Enter')
assert.equal(await p.locator('dialog[open]').count(),0)
assert.equal(await p.getAttribute('#rights','title'),'完全权限')
await p.click('#model');await p.keyboard.press('Escape');assert.equal(await p.evaluate(()=>document.activeElement.id),'model');await p.click('#model');await p.click('#entry',{position:{x:8,y:8}});assert.equal(await p.evaluate(()=>document.activeElement.id),'entry');assert.equal(await p.locator('[role=menu]').count(),0);
const s=p;await p.click('#settingsButton');await p.waitForSelector('#settings-general');await s.click('[data-v="13"]');await p.click('[aria-label="关闭窗口"]');await p.waitForSelector("#entry");await p.waitForFunction(()=>getComputedStyle(document.getElementById('conversation')).fontSize==='13px');assert.equal(ctx.pages().length,1);await p.click('#voice');await s.waitForSelector('#settings-voice h2');await s.click('[data-sec=platform]');await s.click('[role=tab][data-value=qq]');await s.keyboard.press('End');assert.equal(await s.getAttribute('#settings-platform [role=tab][aria-selected=true]','data-value'),'dingtalk');await s.keyboard.press('ArrowRight');assert.equal(await s.getAttribute('#settings-platform [role=tab][aria-selected=true]','data-value'),'qq');await s.click('#channel-qq [role=switch]');await s.getByText('功能正在开发，敬请期待。').waitFor();assert.ok(await s.isDisabled('#qq-appId'));assert.equal(await s.getAttribute('#qq-enabled','aria-checked'),'false');assert.deepEqual(errors,[]);console.log('菜单方向键与焦点、取消选择与回车切换完全权限、设置页关闭与语音跳转和五平台页签键盘切换通过')
}finally {await b.close()}
})().catch(e=>{console.error(e);process.exitCode=1})
