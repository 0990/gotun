// 使用新编译的二进制与临时回环隧道验证页面，不读写线上配置。
// 用法：node scripts/test-link-ui.cjs bin/gotun-link-check.exe
const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || "playwright");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const os = require("node:os");
const net = require("node:net");
const http = require("node:http");
const dgram = require("node:dgram");
const { spawn } = require("node:child_process");
const root = fs.mkdtempSync(path.join(os.tmpdir(),"gotun-link-test-"));
async function ports(){
    const listeners=[];
    const result=[];
    try{
        // Windows 有时只保留同一端口的一种协议，随机换一对端口重试。
        for (let i=0;i<80 && result.length<4;i++){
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
        assert.equal(result.length,4,"未能分配本地 TCP/UDP 测试端口");
    }finally{listeners.forEach(x=>x.close());}
    return result;
}
async function main(){
    const [web,echo,local,proxy]=await ports();
    const base="http://"+web;
    fs.mkdirSync(path.join(root,"tunnel"));
    fs.writeFileSync(path.join(root,"app.yaml"),"web_listen: "+web+"\nlog_level: error\n");
    const save=(f,data)=>fs.writeFileSync(path.join(root,"tunnel",f),JSON.stringify(data));
    save("echo.service",{name:"echo",type:"echo",listen:echo});
    save("http.service",{name:"http",type:"http_proxy",listen:proxy});
    for(const proto of ["tcp","udp"]){
        const probe={enabled:true,echo_only:true,group:"测试线路",timeout_ms:600};
        if(proto==="udp")probe.interval_ms=200;
        save(proto+".tun",{uuid:proto,name:proto,input:proto+"@"+local,output:proto+"@"+echo,probe});
    }
    save("entry.route",{uuid:"entry",name:"entry",mode:"input",listen:"127.0.0.1:0",members:["tcp"]});
    const proc=spawn(path.resolve(process.argv[2]),[],{cwd:root,windowsHide:true,stdio:"ignore"});
    const upstreamRequests=[], historyWindows=[];
    let upstreamAt;
    const upstream=http.createServer((req,res)=>{
        const q=new URL(req.url,base).searchParams;
        res.setHeader("Content-Type","application/json");
        if(q.has("since")){
            const since=Number(q.get("since")),until=Number(q.get("until")),step=10000;
            historyWindows.push(until-since);
            if(until-since===600000){
                const at=Math.ceil(since/step)*step;
                const trends=Array.from({length:58},(_,i)=>({series:"hop",at:at+i*step,count:5,failed:0,slow:0,p95:37}));
                res.end(JSON.stringify({since,until,step,trends,events:[]}));
                return;
            }
            // 模拟旧版上游忽略区间参数，只返回最新值。
        }else upstreamRequests.push(req.url);
        upstreamAt ||= Date.now();
        res.end(JSON.stringify({at:upstreamAt,rtt:30,failed:false}));
    });
    let browser;
    try{
        await new Promise((resolve,reject)=>upstream.once("error",reject).listen(0,"127.0.0.1",resolve));
        const upstreamAddress="http://127.0.0.1:"+upstream.address().port;
        browser=await chromium.launch({channel:process.env.PLAYWRIGHT_CHANNEL||"chrome",headless:true});
        const page=await browser.newPage({viewport:{width:1360,height:960}});
        const errors=[];
        const requests=[];
        page.on("pageerror",e=>errors.push(String(e)));
        page.on("console",m=>{if(m.type()==="error")errors.push(m.text());});
        page.on("request",request=>requests.push(new URL(request.url()).pathname));
        const requestCount=(...paths)=>requests.filter(path=>paths.includes(path)).length;
        const readPath=path=>page.waitForResponse(r=>new URL(r.url()).pathname===path);
        page.setDefaultTimeout(18000);
        for(let i=0;i<50;i++){
            try{const r=await fetch(base+"/api/link/list");if(r.ok)break;}catch{}
            await new Promise(r=>setTimeout(r,100));
        }
        const tunnelReads=["/api/tunnel/list","/api/tunnel/probe_overview","/api/tunnel/traffic_overview"];
        await Promise.all([...tunnelReads.map(readPath),page.goto(base+"/#/tunnel/list")]);
        await page.getByRole("link",{name:"质量对比",exact:true}).waitFor();
        const table=page.locator(".g-tunnel-table");
        await table.locator(".g-probe-echo").first().waitFor();
        const initialTunnelReads=requestCount(...tunnelReads);
        await page.waitForTimeout(10500);
        assert.equal(requestCount(...tunnelReads),initialTunnelReads,"隧道列表闲置时不应定时刷新");
        // 先等自然十秒桶落盘，再点击真实的手动刷新按钮。
        const ready=overview=>["tcp","udp"].every(id=>overview.tunnels[id]?.echo?.length && overview.tunnels[id].echo_stats.count>0);
        const deadline=Date.now()+20000;
        while(!ready((await (await fetch(base+"/api/tunnel/probe_overview")).json()).data)){
            assert.ok(Date.now()<deadline,"十秒聚合未到达隧道列表");
            await page.waitForTimeout(500);
        }
        const [updated,traffic]=await Promise.all([readPath("/api/tunnel/probe_overview"),readPath("/api/tunnel/traffic_overview"),
            page.getByRole("button",{name:"刷新列表",exact:true}).click()]);
        assert.equal((await traffic.json()).code,200,"手动刷新应更新网速");
        const overview=(await updated.json()).data;
        assert.ok(ready(overview),"手动刷新未取到真实 Echo 时段");
        assert.equal(overview.until_ms-overview.since_ms,300000);
        assert.equal(overview.step_ms,10000);
        for(const id of ["tcp","udp"]){
            const series=overview.tunnels[id];
            assert.ok(series.echo.every(b=>b.index>=0 && b.index<30));
            assert.ok(series.echo.some(b=>b.status!=="failed" && series.p95.echo[b.index]>=0),"成功时段应返回 P95");
            assert.ok(series.echo_stats.since>=overview.since_ms && series.echo_stats.at<overview.until_ms);
        }
        await page.locator(".g-tunnel-table .g-probe-echo .g-probe-empty-label").first().waitFor({state:"hidden"});
        await table.getByText("往返丢包",{exact:false}).waitFor();
        assert.equal(await table.locator(".g-probe-echo").count(),2);
        assert.equal(await table.locator(".g-probe-route").count(),0);
        assert.equal(await table.locator(".g-probe-frame").count(),0);
        await page.getByRole("button",{name:"检测工具"}).click();
        const tools=page.locator(".ivu-modal-wrap:visible").filter({hasText:"单跳帧探测"});
        const probeToggle=tools.locator(".ivu-switch");
        const beforeProbe=requestCount(...tunnelReads);
        await Promise.all([readPath("/api/tunnel/probe"),probeToggle.click()]);
        await readPath("/api/tunnel/probe");
        assert.equal(requestCount(...tunnelReads),beforeProbe,"持续帧探测不应定时刷新列表");
        await probeToggle.click();
        await tools.locator(".ivu-modal-close").click();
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
        await page.waitForFunction(()=>document.querySelectorAll(".lq-sample").length>=2);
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
        await page.locator(".lq-list tbody tr").filter({hasText:"udp"}).getByText("配置",{exact:true}).click();
        await page.getByText("链路质量 · 端到端与单跳探测",{exact:true}).waitFor();
        assert.equal(await page.getByLabel("回声间隔（毫秒）").inputValue(),"200");
        await page.getByLabel("回声间隔（毫秒）").fill("300");
        await page.getByRole("button",{name:"保存配置",exact:true}).click();
        await page.waitForURL("**/#/tunnel/list");
        const members=await (await fetch(base+"/api/tunnel/list",{method:"POST",body:"{}"})).json();
        assert.ok(members.data.list.some(t=>t.probe.interval_ms===300&&t.probe.echo_only));
        // 将普通 TCP 回声线路改为 HTTP 代理，验证配置持久化及两类真实回包。
        await page.goto(base+"/#/tunnel/edit?name=tcp");
        assert.equal(await page.getByLabel("回声间隔（毫秒）").inputValue(),"2000");
        await page.getByText("请先在 RELAY 添加上游节点。",{exact:true}).waitFor();
        assert.deepEqual(await page.getByLabel("上游节点别名（可选）").locator("option").allTextContents(),["不选择上游"]);
        await page.getByLabel("目标地址").fill(proxy);
        await page.getByRole("checkbox",{name:/通过 HTTP CONNECT/}).check();
        await page.getByPlaceholder("127.0.0.1:8082").fill(echo);
        await page.getByRole("button",{name:"保存配置",exact:true}).click();
        await page.waitForURL("**/#/tunnel/list");
        const saved=JSON.parse(fs.readFileSync(path.join(root,"tunnel","tcp.tun"),"utf8"));
        assert.ok(saved.probe.http_connect && !saved.probe.echo_only && saved.probe.target===echo);
        await page.waitForFunction(async()=>{
            const tcp=(await (await fetch("/api/link/list")).json()).data.find(r=>r.name==="tcp");
            return ["echo","first"].every(k=>tcp.series[k].count>tcp.series[k].failed);
        });
        await page.goto(base+"/#/tunnel/edit?name=tcp");
        assert.equal(await page.getByRole("checkbox",{name:/通过 HTTP CONNECT/}).isChecked(),true);
        assert.equal(await page.getByPlaceholder("127.0.0.1:8082").inputValue(),echo);
        // 用真实落盘的 Echo 验证首选线路的十分钟视图，旧版单跳入口也应展示。
        await page.waitForFunction(async()=>{
            const result=await (await fetch("/api/route_input/probe_overview")).json();
            const entry=result.data.entries.entry;
            return entry.current==="tcp" && entry.echo.some(b=>b.status==="normal" && b.count>0);
        },null,{polling:500,timeout:25000});
        await page.goto(base+"/#/route_input/list");
        const entryEcho=page.locator(".g-route-input-table .g-probe-echo");
        await entryEcho.waitFor();
        assert.equal(await entryEcho.locator(".g-probe-empty-label").count(),0);
        assert.equal(await entryEcho.evaluate(el=>getComputedStyle(el).getPropertyValue("--g-probe-count").trim()),"60");

        const since=Date.now()-600000;
        const fixture={since,until:since+600000,step:10000,events:[],trends:[
            {series:"echo",at:since,p95:30,count:2,slow:0,failed:0},
            {series:"remote",at:since,p95:30,count:2,slow:0,failed:0},
            {series:"remote",at:since+10000,p95:200,count:2,slow:0,failed:0},
        ]};
        const historyRequest=/\/api\/link\/history\?/;
        await page.route(historyRequest,route=>route.fulfill({json:{code:200,data:fixture}}));
        await page.goto(base+"/#/link/list?uuid=tcp");
        const echoLane=page.locator(".lq-lane").filter({hasText:"Echo 端到端"});
        const remoteLane=page.locator(".lq-lane").filter({hasText:"上游单跳"});
        await remoteLane.waitFor();
        const height=async (lane,index)=>Number(await lane.locator('rect:not([fill="transparent"])').nth(index).getAttribute("height"));
        assert.equal(await height(echoLane,0),await height(remoteLane,0));
        assert.ok(Math.abs(await height(remoteLane,1)/await height(remoteLane,0)-200/30)<1e-9);
        assert.deepEqual(await echoLane.locator(".lq-latency-ticks span").allTextContents(),await remoteLane.locator(".lq-latency-ticks span").allTextContents());
        await page.unroute(historyRequest);

        await page.getByRole("navigation",{name:"主导航",exact:true}).getByRole("button",{name:"RELAY",exact:true}).click();
        await page.getByRole("heading",{name:"RELAY",exact:true}).waitFor();
        await page.getByLabel("本机令牌",{exact:true}).fill("loopback-local-test-token-1234");
        await page.getByRole("button",{name:"添加上游"}).click();
        await page.getByLabel("上游节点别名").fill("RELAY");
        await page.getByLabel("上游管理地址").fill(upstreamAddress);
        await page.getByLabel("上游令牌").fill("loopback-upstream-test-token-1234");
        await page.getByRole("button",{name:"添加上游"}).click();
        await page.getByLabel("上游节点别名").nth(1).fill("BACKUP");
        await page.getByLabel("上游管理地址").nth(1).fill(upstreamAddress);
        await page.getByLabel("上游令牌").nth(1).fill("loopback-backup-test-token-1234");
        await page.getByRole("button",{name:"保存配置",exact:true}).click();
        await page.getByText("配置已保存并生效",{exact:true}).waitFor();
        assert.equal(await page.getByLabel("本机令牌",{exact:true}).inputValue(),"");
        assert.deepEqual(await page.getByLabel("上游令牌").evaluateAll(inputs=>inputs.map(input=>input.value)),["",""]);
        const relay=JSON.parse(fs.readFileSync(path.join(root,"tunnel","relay.relay"),"utf8"));
        assert.ok(relay.local_token && relay.upstreams.RELAY.token && relay.local_token!==relay.upstreams.RELAY.token);
        const relayResponse=await (await fetch(base+"/api/relay")).json();
        const configuredUpstreams=[{alias:"BACKUP",address:upstreamAddress},{alias:"RELAY",address:upstreamAddress}];
        assert.deepEqual(relayResponse.data,{local_token_set:true,upstreams:configuredUpstreams});
        await page.setViewportSize({width:320,height:820});
        assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),"RELAY 页面溢出");

        await page.setViewportSize({width:1360,height:960});
        await page.goto(base+"/#/tunnel/edit?name=tcp");
        const upstreamPicker=page.getByRole("combobox",{name:"上游节点别名（可选）"});
        await upstreamPicker.selectOption("RELAY");
        assert.deepEqual(await upstreamPicker.locator("option").allTextContents(),["不选择上游","BACKUP","RELAY"]);
        await page.getByLabel("上游隧道名").fill("远端隧道");
        await page.getByRole("button",{name:"保存配置",exact:true}).click();
        await page.waitForURL("**/#/tunnel/list");
        assert.equal(upstreamRequests.length+historyWindows.length,0,"配置或隧道列表不应触发上游查询");
        const upstreamResult=()=>page.waitForResponse(r=>new URL(r.url()).pathname==="/api/link/upstream" && r.request().method()==="POST");
        await Promise.all([upstreamResult(),readPath("/api/link/history"),page.getByRole("link",{name:"tcp 质量详情",exact:true}).click()]);
        const upstreamStats=page.locator(".lq-data").filter({hasText:"上游单跳"});
        await upstreamStats.getByText(/P95 30 ms · 失败 0\/1/).waitFor();
        assert.deepEqual(upstreamRequests,["/api/link/hop?name="+encodeURIComponent("远端隧道")]);
        await remoteLane.getByText("峰值 37 ms").waitFor();
        assert.equal(await remoteLane.locator(".lq-sample").count(),58);
        await remoteLane.locator(".lq-sample").nth(10).hover();
        await page.locator(".lq-tip").filter({hasText:/37 ms · 5 次/}).waitFor();
        assert.deepEqual(historyWindows,[600000]);
        await page.getByLabel("趋势时间范围").selectOption("1h");
        await page.getByText(/请升级上游 gotun/).waitFor();
        assert.equal(await remoteLane.count(),0);
        await echoLane.waitFor();
        assert.equal(upstreamRequests.length,1,"切换历史范围不应重复查询最新样本");
        await page.getByLabel("趋势时间范围").selectOption("10m");
        await remoteLane.waitFor();
        assert.deepEqual(historyWindows,[600000,3600000,600000]);
        const linkReads=["/api/link/list","/api/link/history","/api/link/upstream"];
        const initialLinkReads=requestCount(...linkReads);
        await page.waitForTimeout(10500);
        assert.equal(requestCount(...linkReads),initialLinkReads,"质量详情闲置时不应定时刷新");
        await Promise.all([upstreamResult(),readPath("/api/link/history"),readPath("/api/link/list"),page.getByRole("button",{name:"刷新",exact:true}).click()]);
        assert.equal(upstreamRequests.length,2,"手动刷新应查询上游");
        assert.equal(historyWindows.length,4,"手动刷新应重查上游历史");
        assert.match(await upstreamStats.innerText(),/失败 0\/1/,"重复的样本不应重复统计");
        await page.getByRole("button",{name:"对比其他隧道"}).click();
        const tcpSelection=page.locator(".lq-list tbody tr").filter({hasText:"tcp"}).getByRole("checkbox");
        await tcpSelection.uncheck();
        await Promise.all([upstreamResult(),tcpSelection.check()]);
        assert.equal(upstreamRequests.length,3,"质量对比应查询新选择的隧道");

        const removeRelay=await fetch(base+"/api/relay",{method:"PUT",body:JSON.stringify({upstreams:[configuredUpstreams[0]]})});
        assert.equal((await removeRelay.json()).code,200);
        await page.goto(base+"/#/tunnel/edit?name=tcp");
        await page.getByText("已保存的别名 RELAY 不在 RELAY 上游列表中。",{exact:true}).waitFor();
        assert.equal(await upstreamPicker.inputValue(),"RELAY");
        assert.deepEqual(await upstreamPicker.locator("option:not([hidden])").allTextContents(),["不选择上游","BACKUP"]);
        await page.getByRole("button",{name:"保存配置",exact:true}).click();
        await page.waitForURL("**/#/tunnel/list");
        const readSavedTCP=()=>JSON.parse(fs.readFileSync(path.join(root,"tunnel","tcp.tun"),"utf8"));
        assert.equal(readSavedTCP().probe.remote_node,"RELAY");
        await page.goto(base+"/#/tunnel/edit?name=tcp");
        await upstreamPicker.selectOption("");
        await page.getByLabel("上游隧道名").isDisabled().then(disabled=>assert.ok(disabled));
        assert.equal(await page.getByLabel("上游隧道名").inputValue(),"");
        await page.getByRole("button",{name:"保存配置",exact:true}).click();
        await page.waitForURL("**/#/tunnel/list");
        assert.equal(readSavedTCP().probe.remote_node,undefined);
        assert.equal(readSavedTCP().probe.remote_tunnel,undefined);

        await page.goto(base+"/link-guide.html");
        await page.locator("#policy").waitFor();
        await page.setViewportSize({width:320,height:820});
        assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),"说明书溢出");
        assert.deepEqual(errors,[]);
        console.log("通过：真实回环 TCP/UDP、隧道和质量页手动刷新、统一延迟刻度、RELAY 配置与上游按需查询、移动端布局和说明书。");
    }finally{
        if(browser)await browser.close();
        if(upstream.listening)await new Promise(resolve=>upstream.close(resolve));
        if(proc.exitCode===null){const done=new Promise(resolve=>proc.once("exit",resolve));proc.kill();await done;}
    }
}
main().catch(e=>{console.error(e);process.exitCode=1;});
