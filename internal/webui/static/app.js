(function () {
  "use strict";

  const TOKEN_KEY = "asb_webui_token";
  const ALL_TOOLS = ["claude", "codex", "pi", "agy-desktop", "agy-cli"];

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
    drawerItem: null,
    experimentalChecked: false,
    migrating: false,
    lastRunHadSuccess: false,
    sessionsReqSeq: 0,
    sessionsAbort: null,
  };

  function $(id) { return document.getElementById(id); }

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
    t.classList.remove("hidden");
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => t.classList.add("hidden"), 2600);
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

  function showUnlock(errMsg) {
    closeDrawer();
    closeModal(false);
    $("main-view").classList.add("hidden");
    $("action-bar").classList.add("hidden");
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
    $("unlock-view").classList.add("hidden");
    $("closed-view").classList.add("hidden");
    $("main-view").classList.remove("hidden");
    $("btn-refresh").disabled = false;
    $("btn-shutdown").disabled = false;
    renderActionBar();
  }

  function showClosed() {
    $("unlock-view").classList.add("hidden");
    $("main-view").classList.add("hidden");
    $("action-bar").classList.add("hidden");
    closeDrawer();
    closeModal(false);
    $("btn-refresh").disabled = true;
    $("btn-shutdown").disabled = true;
    for (const btn of $("doctor-strip").querySelectorAll("button")) {
      btn.disabled = true;
    }
    $("closed-view").classList.remove("hidden");
  }

  async function loadDoctor() {
    const resp = await apiFetch("/api/doctor");
    const data = await resp.json();
    if (!resp.ok) throw new Error(data.error || "doctor failed");
    state.tools = data.tools || [];
    state.toolsByName = Object.create(null);
    for (const t of state.tools) state.toolsByName[t.tool] = t;
    renderDoctor();
    renderTargetSelect();
    renderActionNotices();
  }

  async function loadSessions() {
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
    if (seq !== state.sessionsReqSeq) return;
    if (!resp.ok) throw new Error(data.error || "load sessions failed");
    state.sessions = data.sessions || [];
    state.cwds = data.cwds || [];
    state.warnings = data.warnings || [];
    renderWarnings();
    renderToolTabs();
    renderCwdSelect();
    renderTable();
  }

  function loadSessionsSafe() {
    loadSessions().catch((e) => {
      if (!e || e.message === "forbidden" || e.name === "AbortError") return;
      showToast(e.message);
    });
  }

  async function refreshAll() {
    $("btn-refresh").disabled = true;
    try {
      await loadDoctor();
      await loadSessions();
      showMain();
    } catch (e) {
      if (e && e.message !== "forbidden" && e.name !== "AbortError") showToast("刷新失败: " + e.message);
    } finally {
      if ($("closed-view").classList.contains("hidden") && $("unlock-view").classList.contains("hidden")) {
        $("btn-refresh").disabled = false;
      }
    }
  }

  function renderDoctor() {
    const strip = $("doctor-strip");
    clearNode(strip);
    for (const t of state.tools) {
      const tipParts = [t.home || ""];
      if (t.version) tipParts.push("v" + t.version);
      if (t.running && t.blocks_when_running) tipParts.push("运行中：原生写入此目标前需先关闭应用");
      const pill = el("button", {
        type: "button",
        class: "doctor-pill",
        title: tipParts.join(" | "),
        onclick: () => {
          state.filterFrom = state.filterFrom === t.tool ? "" : t.tool;
          loadSessionsSafe();
        },
      },
        el("span", { class: "dot" + (t.home_exists ? " dot-ok" : "") }),
        el("span", { text: t.tool }),
        el("span", { class: "mono-muted", text: String(t.sessions || 0) }),
        t.running ? el("span", { class: "run-tag", text: "运行中" }) : null
      );
      strip.appendChild(pill);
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

  function renderToolTabs() {
    const tabs = $("tool-tabs");
    clearNode(tabs);
    const counts = Object.create(null);
    let total = 0;
    for (const t of state.tools) {
      counts[t.tool] = t.sessions || 0;
      total += t.sessions || 0;
    }
    const items = [{ key: "", label: "全部", count: total }].concat(
      ALL_TOOLS.map((name) => ({ key: name, label: name, count: counts[name] || 0 }))
    );
    for (const it of items) {
      const btn = el("button", {
        type: "button",
        role: "tab",
        class: "tab-btn" + (state.filterFrom === it.key ? " active" : ""),
        onclick: () => {
          if (state.filterFrom === it.key) return;
          state.filterFrom = it.key;
          loadSessionsSafe();
        },
      },
        el("span", { text: it.label }),
        el("span", { class: "tab-count", text: String(it.count) })
      );
      tabs.appendChild(btn);
    }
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

  function renderTable() {
    const tbody = $("session-tbody");
    const emptyEl = $("empty-state");
    clearNode(tbody);

    if (!state.sessions.length) {
      emptyEl.textContent = "暂无匹配的会话，可尝试切换目录、关键词或勾选“显示空会话”。";
      emptyEl.classList.remove("hidden");
      updateCheckAllState();
      renderSelectionBadges();
      return;
    }
    emptyEl.classList.add("hidden");

    for (const s of state.sessions) {
      const key = selKey(s.tool, s.id);
      const isChecked = state.selected.has(key);
      const chk = el("input", {
        type: "checkbox",
        checked: isChecked,
        "aria-label": "选择 " + s.tool + ":" + s.id,
        onclick: (ev) => {
          ev.stopPropagation();
          toggleSelect(s);
        },
      });
      const titleNode = s.title
        ? el("span", { class: "title-text", text: s.title, title: s.title })
        : el("span", { class: "title-text title-muted", text: "(无标题)" });

      const tr = el("tr", {
        class: isChecked ? "selected" : "",
        onclick: () => toggleSelect(s),
      },
        el("td", { class: "col-check" }, chk),
        el("td", { class: "col-tool" }, el("span", { class: "tool-badge tool-" + s.tool, text: s.tool })),
        el("td", { class: "col-title" },
          el("div", { class: "title-cell" }, titleNode, s.empty ? el("span", { class: "empty-pill", text: "空" }) : null)
        ),
        el("td", { class: "col-cwd cell-ellipsis mono-muted", text: s.cwd || "—", title: s.cwd || "" }),
        el("td", { class: "col-time mono-muted", text: formatTime(s.updated_at) }),
        el("td", { class: "col-id mono-muted cell-ellipsis", text: shortID(s.id), title: s.id }),
        el("td", { class: "col-act" },
          el("button", {
            type: "button",
            class: "btn btn-secondary btn-sm",
            text: "详情",
            onclick: (ev) => {
              ev.stopPropagation();
              openDrawer(s);
            },
          })
        )
      );
      tbody.appendChild(tr);
    }
    updateCheckAllState();
    renderSelectionBadges();
  }

  function toggleSelect(s) {
    const key = selKey(s.tool, s.id);
    if (state.selected.has(key)) {
      state.selected.delete(key);
    } else {
      state.selected.set(key, { tool: s.tool, id: s.id, title: s.title || "" });
    }
    renderTable();
    renderActionBar();
    updateDrawerSelectBtn();
  }

  function toggleSelectAllVisible(checked) {
    for (const s of state.sessions) {
      const key = selKey(s.tool, s.id);
      if (checked) {
        state.selected.set(key, { tool: s.tool, id: s.id, title: s.title || "" });
      } else {
        state.selected.delete(key);
      }
    }
    renderTable();
    renderActionBar();
    updateDrawerSelectBtn();
  }

  function clearSelection() {
    state.selected.clear();
    renderTable();
    renderActionBar();
    updateDrawerSelectBtn();
  }

  function updateCheckAllState() {
    const chkAll = $("chk-all");
    if (!state.sessions.length) {
      chkAll.checked = false;
      chkAll.indeterminate = false;
      return;
    }
    let hit = 0;
    for (const s of state.sessions) {
      if (state.selected.has(selKey(s.tool, s.id))) hit++;
    }
    chkAll.checked = hit === state.sessions.length;
    chkAll.indeterminate = hit > 0 && hit < state.sessions.length;
  }

  function renderSelectionBadges() {
    const n = state.selected.size;
    const badge = $("selection-badge");
    if (n > 0) {
      $("selection-count").textContent = "已选 " + n + " 条";
      badge.classList.remove("hidden");
    } else {
      badge.classList.add("hidden");
    }
  }

  function renderTargetSelect() {
    const sel = $("target-select");
    const prev = sel.value || "claude";
    clearNode(sel);
    for (const name of ALL_TOOLS) {
      const t = state.toolsByName[name];
      const suffix = t && t.default_mode === "handoff" ? "（默认 handoff）" : "（默认原生）";
      sel.appendChild(el("option", { value: name, text: name + suffix }));
    }
    sel.value = prev;
  }

  function effectiveMode() {
    const mode = $("mode-select").value;
    if (mode) return mode;
    const t = state.toolsByName[$("target-select").value];
    return (t && t.default_mode) || "native";
  }

  function renderActionBar() {
    const n = state.selected.size;
    const bar = $("action-bar");
    if (n === 0 || !$("unlock-view").classList.contains("hidden") || !$("closed-view").classList.contains("hidden")) {
      bar.classList.add("hidden");
      return;
    }
    $("bar-count").textContent = "已选 " + n + " 条会话";
    bar.classList.remove("hidden");
    renderActionNotices();
  }

  function renderActionNotices() {
    const box = $("action-notices");
    clearNode(box);
    const targetName = $("target-select").value;
    const t = state.toolsByName[targetName];
    const mode = effectiveMode();
    let hasAny = false;

    if (t && mode === "native" && t.blocks_when_running && t.running) {
      hasAny = true;
      box.appendChild(el("div", {
        class: "notice-warn",
        text: "提示：" + targetName + " 当前正在运行，原生写入将被安全拦截（退出码 5）；请先关闭该应用或改用 handoff 模式。",
      }));
    }
    if (t && mode === "native" && !t.native_verified) {
      hasAny = true;
      const expChk = el("input", {
        type: "checkbox",
        checked: state.experimentalChecked,
        onchange: (ev) => { state.experimentalChecked = ev.target.checked; },
      });
      box.appendChild(el("label", { class: "notice-warn checkbox-inline" },
        expChk,
        el("span", { text: "允许对未验证版本执行实验性原生写入（--experimental）" })
      ));
    }
    if (hasAny) box.classList.remove("hidden");
    else box.classList.add("hidden");
  }

  async function openDrawer(s) {
    state.drawerItem = s;
    const badge = $("drawer-tool");
    badge.className = "tool-badge tool-" + s.tool;
    badge.textContent = s.tool;
    $("drawer-title").textContent = s.title || "(无标题)";
    const body = $("drawer-body");
    clearNode(body);
    body.appendChild(el("p", { class: "mono-muted", text: "正在加载结构统计..." }));
    updateDrawerSelectBtn();
    $("drawer-backdrop").classList.remove("hidden");
    $("inspect-drawer").classList.remove("hidden");

    try {
      const resp = await apiFetch("/api/inspect", {
        method: "POST",
        body: { tool: s.tool, id: s.id },
      });
      const data = await resp.json();
      if (!resp.ok) throw new Error(data.error || "读取详情失败");
      if (!state.drawerItem || selKey(state.drawerItem.tool, state.drawerItem.id) !== selKey(s.tool, s.id)) return;
      renderDrawerStats(data);
    } catch (e) {
      if (e && e.message === "forbidden") return;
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
      ["标题", st.title || "(无标题)"],
      ["工作目录", st.cwd || "—"],
      ["模型", st.model || "—"],
      ["创建时间", formatTime(st.created_at) || "—"],
      ["更新时间", formatTime(st.updated_at) || "—"],
      ["文件路径", src.path || "—"],
    ];
    const dl = el("div", { class: "meta-list" });
    for (const pair of metaPairs) {
      dl.appendChild(el("div", { class: "meta-key", text: pair[0] }));
      dl.appendChild(el("div", { class: "meta-val mono-muted", text: pair[1] }));
    }
    body.appendChild(dl);

    body.appendChild(renderStatSection("事件统计（不含正文）", st.counts || {}));
    body.appendChild(renderStatSection("转换与省略统计（Losses）", st.losses || {}, "无损耗"));
  }

  function renderStatSection(heading, obj, emptyLabel) {
    const sec = el("div", { class: "stat-section" }, el("h3", { text: heading }));
    const grid = el("div", { class: "stat-grid" });
    const keys = Object.keys(obj).sort();
    if (!keys.length) {
      grid.appendChild(el("span", { class: "stat-chip", text: emptyLabel || "0" }));
    } else {
      for (const k of keys) {
        grid.appendChild(el("span", { class: "stat-chip", text: k + "=" + obj[k] }));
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

  function closeDrawer() {
    state.drawerItem = null;
    $("drawer-backdrop").classList.add("hidden");
    $("inspect-drawer").classList.add("hidden");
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
      if (e && e.message !== "forbidden") showToast("导出失败: " + e.message);
    } finally {
      btn.disabled = false;
    }
  }

  async function runMigrate(dryRun) {
    if (state.migrating || state.selected.size === 0) return;
    const items = [];
    for (const v of state.selected.values()) {
      items.push({ tool: v.tool, id: v.id });
    }
    const payload = {
      items: items,
      to: $("target-select").value,
      mode: $("mode-select").value,
      experimental: Boolean(state.experimentalChecked),
      cwd: $("opt-cwd").value.trim(),
      dry_run: Boolean(dryRun),
    };
    const budget = parseInt($("opt-budget").value, 10);
    if (!Number.isNaN(budget) && budget > 0) payload.budget = budget;

    state.migrating = true;
    $("btn-dryrun").disabled = true;
    $("btn-migrate").disabled = true;
    $("btn-migrate").textContent = dryRun ? "演练中..." : "迁移中...";

    try {
      const resp = await apiFetch("/api/migrate", { method: "POST", body: payload });
      const data = await resp.json();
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
        renderTable();
        renderActionBar();
      } else {
        state.lastRunHadSuccess = false;
      }
      openResultModal(dryRun, results);
    } catch (e) {
      if (e && e.message !== "forbidden") showToast("执行失败: " + e.message);
    } finally {
      state.migrating = false;
      $("btn-dryrun").disabled = false;
      $("btn-migrate").disabled = false;
      $("btn-migrate").textContent = "开始迁移";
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
        const ta = el("textarea", { text: txt });
        ta.style.position = "fixed";
        ta.style.opacity = "0";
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
    let okCount = 0;
    let errCount = 0;
    for (const r of results) {
      if (r.ok) okCount++; else errCount++;
    }
    $("modal-title").textContent = dryRun ? "演练预览结果（未写入任何文件）" : "迁移结果";
    const summary = $("modal-summary");
    clearNode(summary);
    summary.appendChild(el("span", { class: "pill-ok", text: "成功 " + okCount }));
    if (errCount > 0) summary.appendChild(el("span", { class: "pill-err", text: "失败 " + errCount }));

    const body = $("modal-body");
    clearNode(body);
    for (const item of results) {
      const src = item.source || {};
      const card = el("div", { class: "result-card " + (item.ok ? "result-card-ok" : "result-card-err") });
      if (item.ok && item.result) {
        const r = item.result;
        card.appendChild(el("div", { class: "result-head" },
          el("div", { class: "result-route" },
            el("span", { class: "tool-badge tool-" + src.tool, text: src.tool }),
            el("span", { text: src.title || shortID(src.id) }),
            el("span", { text: "→" }),
            el("span", { class: "tool-badge tool-" + r.target, text: r.target }),
            el("span", { class: "version-pill", text: r.mode })
          ),
          el("span", { class: "pill-ok", text: dryRun ? "演练通过" : "已写入" })
        ));
        if (r.fallback_reason) {
          card.appendChild(el("div", { class: "notice-warn", text: "已降级为 handoff：" + r.fallback_reason }));
        }
        const metaLines = [];
        if (r.id) metaLines.push("新会话 ID: " + r.id);
        if (r.path) metaLines.push("输出文件: " + r.path);
        metaLines.push("事件数: " + r.events + " | 损耗: " + formatLosses(r.losses));
        card.appendChild(el("div", { class: "result-meta mono-muted", text: metaLines.join(" | ") }));
        if (r.resume_hint) {
          const copyBtn = el("button", {
            type: "button",
            class: "btn btn-secondary btn-sm",
            text: "复制继续命令",
            onclick: (ev) => copyText(r.resume_hint, ev.currentTarget),
          });
          card.appendChild(el("div", { class: "cmd-box" },
            el("code", { class: "cmd-text", text: r.resume_hint }),
            copyBtn
          ));
        }
      } else {
        card.appendChild(el("div", { class: "result-head" },
          el("div", { class: "result-route" },
            el("span", { class: "tool-badge tool-" + src.tool, text: src.tool }),
            el("span", { text: src.title || shortID(src.id) })
          ),
          el("span", { class: "pill-err", text: "失败 (" + (item.error_code || "error") + ")" })
        ));
        card.appendChild(el("p", { class: "error-text", text: item.error || "未知错误" }));
      }
      body.appendChild(card);
    }

    $("modal-backdrop").classList.remove("hidden");
    $("result-modal").classList.remove("hidden");
  }

  function closeModal(shouldRefresh) {
    $("modal-backdrop").classList.add("hidden");
    $("result-modal").classList.add("hidden");
    if (shouldRefresh && state.lastRunHadSuccess) {
      state.lastRunHadSuccess = false;
      refreshAll();
    }
  }

  async function shutdownServer() {
    if (!window.confirm("确定关闭本地 asb Web 服务吗？")) return;
    try {
      const resp = await apiFetch("/api/shutdown", { method: "POST" });
      if (!resp.ok) {
        const errData = await resp.json().catch(() => ({}));
        showToast("关闭服务失败: " + (errData.error || resp.status));
        return;
      }
    } catch (e) {
      if (e && e.message === "forbidden") return;
      // Server may close connection immediately after sending 200.
    }
    showClosed();
  }

  function bindEvents() {
    $("btn-refresh").addEventListener("click", () => refreshAll());
    $("btn-shutdown").addEventListener("click", () => shutdownServer());
    $("cwd-select").addEventListener("change", (ev) => {
      state.filterCwd = ev.target.value;
      loadSessionsSafe();
    });
    let searchTimer = null;
    $("search-input").addEventListener("input", (ev) => {
      state.filterQ = ev.target.value;
      if (searchTimer) clearTimeout(searchTimer);
      searchTimer = setTimeout(() => loadSessionsSafe(), 220);
    });
    $("chk-empty").addEventListener("change", (ev) => {
      state.includeEmpty = ev.target.checked;
      loadSessionsSafe();
    });
    $("chk-all").addEventListener("change", (ev) => toggleSelectAllVisible(ev.target.checked));
    $("btn-clear-sel").addEventListener("click", () => clearSelection());
    $("btn-clear-sel-top").addEventListener("click", () => clearSelection());
    $("target-select").addEventListener("change", () => {
      state.experimentalChecked = false;
      renderActionNotices();
    });
    $("mode-select").addEventListener("change", () => {
      state.experimentalChecked = false;
      renderActionNotices();
    });
    $("btn-advanced").addEventListener("click", () => $("advanced-panel").classList.toggle("hidden"));
    $("btn-dryrun").addEventListener("click", () => runMigrate(true));
    $("btn-migrate").addEventListener("click", () => runMigrate(false));
    $("btn-close-drawer").addEventListener("click", () => closeDrawer());
    $("drawer-backdrop").addEventListener("click", () => closeDrawer());
    $("btn-drawer-toggle-sel").addEventListener("click", () => {
      if (state.drawerItem) toggleSelect(state.drawerItem);
    });
    $("btn-drawer-export").addEventListener("click", () => exportDrawerMarkdown());
    $("btn-close-modal").addEventListener("click", () => closeModal(true));
    $("modal-backdrop").addEventListener("click", () => closeModal(true));
    $("btn-unlock").addEventListener("click", () => {
      const tok = $("unlock-input").value.trim();
      if (!tok) {
        showUnlock("请粘贴有效的 Token。");
        return;
      }
      state.token = tok;
      sessionStorage.setItem(TOKEN_KEY, tok);
      refreshAll();
    });
    document.addEventListener("keydown", (ev) => {
      if (ev.key === "Escape") {
        if (!$("result-modal").classList.contains("hidden")) closeModal(true);
        else if (!$("inspect-drawer").classList.contains("hidden")) closeDrawer();
      }
    });
  }

  initToken();
  bindEvents();
  if (!state.token) {
    showUnlock("");
  } else {
    refreshAll();
  }
})();
