(function () {
  "use strict";

  const TOKEN_KEY = "asb_webui_token";
  const ALL_TOOLS = ["claude", "codex", "pi", "agy-desktop", "agy-cli"];
  const TOOL_LABELS = {
    claude: "Claude Code",
    codex: "Codex",
    pi: "Pi",
    "agy-desktop": "AGY Desktop",
    "agy-cli": "AGY CLI",
  };

  const state = {
    token: "",
    tools: [],
    toolsByName: Object.create(null),
    sessions: [],
    cwds: [],
    warnings: [],
    filterFrom: "",
    filterCwd: "",
    filterQ: "",
    includeEmpty: false,
    selected: new Map(), // key "tool\0id" -> { tool, id, title }
    target: "",
    mode: "native",
    modeInitialized: false,
    drawerItem: null,
    drawerReqSeq: 0,
    drawerAbort: null,
    activeOverlay: "", // "", "drawer", "result", "confirm"
    lastFocus: null,
    experimentalChecked: false,
    migrating: false,
    closed: false,
    lastRunHadSuccess: false,
    sessionsReqSeq: 0,
    sessionsAbort: null,
    searchTimer: null,
  };

  function $(id) { return document.getElementById(id); }

  function toolLabel(name) {
    return TOOL_LABELS[name] || name || "";
  }

  function icon(name) {
    const tpl = $("ic-" + name);
    return tpl ? tpl.content.firstElementChild.cloneNode(true) : document.createTextNode("");
  }

  function el(tag, attrs) {
    const node = document.createElement(tag);
    if (attrs) {
      for (const k of Object.keys(attrs)) {
        const v = attrs[k];
        if (v === undefined || v === null || v === false) continue;
        if (k === "class") node.className = v;
        else if (k === "text") node.textContent = v;
        else if (k.startsWith("on") && typeof v === "function") node.addEventListener(k.slice(2), v);
        else if (k === "checked" || k === "disabled") node[k] = Boolean(v);
        else node.setAttribute(k, String(v));
      }
    }
    for (let i = 2; i < arguments.length; i++) {
      const child = arguments[i];
      if (child === null || child === undefined || child === false) continue;
      if (typeof child === "string" || typeof child === "number") {
        node.appendChild(document.createTextNode(String(child)));
      } else {
        node.appendChild(child);
      }
    }
    return node;
  }

  function clearNode(node) {
    while (node.firstChild) node.removeChild(node.firstChild);
  }

  function setBtnContent(btn, label, iconName, iconAfter) {
    clearNode(btn);
    if (iconName && !iconAfter) btn.appendChild(icon(iconName));
    if (label) btn.appendChild(document.createTextNode(label));
    if (iconName && iconAfter) btn.appendChild(icon(iconName));
  }

  function selKey(tool, id) { return tool + "\0" + id; }

  function shortID(id) {
    return id && id.length > 13 ? id.slice(0, 13) : (id || "");
  }

  function formatTime(iso) {
    if (!iso) return "";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime()) || d.getFullYear() < 2000) return "";
    const pad = (n) => String(n).padStart(2, "0");
    return d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate()) + " " + pad(d.getHours()) + ":" + pad(d.getMinutes());
  }

  let toastTimer = null;
  function showToast(msg) {
    const t = $("toast");
    t.textContent = msg;
    t.classList.add("open");
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => t.classList.remove("open"), 2600);
  }

  function initStaticIcons() {
    setBtnContent($("btn-refresh"), "刷新", "refresh", false);
    setBtnContent($("btn-shutdown"), "关闭服务", "power", false);
    $("search-icon-slot").appendChild(icon("search"));
    $("unlock-icon").appendChild(icon("lock"));
    $("closed-icon").appendChild(icon("check-circle"));
    setBtnContent($("btn-advanced"), "高级", "sliders", false);
    setBtnContent($("btn-migrate"), "开始迁移", "arrow", true);
    setBtnContent($("btn-close-drawer"), "", "x", false);
    setBtnContent($("btn-close-modal"), "", "x", false);
    setBtnContent($("btn-drawer-export"), "导出 Markdown (.md)", "download", false);
  }

  function initToken() {
    const params = new URLSearchParams(window.location.search);
    const urlTok = params.get("token");
    if (urlTok) {
      sessionStorage.setItem(TOKEN_KEY, urlTok);
      window.history.replaceState(null, "", "/");
      state.token = urlTok;
      return;
    }
    state.token = sessionStorage.getItem(TOKEN_KEY) || "";
  }

  async function apiFetch(path, opts) {
    const headers = Object.assign({ "X-ASB-Token": state.token }, (opts && opts.headers) || {});
    if (opts && opts.body !== undefined) {
      headers["Content-Type"] = "application/json; charset=utf-8";
    }
    const resp = await fetch(path, {
      method: (opts && opts.method) || "GET",
      headers: headers,
      body: opts && opts.body !== undefined ? JSON.stringify(opts.body) : undefined,
      signal: opts && opts.signal ? opts.signal : undefined,
      credentials: "omit",
    });
    if (resp.status === 403) {
      showUnlock("访问令牌无效或已失效，请重新粘贴终端中的 Token。");
      throw new Error("forbidden");
    }
    return resp;
  }

  function setLayerVisible(node, visible) {
    node.classList.toggle("open", visible);
    node.inert = !visible;
    node.setAttribute("aria-hidden", String(!visible));
  }

  function closeOverlays(shouldRefresh) {
    const wasResult = state.activeOverlay === "result";
    state.activeOverlay = "";
    state.drawerItem = null;
    if (state.drawerAbort) {
      state.drawerAbort.abort();
      state.drawerAbort = null;
    }
    $("overlay-scrim").classList.remove("open");
    setLayerVisible($("inspect-drawer"), false);
    setLayerVisible($("result-modal"), false);
    setLayerVisible($("confirm-modal"), false);
    if (state.lastFocus && typeof state.lastFocus.focus === "function" && document.contains(state.lastFocus)) {
      state.lastFocus.focus();
    }
    state.lastFocus = null;
    if (shouldRefresh && !state.closed && wasResult && state.lastRunHadSuccess) {
      state.lastRunHadSuccess = false;
      refreshAll();
    }
  }

  function openOverlay(kind) {
    if (state.closed) return;
    if (!state.activeOverlay && document.activeElement instanceof HTMLElement) {
      state.lastFocus = document.activeElement;
    }
    if (kind !== "drawer") {
      state.drawerItem = null;
      if (state.drawerAbort) {
        state.drawerAbort.abort();
        state.drawerAbort = null;
      }
    }
    setLayerVisible($("inspect-drawer"), kind === "drawer");
    setLayerVisible($("result-modal"), kind === "result");
    setLayerVisible($("confirm-modal"), kind === "confirm");
    $("overlay-scrim").classList.add("open");
    state.activeOverlay = kind;

    const focusMap = {
      drawer: "btn-close-drawer",
      result: "btn-close-modal",
      confirm: "btn-confirm-cancel",
    };
    const targetEl = $(focusMap[kind]);
    if (targetEl) targetEl.focus();
  }

  function showUnlock(errMsg) {
    if (state.closed) return;
    closeOverlays(false);
    $("main-view").classList.add("hidden");
    setLayerVisible($("action-bar"), false);
    $("closed-view").classList.add("hidden");
    $("btn-refresh").disabled = true;
    $("btn-shutdown").disabled = true;
    $("unlock-view").classList.remove("hidden");
    const errEl = $("unlock-error");
    if (errMsg) {
      errEl.textContent = errMsg;
      errEl.classList.remove("hidden");
    } else {
      errEl.classList.add("hidden");
    }
  }

  function showMain() {
    if (state.closed) return;
    $("unlock-view").classList.add("hidden");
    $("closed-view").classList.add("hidden");
    $("main-view").classList.remove("hidden");
    $("btn-refresh").disabled = false;
    $("btn-shutdown").disabled = state.migrating;
    renderActionBar();
  }

  function showClosed() {
    state.closed = true;
    if (state.searchTimer) {
      clearTimeout(state.searchTimer);
      state.searchTimer = null;
    }
    if (state.sessionsAbort) {
      state.sessionsAbort.abort();
      state.sessionsAbort = null;
    }
    closeOverlays(false);
    $("unlock-view").classList.add("hidden");
    $("main-view").classList.add("hidden");
    setLayerVisible($("action-bar"), false);
    $("btn-refresh").disabled = true;
    $("btn-shutdown").disabled = true;
    for (const btn of $("endpoint-panel").querySelectorAll("button")) {
      btn.disabled = true;
    }
    $("closed-view").classList.remove("hidden");
  }

  async function loadDoctor() {
    if (state.closed) return;
    const resp = await apiFetch("/api/doctor");
    const data = await resp.json();
    if (state.closed) return;
    if (!resp.ok) throw new Error(data.error || "doctor failed");
    state.tools = data.tools || [];
    state.toolsByName = Object.create(null);
    for (const t of state.tools) state.toolsByName[t.tool] = t;
    renderEndpoints();
    renderTargetSelect();
    renderActionBar();
  }

  async function loadSessions() {
    if (state.closed) return;
    const seq = ++state.sessionsReqSeq;
    if (state.sessionsAbort) {
      state.sessionsAbort.abort();
    }
    const controller = typeof AbortController !== "undefined" ? new AbortController() : null;
    state.sessionsAbort = controller;

    const params = new URLSearchParams();
    if (state.filterFrom) params.set("from", state.filterFrom);
    if (state.filterCwd) params.set("cwd", state.filterCwd);
    if (state.filterQ) params.set("q", state.filterQ);
    if (state.includeEmpty) params.set("include_empty", "1");
    const qs = params.toString();
    const resp = await apiFetch("/api/sessions" + (qs ? "?" + qs : ""), {
      signal: controller ? controller.signal : undefined,
    });
    const data = await resp.json();
    if (state.closed || seq !== state.sessionsReqSeq) return;
    if (!resp.ok) throw new Error(data.error || "load sessions failed");
    state.sessions = data.sessions || [];
    state.cwds = data.cwds || [];
    state.warnings = data.warnings || [];
    renderWarnings();
    renderEndpoints();
    renderCwdSelect();
    renderList();
  }

  function loadSessionsSafe() {
    if (state.closed) return;
    loadSessions().catch((e) => {
      if (state.closed || !e || e.message === "forbidden" || e.name === "AbortError") return;
      showToast(e.message);
    });
  }

  async function refreshAll() {
    if (state.closed) return;
    $("btn-refresh").disabled = true;
    try {
      await loadDoctor();
      await loadSessions();
      if (!state.closed) showMain();
    } catch (e) {
      if (!state.closed && e && e.message !== "forbidden" && e.name !== "AbortError") {
        showToast("刷新失败：" + e.message);
      }
    } finally {
      if (!state.closed && $("closed-view").classList.contains("hidden") && $("unlock-view").classList.contains("hidden")) {
        $("btn-refresh").disabled = false;
      }
    }
  }

  function renderEndpoints() {
    const panel = $("endpoint-panel");
    clearNode(panel);

    let total = 0;
    let readyCount = 0;
    for (const t of state.tools) {
      total += t.sessions || 0;
      if (t.home_exists) readyCount++;
    }
    $("hero-meta").textContent = "已检测 " + readyCount + " / " + state.tools.length + " 个端点 · 共 " + total + " 条会话";

    const cells = [{
      key: "",
      name: "全部端点",
      count: total,
      ok: readyCount > 0,
      running: false,
      sub: readyCount + " 个已就绪",
      tip: "查看全部端点会话",
    }].concat(ALL_TOOLS.map((name) => {
      const t = state.toolsByName[name] || { tool: name, sessions: 0, home_exists: false, running: false };
      const tipParts = [t.home || ""];
      if (t.version) tipParts.push("v" + t.version);
      if (t.running && t.blocks_when_running) tipParts.push("运行中：原生写入前请先退出应用");
      return {
        key: name,
        name: toolLabel(name),
        count: t.sessions || 0,
        ok: Boolean(t.home_exists),
        running: Boolean(t.running),
        sub: t.version ? ("v" + t.version) : (t.home_exists ? "已就绪" : "未发现"),
        tip: tipParts.filter(Boolean).join(" | "),
      };
    }));

    for (const c of cells) {
      const isActive = state.filterFrom === c.key;
      const btn = el("button", {
        type: "button",
        role: "tab",
        "aria-selected": String(isActive),
        class: "ep-cell" + (isActive ? " active" : ""),
        title: c.tip,
        onclick: () => {
          const next = c.key !== "" && state.filterFrom === c.key ? "" : c.key;
          if (next === state.filterFrom) return;
          state.filterFrom = next;
          renderEndpoints();
          loadSessionsSafe();
        },
      },
        el("div", { class: "ep-top" },
          el("span", { class: "ep-name-wrap" },
            c.key ? el("span", { class: "ep-dot" + (c.ok ? " ok" : "") }) : null,
            el("span", { class: "ep-name", text: c.name })
          ),
          c.running ? el("span", { class: "heat-pill", text: "运行中" }) : null
        ),
        el("div", { class: "ep-bottom" },
          el("span", { class: "ep-count num", text: String(c.count) }),
          el("span", { class: "ep-sub num", text: c.sub })
        )
      );
      panel.appendChild(btn);
    }
  }

  function renderWarnings() {
    const bar = $("warnings-bar");
    clearNode(bar);
    if (!state.warnings.length) {
      bar.classList.add("hidden");
      return;
    }
    bar.classList.remove("hidden");
    bar.textContent = "部分端点读取提示：" + state.warnings.join("；");
  }

  function renderCwdSelect() {
    const sel = $("cwd-select");
    const cur = state.filterCwd;
    clearNode(sel);
    sel.appendChild(el("option", { value: "", text: "全部目录 (" + state.cwds.length + ")" }));
    for (const dir of state.cwds) {
      sel.appendChild(el("option", { value: dir, text: dir }));
    }
    sel.value = cur;
    if (sel.value !== cur && cur !== "") {
      sel.appendChild(el("option", { value: cur, text: cur }));
      sel.value = cur;
    }
  }

  function renderList() {
    const list = $("session-list");
    const emptyEl = $("empty-state");
    clearNode(list);

    $("list-meta").textContent = "显示 " + state.sessions.length + " 条会话";
    updateCheckAllState();
    renderSelectionBadges();

    if (!state.sessions.length) {
      emptyEl.textContent = "暂无匹配的会话，可切换来源端点、目录或开启「显示空会话」。";
      emptyEl.classList.remove("hidden");
      return;
    }
    emptyEl.classList.add("hidden");

    for (const s of state.sessions) {
      const key = selKey(s.tool, s.id);
      const isChecked = state.selected.has(key);

      const box = el("span", { class: "chk-box" + (isChecked ? " checked" : "") });
      if (isChecked) box.appendChild(icon("check"));

      const chkBtn = el("button", {
        type: "button",
        class: "chk-hit",
        "aria-label": "勾选 " + s.tool + ":" + s.id,
        "aria-pressed": String(isChecked),
        onclick: (ev) => {
          ev.stopPropagation();
          toggleSelect(s);
        },
      }, box);

      const titleNode = s.title
        ? el("span", { class: "row-title", text: s.title, title: s.title })
        : el("span", { class: "row-title muted", text: "(无标题会话)" });

      const inspectBtn = el("button", {
        type: "button",
        class: "row-inspect",
        title: "查看会话结构统计",
        "aria-label": "查看详情",
        onclick: (ev) => {
          ev.stopPropagation();
          openDrawer(s);
        },
      }, icon("chevron"));

      const row = el("div", {
        class: "session-row" + (isChecked ? " selected" : ""),
        onclick: () => toggleSelect(s),
      },
        chkBtn,
        el("div", { class: "row-main" },
          el("div", { class: "row-title-line" },
            titleNode,
            s.empty ? el("span", { class: "quiet-pill", text: "空" }) : null
          ),
          el("div", { class: "row-sub" },
            el("span", { class: "tool-chip", text: toolLabel(s.tool) }),
            el("span", { class: "row-cwd", text: s.cwd || "—", title: s.cwd || "" }),
            el("span", { class: "row-id", text: shortID(s.id), title: s.id })
          )
        ),
        el("div", { class: "row-right" },
          el("span", { class: "row-time num", text: formatTime(s.updated_at) }),
          inspectBtn
        )
      );
      list.appendChild(row);
    }
  }

  function toggleSelect(s) {
    const key = selKey(s.tool, s.id);
    if (state.selected.has(key)) {
      state.selected.delete(key);
    } else {
      state.selected.set(key, { tool: s.tool, id: s.id, title: s.title || "" });
    }
    renderList();
    renderActionBar();
    updateDrawerSelectBtn();
  }

  function toggleSelectAllVisible() {
    if (!state.sessions.length) return;
    const allSelected = state.sessions.every((s) => state.selected.has(selKey(s.tool, s.id)));
    for (const s of state.sessions) {
      const key = selKey(s.tool, s.id);
      if (allSelected) {
        state.selected.delete(key);
      } else {
        state.selected.set(key, { tool: s.tool, id: s.id, title: s.title || "" });
      }
    }
    renderList();
    renderActionBar();
    updateDrawerSelectBtn();
  }

  function clearSelection() {
    state.selected.clear();
    renderList();
    renderActionBar();
    updateDrawerSelectBtn();
  }

  function updateCheckAllState() {
    const btn = $("chk-all-btn");
    const box = $("chk-all-box");
    clearNode(box);
    if (!state.sessions.length) {
      box.className = "chk-box";
      btn.setAttribute("aria-checked", "false");
      return;
    }
    let hit = 0;
    for (const s of state.sessions) {
      if (state.selected.has(selKey(s.tool, s.id))) hit++;
    }
    if (hit === state.sessions.length) {
      box.className = "chk-box checked";
      box.appendChild(icon("check"));
      btn.setAttribute("aria-checked", "true");
    } else if (hit > 0) {
      box.className = "chk-box indeterminate";
      box.appendChild(icon("minus"));
      btn.setAttribute("aria-checked", "mixed");
    } else {
      box.className = "chk-box";
      btn.setAttribute("aria-checked", "false");
    }
  }

  function renderSelectionBadges() {
    const n = state.selected.size;
    const badge = $("selection-badge");
    const clrTop = $("btn-clear-sel-top");
    if (n > 0) {
      $("selection-count").textContent = "已选 " + n + " 条";
      badge.classList.remove("hidden");
      clrTop.classList.remove("hidden");
    } else {
      badge.classList.add("hidden");
      clrTop.classList.add("hidden");
    }
  }

  function renderTargetSelect() {
    const sel = $("target-select");
    const prev = state.target || sel.value || "claude";
    clearNode(sel);
    for (const name of ALL_TOOLS) {
      sel.appendChild(el("option", { value: name, text: toolLabel(name) }));
    }
    sel.value = prev;
    state.target = sel.value;
    if (!state.modeInitialized) {
      const t = state.toolsByName[state.target];
      state.mode = (t && t.default_mode) || "native";
      state.modeInitialized = true;
    }
  }

  function setMode(nextMode) {
    if (state.mode === nextMode) return;
    state.mode = nextMode;
    state.experimentalChecked = false;
    renderActionBar();
  }

  function renderActionBar() {
    const n = state.selected.size;
    const bar = $("action-bar");
    const isMainVisible = !state.closed && $("unlock-view").classList.contains("hidden") && $("closed-view").classList.contains("hidden");
    $("bar-count").textContent = "已选 " + n + " 条会话";
    setLayerVisible(bar, n > 0 && isMainVisible);

    const isNative = state.mode === "native";
    $("mode-native").classList.toggle("active", isNative);
    $("mode-native").setAttribute("aria-checked", String(isNative));
    $("mode-handoff").classList.toggle("active", !isNative);
    $("mode-handoff").setAttribute("aria-checked", String(!isNative));

    renderActionNotices();
  }

  function renderActionNotices() {
    const box = $("action-notices");
    clearNode(box);
    const targetName = state.target || $("target-select").value;
    const t = state.toolsByName[targetName];
    const label = toolLabel(targetName);

    if (state.mode === "handoff") {
      box.appendChild(el("span", {
        text: "将在 ~/.asb/handoffs/ 生成交接 Markdown，不会直接出现在目标应用侧边栏；在 " + label + " 新建会话并粘贴提示词即可接续。",
      }));
      return;
    }

    if (t && t.blocks_when_running && t.running) {
      box.appendChild(el("span", {
        class: "dock-notice-heat",
        text: label + " 当前正在运行 · 直接写入前请先退出应用，或切换为「生成交接文档」",
      }));
    } else {
      box.appendChild(el("span", {
        text: "直接写入 " + label + " 的原生会话存储，打开目标应用即可在列表中继续对话。",
      }));
    }

    if (t && !t.native_verified) {
      const expChk = el("input", {
        type: "checkbox",
        checked: state.experimentalChecked,
        onchange: (ev) => { state.experimentalChecked = ev.target.checked; },
      });
      box.appendChild(el("label", { class: "dock-exp-label" },
        expChk,
        el("span", { text: "允许对未验证版本执行实验性原生写入 (--experimental)" })
      ));
    }
  }

  async function openDrawer(s) {
    if (state.closed) return;
    const seq = ++state.drawerReqSeq;
    if (state.drawerAbort) {
      state.drawerAbort.abort();
    }
    const controller = typeof AbortController !== "undefined" ? new AbortController() : null;
    state.drawerAbort = controller;
    state.drawerItem = s;

    $("drawer-tool").textContent = toolLabel(s.tool);
    $("drawer-title").textContent = s.title || "(无标题会话)";
    const body = $("drawer-body");
    clearNode(body);
    body.appendChild(el("p", { class: "loading-note", text: "正在加载结构统计…" }));
    updateDrawerSelectBtn();
    openOverlay("drawer");

    try {
      const resp = await apiFetch("/api/inspect", {
        method: "POST",
        body: { tool: s.tool, id: s.id },
        signal: controller ? controller.signal : undefined,
      });
      const data = await resp.json();
      if (state.closed || seq !== state.drawerReqSeq) return;
      if (!resp.ok) throw new Error(data.error || "读取详情失败");
      if (!state.drawerItem || selKey(state.drawerItem.tool, state.drawerItem.id) !== selKey(s.tool, s.id)) return;
      renderDrawerStats(data);
    } catch (e) {
      if (state.closed || seq !== state.drawerReqSeq || !e || e.message === "forbidden" || e.name === "AbortError") return;
      clearNode(body);
      body.appendChild(el("p", { class: "error-text", text: "详情加载失败：" + e.message }));
    }
  }

  function renderDrawerStats(st) {
    const body = $("drawer-body");
    clearNode(body);
    const src = st.source || {};
    const metaPairs = [
      ["会话引用", (src.tool || "") + ":" + (src.id || "")],
      ["标题", st.title || "(无标题会话)"],
      ["工作目录", st.cwd || "—"],
      ["模型", st.model || "—"],
      ["创建时间", formatTime(st.created_at) || "—"],
      ["更新时间", formatTime(st.updated_at) || "—"],
      ["文件路径", src.path || "—"],
    ];
    const panel = el("div", { class: "meta-panel" });
    for (const pair of metaPairs) {
      panel.appendChild(el("div", { class: "meta-row" },
        el("span", { class: "meta-k", text: pair[0] }),
        el("span", { class: "meta-v mono num", text: pair[1] })
      ));
    }
    body.appendChild(panel);
    body.appendChild(renderStatSection("事件统计（不含对话正文）", st.counts || {}));
    body.appendChild(renderStatSection("转换与省略统计（Losses）", st.losses || {}, "无损耗"));
  }

  function renderStatSection(heading, obj, emptyLabel) {
    const sec = el("div", {}, el("div", { class: "stat-heading", text: heading }));
    const grid = el("div", { class: "stat-grid" });
    const keys = Object.keys(obj).sort();
    if (!keys.length) {
      grid.appendChild(el("span", { class: "stat-chip", text: emptyLabel || "0" }));
    } else {
      for (const k of keys) {
        grid.appendChild(el("span", { class: "stat-chip num", text: k + "=" + obj[k] }));
      }
    }
    sec.appendChild(grid);
    return sec;
  }

  function updateDrawerSelectBtn() {
    if (!state.drawerItem) return;
    const btn = $("btn-drawer-toggle-sel");
    const hit = state.selected.has(selKey(state.drawerItem.tool, state.drawerItem.id));
    btn.textContent = hit ? "取消勾选" : "勾选此会话";
  }

  async function exportDrawerMarkdown() {
    if (!state.drawerItem) return;
    const s = state.drawerItem;
    const btn = $("btn-drawer-export");
    btn.disabled = true;
    try {
      const budget = parseInt($("opt-budget").value, 10);
      const body = { tool: s.tool, id: s.id };
      if (!Number.isNaN(budget) && budget > 0) body.budget = budget;
      const resp = await apiFetch("/api/export", { method: "POST", body: body });
      if (!resp.ok) {
        const errData = await resp.json().catch(() => ({}));
        throw new Error(errData.error || "导出失败");
      }
      const blob = await resp.blob();
      let fname = s.tool + "-" + shortID(s.id) + ".md";
      const cd = resp.headers.get("Content-Disposition") || "";
      const m = /filename="?([^";]+)"?/i.exec(cd);
      if (m && m[1]) fname = m[1];
      const url = URL.createObjectURL(blob);
      const a = el("a", { href: url, download: fname });
      document.body.appendChild(a);
      a.click();
      document.body.removeChild(a);
      setTimeout(() => URL.revokeObjectURL(url), 1000);
      showToast("已导出 " + fname);
    } catch (e) {
      if (e && e.message !== "forbidden") showToast("导出失败：" + e.message);
    } finally {
      btn.disabled = false;
    }
  }

  async function runMigrate(dryRun) {
    if (state.closed || state.migrating || state.selected.size === 0) return;
    const items = [];
    for (const v of state.selected.values()) {
      items.push({ tool: v.tool, id: v.id });
    }
    const payload = {
      items: items,
      to: state.target || $("target-select").value,
      mode: state.mode,
      experimental: Boolean(state.experimentalChecked),
      cwd: $("opt-cwd").value.trim(),
      dry_run: Boolean(dryRun),
    };
    const budget = parseInt($("opt-budget").value, 10);
    if (!Number.isNaN(budget) && budget > 0) payload.budget = budget;

    state.migrating = true;
    $("btn-dryrun").disabled = true;
    $("btn-migrate").disabled = true;
    $("btn-shutdown").disabled = true;
    setBtnContent($("btn-migrate"), dryRun ? "演练中…" : "迁移中…", "", false);

    try {
      const resp = await apiFetch("/api/migrate", { method: "POST", body: payload });
      const data = await resp.json();
      if (state.closed) return;
      if (!resp.ok) throw new Error(data.error || "请求失败");
      const results = data.results || [];
      if (!dryRun) {
        let okCnt = 0;
        for (const r of results) {
          if (r.ok) {
            okCnt++;
            state.selected.delete(selKey(r.source.tool, r.source.id));
          }
        }
        state.lastRunHadSuccess = okCnt > 0;
        renderList();
        renderActionBar();
      } else {
        state.lastRunHadSuccess = false;
      }
      openResultModal(dryRun, results);
    } catch (e) {
      if (!state.closed && e && e.message !== "forbidden") showToast("执行失败：" + e.message);
    } finally {
      state.migrating = false;
      $("btn-dryrun").disabled = false;
      $("btn-migrate").disabled = false;
      if (!state.closed && $("unlock-view").classList.contains("hidden")) {
        $("btn-shutdown").disabled = false;
      }
      setBtnContent($("btn-migrate"), "开始迁移", "arrow", true);
    }
  }

  function formatLosses(losses) {
    if (!losses) return "无";
    const keys = Object.keys(losses).sort();
    if (!keys.length) return "无";
    return keys.map((k) => k + "=" + losses[k]).join(", ");
  }

  async function copyText(txt, btn) {
    let copied = false;
    if (navigator.clipboard && navigator.clipboard.writeText) {
      try {
        await navigator.clipboard.writeText(txt);
        copied = true;
      } catch (_e) {
        copied = false;
      }
    }
    if (!copied) {
      try {
        const ta = el("textarea", { class: "sr-copy-ta", text: txt });
        document.body.appendChild(ta);
        ta.select();
        copied = Boolean(document.execCommand("copy"));
        document.body.removeChild(ta);
      } catch (_e) {
        copied = false;
      }
    }
    if (!copied) {
      showToast("复制失败，请手动选中命令复制");
      return;
    }
    btn.textContent = "已复制";
    if (btn._copyTimer) clearTimeout(btn._copyTimer);
    btn._copyTimer = setTimeout(() => {
      btn.textContent = "复制继续命令";
      btn._copyTimer = null;
    }, 1600);
  }

  function openResultModal(dryRun, results) {
    if (state.closed) return;
    let okCount = 0;
    let errCount = 0;
    for (const r of results) {
      if (r.ok) okCount++; else errCount++;
    }
    $("modal-title").textContent = dryRun ? "演练预览结果（未写入磁盘）" : "迁移结果";
    const summary = $("modal-summary");
    clearNode(summary);
    summary.appendChild(el("span", { class: "status-ok", text: "成功 " + okCount }));
    if (errCount > 0) summary.appendChild(el("span", { class: "status-err", text: "失败 " + errCount }));

    const body = $("modal-body");
    clearNode(body);
    const list = el("div", { class: "result-list" });

    for (const item of results) {
      const src = item.source || {};
      const row = el("div", { class: "result-item" });

      if (item.ok && item.result) {
        const r = item.result;
        const modeLabel = r.mode === "handoff" ? "交接文档" : "原生列表";
        row.appendChild(el("div", { class: "result-top" },
          el("div", { class: "result-route" },
            el("span", { class: "tool-chip", text: toolLabel(src.tool) }),
            el("span", { text: src.title || shortID(src.id) }),
            el("span", { class: "result-arrow", text: "→" }),
            el("span", { class: "tool-chip", text: toolLabel(r.target) }),
            el("span", { class: "quiet-pill", text: modeLabel })
          ),
          el("span", { class: "status-ok", text: dryRun ? "演练通过" : "已写入" })
        ));

        if (r.fallback_reason) {
          row.appendChild(el("div", { class: "dock-notice-heat", text: "已降级为交接文档：" + r.fallback_reason }));
        }

        const metaLines = [];
        if (r.id) metaLines.push("新会话 ID: " + r.id);
        if (r.path) metaLines.push("输出文件: " + r.path);
        metaLines.push("事件数: " + r.events + " · 损耗: " + formatLosses(r.losses));
        row.appendChild(el("div", { class: "result-meta mono num", text: metaLines.join(" · ") }));

        if (!dryRun && r.mode === "handoff") {
          row.appendChild(el("div", {
            class: "result-tip",
            text: "提示：交接文档不会直接出现在目标侧边栏，请在 " + toolLabel(r.target) + " 新建会话并发送下方命令即可接续。",
          }));
        } else if (!dryRun && r.mode === "native" && r.target === "agy-desktop") {
          row.appendChild(el("div", {
            class: "result-tip",
            text: "提示：已写入原生存储，重新打开 Antigravity Desktop 即可在对应工作区列表中看到该会话。",
          }));
        }

        if (r.resume_hint) {
          const copyBtn = el("button", {
            type: "button",
            class: "cmd-copy",
            text: "复制继续命令",
            onclick: (ev) => copyText(r.resume_hint, ev.currentTarget),
          });
          row.appendChild(el("div", { class: "cmd-bar" },
            el("code", { class: "cmd-text", text: r.resume_hint }),
            copyBtn
          ));
        }
      } else {
        row.appendChild(el("div", { class: "result-top" },
          el("div", { class: "result-route" },
            el("span", { class: "tool-chip", text: toolLabel(src.tool) }),
            el("span", { text: src.title || shortID(src.id) })
          ),
          el("span", { class: "status-err", text: "失败 (" + (item.error_code || "error") + ")" })
        ));
        row.appendChild(el("p", { class: "error-text", text: item.error || "未知错误" }));
      }
      list.appendChild(row);
    }

    body.appendChild(list);
    openOverlay("result");
  }

  async function executeShutdown() {
    if (state.activeOverlay !== "confirm" || state.closed) return;
    closeOverlays(false);
    try {
      const resp = await apiFetch("/api/shutdown", { method: "POST" });
      if (!resp.ok) {
        const errData = await resp.json().catch(() => ({}));
        showToast("关闭服务失败：" + (errData.error || resp.status));
        return;
      }
    } catch (e) {
      if (e && e.message === "forbidden") return;
      // Server may close connection immediately after sending 200.
    }
    showClosed();
  }

  function submitUnlock() {
    const tok = $("unlock-input").value.trim();
    if (!tok) {
      showUnlock("请粘贴有效的 Token。");
      return;
    }
    state.token = tok;
    sessionStorage.setItem(TOKEN_KEY, tok);
    refreshAll();
  }

  function bindEvents() {
    window.addEventListener("scroll", () => {
      $("nav").classList.toggle("scrolled", window.scrollY > 8);
    }, { passive: true });

    $("btn-refresh").addEventListener("click", () => refreshAll());
    $("btn-shutdown").addEventListener("click", () => openOverlay("confirm"));
    $("btn-confirm-cancel").addEventListener("click", () => closeOverlays(false));
    $("btn-confirm-stop").addEventListener("click", () => executeShutdown());

    $("cwd-select").addEventListener("change", (ev) => {
      state.filterCwd = ev.target.value;
      loadSessionsSafe();
    });

    $("search-input").addEventListener("input", (ev) => {
      state.filterQ = ev.target.value;
      if (state.searchTimer) clearTimeout(state.searchTimer);
      state.searchTimer = setTimeout(() => {
        state.searchTimer = null;
        loadSessionsSafe();
      }, 220);
    });

    $("tg-empty").addEventListener("click", (ev) => {
      state.includeEmpty = !state.includeEmpty;
      ev.currentTarget.setAttribute("aria-checked", String(state.includeEmpty));
      loadSessionsSafe();
    });

    $("chk-all-btn").addEventListener("click", () => toggleSelectAllVisible());
    $("btn-clear-sel").addEventListener("click", () => clearSelection());
    $("btn-clear-sel-top").addEventListener("click", () => clearSelection());

    $("target-select").addEventListener("change", (ev) => {
      state.target = ev.target.value;
      const t = state.toolsByName[state.target];
      state.mode = (t && t.default_mode) || "native";
      state.experimentalChecked = false;
      renderActionBar();
    });

    $("mode-native").addEventListener("click", () => setMode("native"));
    $("mode-handoff").addEventListener("click", () => setMode("handoff"));
    $("btn-advanced").addEventListener("click", () => $("advanced-panel").classList.toggle("hidden"));

    $("btn-dryrun").addEventListener("click", () => runMigrate(true));
    $("btn-migrate").addEventListener("click", () => runMigrate(false));

    $("btn-close-drawer").addEventListener("click", () => closeOverlays(false));
    $("btn-close-modal").addEventListener("click", () => closeOverlays(true));
    $("overlay-scrim").addEventListener("click", () => closeOverlays(true));

    $("btn-drawer-toggle-sel").addEventListener("click", () => {
      if (state.drawerItem) toggleSelect(state.drawerItem);
    });
    $("btn-drawer-export").addEventListener("click", () => exportDrawerMarkdown());

    $("btn-unlock").addEventListener("click", () => submitUnlock());
    $("unlock-input").addEventListener("keydown", (ev) => {
      if (ev.key === "Enter") submitUnlock();
    });

    document.addEventListener("keydown", (ev) => {
      if (ev.key === "Escape" && state.activeOverlay) {
        closeOverlays(true);
      }
    });
  }

  initStaticIcons();
  initToken();
  bindEvents();
  if (!state.token) {
    showUnlock("");
  } else {
    refreshAll();
  }
})();
