// 使用真实启动包与动态模板，在内存接口上验证界面，避免修改运行实例的配置。
// npm install --prefix <临时目录> playwright
// 设置 PLAYWRIGHT_MODULE_PATH 为该目录下 node_modules/playwright 的路径后运行本脚本。
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const http = require("node:http");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE_PATH || "playwright");

const root = path.resolve(__dirname, "..");
const output = process.env.ADMIN_UI_SCREENSHOTS;
const tunnels = [
    {
        uuid: "a",
        name: "goai_tcpmux_pw",
        tags: ["香港", "生产"],
        probe: { enabled: true, target: "127.0.0.1:9092" },
        disabled: false,
        status: "running",
        mode: "default",
        input: "socks5x@0.0.0.0:1072",
        output: "tcp_mux@154.36.173.131:4000",
        out_tcpmux: { current: 13, pool: { ready: 12, draining: 1, target: 10, business: 40, min: 2, max: 50 } },
        quality_summary: { status: "up", rtt_ms: 159, loss_pct: 0 },
        bandwidth_summary: { status: "disabled" },
        in_proto_cfg: "{}",
        out_proto_cfg: "{}",
        in_decrypt_mode: "none",
        out_crypt_mode: "none",
    },
    {
        uuid: "b",
        name: "备用线路与很长的名称_for_mobile_ipv6_layout",
        tags: ["香港", "备用"],
        disabled: true,
        status: "disabled",
        input: "tcp@[2001:db8:1234:5678:abcd:1234:5678:abcd]:1080",
        output: "quic@[2001:db8:1234:5678:abcd:1234:5678:abcd]:4000",
        quality_summary: { status: "disabled" },
    },
    {
        uuid: "c",
        name: "failed_tunnel",
        disabled: false,
        status: "input run:bind failed",
        input: "udp@0.0.0.0:1081",
        output: "udp@127.0.0.1:4000",
        quality_summary: { status: "down", rtt_ms: -1, loss_pct: 100 },
    },
];
const routeFixture = (id) => ({
    uuid: id,
    name: "auto_" + id,
    disabled: false,
    status: "running",
    listen: "[2001:db8::1]:1088",
    members: [tunnels[0].name, tunnels[1].name],
    preferred_member: tunnels[0].name,
    member_health: { [tunnels[0].name]: "up", [tunnels[1].name]: "unknown" },
});
const primaryMemberName = tunnels[0].name;
const backupMemberName = tunnels[1].name;
const records = {
    tunnel: tunnels,
    route_input: [{ ...routeFixture("input"), policy: "quality",
        quality: { download_url: "https://speed.cloudflare.com/__down?bytes=16384", connectivity_url: "https://www.gstatic.com/generate_204", download_status: 200, connectivity_status: 204, download_bytes: 16384, interval_sec: 30, timeout_ms: 5000, normal_ms: 2000 },
        member_quality: { [tunnels[0].name]: { status: "normal", samples: 12, bad_samples: 2, consecutive_failures: 0, last_duration_ms: 800 }, [tunnels[1].name]: { status: "failed", samples: 12, bad_samples: 4, consecutive_failures: 2, last_duration_ms: 5000, last_error: "完整路径探测超时，需要检查代理协商以及最终下载目标是否可达" } },
    }],
    service: ["echo", "http_proxy", "socks5_server", "socks5x_server"].map((type, i) => ({
        uuid: "s" + i,
        name: type,
        disabled: false,
        status: "running",
        type,
        listen: "127.0.0.1:4003",
        listen_port: 1085,
        tcp_timeout: 300,
        udp_timeout: 120,
    })),
};
records.route_input[0].probe_mode = "full_path";
records.route_input.push({
    ...structuredClone(records.route_input[0]), uuid: "priority", name: "auto_priority", policy: "priority",
    quality: { ...records.route_input[0].quality, download_url: "https://priority.example.com/probe.bin", interval_sec: 45 },
    member_quality: {
        [tunnels[0].name]: { status: "normal", samples: 2, bad_samples: 0, consecutive_failures: 0, consecutive_normal: 2, last_duration_ms: 800 },
        [tunnels[1].name]: { status: "failed", samples: 2, bad_samples: 2, consecutive_failures: 2, consecutive_normal: 0, last_duration_ms: 5000 },
    },
});
records.route_input.push({
    ...routeFixture("legacy"), listen: "127.0.0.1:1089", policy: "priority", probe_mode: "legacy_frame",
    probe_warnings: ["legacy_tcp：完整链路探测要求 member 的 input 为 socks5x"],
});
records.route_input[0].quality.link_mode = "observe";
records.route_input[0].quality.independent_udp = true;
let failAdvice = false;
const adviceReads = [];
let failSave = false,
    failList = false,
    failToggle = false,
    probeCount = 0,
    streamClosed = false;
const writes = [];
let failHistory = false;
let failOverview = false;
const historyReads = [];
const historyTime = new Date(Math.floor((Date.now() - 5 * 60000) / 1000) * 1000 + 8 * 3600000).toISOString().slice(0, 19);
const overviewStart = Date.parse("2026-12-05T11:34:00+08:00");
const routeSwitchTime = overviewStart + 350400;
const routeSwitchReason = "质量切换：最近 20 次不良由 5 次降为 1 次";
const historyFixture = Array.from({ length: 55 }, (_, i) => ({
    id: i + 2, tunnel_uuid: "a", time: historyTime + ".123+08:00",
    kind: i % 2 ? "route" : "frame", route_name: i % 2 ? "socks5-password" : "",
    route_uuid: i % 2 ? (i % 4 === 1 ? "input" : "priority") : "",
    status: i % 2 ? "failed" : "normal", duration_ms: i % 2 ? 5000 : 159,
    connectivity: i % 2 ? "ok" : "", error: i % 2 ? "下载探测超时" : "",
}));
historyFixture.unshift({ ...historyFixture[1], id: 1, time: new Date(Date.parse(historyTime + "+08:00") - 7200000).toISOString() });

