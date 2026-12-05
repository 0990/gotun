// 使用新编译的二进制与临时回环隧道验证页面，不读写线上配置。
// 用法：node scripts/test-link-ui.cjs bin/gotun-link-check.exe
const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || "playwright");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const os = require("node:os");
const net = require("node:net");
const dgram = require("node:dgram");
const { spawn } = require("node:child_process");
const root = fs.mkdtempSync(path.join(os.tmpdir(),"gotun-link-test-"));
async function ports(){
    const listeners=[];
    const result=[];
    try{
        // Windows 有时只保留同一端口的一种协议，随机换一对端口重试。
        for (let i=0;i<80 && result.length<3;i++){
            const port=20000+Math.floor(Math.random()*28000);
            const tcp=net.createServer();
            const udp=dgram.createSocket("udp4");
            try{
                await new Promise((res,rej)=>tcp.once("error",rej).listen(port,"127.0.0.1",res));
                await new Promise((res,rej)=>udp.once("error",rej).bind(port,"127.0.0.1",res));
                listeners.push(tcp,udp);
                result.push("127.0.0.1:"+port);
            }catch(e){
                if(tcp.listening)tcp.close();
                udp.close();
                if(!["EACCES","EADDRINUSE"].includes(e.code))throw e;
            }
        }
        assert.equal(result.length,3,"未能分配本地 TCP/UDP 测试端口");
    }finally{listeners.forEach(x=>x.close());}
    return result;
}
async function main(){
    const [web,echo,local]=await ports();
    const base="http://"+web;
    fs.mkdirSync(path.join(root,"tunnel"));
    fs.writeFileSync(path.join(root,"app.yaml"),"web_listen: "+web+"\nlog_level: error\n");
    const save=(f,data)=>fs.writeFileSync(path.join(root,"tunnel",f),JSON.stringify(data));
    save("echo.service",{name:"echo",type:"echo",listen:echo});
    for(const proto of ["tcp","udp"]){
        save(proto+".tun",{uuid:proto,name:proto,input:proto+"@"+local,output:proto+"@"+echo,probe:{enabled:true,echo_only:true,group:"测试线路",interval_ms:200,timeout_ms:600}});
    }
    const proc=spawn(path.resolve(process.argv[2]),[],{cwd:root,windowsHide:true,stdio:"ignore"});
    let browser;
    try{
        browser=await chromium.launch({channel:process.env.PLAYWRIGHT_CHANNEL||"chrome",headless:true});
        const page=await browser.newPage({viewport:{width:1360,height:960}});
        const errors=[];
        page.on("pageerror",e=>errors.push(String(e)));
        page.on("console",m=>{if(m.type()==="error")errors.push(m.text());});
        page.setDefaultTimeout(18000);
        for(let i=0;i<50;i++){
            try{const r=await fetch(base+"/api/link/list");if(r.ok)break;}catch{}
            await new Promise(r=>setTimeout(r,100));
        }
        await page.goto(base+"/#/tunnel/list");
        await page.getByRole("link",{name:"质量对比",exact:true}).waitFor();
        const table=page.locator(".g-tunnel-table");
        await table.locator(".g-probe-echo").first().waitFor();
        // 先等自然十秒桶落盘，再点击真实的手动刷新按钮。
        const ready=overview=>["tcp","udp"].every(id=>overview.tunnels[id]?.echo?.length && overview.tunnels[id].echo_stats.count>0);
        const deadline=Date.now()+20000;
        while(!ready((await (await fetch(base+"/api/tunnel/probe_overview")).json()).data)){
            assert.ok(Date.now()<deadline,"十秒聚合未到达隧道列表");
            await page.waitForTimeout(500);
        }
        const [updated]=await Promise.all([page.waitForResponse("**/api/tunnel/probe_overview"),
            page.getByRole("button",{name:"刷新列表",exact:true}).click()]);
        assert.ok(ready((await updated.json()).data),"手动刷新未取到真实 Echo 时段");
        await page.locator(".g-tunnel-table .g-probe-echo .g-probe-empty-label").first().waitFor({state:"hidden"});
        await table.getByText("往返丢包",{exact:false}).waitFor();
        assert.equal(await table.locator(".g-probe-echo").count(),2);
        assert.equal(await table.locator(".g-probe-route").count(),0);
        assert.equal(await table.locator(".g-probe-frame").count(),0);
        for (const width of [1360,390,320]){
            await page.setViewportSize({width,height:930});
            await page.waitForTimeout(150);
            assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),"隧道溢出 "+width);
            if(process.env.ADMIN_UI_SCREENSHOTS)await page.screenshot({path:path.join(process.env.ADMIN_UI_SCREENSHOTS,"tunnel-echo-"+width+".png"),fullPage:true});
        }
        await page.getByRole("link",{name:"udp 质量详情",exact:true}).click();
        await page.getByText("隧道质量详情",{exact:true}).waitFor();
        await page.locator(".lq-card h3").first().waitFor();
        assert.equal(await page.locator(".lq-card h3").count(),1);
        assert.match(await page.locator(".lq-card h3").first().innerText(),/udp/);
        await page.getByRole("button",{name:"对比其他隧道",exact:true}).click();
        await page.locator(".lq-list tbody tr").filter({hasText:"tcp"}).getByRole("checkbox").check();
        await page.locator(".lq-card h3").nth(1).waitFor();
        await page.getByText("‹ 返回隧道管理",{exact:true}).click();
        await page.getByRole("link",{name:"质量对比",exact:true}).click();
        await page.locator(".lq-card h3").first().waitFor();
        assert.equal(await page.locator(".lq-card h3").count(),2);
        await page.waitForFunction(()=>document.querySelectorAll(".lq-lane rect").length>=2);
        const data=await (await fetch(base+"/api/link/list")).json();
        for(const r of data.data)assert.ok(r.series.echo.count>r.series.echo.failed,JSON.stringify(r));
        assert.equal(data.data.find(v=>v.network==="UDP").series.echo.sent>0,true);
        for(const w of [1360,390,320]){
            await page.setViewportSize({width:w,height:940});
            await page.waitForTimeout(200);
            assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),"页面溢出 "+w);
            if(process.env.ADMIN_UI_SCREENSHOTS)await page.screenshot({path:path.join(process.env.ADMIN_UI_SCREENSHOTS,"link-"+w+".png"),fullPage:true});
        }
        await page.setViewportSize({width:1360,height:960});
        await page.getByText("配置",{exact:true}).first().click();
        await page.getByText("链路质量 · 端到端与单跳探测",{exact:true}).waitFor();
        assert.equal(await page.getByLabel("回声间隔（毫秒）").inputValue(),"200");
        await page.getByLabel("回声间隔（毫秒）").fill("300");
        await page.getByRole("button",{name:"保存配置",exact:true}).click();
        await page.waitForURL("**/#/tunnel/list");
        const members=await (await fetch(base+"/api/tunnel/list",{method:"POST",body:"{}"})).json();
        assert.ok(members.data.list.some(t=>t.probe.interval_ms===300&&t.probe.echo_only));
        await page.goto(base+"/link-guide.html");
        await page.locator("#policy").waitFor();
        await page.setViewportSize({width:320,height:820});
        assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),"说明书溢出");
        assert.deepEqual(errors,[]);
        console.log("通过：真实回环 TCP/UDP、隧道内 Echo、单条详情和跨隧道对比、嵌入页面、历史图、320/390/1360 布局、编辑持久化与说明书。");
    }finally{
        if(browser)await browser.close();
        if(proc.exitCode===null){const done=new Promise(resolve=>proc.once("exit",resolve));proc.kill();await done;}
    }
}
main().catch(e=>{console.error(e);process.exitCode=1;});
