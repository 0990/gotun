(function (global) {
    "use strict";

    const paths = {
        tunnel: "M4 7h11m-3-3 3 3-3 3M20 17H9m3-3-3 3 3 3M4 5v4m16 6v4",
        input: "M5 4v4a4 4 0 0 0 4 4h10m-3-3 3 3-3 3M5 20v-4a4 4 0 0 1 4-4",
        service: "M5 4h14v6H5zM5 14h14v6H5zM8 7h.01M8 17h.01m4-10h4m-4 10h4",
        relay: "M4 7h15m-4-4 4 4-4 4m5 6H5m4-4-4 4 4 4",
        search: "M16 16l4 4M17 10.5a6.5 6.5 0 1 1-13 0 6.5 6.5 0 0 1 13 0",
        plus: "M12 5v14M5 12h14",
        tag: "M3 4a1 1 0 0 1 1-1h8l9 9a1.5 1.5 0 0 1 0 2l-7 7a1.5 1.5 0 0 1-2 0l-9-9Z M9 7.5A1.5 1.5 0 1 1 6 7.5a1.5 1.5 0 0 1 3 0",
        check: "m4 12 5 5L20 6",
        close: "m6 6 12 12M18 6 6 18",
        import: "M12 3v12m-4-4 4 4 4-4M4 15v5h16v-5",
        refresh: "M20 10A8 8 0 0 0 6 6L3 9m0-6v6h6M4 14a8 8 0 0 0 14 4l3-3m0 6v-6h-6",
        more: "M5 12h.01M12 12h.01M19 12h.01",
        activity: "M3 12h4l3-8 4 16 3-8h4",
        logout: "M9 4H4v16h5m6-12 4 4-4 4M8 12h11",
        down: "m7 10 5 5 5-5",
        info: "M12 11v6m0-10h.01M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0",
    };
    const components = {
        "g-icon": {
            functional: true,
            props: { name: String },
            render: function (h, ctx) {
                return h("svg", { class: "g-icon", attrs: { viewBox: "0 0 24 24", "aria-hidden": "true" } }, [
                    h("path", { attrs: { d: paths[ctx.props.name] || paths.tunnel } }),
                ]);
            },
        },
        "g-page-heading": {
            props: ["title", "subtitle", "eyebrow", "unit"],
            template:
                '<div class="g-page-heading"><div><div v-if="eyebrow" class="g-eyebrow">{{eyebrow}}</div><h1>{{title}}</h1><p v-if="subtitle">{{subtitle}}</p></div><div class="g-actions"><slot></slot><button class="g-btn primary" @click="$emit(\'create\')"><g-icon name="plus"></g-icon>新建{{unit}}</button></div></div>',
        },
        "g-summary": {
            props: ["rows", "unit", "loading"],
            computed: {
                counts: function () {
                    return countRows(this.rows || []);
                },
            },
            template:
                '<div class="g-summary"><div><strong>{{rows.length}}</strong><span>本页{{unit}}</span></div><div><strong class="g-green">{{counts.running}}</strong><span>运行中</span></div><div><strong>{{counts.off}}</strong><span>已停用</span></div><button class="g-refresh" :disabled="loading" @click="$emit(\'refresh\')"><span class="g-dot"></span>{{loading ? \'正在更新\' : \'刷新列表\'}}<g-icon name="refresh"></g-icon></button></div>',
        },
        "g-list-toolbar": {
            props: ["value", "filter", "counts"],
            template: `
                <div class="g-toolbar">
                    <label class="g-search"><g-icon name="search"></g-icon>
                        <input type="search" :value="value" @input="$emit('input', $event.target.value)" placeholder="搜索本页名称、协议或地址…" aria-label="搜索当前页" autocomplete="off">
                    </label>
                    <slot name="legend"></slot>
                    <div class="g-toolbar-right">
                        <div class="g-segmented" role="group" aria-label="状态筛选">
                            <button v-for="f in [{id:'all',text:'全部'},{id:'running',text:'运行中'},{id:'off',text:'已停用'}]"
                                :key="f.id" :class="{active: filter === f.id}" :aria-pressed="filter === f.id ? 'true' : 'false'"
                                @click="$emit('update:filter',f.id)">{{f.text}} <small>{{counts[f.id]}}</small></button>
                        </div>
                        <div v-if="$slots.default" class="g-toolbar-actions"><slot></slot></div>
                    </div>
                </div>`,
        },
        "g-list-feedback": {
            props: ["loading", "error", "empty"],
            template:
                '<div v-if="error || loading || empty" class="g-feedback" role="status"><template v-if="error"><p>{{error}}</p><button class="g-btn" @click="$emit(\'retry\')">重试</button></template><template v-else-if="loading">正在加载列表…</template><template v-else>暂无匹配记录，可调整筛选或新建配置。</template></div>',
        },
        "g-list-footer": {
            props: ["total", "size", "page", "visible"],
            template:
                '<div class="g-list-footer"><span>本页显示 {{visible}} 条 · 共 {{total}} 条</span><i-page v-if="total > 0" :total="total" :page-size="size || 20" :current="Number(page) || 1" simple @on-change="$emit(\'change\',$event)"></i-page></div>',
        },
        "g-row-toggle": {
            props: ["row", "pending"],
            template: `
                <button class="g-switch" role="switch" :aria-checked="row.disabled ? 'false' : 'true'"
                    :aria-label="row.name + ' 启用状态'" :disabled="!!pending" @click.stop="$emit('toggle', row, row.disabled)"></button>`,
        },
        "g-row-menu": {
            props: ["row", "unit", "bandwidthPending", "mtrPending", "clonePending"],
            template: `
                <i-dropdown trigger="click" placement="bottom-end" transfer @on-click="$emit('action', $event, row)">
                    <button class="g-more" :aria-label="row.name + ' 更多操作'" aria-haspopup="menu"><g-icon name="more"></g-icon></button>
                    <i-dropdown-menu slot="list">
                        <template v-if="unit === '隧道'">
                            <i-dropdown-item name="view">查看详情</i-dropdown-item>
                            <i-dropdown-item name="history">探测历史</i-dropdown-item>
                        </template>
                        <i-dropdown-item name="edit">编辑配置</i-dropdown-item>
                        <i-dropdown-item v-if="unit === '入口'" name="advice">选路建议</i-dropdown-item>
                        <i-dropdown-item v-if="unit === '入口'" name="log">切换记录</i-dropdown-item>
                        <template v-if="unit === '隧道'">
                            <i-dropdown-item name="bandwidth" :disabled="row.disabled || !!bandwidthPending">带宽测速</i-dropdown-item>
                            <i-dropdown-item name="mtr" :disabled="row.disabled || !!mtrPending">MTR 诊断</i-dropdown-item>
                            <i-dropdown-item name="export">导出配置</i-dropdown-item>
                            <i-dropdown-item name="clone" :disabled="clonePending">克隆隧道</i-dropdown-item>
                        </template>
                        <i-dropdown-item name="delete" divided><span class="g-danger">删除{{ unit }}</span></i-dropdown-item>
                    </i-dropdown-menu>
                </i-dropdown>`,
        },
        "g-member-picker": {
            props: ["value", "options", "placeholder"],
            methods: {
                move(index, delta) {
                    const members = this.value.slice();
                    const target = index + delta;
                    if (target < 0 || target >= members.length) return;
                    const [name] = members.splice(index, 1);
                    members.splice(target, 0, name);
                    this.$emit("input", members);
                },
            },
            template: `
                <i-form-item label="成员隧道（按优先级）">
                    <i-select :value="value" @input="$emit('input', $event)" multiple filterable :placeholder="placeholder">
                        <i-option v-for="name in options" :value="name" :key="name">{{ name }}</i-option>
                    </i-select>
                    <ol class="g-member-order">
                        <li v-for="(name, index) in value" :key="name">
                            <span>{{ index + 1 }}. {{ name }}</span>
                            <button type="button" :disabled="index === 0" @click="move(index, -1)" :aria-label="name + ' 上移'">↑</button>
                            <button type="button" :disabled="index === value.length - 1" @click="move(index, 1)" :aria-label="name + ' 下移'">↓</button>
                        </li>
                    </ol>
                    <slot></slot>
                </i-form-item>`,
        },
        "g-switch-log": {
            props: ["endpoint", "showReason"],
            data() {
                const columns = [
                    { title: "时间（北京时间）", key: "time", width: 170 },
                    { title: "切换", slot: "change_slot" },
                ];
                if (this.showReason) columns.push({ title: "原因", key: "reason", minWidth: 150 });
                return { visible: false, name: "", records: [], columns };
            },
            methods: {
                open(row) {
                    this.name = row.name;
                    this.records = [];
                    this.visible = true;
                    this.load();
                },
                async load() {
                    try {
                        const { data } = await this.axios.post(this.endpoint + "/switch_log?name=" + encodeURIComponent(this.name), {});
                        if (data.code !== 200) return this.$emit("error", data.msg);
                        this.records = data.data || [];
                    } catch (error) {
                        this.$emit("error", error);
                    }
                },
            },
            template: `
                <i-modal v-model="visible" :title="'切换记录 - ' + name" :width="showReason ? 640 : 480" footer-hide class-name="g-dialog">
                    <div style="text-align:right; margin-bottom:8px"><i-button size="small" @click="load">刷新</i-button></div>
                    <div class="g-log-table">
                        <i-table :columns="columns" :data="records" size="small">
                            <template slot-scope="{ row }" slot="change_slot">
                                <span>{{ row.from || "无" }}</span>
                                <span class="g-form-note" style="margin:0 6px">→</span>
                                <span class="g-log-target">{{ row.to || "无" }}</span>
                            </template>
                        </i-table>
                    </div>
                    <div v-if="!records.length" class="g-form-note" style="text-align:center; padding:16px">暂无切换记录</div>
                    <div class="g-form-note" style="margin-top:8px">仅保留最近 20 次切换；「无」表示当时无可用 member。</div>
                </i-modal>`,
        },
        "g-probe-legend": {
            props: { minutes: { type: Number, default: 10 }, latencyBands: Array },
            data: function () {
                return { visible: false };
            },
            computed: {
                latencyRanges() {
                    return (this.latencyBands || []).map((band, i) => {
                        const previous = i && this.latencyBands[i - 1].max;
                        const range = !i ? "≤ " + band.max : !Number.isFinite(band.max) ? "> " + previous : (previous + 1) + "–" + band.max;
                        return { ...band, range };
                    });
                },
                statuses() {
                    const slow = this.latencyBands ? [["slow-light", "慢 · 浅橙"], ["slow", "慢 · 深橙"]] : [["slow", "慢"]];
                    const failed = this.latencyBands ? [["failed-light", "失败 · 浅红"], ["failed", "失败 · 深红"]] : [["failed", "失败"]];
                    return [["normal", "正常"], ...slow, ...failed, ["common_failure", "共同失败"], ["empty", "无记录"]];
                },
            },
            template: `
                <div class="g-toolbar-legend">
                    <button type="button" class="g-tools-button g-probe-key-button" title="探测图例" aria-label="探测图例" aria-haspopup="dialog" @click="visible = true">
                        <g-icon name="info"></g-icon><span>探测图例</span>
                    </button>
                    <i-modal v-model="visible" title="探测图例" :width="420" class-name="g-dialog" footer-hide>
                        <div class="g-probe-key">
                            <strong>最近 {{ minutes }} 分钟 · 北京时间 · 每格 10 秒</strong>
                            <template v-if="latencyBands">
                                <p>Echo、单跳和 DNS 按每格成功样本的 P95 着色。</p>
                                <ul class="g-latency-key" aria-label="延迟分档">
                                    <li v-for="band in latencyRanges" :key="band.color">
                                        <i class="g-probe-swatch" :class="'g-probe-color-' + band.color"></i>
                                        {{ band.label }}
                                        <b>{{ band.range }} ms</b>
                                    </li>
                                </ul>
                                <p>延迟基准只影响列表配色。详情中的慢响应和卡顿仍按各线路的动态阈值统计。</p>
                                <p>HTTPS 沿用入口的正常耗时上限。慢至少 2 次且占比 ≥ 20% 时用深橙，其余慢响应用浅橙。</p>
                            </template>
                            <ul aria-label="探测状态图例">
                                <li v-for="[id, label] in statuses" :key="id"><i class="g-probe-swatch" :class="'g-probe-color-' + id"></i>{{ label }}</li>
                            </ul>
                            <p v-if="latencyBands">所有探测都优先显示失败，其次是共同失败。失败至少 2 次且占比 ≥ 10% 时用深红，其余失败用浅红。灰色表示无记录。</p>
                            <p>点按时间格或使用方向键查看该时段的探测详情。</p>
                            <p>单跳只测到下一站，Echo 测到回声目标。HTTPS 完整链路探测和 DNS 探测还会经过出口访问外部服务。</p>
                            <p><a href="/link-guide.html" target="_blank" rel="noopener">查看指标说明书 ↗</a></p>
                        </div>
                    </i-modal>
                </div>`,
        },
        "g-probe-feedback": {
            props: { loaded: Boolean },
            template: `
                <div role="status" class="g-probe-error">
                    {{ loaded ? '探测图更新失败，显示上次结果' : '探测图加载失败' }}
                    <button class="g-btn-link" @click="$emit('retry')">重试探测图</button>
                </div>`,
        },
        "g-refresh-control": {
            props: {
                auto: Boolean,
                state: { type: String, default: "idle" },
                loading: Boolean,
            },
            computed: {
                isReconnecting: function () {
                    return this.auto && (this.state === "connecting" || this.state === "reconnecting");
                },
                modeLabel: function () {
                    if (!this.auto) return "手动";
                    return this.isReconnecting ? "重连" : "自动";
                },
                modeTitle: function () {
                    if (!this.auto) return "当前为手动刷新，点击切换为自动实时推送（有变化时静默更新）";
                    if (this.state === "live") return "已连接自动实时推送（有变化时静默更新），点击切回手动";
                    if (this.state === "connecting") return "正在建立实时推送连接，点击切回手动";
                    return "实时推送重连中，点击切回手动";
                },
            },
            template: `
                <div class="g-refresh-control" :class="{ 'is-auto': auto, 'is-live': auto && state === 'live', 'is-reconnecting': isReconnecting }">
                    <button type="button" class="g-refresh-now" @click="$emit('refresh')" :disabled="loading"
                        :aria-label="auto ? '立即校准数据' : '刷新列表'" :title="auto ? '立即校准最新数据' : '刷新列表'">
                        <g-icon name="refresh"></g-icon>
                    </button>
                    <button type="button" class="g-refresh-mode" role="switch" :aria-checked="auto ? 'true' : 'false'"
                        :aria-label="auto ? '自动实时更新已开启，点击切换为手动' : '手动刷新模式，点击切换为自动实时更新'"
                        :title="modeTitle" @click="$emit('toggle')">
                        <span class="g-refresh-dot" aria-hidden="true"></span>
                        <span class="g-refresh-label">{{ modeLabel }}</span>
                    </button>
                </div>`,
        },
    };
    // 子组件局部注册，避免依赖启动包是否暴露全局 Vue。
    Object.keys(components).forEach(function (name) {
        if (name !== "g-icon") components[name].components = { "g-icon": components["g-icon"] };
    });

    function isRunning(row) {
        return !row.disabled && String(row.status).toLowerCase() === "running";
    }
    function countRows(rows) {
        return {
            all: rows.length,
            running: rows.filter(isRunning).length,
            off: rows.filter((r) => r.disabled).length,
        };
    }
    const base = {
        components: components,
        methods: {
            endpointProto: function (value) {
                return global.TunnelFormHelper.splitEndpoint(value, "").proto || "TCP";
            },
            endpointAddr: function (value) {
                return global.TunnelFormHelper.splitEndpoint(value, "").addr || "—";
            },
            isRunning: isRunning,
            stateLabel: function (row) {
                if (row.disabled) return "已停用";
                if (isRunning(row)) return "运行中";
                return row.status === "error" || /run:/.test(row.status || "") ? "运行异常" : "待就绪";
            },
            stateClass: function (row) {
                if (row.disabled) return "off";
                if (isRunning(row)) return "";
                return row.status === "error" || /run:/.test(row.status || "") ? "error" : "waiting";
            },
            healthLabel: function (value) {
                return (
                    { up: "健康", degraded: "不稳定", down: "不可用", disabled: "未探测" }[value] || "未知"
                );
            },
            showError: function (error) {
                this.$Message.error(
                    typeof error === "string"
                        ? error
                        : error && error.message
                          ? error.message
                          : "请求失败，请重试",
                );
            },
        },
    };
    const list = {
        mixins: [base],
        data: function () {
            return {
                main_data: [],
                pageTotal: 0,
                pageSize: 0,
                deleteModal: false,
                deleteModalData: {},
                searchText: "",
                statusFilter: "all",
                listLoading: true,
                listError: "",
                listRequestId: 0,
                mutationPending: {},
                saving: false,
            };
        },
        computed: {
            listCounts: function () {
                return countRows(this.main_data);
            },
            filteredRows: function () {
                return this.searchRows;
            },
            searchRows: function () {
                const query = this.searchText.trim().toLowerCase();
                return this.main_data.filter((row) => {
                    if (this.statusFilter === "off" && !row.disabled) return false;
                    if (this.statusFilter === "running" && !isRunning(row)) return false;
                    const text = [row.name, row.input, row.output, row.listen, row.listen_port, row.type]
                        .concat(row.members || [])
                        .join(" ")
                        .toLowerCase();
                    return !query || text.indexOf(query) >= 0;
                });
            },
        },
        watch: {
            "$route.query.page": function () {
                this.tableData();
            },
        },
        methods: {
            invokeChangePage(page) {
                this.$router.push({ query: { page } });
            },
            invokeDelete(row) {
                this.deleteModalData = row;
                this.deleteModal = true;
            },
            async invokeConfirmDelete() {
                const { name, uuid } = this.deleteModalData;
                const payload = this.$options.routeMode ? { uuid } : { name };
                try {
                    const { data } = await this.axios.post(this.$options.endpoint + "/delete", payload);
                    if (data.code !== 200) return this.showError(data.msg);
                    this.deleteModal = false;
                    this.afterDelete();
                } catch (error) {
                    this.showError(error);
                }
            },
            loadList: function (endpoint, normalize) {
                const requestId = ++this.listRequestId;
                this.listLoading = true;
                this.listError = "";
                const page = this.$route.query.page || "";
                return this.axios
                    .post(endpoint + (page ? "?page=" + encodeURIComponent(page) : ""), {})
                    .then((response) => {
                        if (requestId !== this.listRequestId) return;
                        if (response.data.code !== 200) throw new Error(response.data.msg || "列表加载失败");
                        const payload = response.data.data;
                        const nextRows = (payload.list || []).map(
                            normalize || ((row) => Object.assign(row, { disabled: !!row.disabled })),
                        );
                        if (this.main_data.length) {
                            patchRowsInPlace(this, this.main_data, nextRows, "uuid");
                        } else {
                            this.main_data = nextRows;
                        }
                        this.pageTotal = payload.pagination.total_nums;
                        this.pageSize = payload.pagination.page_size;
                        if (payload.version)
                            global.dispatchEvent(
                                new CustomEvent("gotun-version", { detail: payload.version }),
                            );
                    })
                    .catch((error) => {
                        if (requestId === this.listRequestId)
                            this.listError = error.message || "列表加载失败，请重试";
                    })
                    .finally(() => {
                        if (requestId === this.listRequestId) this.listLoading = false;
                    });
            },
            saveConfiguration: function (url, payload) {
                if (this.saving) return;
                if (!String(payload.name || "").trim()) {
                    this.showError("请填写名称");
                    return;
                }
                this.saving = true;
                return this.axios
                    .post(url, payload)
                    .then((response) => {
                        if (response.data.code !== 200) throw new Error(response.data.msg || "保存失败");
                        this.$Message.success("已保存");
                        this.editModal = false;
                        return this.tableData();
                    })
                    .catch(this.showError)
                    .finally(() => {
                        this.saving = false;
                    });
            },
            setDisabled: function (row, enabled, endpoint, query) {
                if (this.mutationPending[row.name]) return;
                this.$set(this.mutationPending, row.name, true);
                const disabled = !enabled;
                const suffix = query ? "?name=" + encodeURIComponent(row.name) + "&disabled=" + disabled : "";
                return this.axios
                    .post(endpoint + suffix, query ? {} : { name: row.name, disabled: disabled })
                    .then((response) => {
                        if (response.data.code !== 200) throw new Error(response.data.msg || "更新失败");
                        this.$Message.success(row.name + (disabled ? " 已停用" : " 已启用"));
                        return this.tableData();
                    })
                    .catch(this.showError)
                    .finally(() => {
                        this.$delete(this.mutationPending, row.name);
                    });
            },
        },
        beforeDestroy: function () {
            this.listRequestId++;
        },
    };
    const editableList = {
        mixins: [list],
        data() {
            return { editModal: false, editModalEnabled: true };
        },
        methods: {
            afterDelete() {
                this.$Message.success("已删除");
                this.tableData();
            },
            tableData() {
                return this.loadList(this.$options.endpoint + "/list", row =>
                    Object.assign(row, { disabled: !!row.disabled, member_health: row.member_health || {} }),
                );
            },
            invokeSetDisabled(row, enabled) {
                return this.setDisabled(row, enabled, this.$options.endpoint + "/set_disabled", !!this.$options.routeMode);
            },
            invokeRowAction(action, row) {
                if (action === "edit") this.invokeEdit(row);
                if (action === "delete") this.invokeDelete(row);
                if (action === "log") this.invokeSwitchLog(row);
                if (action === "advice") this.invokeAdvice(row);
            },
            saveForm(fields) {
                const { uuid, name } = this.editModalData;
                return this.saveConfiguration(this.$options.endpoint + (uuid ? "/edit" : "/create"),
                    { ...fields, uuid, name, disabled: !this.editModalEnabled });
            },
        },
    };
    const routeList = {
        mixins: [editableList],
        routeMode: true,
        computed: {
            memberOptions: function () {
                // 保留已配置但暂未加载或已失效的成员，避免打开编辑框时静默丢失配置。
                const selected = (this.editModalData && this.editModalData.members) || [];
                return Array.from(new Set((this.tunnelOptions || []).concat(selected)));
            },
        },
        data() {
            return { tunnelOptions: [] };
        },
        created() {
            if (!this.autoRefresh) {
                this.tableData();
                this.axios.post("/api/tunnel/list", {}).then(({ data }) => {
                    if (data.code === 200) this.tunnelOptions = (data.data.list || []).map(t => t.name);
                }).catch(this.showError);
            }
        },
        methods: {
            invokeSwitchLog(row) {
                this.$refs.switchLog.open(row);
            },
        },
    };
    const probeOverview = {
        data: function () {
            return { probeOverview: null, probeOverviewError: false, probeOverviewPending: false, probeOverviewRequestId: 0 };
        },
        created: function () {
            if (!this.autoRefresh) {
                this.loadProbeOverview();
            }
        },
        beforeDestroy: function () {
            this.probeOverviewRequestId++;
        },
        methods: {
            refreshProbeList: function () {
                this.loadProbeOverview();
                return this.tableData();
            },
            loadProbeOverview: async function () {
                if (this.probeOverviewPending) return;
                this.probeOverviewPending = true;
                const requestId = ++this.probeOverviewRequestId;
                try {
                    const response = await this.axios.get(this.$options.probeOverviewEndpoint, { timeout: 10000 });
                    if (requestId !== this.probeOverviewRequestId) return;
                    if (response.data.code !== 200) throw new Error(response.data.msg);
                    this.probeOverview = response.data.data;
                    this.probeOverviewError = false;
                } catch (_) {
                    if (requestId === this.probeOverviewRequestId) this.probeOverviewError = true;
                } finally {
                    if (requestId === this.probeOverviewRequestId) this.probeOverviewPending = false;
                }
            },
        },
    };
    function readAutoRefreshPreference(key) {
        if (!key) return false;
        try {
            return global.localStorage.getItem(key) === "true";
        } catch (_) {
            return false;
        }
    }

    function writeAutoRefreshPreference(key, enabled) {
        if (!key) return;
        try {
            global.localStorage.setItem(key, enabled ? "true" : "false");
        } catch (_) {
            // 本地存储不可用时仅在当前会话生效。
        }
    }

    function sameValue(a, b) {
        if (a === b) return true;
        if (a == null || b == null || typeof a !== "object" || typeof b !== "object") return false;
        return JSON.stringify(a) === JSON.stringify(b);
    }

    // 就地合并行数组：保留已有行对象引用，仅更新变更字段，避免整行重渲染与菜单闪烁。
    function patchRowsInPlace(vm, target, nextRows, keyField) {
        const keyOf = (row) => (row && (row[keyField] || row.name)) || "";
        const existingByKey = new Map();
        for (let i = 0; i < target.length; i++) {
            existingByKey.set(keyOf(target[i]), target[i]);
        }
        const ordered = [];
        let orderChanged = target.length !== nextRows.length;
        for (let i = 0; i < nextRows.length; i++) {
            const incoming = nextRows[i];
            const key = keyOf(incoming);
            const current = existingByKey.get(key);
            if (!current) {
                ordered.push(incoming);
                orderChanged = true;
                continue;
            }
            if (!orderChanged && keyOf(target[i]) !== key) {
                orderChanged = true;
            }
            const nextKeys = Object.keys(incoming);
            for (let j = 0; j < nextKeys.length; j++) {
                const k = nextKeys[j];
                if (!sameValue(current[k], incoming[k])) {
                    vm.$set(current, k, incoming[k]);
                }
            }
            const oldKeys = Object.keys(current);
            for (let j = 0; j < oldKeys.length; j++) {
                const k = oldKeys[j];
                if (!Object.prototype.hasOwnProperty.call(incoming, k)) {
                    vm.$delete(current, k);
                }
            }
            ordered.push(current);
        }
        if (orderChanged) {
            target.splice(0, target.length, ...ordered);
        }
    }

    const liveStream = {
        data: function () {
            return {
                autoRefresh: readAutoRefreshPreference(this.$options.liveStreamStorageKey),
                streamState: "idle",
                streamSource: null,
                streamReconnectTimer: null,
                streamRetryAttempt: 0,
                streamDestroyed: false,
            };
        },
        created: function () {
            this._onStreamVisibilityChange = () => this.handleStreamVisibilityChange();
            document.addEventListener("visibilitychange", this._onStreamVisibilityChange);
            if (this.autoRefresh) {
                this.openLiveStream();
            }
        },
        beforeDestroy: function () {
            this.streamDestroyed = true;
            if (this._onStreamVisibilityChange) {
                document.removeEventListener("visibilitychange", this._onStreamVisibilityChange);
                this._onStreamVisibilityChange = null;
            }
            this.closeLiveStream();
        },
        methods: {
            toggleAutoRefresh: function () {
                this.autoRefresh = !this.autoRefresh;
                writeAutoRefreshPreference(this.$options.liveStreamStorageKey, this.autoRefresh);
                if (this.autoRefresh) {
                    this.streamRetryAttempt = 0;
                    this.openLiveStream();
                } else {
                    this.closeLiveStream();
                }
            },
            openLiveStream: function () {
                if (this.streamDestroyed || !this.autoRefresh || document.hidden) return;
                const endpoint = this.$options.liveStreamEndpoint;
                if (!endpoint || typeof global.EventSource !== "function") return;

                this.clearStreamReconnect();
                if (this.streamSource) {
                    this.streamSource.close();
                    this.streamSource = null;
                }

                this.streamState = this.streamRetryAttempt > 0 ? "reconnecting" : "connecting";
                const source = new global.EventSource(endpoint);
                this.streamSource = source;

                source.onopen = () => {
                    if (this.streamSource !== source) return;
                    this.streamState = "live";
                    this.streamRetryAttempt = 0;
                };

                const events = this.$options.liveStreamEvents || ["snapshot"];
                events.forEach((eventName) => {
                    source.addEventListener(eventName, (event) => {
                        if (this.streamSource !== source || !event || !event.data) return;
                        this.streamState = "live";
                        this.streamRetryAttempt = 0;
                        try {
                            const payload = JSON.parse(event.data);
                            if (typeof this.onLiveStreamEvent === "function") {
                                this.onLiveStreamEvent(eventName, payload);
                            }
                        } catch (_) {
                            // 忽略异常帧，等待后续正常事件。
                        }
                    });
                });

                source.onerror = () => {
                    if (this.streamSource !== source) return;
                    source.close();
                    this.streamSource = null;
                    if (this.streamDestroyed || !this.autoRefresh || document.hidden) {
                        this.streamState = "idle";
                        return;
                    }
                    this.streamState = "reconnecting";
                    this.verifyStreamSessionAndReconnect();
                };
            },
            verifyStreamSessionAndReconnect: function () {
                const scheduleNext = () => {
                    if (this.streamDestroyed || !this.autoRefresh || document.hidden) return;
                    const delay = Math.min(15000, 2000 * Math.pow(2, this.streamRetryAttempt));
                    this.streamRetryAttempt = Math.min(this.streamRetryAttempt + 1, 4);
                    this.clearStreamReconnect();
                    this.streamReconnectTimer = setTimeout(() => {
                        this.streamReconnectTimer = null;
                        this.openLiveStream();
                    }, delay);
                };

                if (!this.axios) {
                    scheduleNext();
                    return;
                }
                this.axios
                    .get("/api/auth/session", { timeout: 5000 })
                    .then((response) => {
                        const payload = response.data && response.data.data ? response.data.data : {};
                        if (payload.authenticated === false) {
                            this.closeLiveStream();
                            if (!global.__gotunAuthRedirecting) {
                                global.__gotunAuthRedirecting = true;
                                global.location.replace("/login");
                            }
                            return;
                        }
                        scheduleNext();
                    })
                    .catch(() => {
                        scheduleNext();
                    });
            },
            handleStreamVisibilityChange: function () {
                if (!this.autoRefresh || this.streamDestroyed) return;
                if (document.hidden) {
                    this.closeLiveStream();
                } else if (!this.streamSource) {
                    this.streamRetryAttempt = 0;
                    this.openLiveStream();
                }
            },
            clearStreamReconnect: function () {
                if (this.streamReconnectTimer) {
                    clearTimeout(this.streamReconnectTimer);
                    this.streamReconnectTimer = null;
                }
            },
            closeLiveStream: function () {
                this.clearStreamReconnect();
                if (this.streamSource) {
                    this.streamSource.close();
                    this.streamSource = null;
                }
                this.streamState = "idle";
            },
        },
    };

    global.GotunUI = { base, list, editableList, routeList, components, probeOverview, liveStream, patchRowsInPlace };
})(window);