function json(res, data) {
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify(data));
}
const server = http.createServer(async (req, res) => {
    try {
        const url = new URL(req.url, "http://localhost");
        if (url.pathname.startsWith("/api/")) {
            let body = "";
            for await (const chunk of req) body += chunk;
            let payload = body ? JSON.parse(body) : {};
            if (url.pathname === "/api/auth/session")
                return json(res, { code: 200, data: { authenticated: true, username: "admin" } });
            if (url.pathname === "/api/tunnel/probe") {
                probeCount++;
                return json(res, { code: 200 });
            }
            if (url.pathname === "/api/tunnel/stream") {
                res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
                res.write("event: snapshot\ndata: " + JSON.stringify({ tunnels: { list: records.tunnel } }) + "\n\n");
                const list = records.tunnel.map((row, i) => i ? row : {
                    ...row, tags: ["推送标签"],
                    out_tcpmux: { current: 7, pool: { ready: 7, draining: 0, target: 7, business: 26, min: 2, max: 50 } },
                });
                res.write("event: tunnels\ndata: " + JSON.stringify({ list }) + "\n\n");
                return;
            }
            if (url.pathname === "/api/tunnel/mtr/stream") {
                res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
                res.write(
                    "event: start\ndata: " +
                        JSON.stringify({ name: tunnels[0].name, command: "mtr --tcp 127.0.0.1" }) +
                        "\n\n",
                );
                res.write(
                    "event: terminal\ndata: " +
                        JSON.stringify({
                            chunk: Buffer.from("Host  Loss%  Last\r\nlocalhost  0%  1ms\r\n").toString(
                                "base64",
                            ),
                        }) +
                        "\n\n",
                );
                res.on("close", () => {
                    streamClosed = true;
                });
                return;
            }
            const [, , kind, action] = url.pathname.split("/");
            if (url.pathname === "/api/link/decisions") {
                const id = url.searchParams.get("uuid");
                adviceReads.push(id);
                if (failAdvice) return json(res, {code:500,msg:"建议读取失败测试"});
                if (id !== "input") return json(res, {code:200,data:[]});
                const data = Array.from({length:14}, (_, i)=>({
                    series:i%2 ? "udp" : "tcp", step:-1, at:overviewStart+600000-i*30000,
                    data:{mode:i===2?"auto":"observe", applied:i===2, from:primaryMemberName,
                        to:i===1?primaryMemberName:backupMemberName,
                        reason:i===1 ? "切换冷却中" : "链路质量改善 23.4 → 10.6 分，失败 0 → 0 次，卡顿 7 → 2 次",
                        scores:{[primaryMemberName]:{cost:23.4,failed:0,count:599,stalls:7,p95:418},
                            [backupMemberName]:{cost:10.6,failed:0,count:600,stalls:2,p95:98}}
                    }
                }));
                data.unshift({series:"tcp",step:-2,at:overviewStart+600000,data:{reason:"模拟真实切换"}});
                return json(res,{code:200,data});
            }
            if (action === "list") {
                if (failList) return json(res, { code: 500, msg: "列表加载失败测试" });
                return json(res, {
                    code: 200,
                    data: {
                        version: "ui-test",
                        list: records[kind],
                        pagination: {
                            total_nums: records[kind].length,
                            page_size: 20,
                            current_page: Number(url.searchParams.get("page") || 1),
                        },
                    },
                });
            }
            if (url.pathname === "/api/relay") return json(res, { code: 200, data: { upstreams: [] } });
            if (action === "traffic_overview") {
                const samples = (peakDown, peakUp, latestDown = peakDown) =>
                    Array.from({ length: 30 }, (_, index) => ({
                        at_ms: overviewStart + (index + 1) * 10000,
                        download_bps: index === 29 ? latestDown : (index % 3 === 0 ? peakDown : peakDown * 0.25),
                        upload_bps: peakUp * (index % 2 ? 0.5 : 1),
                    }));
                return json(res, {
                    code: 200,
                    data: {
                        since_ms: overviewStart,
                        until_ms: overviewStart + 300000,
                        tunnels: {
                            a: samples(18500, 1200, 18500),
                            t_idle: samples(1600, 900, 1100),
                            t_fast: samples(4500000, 1200000, 3200000),
                            t_burst: samples(20000000, 2500000, 14500000),
                        },
                    },
                });
            }
            if (action === "quality")
                return json(res, { code: 200, data: { summary: tunnels[0].quality_summary, details: {} } });
            if (action === "probe_overview") {
                if (failOverview) return json(res, { code: 500, msg: "探测图查询失败测试" });
                const count = kind === "route_input" ? 60 : 30;
                const frame = Array.from({ length: count }, (_, index) => ({ index, status: "normal", count: 3 }));
                frame.push({ index: count - 1, status: "failed", count: 1 });
                const route = Array.from({ length: count / 3 }, (_, index) => ({ index: index * 3 + 2, status: index > count / 3 - 4 ? "slow" : "normal", count: 1 }));
                const echo = Array.from({ length: count }, (_, index) => ({ index, status: "normal", count: 20 }));
                for (const [index, status, samples] of [
                    [5, "slow", 2], [8, "slow", 4], [8, "failed", 1], [13, "failed", 2],
                    [17, "failed", 2], [21, "slow", 4], [29, "slow", 2],
                ]) {
                    echo[index].count -= samples;
                    echo.push({ index, status, count: samples });
                }
                echo[17].count++; // 同格 2 次失败，但占比略低于 10%。
                if (kind === "route_input") return json(res, { code: 200, data: {
                    since_ms: overviewStart, until_ms: overviewStart + 600000, step_ms: 10000,
                    entries: {
                        input: { current: backupMemberName, echo: echo.filter(bucket => bucket.index >= 2), frame: frame.filter(bucket => bucket.index >= 2), route, segments: [
                            { since_ms: overviewStart + 20000, until_ms: routeSwitchTime, member: primaryMemberName },
                            { since_ms: routeSwitchTime, until_ms: overviewStart + 600000, member: backupMemberName },
                        ], switches: [
                            { at_ms: overviewStart + 20000, from: "", to: primaryMemberName, reason: "选择首选线路" },
                            { at_ms: routeSwitchTime, from: primaryMemberName, to: backupMemberName, reason: routeSwitchReason },
                        ] },
                        priority: { current: primaryMemberName, echo, frame, route, segments: [
                            { since_ms: overviewStart, until_ms: overviewStart + 600000, member: primaryMemberName },
                        ], switches: [] },
                        legacy: { current: primaryMemberName, echo: [], frame: [], route: [], segments: [], switches: [] },
                    },
                } });
                return json(res, { code: 200, data: {
                    since_ms: overviewStart, until_ms: overviewStart + 300000, step_ms: 10000,
                    tunnels: { a: { frame, route, echo,
                        p95: {
                            echo: echo.slice(0, count).map((_, i) => ({ 1: 0, 2: 200, 3: 300, 4: 400, 5: 401, 6: 100, 8: 600, 21: 250, 29: 210 }[i] ?? 125)),
                            frame: Array(count).fill(80),
                        },
                        echo_stats: {at:overviewStart+299600,count:599,failed:2,stalls:4,p95:418}, entrances: ["socks5-in", "socks5-backup"] }, b: { entrances: ["socks5-in"] } },
                } });
            }
            if (action === "probe_history") {
                historyReads.push(Object.fromEntries(url.searchParams));
                if (failHistory) return json(res, { code: 500, msg: "历史查询失败测试" });
                const before = Number(url.searchParams.get("before") || Infinity);
                const since = Number(url.searchParams.get("since")), until = Number(url.searchParams.get("until"));
                const route = records.route_input.find(route => route.uuid === url.searchParams.get("route_uuid"));
                const member = url.searchParams.get("member");
                const uuid = route ? tunnels.find(tunnel => tunnel.name === member)?.uuid : url.searchParams.get("uuid");
                const kind = route ? (route.probe_mode === "legacy_frame" ? "frame" : "route") : url.searchParams.get("kind");
                const status = url.searchParams.get("status");
                const matches = historyFixture.filter(row => row.tunnel_uuid === uuid && row.id < before && Date.parse(row.time) >= since && Date.parse(row.time) <= until && (!kind || row.kind === kind) && (!status || row.status === status) && (!route || kind === "frame" || row.route_uuid === route.uuid)).reverse();
                if (url.searchParams.get("view") === "timeline") {
                    const step = Math.max(1000, Math.ceil((until - since + 1) / 360));
                    const buckets = new Map();
                    for (const row of matches) {
                        const index = Math.floor((Date.parse(row.time) - since) / step);
                        const key = index + "/" + row.status;
                        if (!buckets.has(key)) buckets.set(key, { index, status: row.status, count: 0 });
                        buckets.get(key).count++;
                    }
                    return json(res, { code: 200, data: { since_ms: since, until_ms: until, step_ms: step, buckets: [...buckets.values()].sort((a, b) => a.index - b.index) } });
                }
                const rows = matches.slice(0, 50);
                return json(res, { code: 200, data: { records: rows, next_before: matches.length > 50 ? rows.at(-1).id : 0 } });
            }
            if (action === "switch_log") {
                if (kind === "route_input" && url.searchParams.get("name") === "auto_input")
                    return json(res, { code: 200, data: [{ time: "2026-12-05 11:39:50", from: primaryMemberName, to: backupMemberName, reason: routeSwitchReason }] });
                return json(res, {
                    code: 200,
                    data: [{ time: "2026-10-17 18:10:00", from: tunnels[1].name, to: tunnels[0].name }],
                });
            }
            if (action === "check_server") return json(res, { code: 200, msg: "检测完成（内存接口）" });
            if (action === "bandwidth")
                return json(res, { code: 200, data: { summary: { status: "ok", mbps: 50 } } });
            writes.push({ kind, action, payload, url: url.toString() });
            if (action === "set_tags") {
                if (failSave) return json(res, { code: 500, msg: "保存标签失败测试" });
                records[kind].find(r => r.uuid === payload.uuid).tags = payload.tags;
            }
            if (action === "set_disabled") {
                if (failToggle) return json(res, { code: 500, msg: "启停失败测试" });
                const name = url.searchParams.get("name") || payload.name;
                const row = records[kind].find((r) => r.name === name);
                row.disabled = url.searchParams.has("disabled")
                    ? url.searchParams.get("disabled") === "true"
                    : payload.disabled;
                row.status = row.disabled ? "disabled" : "running";
            }
            if (["create", "edit", "import"].includes(action)) {
                if (failSave) return json(res, { code: 500, msg: "保存失败测试" });
                if (action === "edit")
                    Object.assign(
                        records[kind].find((r) => r.uuid === payload.uuid),
                        payload,
                    );
                else
                    records[kind].unshift({
                        ...payload,
                        uuid: payload.uuid || "created",
                        status: payload.disabled ? "disabled" : "running",
                    });
            }
            if (action === "delete") {
                records[kind] = records[kind].filter((r) =>
                    payload.uuid ? r.uuid !== payload.uuid : r.name !== payload.name,
                );
            }
            return json(res, { code: 200 });
        }
        let file;
        if (url.pathname === "/render") {
            const component = url.searchParams.get("path");
            assert.match(
                component,
                /^\/(layout\/default|shared\/(probe_history|probe_overview|traffic_chart|route_advice|tunnel_form|tunnel_tags|tcpmux_count)|tunnel\/(list|create|edit)|route_input\/list|service\/list)$/,
            );
            file = path.join(root, "admin/view", component + ".html");
        } else if (url.pathname === "/login") file = path.join(root, "admin/view/login.html");
        else if (url.pathname.startsWith("/go_sword_public/"))
            file = path.join(root, url.pathname.slice("/go_sword_public/".length));
        else
            file = path.join(root, "admin/resource/dist", url.pathname === "/" ? "index.html" : url.pathname);
        const mime = {
            ".js": "text/javascript",
            ".css": "text/css",
            ".html": "text/html",
            ".woff2": "font/woff2",
            ".woff": "font/woff",
        };
        res.writeHead(200, { "Content-Type": mime[path.extname(file)] || "application/octet-stream" });
        res.end(fs.readFileSync(file));
    } catch (error) {
        res.writeHead(500);
        res.end(String(error));
    }
});

