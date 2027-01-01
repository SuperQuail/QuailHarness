const {chromium}=require('playwright-core')
const {pathToFileURL}=require('node:url')
const {resolve}=require('node:path')
const {strict:assert}=require('node:assert')
const mode=process.argv[2]||'chrome'
const url=process.argv[3]||pathToFileURL(resolve('index.html')).href
const snap=(page,name)=>page.screenshot(process.env.QH_UI_TRANSIENT==='1'?{}:{path:resolve('.react-check',name+'.png')})
;(async()=>{
 const browser=await chromium.launch({channel:mode})
 const context=await browser.newContext({offline:url.startsWith('file:'),viewport:{width:1440,height:860}})
 let errors=[], urls=[]
 context.on('request',r=>{if(!r.url().startsWith('file:')&&!r.url().startsWith('http://127.0.0.1:')&&!r.url().startsWith('data:'))urls.push(new URL(r.url()).hostname)})
 context.on('page',p=>{p.setDefaultTimeout(3000);p.on('pageerror',e=>errors.push(e.message));p.on('console',e=>{if(['warning','error'].includes(e.type()))errors.push(e.text().slice(0,240))})})
 try {
 const p=await context.newPage()
 await p.goto(url);await p.waitForSelector('#entry');await snap(p,'main')
 const measure=()=>{
 const bad=[],paint=new Set()
 for(const el of document.querySelectorAll('body *')){
   if(!el.getClientRects().length)continue
   const css=getComputedStyle(el)
   if(el.scrollWidth>el.clientWidth+3&&el.clientWidth&&css.overflowX==='visible'&&css.display!=='inline'&&el.tagName!=='svg')bad.push([el.id||el.tagName,el.className.toString().slice(0,39),el.scrollWidth-el.clientWidth])
   for (const name of ['color','backgroundColor','borderTopColor','outlineColor','accentColor','fill','stroke','textDecorationColor']){let c=css[name];let parts=c.match(/^rgba?\((\d+), (\d+), (\d+)/);if(parts&&(parts[1]!==parts[2]||parts[2]!==parts[3]))paint.add(c);if(c.startsWith('oklch(')&&Number(c.split(' ')[1])!==0)paint.add(c)}
 }
 return {size:[window.innerWidth,document.documentElement.scrollWidth],bad:bad.slice(0,6),paint:[...paint].slice(0,5)}
 }
 const measurements={},probe=async (p,key)=>{const m=await p.evaluate(measure); if(m.bad.length||m.paint.length||m.size[0]!==m.size[1])measurements[key]=m}
 await probe(p,'main');console.log('工作台',await p.locator('#detailContent').innerText(),await p.locator('#conversation').evaluate(el=>getComputedStyle(el).fontSize))
 assert.equal(await p.innerText('#detail h2'),'任务')
 assert.equal(await p.locator('#detail .file').count(),0)
 assert.equal(await p.locator('#detail [role=tab] svg').count(),2)
 assert.equal(await p.getByRole('tab',{name:'AGENTS',selected:true}).count(),1)
 const agents=await p.locator('#detailContent li').allInnerTexts()
 assert.equal(agents.length,2)
 assert.match(agents[0],/梳理会话排序规则\s*研究员/)
 assert.match(agents[1],/复核未合并文件过滤\s*代码审阅/)
 assert.equal(await p.locator('#detailContent input, #detailContent button').count(),0)
 await probe(p,'tasks')
 await p.locator('#conversation figure .bg-diff-add').first().waitFor()
 await p.click('#inspect');assert.equal(await p.getAttribute('#inspect','aria-expanded'),'false')
 await p.click('#inspect');assert.equal(await p.getAttribute('#inspect','aria-expanded'),'true')
 await p.click('#model');await p.waitForSelector('[role=menu]');await snap(p,'menu');await p.keyboard.press('Escape')
 const s=p;await p.click('#settingsButton');await s.waitForSelector('#settings-general h2');await s.setViewportSize({width:1020,height:760});await snap(s,'general')
 await s.click('[data-v="16"]');assert.equal(context.pages().length,1)
 for(const width of [1020,820,680,645,601,520,390]){
  await s.setViewportSize({width,height:760})
  for(const section of ['general','context','voice','model','agent','environment','platform']){
   await s.click(`[data-sec=${section}]`);await s.waitForSelector('#settings-'+section); if(section==='platform'&&width===1020)await s.click('#channel-qq [role=switch]')
   await probe(s,section+width);if(width===1020&&['model','agent','platform'].includes(section)||[680,645].includes(width)&&section==='model')await snap(s,section+width)
  }
 }
 await p.click('[aria-label="关闭窗口"]');await p.waitForSelector("#entry");await p.waitForFunction(()=>getComputedStyle(document.querySelector('#conversation')).fontSize==='16px');;
 for(const width of [1260,1181,1080,861,780,490,380]){
  await p.setViewportSize({width,height:740});await p.evaluate(()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve))))
  await probe(p,'workspace'+width);if(width===861||width===380)await snap(p,'narrow'+width)
 }
 console.log('布局与灰阶',JSON.stringify(measurements));console.log('字号同步，设置页导航，行内差异，任务栏展开与收起 OK')
 }finally{console.log('控制台/运行错误',JSON.stringify(errors.slice(0,10)),'外部请求',urls);await browser.close()}
})().catch(e=>{console.error(e);process.exitCode=1})