async function main() {
    await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
    const base = "http://127.0.0.1:" + server.address().port;
    const browser = await chromium.launch({
        channel: process.env.PLAYWRIGHT_CHANNEL || "chrome",
        headless: true,
    });
    const page = await browser.newPage({ viewport: { width: 1440, height: 1050 }, timezoneId: "America/Los_Angeles" });
    page.setDefaultTimeout(8000);
    const errors = [];
    page.on("pageerror", (error) => errors.push(String(error)));
    page.on("console", (msg) => {
        if (msg.type() === "error") errors.push(msg.text());
    });
    const screenshot = async (name) => {
        if (output) {
            await page.waitForTimeout(400);
            fs.mkdirSync(output, { recursive: true });
            await page.screenshot({
                path: path.join(output, name + ".png"),
                fullPage: !name.includes("mtr"),
            });
        }
    };
    const overflow = async () =>
        assert.equal(
            await page.evaluate(() => document.documentElement.scrollWidth > innerWidth),
            false,
            "整页横向溢出",
        );
    const readableText = async () => {
        const failures = await page.evaluate(() => {
            const luminance = (rgb) =>
                rgb
                    .slice(0, 3)
                    .map((value) => {
                        const channel = value / 255;
                        return channel <= 0.04045
                            ? channel / 12.92
                            : Math.pow((channel + 0.055) / 1.055, 2.4);
                    })
                    .reduce((total, value, index) => total + value * [0.2126, 0.7152, 0.0722][index], 0);
            const rgb = (color) => (color.match(/[\d.]+/g) || []).map(Number);
            const selectors =
                ".g-version,.g-nav-link,.g-page-heading p,.g-summary>div>span,.g-refresh,.g-segmented button,.g-desktop-table th,.g-name,.g-subtext,.g-proto,.g-endpoint,.g-quality small,.g-page-note,.g-member-name,.g-form-note,.g-detail-key,.g-field>span,.g-advanced summary,.g-bottom-nav button,.ivu-form-item-label,.ivu-select-placeholder";
            return [...document.querySelectorAll(selectors)]
                .filter((el) => el.getClientRects().length && el.textContent.trim())
                .flatMap((el) => {
                    let background = [255, 255, 255];
                    for (let parent = el; parent; parent = parent.parentElement) {
                        const candidate = rgb(getComputedStyle(parent).backgroundColor);
                        if (candidate.length === 3 || candidate[3] > 0) {
                            background = candidate;
                            break;
                        }
                    }
                    const textLuminance = luminance(rgb(getComputedStyle(el).color));
                    const backgroundLuminance = luminance(background);
                    const ratio =
                        (Math.max(textLuminance, backgroundLuminance) + 0.05) /
                        (Math.min(textLuminance, backgroundLuminance) + 0.05);
                    return ratio < 4.5
                        ? [{ text: el.textContent.trim().slice(0, 50), ratio: Number(ratio.toFixed(2)) }]
                        : [];
                });
        });
        assert.deepEqual(failures, [], "可读文字与背景的对比度不足");
    };
    const goto = async (kind) => {
        await page.goto(base + "/#/" + kind + "/list");
        await page.locator(".g-page-heading").waitFor();
        await page.waitForFunction(() => !document.body.innerText.includes("正在加载列表"));
    };
    const modal = () => page.locator(".ivu-modal:visible");
    const save = () => modal().locator(".ivu-modal-footer").getByText("保存配置", { exact: true });
    try {
        const closeProbe = async () => {
            await modal().locator(".ivu-modal-close").click();
            await modal().waitFor({ state: "hidden" });
        };
        await goto("route_input");
        // 切换主菜单时只改变高亮，导航的位置、尺寸和文字样式应保持稳定。
        for (const width of [390, 1024, 1440]) {
            await page.setViewportSize({ width, height: 1050 });
            const buttons = page.locator(width > 900 ? ".g-nav-link" : ".g-bottom-nav button");
            const metrics = () => buttons.evaluateAll(items => items.map(item => {
                const { x, y, width, height } = item.getBoundingClientRect();
                const { fontSize, fontWeight } = getComputedStyle(item);
                return { x, y, width, height, fontSize, fontWeight };
            }));
            const initial = await metrics();
            const heading = page.locator(".g-page-heading h1");
            const titleSize = await heading.evaluate(el => getComputedStyle(el).fontSize);
            for (const [index, title] of [[2, "内置服务"], [0, "隧道管理"], [1, "智能路由 · 入口"]]) {
                await buttons.nth(index).click();
                await heading.getByText(title, { exact: true }).waitFor();
                assert.deepEqual(await metrics(), initial, width + "px 切换到" + title + "时导航跳动");
                assert.equal(await heading.evaluate(el => getComputedStyle(el).fontSize), titleSize);
            }
        }
        const entryChart = page.locator(".g-route-input-table tbody tr").first().locator(".g-probe-overview");
        const selectionTrack = entryChart.locator(".g-probe-selection");
        await selectionTrack.waitFor();
        assert.ok((await page.locator(".g-route-input-table tbody tr").first().boundingBox()).y < 180, "桌面首条入口应出现在顶部 180px 内");
        assert.equal(await entryChart.locator(".g-route-probe-current > strong").textContent(), backupMemberName);
        assert.equal(await selectionTrack.locator(".g-probe-member-band").count(), 2);
        assert.equal(await entryChart.locator(".g-probe-switch-marker").count(), 4, "切换竖线应在四条图对齐");
        assert.deepEqual(await entryChart.locator(".g-probe-ticks span").allTextContents(), ["11:34", "11:39", "11:44"]);
        const entryEcho = entryChart.locator(".g-probe-echo");
        assert.equal(await entryEcho.evaluate(el => getComputedStyle(el).getPropertyValue("--g-probe-count").trim()), "60");
        assert.equal((await entryEcho.boundingBox()).x, (await selectionTrack.boundingBox()).x);
        await entryEcho.focus();
        await entryChart.locator(".g-probe-reading").filter({ hasText: "Echo 端到端" }).getByText("正常 20 次", { exact: true }).waitFor();
        await entryEcho.press("Escape");
        const selectionWidth = (await selectionTrack.boundingBox()).width;
        await selectionTrack.hover({ position: { x: selectionWidth * 0.5 / 60, y: 10 } });
        await entryChart.locator(".g-probe-tooltip").getByText("未知", { exact: true }).waitFor();
        await selectionTrack.focus();
        await entryChart.locator(".g-probe-tooltip").getByText(backupMemberName, { exact: true }).waitFor();
        await selectionTrack.hover({ position: { x: selectionWidth * 35.5 / 60, y: 10 } });
        await entryChart.locator(".g-probe-tooltip").getByText(routeSwitchReason, { exact: true }).waitFor();
        await entryChart.locator(".g-probe-tooltip").getByText(primaryMemberName + " → " + backupMemberName, { exact: true }).waitFor();
        await selectionTrack.press("Escape");
        await screenshot("desktop-route-overview");
        const adviceButton=page.getByRole("button",{name:"选路建议",exact:true}).first();
        await adviceButton.click();
        await modal().getByText("选路建议 · auto_input",{exact:true}).waitFor();
        await modal().getByText("共 14 条 · 北京时间",{exact:true}).waitFor();
        assert.equal(adviceReads.at(-1),"input");
        assert.equal(await modal().getByText("模拟真实切换").count(),0);
        await modal().getByText("已采纳",{exact:true}).waitFor();
        await modal().getByText("下一页",{exact:true}).click();
        assert.equal(await modal().locator(".advice-item").count(),4);
        await modal().getByRole("button",{name:"UDP",exact:true}).click();
        await modal().getByText("切换冷却中",{exact:true}).waitFor();
        await modal().getByLabel("只看建议换线").check();
        assert.equal(await modal().locator(".advice-item").count(),6);
        assert.equal(await modal().getByText("切换冷却中").count(),0);
        failAdvice=true;
        await modal().getByRole("button",{name:"刷新",exact:true}).click();
        await modal().getByText("建议读取失败测试",{exact:false}).first().waitFor();
        failAdvice=false;
        await modal().getByText("重试",{exact:true}).click();
        await modal().locator(".advice-item").first().waitFor();
        await closeProbe();
        const firstEntry=page.locator(".g-route-input-table tbody tr").first();
        await firstEntry.getByText("编辑",{exact:true}).click();
        await modal().getByText("查看已记录的选路建议",{exact:true}).click();
        const nestedAdvice=page.locator(".g-advice-dialog .ivu-modal:visible");
        await nestedAdvice.locator(".advice-item").first().waitFor();
        await nestedAdvice.locator(".ivu-modal-close").click();
        await nestedAdvice.waitFor({state:"hidden"});
        await modal().getByText("编辑入口",{exact:true}).waitFor();
        await closeProbe();
        await entryChart.getByRole("button", { name: /最近切换 11:39:50/ }).click();
        await modal().getByText(routeSwitchReason, { exact: true }).waitFor();
        await closeProbe();
        await page.getByRole("button", { name: "切换规则", exact: true }).click();
        await modal().getByText(/所有成员必须使用相同的 input 协议/).waitFor();
        await modal().getByText("质量优先", { exact: true }).waitFor();
        await closeProbe();
        await page.getByRole("button", { name: "查看探测 · auto_input · " + primaryMemberName }).click();
        await modal().getByText("auto_input · 完整链路探测", { exact: true }).waitFor();
        await modal().getByText("15 次探测", { exact: true }).waitFor();
        assert.equal(historyReads.at(-1).route_uuid, "input");
        assert.equal(historyReads.at(-1).member, primaryMemberName);
        await screenshot("desktop-route-history");
        await modal().getByRole("button", { name: "逐条记录", exact: true }).click();
        await modal().getByText("入口：socks5-password", { exact: true }).first().waitFor();
        assert.equal(historyReads.at(-1).route_uuid, "input");
        await closeProbe();
        await page.setViewportSize({ width: 390, height: 844 });
        assert.ok((await page.locator(".g-card").first().boundingBox()).y < 215, "手机首条入口应出现在顶部 215px 内");
        await page.getByRole("button", { name: "探测图例", exact: true }).click();
        await modal().getByText("最近 10 分钟 · 北京时间 · 每格 10 秒", { exact: true }).waitFor();
        assert.equal(await modal().locator(".g-probe-key li").count(), 5);
        await closeProbe();
        const legacyCard = page.locator(".g-card").filter({ has: page.getByRole("button", { name: "auto_legacy", exact: true }) });
        const legacyChart = legacyCard.locator(".g-probe-overview");
        await legacyChart.locator(".g-probe-echo").getByText("暂无探测记录", { exact: true }).waitFor();
        await legacyChart.getByText("暂无首选记录", { exact: true }).waitFor();
        await legacyChart.getByText("旧版单跳入口", { exact: true }).waitFor();
        await overflow();
        await screenshot("mobile-route-overview");
        await adviceButton.click();
        await modal().locator(".advice-item").first().locator("summary").click();
        await modal().getByText(primaryMemberName+" · 23.4 分",{exact:true}).first().waitFor();
        await screenshot("mobile-route-advice");
        await page.setViewportSize({width:320,height:740});
        assert.ok(await modal().locator(".advice-items").evaluate(el=>el.scrollWidth<=el.clientWidth),"建议列表横向溢出");
        await closeProbe();
        await page.setViewportSize({width:390,height:844});
        await legacyCard.getByRole("button",{name:"选路建议",exact:true}).click();
        await modal().getByText("暂无符合条件的评估记录。",{exact:true}).waitFor();
        assert.equal(adviceReads.at(-1),"legacy");
        await closeProbe();
        const touch = await browser.newPage({ viewport: { width: 320, height: 740 }, hasTouch: true, isMobile: true });
        try {
            await touch.goto(base + "/#/route_input/list");
            const chart = touch.locator(".g-cards .g-card").first().locator(".g-probe-overview");
            await chart.locator(".g-probe-selection").tap();
            const details = chart.locator(".g-probe-tooltip");
            await details.getByText("首选隧道", { exact: true }).waitFor();
            const plotBox = await chart.locator(".g-probe-pair").boundingBox();
            const detailsBox = await details.boundingBox();
            assert.ok(detailsBox.y >= plotBox.y + plotBox.height, "手机时段详情应展开在图下方");
            await details.getByRole("button", { name: "收起时段详情" }).tap();
            await details.waitFor({ state: "hidden" });
            assert.equal(await touch.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);
        } finally {
            await touch.close();
        }
        const priorityCard = page.locator(".g-card").filter({ has: page.getByRole("button", { name: "auto_priority", exact: true }) });
        const priorityHistory = priorityCard.getByRole("button", { name: "查看探测 · auto_priority · " + primaryMemberName });
        assert.equal(await priorityHistory.isVisible(), false);
        await priorityCard.locator("summary").click();
        await priorityHistory.click();
        await modal().getByText("auto_priority · 完整链路探测", { exact: true }).waitFor();
        await modal().getByText("13 次探测", { exact: true }).waitFor();
        assert.equal(historyReads.at(-1).route_uuid, "priority");
        await overflow();
        await screenshot("mobile-route-history");
        await closeProbe();
        await legacyCard.locator("summary").click();
        await legacyCard.getByRole("button", { name: "查看探测 · auto_legacy · " + backupMemberName }).click();
        await modal().getByText("auto_legacy · 隧道帧探测", { exact: true }).waitFor();
        await modal().getByText("此范围内暂无探测记录", { exact: true }).waitFor();
        assert.equal(historyReads.at(-1).member, backupMemberName);
        await closeProbe();
        await page.setViewportSize({ width: 1440, height: 1050 });
        await goto("tunnel");
        await page.locator(".g-desktop-table tbody tr").first().waitFor();
        const runningFilter = page.getByRole("button", { name: "运行中 1", exact: true });
        assert.equal(await runningFilter.getAttribute("aria-pressed"), "true");
        const tagBar = page.locator(".g-tag-bar");
        assert.ok((await tagBar.boundingBox()).height < 65, "桌面标签栏应保持单行");
        assert.ok((await page.locator(".g-desktop-table tbody tr").first().boundingBox()).y < 245, "桌面首条隧道应紧跟标签栏");
        assert.equal(await page.getByRole("button", { name: "退出登录", exact: true }).count(), 1);
        assert.equal(await page.locator(".g-desktop-table tbody tr").count(), 1, "隧道管理默认仅显示运行中");
        const desktopRows = page.locator(".g-tunnel-table tbody tr");
        const mux = desktopRows.locator(".g-mux-count");
        await mux.waitFor();
        for (const width of [1280, 1440, 1920]) {
            await page.setViewportSize({ width, height: 1050 });
            const path = desktopRows.locator(".g-mux-path");
            assert.ok((await path.locator(".g-mux-endpoint").last().boundingBox()).height <= 20, "协议和连接数应在同一行");
            if (width === 1920) assert.ok((await path.boundingBox()).height <= 20, "宽屏下入口与出口应同一行");
        }
        await page.setViewportSize({ width: 1440, height: 1050 });
        await mux.getByRole("button", { name: "TCP_MUX 当前连接数 13" }).hover();
        const details = mux.getByRole("tooltip");
        await details.waitFor();
        assert.deepEqual(await details.locator("b").allTextContents(), ["13", "12", "1", "10", "40", "2～50"]);
        await screenshot("desktop-mux-details");
        await mux.locator("button").press("Escape");
        await details.waitFor({ state: "hidden" });
        const tagFilter = name => tagBar.locator(".g-tag-filter").filter({ hasText: name });
        await page.getByRole("button", { name: "全部 3", exact: true }).click();
        assert.equal(await mux.count(), 1, "非 TCPMux 隧道不显示连接数");
        await tagFilter("生产").click();
        assert.equal(await desktopRows.count(), 1);
        await tagFilter("香港").click();
        assert.equal(await desktopRows.count(), 2, "多选命中任一标签且不重复");
        await screenshot("desktop-tags");
        await page.getByRole("searchbox").fill("quic");
        assert.equal(await desktopRows.count(), 1);
        await runningFilter.click();
        assert.equal(await desktopRows.count(), 0);
        await page.getByRole("searchbox").fill("");
        assert.equal(await desktopRows.count(), 1);
        await tagBar.getByText("清空筛选").click();
        await page.getByRole("button", { name: "全部 3", exact: true }).click();
        await tagFilter("无标签").click();
        assert.equal(await desktopRows.count(), 1);
        await desktopRows.getByText("添加标签").click();
        const tagEditor = page.locator(".g-tunnel-table .g-tag-editor");
        await tagEditor.getByText("香港", { exact: true }).click();
        const tagQuery = tagEditor.getByRole("searchbox");
        await tagQuery.fill(" 测试 ");
        await tagQuery.press("Enter");
        await screenshot("desktop-tag-editor");
        failSave = true;
        await tagEditor.getByText("保存", { exact: true }).click();
        await tagEditor.getByText("保存标签失败测试").waitFor();
        failSave = false;
        await tagEditor.getByText("保存", { exact: true }).click();
        await tagFilter("测试").waitFor();
        assert.equal(await desktopRows.count(), 0, "保存后更新无标签筛选结果");
        assert.deepEqual(writes.at(-1).payload, { name: "failed_tunnel", uuid: "c", tags: ["香港", "测试"] });
        await tagBar.getByText("清空筛选").click();
        await runningFilter.click();
        assert.equal(await page.getByRole("columnheader", { name: "延迟 / 丢包" }).count(), 0);
        assert.equal(await page.getByRole("columnheader", { name: "探测状态" }).count(), 1);
        const overview = page.locator(".g-desktop-table .g-probe-overview");
        const frameTrack = overview.locator(".g-probe-frame"), routeTrack = overview.locator(".g-probe-route");
        await routeTrack.waitFor();
        const echoTrack = overview.locator(".g-probe-echo");
        await echoTrack.waitFor();
        assert.match(await overview.locator(".g-echo-metrics").innerText(), /418 ms/);
        assert.match(await overview.locator(".g-echo-metrics").innerText(), /2\/599/);
        const echoCenters = await overview.locator(".g-echo-summary > strong, .g-echo-metrics > span, .g-echo-summary > a")
            .evaluateAll(items => items.map(item => {
                const box = item.getBoundingClientRect();
                return box.y + box.height / 2;
            }));
        assert.equal(echoCenters.length, 5);
        assert.ok(Math.max(...echoCenters) - Math.min(...echoCenters) < 2, "桌面端 Echo 标题、三项指标和质量详情应在同一行");
        assert.equal(await page.locator(".g-nav-link").count(), 4);
        assert.equal(await overview.getByText("Echo 端到端",{exact:true}).count(),1);
        assert.equal(await overview.getByText("HTTPS 探测",{exact:false}).count(),1);
        assert.equal((await echoTrack.boundingBox()).x,(await frameTrack.boundingBox()).x);
        assert.equal(await overview.locator(".g-probe-source").textContent(), "2 个入口");
        assert.deepEqual(await overview.locator(".g-probe-ticks span").allTextContents(), ["11:34:00", "11:36:30", "11:39:00"]);
        await page.getByRole("columnheader", { name: "探测状态 · 近 5 分钟" }).waitFor();
        await overview.getByText("Echo", { exact: true }).waitFor();
        assert.equal(await echoTrack.evaluate(el => getComputedStyle(el).getPropertyValue("--g-probe-count").trim()), "30");
        await page.getByRole("button", { name: "探测图例", exact: true }).click();
        await modal().getByText("最近 5 分钟 · 北京时间 · 每格 10 秒", { exact: true }).waitFor();
        await modal().getByText(/慢至少 2 次且占比 ≥ 20%/).waitFor();
        await modal().getByText(/失败至少 2 次且占比 ≥ 10%/).waitFor();
        await modal().getByText("101–200 ms", { exact: true }).waitFor();
        await closeProbe();
        const frameBox = await frameTrack.boundingBox(), routeBox = await routeTrack.boundingBox();
        assert.ok(frameBox.x === routeBox.x && frameBox.y < routeBox.y, "两个探测图应在同一列上下对齐");
        assert.match(await frameTrack.evaluate(el => getComputedStyle(el).backgroundImage), /rgb\(232, 160, 169\)/);
        assert.match(await routeTrack.evaluate(el => getComputedStyle(el).backgroundImage), /rgb\(233, 194, 140\)/);
        const echoFill = await echoTrack.evaluate(el => el.style.getPropertyValue("--g-probe-fill"));
        for (const [index, status] of [[1, "excellent"], [2, "good"], [3, "elevated"], [4, "high"], [5, "severe"],
            [6, "excellent"], [8, "failed-light"], [13, "failed"], [17, "failed-light"], [21, "elevated"]]) {
            const color = `var(--g-probe-${status})`;
            const start = index / 30 * 100, end = (index + 1) / 30 * 100;
            assert.ok(echoFill.includes(`${color} ${start}%, ${color} ${end}%`), `Echo 第 ${index + 1} 格应为 ${status}`);
        }
        const slider = page.getByRole("slider", { name: "延迟基准" });
        const fill = track => track.evaluate(el => el.style.getPropertyValue("--g-probe-fill"));
        const httpsFill = await fill(routeTrack);
        assert.equal(await slider.inputValue(), "200");
        await slider.press("ArrowRight");
        assert.equal(await slider.inputValue(), "210");
        await slider.press("Home");
        assert.equal(await slider.inputValue(), "50");
        assert.ok((await fill(frameTrack)).includes("--g-probe-high"));
        assert.ok((await fill(echoTrack)).includes("--g-probe-severe"));
        assert.equal(await fill(routeTrack), httpsFill);
        await slider.press("End");
        assert.equal(await slider.inputValue(), "500");
        await page.getByRole("button", { name: "探测图例", exact: true }).click();
        await modal().getByText("251–500 ms", { exact: true }).waitFor();
        await closeProbe();
        assert.ok(!(await fill(echoTrack)).includes("--g-probe-severe"));
        assert.ok((await fill(echoTrack)).includes("--g-probe-failed-light"));
        await page.reload();
        await echoTrack.waitFor();
        assert.equal(await slider.inputValue(), "500");
        await page.getByRole("button", { name: "重置", exact: true }).click();
        assert.equal(await slider.inputValue(), "200");
        assert.equal(await fill(echoTrack), echoFill);
        await frameTrack.focus();
        await overview.getByText(/11:38:50 – 11:39:00/).waitFor();
        assert.ok(Math.abs((await frameTrack.locator(".g-probe-marker").boundingBox()).width * 30 - frameBox.width) < 1);
        await frameTrack.press("ArrowLeft");
        await overview.getByText(/11:38:40 – 11:38:50/).waitFor();
        await frameTrack.press("ArrowRight");
        await overview.locator(".g-probe-tooltip").getByText("P95 210 ms · 偏慢", { exact: true }).waitFor();
        await overview.locator(".g-probe-tooltip").getByText("慢 2 次（10%）", { exact: true }).waitFor();
        await overview.locator(".g-probe-tooltip").getByText("失败 1 次（25%）", { exact: true }).waitFor();
        await overview.locator(".g-probe-tooltip").getByText("正常 3 次（75%）", { exact: true }).waitFor();
        await overview.locator(".g-probe-tooltip").getByText("慢 1 次（100%）", { exact: true }).waitFor();
        await frameTrack.press("Escape");
        failOverview = true;
        const tunnelRefresh = page.locator(".g-toolbar").getByRole("button", { name: "刷新列表", exact: true });
        await Promise.all([page.waitForResponse("**/api/tunnel/list"), tunnelRefresh.click()]);
        await page.getByText("探测图更新失败，显示上次结果", { exact: false }).waitFor();
        assert.ok(await routeTrack.isVisible());
        failOverview = false;
        await page.getByRole("button", { name: "重试探测图", exact: true }).click();
        await page.getByText("探测图更新失败，显示上次结果", { exact: false }).waitFor({ state: "hidden" });
        await screenshot("desktop-probe-overview");
        await page.locator(".g-desktop-table .g-more").first().click();
        await page.locator(".ivu-dropdown-transfer:visible").getByText("探测历史", { exact: true }).click();
        await modal().getByText("探测历史 - goai_tcpmux_pw", { exact: true }).waitFor();
        await modal().getByText("56 次探测", { exact: true }).waitFor();
        assert.equal(historyReads.at(-1).view, "timeline");
        assert.equal(await modal().locator(".g-history-plot .g-history-failed .g-history-mark").count(), 2);
        assert.equal(await modal().locator(".g-history-plot .g-history-normal .g-history-mark").count(), 1);
        assert.equal(await modal().locator(".g-history-table").count(), 0);
        const plot = modal().getByRole("group", { name: /探测状态分布/ });
        await plot.focus();
        await modal().locator(".g-history-inspect").getByText("失败 1 次", { exact: true }).waitFor();
        await plot.press("Enter");
        await modal().getByText("1 次探测", { exact: true }).waitFor();
        assert.equal(await modal().getByLabel("时间范围").inputValue(), "custom");
        await modal().getByRole("button", { name: "返回上个范围", exact: true }).click();
        await modal().getByText("56 次探测", { exact: true }).waitFor();
        await screenshot("desktop-history-timeline");
        await page.setViewportSize({ width: 390, height: 844 });
        const mobileTagHeight = (await tagBar.boundingBox()).height;
        assert.ok(mobileTagHeight < 75, "手机标签栏应保持单行滚动");
        assert.ok((await page.locator(".g-card").first().boundingBox()).y - mobileTagHeight < 260, "除标签栏和间距外，保持手机首条隧道位置");
        await overflow();
        await screenshot("mobile-history-timeline");
        await page.setViewportSize({ width: 1440, height: 1050 });
        await modal().getByRole("button", { name: "逐条记录", exact: true }).click();
        await modal().getByText(historyTime.replace("T", " "), { exact: true }).first().waitFor();
        assert.equal(await modal().locator(".ivu-table-tbody tr").count(), 50);
        assert.equal(historyReads.at(-1).uuid, "a");
        await modal().getByRole("button", { name: "下一页", exact: true }).click();
        await modal().getByText("第 2 页", { exact: true }).waitFor();
        await page.waitForFunction(() => document.querySelectorAll(".ivu-modal:not([style*='display: none']) .ivu-table-tbody tr").length === 6);
        assert.equal(historyReads.at(-1).before, "7");
        await modal().getByRole("button", { name: "上一页", exact: true }).click();
        await modal().getByText("第 1 页", { exact: true }).waitFor();
        await modal().getByLabel("探测类型").selectOption("route");
        await modal().getByText("入口：socks5-password", { exact: true }).first().waitFor();
        assert.equal(historyReads.at(-1).kind, "route");
        await modal().getByLabel("探测结果").selectOption("slow");
        await modal().getByText("此范围内暂无探测记录", { exact: true }).waitFor();
        assert.equal(historyReads.at(-1).status, "slow");
        await modal().getByLabel("时间范围").selectOption("168");
        await page.waitForFunction(() => document.querySelector(".g-history-filters select").value === "168");
        await page.waitForTimeout(100);
        assert.equal(Number(historyReads.at(-1).until) - Number(historyReads.at(-1).since), 168 * 3600000);
        failHistory = true;
        await modal().getByRole("button", { name: "刷新", exact: true }).click();
        await modal().getByRole("alert").getByText("历史查询失败测试", { exact: false }).waitFor();
        failHistory = false;
        await modal().getByRole("button", { name: "重试", exact: true }).click();
        await modal().getByText("此范围内暂无探测记录", { exact: true }).waitFor();
        await modal().getByLabel("探测结果").selectOption("");
        await modal().getByText("入口：socks5-password", { exact: true }).first().waitFor();
        const historyQuery = async (action) => {
            const response = page.waitForResponse(res => res.url().includes("/api/tunnel/probe_history?"));
            await Promise.all([response, action()]);
            await page.waitForFunction(() => document.querySelector(".g-history-table").getAttribute("aria-busy") === "false");
        };
        await historyQuery(() => modal().getByLabel("探测类型").selectOption(""));
        const preset = historyReads.at(-1);
        const beijingInput = ms => new Date(Number(ms) + 8 * 3600000).toISOString().slice(0, 19);
        const startInput = modal().getByLabel("开始时间（北京时间）", { exact: true });
        const endInput = modal().getByLabel("结束时间（北京时间）", { exact: true });
        assert.equal(await startInput.inputValue(), beijingInput(preset.since), "快捷范围应直接显示北京时间");
        assert.equal(await endInput.inputValue(), beijingInput(preset.until));
        const changeTime = async (input, value) => {
            await input.fill(value);
            await input.dispatchEvent("change");
        };
        await historyQuery(() => changeTime(startInput, historyTime));
        assert.equal(await modal().getByLabel("时间范围").inputValue(), "custom", "编辑起止时间应自动切换为自定义");
        assert.equal(await endInput.inputValue(), beijingInput(preset.until), "只修改开始时间应保留当前结束时间");
        await historyQuery(() => changeTime(endInput, historyTime));
        assert.equal(await modal().locator(".ivu-table-tbody tr").count(), 50, "相同起止秒应包含该秒内的记录");
        const custom = { ...historyReads.at(-1) };
        assert.equal(Number(custom.since), Date.parse(historyTime + "+08:00"), "查询时间不能随浏览器时区变化");
        assert.equal(Number(custom.until), Number(custom.since) + 999);
        await historyQuery(() => modal().getByRole("button", { name: "下一页", exact: true }).click());
        assert.equal(await modal().locator(".ivu-table-tbody tr").count(), 5);
        assert.equal(historyReads.at(-1).since, custom.since);
        assert.equal(historyReads.at(-1).until, custom.until);
        await historyQuery(() => modal().getByLabel("探测类型").selectOption("route"));
        await modal().getByText("第 1 页", { exact: true }).waitFor();
        assert.equal(historyReads.at(-1).before, undefined, "修改筛选应重置游标");
        assert.equal(historyReads.at(-1).since, custom.since);
        await historyQuery(() => modal().getByRole("button", { name: "刷新", exact: true }).click());
        assert.equal(historyReads.at(-1).until, custom.until, "刷新应保留自定义区间");
        const readCount = historyReads.length;
        await changeTime(startInput, beijingInput(Number(custom.until) + 1000));
        await modal().getByRole("alert").getByText("开始时间不能晚于结束时间", { exact: false }).waitFor();
        await changeTime(startInput, "");
        await modal().getByRole("alert").getByText("请选择完整的开始时间和结束时间", { exact: false }).waitFor();
        assert.equal(historyReads.length, readCount, "无效时间区间不能发送查询");
        await historyQuery(() => changeTime(startInput, historyTime));
        const beforeRecord = beijingInput(Number(custom.since) - 1000);
        await historyQuery(() => changeTime(startInput, beforeRecord));
        await historyQuery(() => changeTime(endInput, beforeRecord));
        await modal().getByText("此范围内暂无探测记录", { exact: true }).waitFor();
        const afterRecord = beijingInput(Number(custom.until) + 1000);
        await historyQuery(() => changeTime(endInput, afterRecord));
        await historyQuery(() => changeTime(startInput, afterRecord));
        await modal().getByText("此范围内暂无探测记录", { exact: true }).waitFor();
        await historyQuery(() => changeTime(startInput, historyTime));
        await historyQuery(() => changeTime(endInput, historyTime));
        await historyQuery(() => modal().getByLabel("时间范围").selectOption("1"));
        assert.equal(Number(historyReads.at(-1).until) - Number(historyReads.at(-1).since), 3600000);
        assert.equal(await startInput.inputValue(), beijingInput(historyReads.at(-1).since));
        await historyQuery(() => modal().getByLabel("时间范围").selectOption("custom"));
        assert.equal(historyReads.at(-1).since, custom.since, "切换回自定义应保留所选区间");
        await screenshot("desktop-history");
        await page.setViewportSize({ width: 390, height: 844 });
        await overflow();
        await screenshot("mobile-history");
        await modal().locator(".ivu-modal-close").click();
        await page.setViewportSize({ width: 1440, height: 1050 });
        await screenshot("desktop");
        // 验证多条不同量级隧道下的统一刻度（平方根）、独立刻度切换、峰值排序、量级分层与对比度。
        const speedRows = [
            { ...tunnels[0], uuid: "t_idle", name: "speed_idle_udp", input: "udp@0.0.0.0:1080", output: "udp@154.36.173.131:4000" },
            { ...tunnels[0], uuid: "a", name: "speed_active_tcp" },
            { ...tunnels[0], uuid: "t_burst", name: "speed_burst_mux", input: "tcp@0.0.0.0:3128", output: "tcp_mux@101.32.190.230:4008" },
            { ...tunnels[0], uuid: "t_fast", name: "speed_fast_socks", input: "socks5x@0.0.0.0:1073", output: "tcp_mux@154.36.173.131:4001" },
            { ...tunnels[1], uuid: "t_off", name: "speed_disabled_off" },
        ];
        await page.route("**/api/tunnel/list**", route =>
            route.fulfill({
                json: {
                    code: 200,
                    data: {
                        version: "ui-test",
                        list: speedRows,
                        pagination: { total_nums: speedRows.length, page_size: 20, current_page: 1 },
                    },
                },
            }),
        );
        try {
            await Promise.all([page.waitForResponse("**/api/tunnel/list**"), tunnelRefresh.click()]);
            await page.locator(".g-desktop-table tbody tr").filter({ hasText: "speed_burst_mux" }).waitFor();
            const speedHeader = page.locator(".g-desktop-table th.g-tunnel-speed-cell");
            assert.equal(await speedHeader.getAttribute("aria-sort"), "none");
            // 默认统一刻度（平方根映射）：四条运行中隧道共用 20 M / 5 M / 0 刻度。
            const sharedAxes = await page.locator(".g-desktop-table .g-traffic-axis").evaluateAll(els =>
                els.map(el => [...el.querySelectorAll("span")].map(s => s.textContent)),
            );
            assert.deepEqual(sharedAxes, Array(4).fill(["20 M", "5 M", "0"]), "默认统一刻度应共享平方根坐标轴");
            assert.equal(await page.locator(".g-desktop-table .g-traffic-peak.g-speed-tier-burst").count(), 1);
            assert.equal(await page.locator(".g-desktop-table .g-traffic-peak.g-speed-tier-fast").count(), 1);
            assert.equal(await page.locator(".g-desktop-table .g-traffic-peak.g-speed-tier-active").count(), 1);
            assert.equal(await page.locator(".g-desktop-table .g-traffic-peak.g-speed-tier-idle").count(), 1);
            // 按网速降序排序：最高峰值置顶，再点击切升序，再点击恢复默认。
            const rowNames = async () => (await page.locator(".g-desktop-table tbody tr .g-name").allTextContents()).map(s => s.trim());
            await speedHeader.locator(".g-speed-sort").click();
            assert.equal(await speedHeader.getAttribute("aria-sort"), "descending");
            assert.deepEqual(await rowNames(), ["speed_burst_mux", "speed_fast_socks", "speed_active_tcp", "speed_idle_udp"]);
            await overflow();
            await readableText();
            await screenshot("desktop-traffic-unified");
            // 切换到全部后，停用隧道在升序/降序下都应排在有数据隧道之后。
            await page.getByRole("button", { name: "全部 5", exact: true }).click();
            assert.deepEqual(await rowNames(), ["speed_burst_mux", "speed_fast_socks", "speed_active_tcp", "speed_idle_udp", "speed_disabled_off"]);
            await speedHeader.locator(".g-speed-sort").click();
            assert.equal(await speedHeader.getAttribute("aria-sort"), "ascending");
            assert.deepEqual(await rowNames(), ["speed_idle_udp", "speed_active_tcp", "speed_fast_socks", "speed_burst_mux", "speed_disabled_off"]);
            await speedHeader.locator(".g-speed-sort").click();
            assert.equal(await speedHeader.getAttribute("aria-sort"), "none");
            assert.deepEqual(await rowNames(), ["speed_idle_udp", "speed_active_tcp", "speed_burst_mux", "speed_fast_socks", "speed_disabled_off"]);
            await page.getByRole("button", { name: "运行中 4", exact: true }).click();
            // 切换独立刻度：每行按各自峰值独立线性缩放，并验证刷新记忆与手机端布局。
            await speedHeader.getByRole("button", { name: "独立", exact: true }).click();
            const individualAxes = await page.locator(".g-desktop-table .g-traffic-axis").evaluateAll(els =>
                els.map(el => [...el.querySelectorAll("span")].map(s => s.textContent)),
            );
            assert.deepEqual(individualAxes, [
                ["2 K", "1 K", "0"],
                ["20 K", "10 K", "0"],
                ["20 M", "10 M", "0"],
                ["5 M", "2.5 M", "0"],
            ], "独立刻度应各自按线性比例缩放");
            await page.reload();
            await page.locator(".g-desktop-table tbody tr").filter({ hasText: "speed_burst_mux" }).waitFor();
            assert.equal(await speedHeader.getByRole("button", { name: "独立", exact: true }).getAttribute("aria-pressed"), "true");
            await speedHeader.getByRole("button", { name: "统一", exact: true }).click();
            await page.setViewportSize({ width: 1280, height: 900 });
            await overflow();
            await readableText();
            await page.setViewportSize({ width: 390, height: 844 });
            await page.locator(".g-card-speed .g-speed-sort").first().click();
            assert.deepEqual(
                (await page.locator(".g-card .g-name").allTextContents()).map(s => s.trim()),
                ["speed_burst_mux", "speed_fast_socks", "speed_active_tcp", "speed_idle_udp"],
            );
            await overflow();
            await readableText();
            await screenshot("mobile-traffic-unified");
            // 恢复默认排序，避免影响后续已有断言。
            await page.locator(".g-card-speed .g-speed-sort").first().click();
            await page.locator(".g-card-speed .g-speed-sort").first().click();
            await page.setViewportSize({ width: 1440, height: 1050 });
        } finally {
            await page.unroute("**/api/tunnel/list**");
            await Promise.all([page.waitForResponse("**/api/tunnel/list**"), tunnelRefresh.click()]);
            await page.locator(".g-desktop-table tbody tr").filter({ hasText: "goai_tcpmux_pw" }).waitFor();
        }
        const endpoints = page.locator(".g-tunnel-endpoints code");
        assert.deepEqual(await endpoints.allTextContents(), ["0.0.0.0:1072", "154.36.173.131:4000"]);
        assert.ok(await endpoints.first().evaluate(el => parseFloat(getComputedStyle(el).fontSize) >= 12));
        for (const width of [320, 375, 390, 414, 768, 900, 1024, 1440, 1920]) {
            await page.setViewportSize({ width, height: 844 });
            await overflow();
            await readableText();
            const filters = await page.getByRole("group", { name: "状态筛选" }).boundingBox();
            const tools = await page.locator(".g-toolbar-actions").boundingBox();
            assert.ok(filters && tools && filters.x + filters.width <= tools.x, `宽度 ${width} 下筛选器与工具按钮重叠`);
            assert.ok(await tunnelRefresh.isVisible());
        }
        await page.setViewportSize({ width: 390, height: 844 });
        assert.ok(
            await page
                .locator(".g-card-endpoint .g-endpoint")
                .first()
                .evaluate((el) => parseFloat(getComputedStyle(el).fontSize) >= 13),
        );
        for (const label of await page.locator(".g-endpoint-label").evaluateAll((els) =>
            els.map((el) => ({
                width: el.clientWidth,
                height: el.clientHeight,
                font: parseFloat(getComputedStyle(el).fontSize),
            })),
        )) {
            assert.ok(label.width >= label.font * 2 && label.height < label.font * 2.5, "入口出口标签换行");
        }
        const cardProbes = page.locator(".g-card .g-card-probes").first();
        assert.equal(await cardProbes.locator(".g-probe-strip:visible").count(), 3);
        assert.equal(await cardProbes.locator(".g-probe-ticks:visible").count(), 1);
        const cardMux = page.locator(".g-card-endpoint .g-mux-count");
        await cardMux.locator("button").click();
        await cardMux.getByRole("tooltip").waitFor();
        await overflow();
        await cardMux.locator("button").press("Escape");
        await screenshot("mobile");
        const mobileEditor = page.locator(".g-card .g-tag-editor");
        await page.locator(".g-card .g-tag-add").first().click();
        await mobileEditor.getByText("生产", { exact: true }).click();
        await mobileEditor.getByText("取消", { exact: true }).click();
        assert.equal(await page.locator(".g-card .g-tag-label").count(), 2, "取消应丢弃修改");
        await slider.press("Home");
        assert.ok((await fill(cardProbes.locator(".g-probe-frame"))).includes("--g-probe-high"));
        await page.getByRole("button", { name: "重置", exact: true }).click();
        await page.getByRole("button", { name: "全部 3", exact: true }).click();
        await page.getByRole("searchbox").fill("quic");
        assert.equal(await page.locator(".g-card").count(), 1);
        await page.getByRole("searchbox").fill("");
        await page.getByRole("button", { name: "已停用 1", exact: true }).click();
        assert.equal(await page.locator(".g-card").count(), 1);
        assert.equal(await cardProbes.getByText("暂无探测记录", { exact: true }).count(), 1);
        await cardProbes.getByText("Echo 未开启", {exact:true}).waitFor();
        await page.getByRole("button", { name: "全部 3", exact: true }).click();
        failToggle = true;
        await page.locator(".g-card .g-switch").first().click();
        await page.getByText("启停失败测试", { exact: true }).waitFor();
        assert.equal(await page.locator(".g-card .g-switch").first().getAttribute("aria-checked"), "true");
        failToggle = false;
        await page.locator(".g-card .g-switch").first().click();
        await page.waitForFunction(
            () => document.querySelector(".g-card .g-switch").getAttribute("aria-checked") === "false",
        );
        await page.locator(".g-card .g-switch").first().click();
        await page.waitForFunction(
            () => document.querySelector(".g-card .g-switch").getAttribute("aria-checked") === "true",
        );
        await page.locator(".g-card").first().getByText("编辑", { exact: true }).click();
        await page.locator(".g-form-panel").waitFor();
        await page.reload();
        await page.locator(".g-form-panel").waitFor();
        await page.locator(".g-field input").first().fill("edited_tunnel");
        await page.locator(".g-advanced summary").click();
        assert.equal(await page.locator(".g-advanced textarea").count(), 4);
        await overflow();
        await readableText();
        failSave = true;
        await page.getByRole("button", { name: "保存配置", exact: true }).click();
        await page.getByText("保存失败测试", { exact: true }).waitFor();
        assert.ok(await page.locator(".g-form-panel").isVisible());
        failSave = false;
        await page.getByRole("button", { name: "保存配置", exact: true }).click();
        await page.locator(".g-card").first().getByText("edited_tunnel", { exact: true }).waitFor();
        const edit = writes.find((w) => w.kind === "tunnel" && w.action === "edit");
        for (const key of [
            "input",
            "output",
            "mode",
            "in_proto_cfg",
            "out_proto_cfg",
            "in_decrypt_mode",
            "in_decrypt_key",
            "out_crypt_mode",
            "out_crypt_key",
            "in_extend",
            "out_extend",
        ])
            assert.ok(key in edit.payload, key);
        await page.locator(".g-card .g-more").first().click();
        await page.locator(".ivu-dropdown-transfer:visible").getByText("MTR 诊断", { exact: true }).click();
        await page.locator(".xterm-screen").waitFor();
        await overflow();
        await screenshot("mobile-mtr");
        await page.locator(".ivu-modal-footer:visible").getByText("关闭", { exact: true }).click();
        await page.locator(".mtr-modal-shell .ivu-modal").waitFor({ state: "hidden" });
        await new Promise((resolve) => setTimeout(resolve, 100));
        assert.ok(streamClosed, "关闭 MTR 后未释放连接");
        // 克隆与导入继续使用现有接口，克隆必须默认禁用并保留原协议参数。
        await page.locator(".g-card .g-more").first().click();
        await page.locator(".ivu-dropdown-transfer:visible").getByText("克隆隧道", { exact: true }).click();
        await page.getByRole("button", { name: /^全部 \d+$/ }).click();
        await page.locator(".g-card").getByText("edited_tunnel-copy", { exact: true }).waitFor();
        const clone = writes.filter((w) => w.kind === "tunnel" && w.action === "import").at(-1).payload;
        assert.equal(clone.disabled, true);
        assert.deepEqual(clone.tags, ["香港", "生产"]);
        assert.equal(clone.input, tunnels.find((t) => t.name === "edited_tunnel").input);
        assert.notEqual(clone.uuid, tunnels.find((t) => t.name === "edited_tunnel").uuid);
        await page.locator("#input").setInputFiles({
            name: "browser-import.tun",
            mimeType: "application/json",
            buffer: Buffer.from(JSON.stringify({ ...clone, uuid: "browser-import", name: "browser-import" })),
        });
        await page.locator(".g-card").getByText("browser-import", { exact: true }).waitFor();
        await page.locator(".g-card .g-more").first().click();
        const [exportPage] = await Promise.all([
            page.waitForEvent("popup"),
            page.locator(".ivu-dropdown-transfer:visible").getByText("导出配置", { exact: true }).click(),
        ]);
        await exportPage.waitForLoadState();
        assert.ok(exportPage.url().includes("/api/tunnel/export?name=browser-import"));
        await exportPage.close();
        await page.locator(".g-card .g-more").first().click();
        await page.locator(".ivu-dropdown-transfer:visible").getByText("删除隧道", { exact: true }).click();
        await modal().getByRole("button", { name: "确认删除", exact: true }).click();
        await page
            .locator(".g-card")
            .getByText("browser-import", { exact: true })
            .waitFor({ state: "hidden" });
        await page.getByRole("button", { name: "检测工具", exact: false }).click();
        await modal().getByRole("button", { name: "SOCKS5 检测", exact: true }).click();
        await page.getByText("socks5 tcp 检测结果", { exact: true }).waitFor();
        await page.getByText("socks5 udp 检测结果", { exact: true }).waitFor();
        await modal().locator(".ivu-switch").click();
        await page.waitForFunction(() => document.body.innerText.includes("已开启，每秒探测"));
        await modal().locator(".ivu-modal-close").click();
        assert.equal(await page.locator(".g-bottom-nav button").count(), 4);
        await page.locator(".g-bottom-nav").getByText("路由入口", { exact: true }).click();
        await page.locator(".g-page-heading h1").getByText("智能路由 · 入口", { exact: true }).waitFor();
        const count = probeCount;
        await new Promise((resolve) => setTimeout(resolve, 1100));
        assert.equal(probeCount, count, "离开页面后探测未停止");
        for (const [kind, label] of [
            ["route_input", "路由入口"],
            ["service", "服务"],
        ]) {
            await page.locator(".g-bottom-nav").getByText(label, { exact: true }).click();
            await page.locator(".g-card").first().waitFor();
            await overflow();
            await readableText();
            await page.locator(".g-card").first().getByText("编辑", { exact: true }).click();
            await modal().waitFor();
            await overflow();
            await readableText();
            if (kind !== "service") {
                await modal()
                    .locator(".g-member-order li")
                    .first()
                    .getByRole("button", { name: /下移/ })
                    .click();
                assert.ok(
                    (await modal().locator(".g-member-order li").first().textContent()).includes(
                        backupMemberName,
                    ),
                );
            }
            failSave = true;
            if (kind === "route_input") {
                await modal().getByText("2 条共 2.83 GB", { exact: false }).waitFor();
                const thresholdGrid = modal().locator(".g-route-threshold-grid");
                for (const [label, expected, value] of [["连续失败次数", "2", "4"], ["备用连续正常次数", "2", "3"], ["切换冷却秒", "60", "0"]]) {
                    const input = thresholdGrid.getByRole("spinbutton", { name: label, exact: true });
                    assert.equal(await input.inputValue(), expected);
                    assert.equal(await input.getAttribute("inputmode"), "numeric");
                    await input.fill(value);
                    await input.blur();
                }
                for (const width of [320, 375, 390]) {
                    await page.setViewportSize({ width, height: 844 });
                    await thresholdGrid.scrollIntoViewIfNeeded();
                    const boxes = await thresholdGrid.locator("input").evaluateAll(fields => fields.map(field => {
                        const { x, y, width, height } = field.getBoundingClientRect();
                        return { x, y, width, height };
                    }));
                    assert.ok(boxes.every((box, index) => box.height >= 44 && box.x + box.width <= width && Math.abs(box.y - boxes[0].y) < 1 && (!index || box.x > boxes[index - 1].x)), "窄屏的三个切换阈值应并排，输入框至少 44px 高");
                    await overflow();
                }
                await screenshot("mobile-switch-thresholds");
                await modal().getByPlaceholder("HTTPS 下载 URL").fill("https://download.example.com/probe.bin");
                await modal().getByPlaceholder("HTTPS 连通性 URL").fill("https://check.example.com/ok");
                const interval = modal().locator('[aria-label="探测间隔秒"] input');
                await interval.fill("60");
                await interval.blur();
                await modal().getByText("2 条共 1.42 GB", { exact: false }).waitFor();
                await overflow();
                await readableText();
                await screenshot("mobile-quality-config");
            }
            const [failedSave] = await Promise.all([
                page.waitForResponse((response) => response.url().includes("/api/" + kind + "/edit")),
                save().click(),
            ]);
            assert.equal((await failedSave.json()).code, 500);
            await page.getByText("保存失败测试", { exact: true }).last().waitFor();
            assert.ok(await modal().isVisible());
            failSave = false;
            await save().click();
            await modal().waitFor({ state: "hidden" });
            if (kind !== "service")
                assert.equal(
                    writes.filter((w) => w.kind === kind && w.action === "edit").at(-1).payload.members[0],
                    backupMemberName,
                );
            if (kind === "route_input") {
                const payload = writes.filter((w) => w.kind === kind && w.action === "edit").at(-1).payload;
                assert.equal(payload.policy, "quality");
                assert.equal(payload.quality.download_url, "https://download.example.com/probe.bin");
                assert.equal(payload.quality.connectivity_url, "https://check.example.com/ok");
                assert.equal(payload.quality.interval_sec, 60);
                assert.equal(payload.quality.failover_failures, 4);
                assert.equal(payload.quality.recovery_successes, 3);
                assert.equal(payload.quality.switch_cooldown_sec, 0);
                await page.locator(".g-card").first().getByText("编辑", { exact: true }).click();
                await modal().waitFor();
                assert.equal(await modal().getByPlaceholder("HTTPS 下载 URL").inputValue(), payload.quality.download_url);
                assert.equal(await modal().getByRole("spinbutton", { name: "切换冷却秒", exact: true }).inputValue(), "0");
                await modal().getByRole("button", { name: "取消", exact: true }).click();
                const priority = page.locator(".g-card").filter({ has: page.locator(".g-name", { hasText: "auto_priority" }) });
                await priority.getByText("优先级故障转移（完整链路）", { exact: true }).waitFor();
                assert.ok((await priority.textContent()).includes("连续正常 2"));
                assert.ok(!(await priority.textContent()).includes("评估中"), "优先级策略不应等待窗口收满");
                await priority.getByText("编辑", { exact: true }).click();
                assert.equal(await modal().getByPlaceholder("HTTPS 下载 URL").inputValue(), "https://priority.example.com/probe.bin");
                await modal().getByText("高优先级连续正常 2 次", { exact: false }).waitFor();
                const recovery = modal().getByRole("spinbutton", { name: "备用连续正常次数", exact: true });
                await recovery.fill("5");
                await recovery.blur();
                const choosePolicy = async (label) => {
                    await modal().locator('[aria-label="切换策略"]').click();
                    await page.locator(".ivu-select-dropdown:visible .ivu-select-item").getByText(label, { exact: true }).click();
                };
                await choosePolicy("质量优先（完整链路）");
                await choosePolicy("优先级故障转移（完整链路）");
                assert.equal(await recovery.inputValue(), "5");
                await modal().getByText("高优先级连续正常 5 次", { exact: false }).waitFor();
                assert.equal(await modal().getByPlaceholder("HTTPS 下载 URL").inputValue(), "https://priority.example.com/probe.bin");
                await overflow();
                await screenshot("mobile-priority-config");
                await save().click();
                await modal().waitFor({ state: "hidden" });
                const priorityPayload = writes.filter((w) => w.kind === kind && w.action === "edit").at(-1).payload;
                assert.equal(priorityPayload.policy, "priority");
                assert.equal(priorityPayload.quality.interval_sec, 45);
                assert.equal(priorityPayload.quality.download_url, "https://priority.example.com/probe.bin");
                assert.equal(priorityPayload.quality.recovery_successes, 5);
                assert.equal(priorityPayload.quality.failover_failures, 2);
                assert.equal(priorityPayload.quality.switch_cooldown_sec, 60);
                const legacy = page.locator(".g-card").filter({ has: page.locator(".g-name", { hasText: "auto_legacy" }) });
                await legacy.getByText("优先级故障转移（旧版单跳探测）", { exact: true }).waitFor();
                await legacy.getByText("legacy_tcp：完整链路探测要求 member 的 input 为 socks5x", { exact: true }).waitFor();
                await legacy.getByText("编辑", { exact: true }).click();
                await modal().getByText("保存将升级为完整链路探测", { exact: false }).waitFor();
                await overflow();
                await screenshot("mobile-legacy-config");
                await modal().getByRole("button", { name: "取消", exact: true }).click();
                await page.setViewportSize({ width: 1440, height: 1050 });
                await overflow();
                await readableText();
                await screenshot("desktop-priority-routes");
                await page.setViewportSize({ width: 390, height: 844 });
            }
            await screenshot("mobile-" + kind);
        }
        failList = true;
        await page.getByRole("button", { name: "刷新", exact: true }).click();
        await page.getByText("列表加载失败测试", { exact: true }).waitFor();
        failList = false;
        await page.getByRole("button", { name: "重试", exact: true }).click();
        await page.locator(".g-card").first().waitFor();
        // 所有服务类型均可打开原有配置字段，特别是 SOCKS 的认证与超时。
        for (const type of ["http_proxy", "socks5_server", "socks5x_server"]) {
            const card = page.locator(".g-card").filter({ has: page.locator(".g-name", { hasText: type }) });
            await card.getByText("编辑", { exact: true }).click();
            if (type.includes("socks"))
                assert.ok(await modal().getByText("tcp超时(秒)", { exact: true }).isVisible());
            if (type === "socks5_server")
                assert.ok(await modal().getByText("用户名(可空)", { exact: true }).isVisible());
            await modal().getByRole("button", { name: "取消", exact: true }).click();
        }
        await page.setViewportSize({ width: 320, height: 740 });
        await page.locator(".g-actions .primary").click();
        await overflow();
        await screenshot("small-mobile-form");
        await readableText();
        // 新建和编辑共用同一个表单，确保新建走独立端点且保留原协议默认值。
        await goto("tunnel");
        await page.getByRole("button", { name: "新建隧道", exact: true }).click();
        await page.locator(".g-form-panel").waitFor();
        assert.equal(await page.locator(".g-field input").first().inputValue(), "tcp客户端");
        await page.locator(".g-advanced summary").click();
        const minimum = page.getByLabel("出口最小连接数");
        const maximum = page.getByLabel("出口最大连接数");
        assert.equal(await minimum.inputValue(), "2");
        assert.equal(await maximum.inputValue(), "50");
        assert.equal(await page.getByLabel("入口最小连接数").count(), 0);
        const ext = page.locator(".g-advanced textarea").last();
        await ext.fill('{"mux_conn":10,"auto_expire":30}');
        assert.equal(await minimum.inputValue(), "10");
        assert.equal(await maximum.inputValue(), "10");
        await minimum.fill("3");
        await minimum.blur();
        assert.deepEqual(JSON.parse(await ext.inputValue()), {mux_min_conn:3,mux_max_conn:10,auto_expire:30});
        await ext.fill('{"mux_min_conn":2,"mux_max_conn":50,"frame_header_enable":true}');
        await overflow();
        await page.getByRole("button", { name: "保存配置", exact: true }).click();
        await page.locator(".g-card").getByText("tcp客户端", { exact: true }).waitFor();
        const created = writes.find(w => w.kind === "tunnel" && w.action === "create").payload;
        assert.equal("uuid" in created, false);
        assert.equal(created.input, "tcp@0.0.0.0:4000");
        assert.equal(created.output, "tcp_mux@127.0.0.1:9999");
        assert.equal(created.out_crypt_key, "goodweather");
        assert.deepEqual(JSON.parse(created.out_extend), { mux_min_conn: 2, mux_max_conn: 50, frame_header_enable: true });
        // 实际通过 EventSource 接收列表变化，确认合并后的标签筛选同步更新。
        await page.locator(".g-refresh-mode").click();
        await page.locator(".g-refresh-control.is-live").waitFor();
        await page.locator(".g-tag-filter").filter({ hasText: "推送标签" }).waitFor();
        await page.getByRole("button", { name: "TCP_MUX 当前连接数 7" }).waitFor();
        await page.locator(".g-refresh-mode").click();
        assert.equal(await page.locator(".g-refresh-mode").getAttribute("aria-checked"), "false");
        await page.route("**/api/auth/session", (route) =>
            route.fulfill({ json: { code: 200, data: { authenticated: false } } }),
        );
        await page.goto(base + "/login");
        assert.equal(
            await page
                .locator("label")
                .first()
                .evaluate((el) => getComputedStyle(el).color),
            "rgb(71, 85, 105)",
        );
        await overflow();
        assert.deepEqual(errors, [], "浏览器运行错误");
        console.log(
            "通过：三个页面、9 种宽度、文字对比度与地址字号、长 IPv6、默认运行中筛选、隧道 Echo、单跳、HTTPS 三轨图/跨时区/刷新重试、入口首选隧道/Echo/切换标记/策略说明、探测状态时间图/放大/入口线路/自定义时间区间/筛选/翻页、搜索筛选、保存失败重试、真实字段、四种服务、成员排序、两种入口策略共用探测配置与切换保留、优先级状态、旧版兼容提示、启停失败回退、导入导出、克隆删除、SOCKS5 双阶段检测、MTR 关闭与探测清理。",
        );
    } finally {
        await browser.close();
        await new Promise((resolve) => server.close(resolve));
    }
}
main().catch((error) => {
    console.error(error);
    process.exitCode = 1;
    server.close();
});
