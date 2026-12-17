/* v2sub 订阅面板前端：只读展示，所有动态数据通过 textContent 写入，避免 XSS。 */
(function () {
  "use strict";

  var TOKEN_KEY = "v2sub.token";
  var state = {
    token: "",
    subs: [],
    providers: [],
    health: null,
    allUUID: "",
    autoMatch: false,
    autoPairs: [],
    adminPrefix: "/api",
    subPrefix: "/sub",
    loading: false
  };

  function $(id) { return document.getElementById(id); }

  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined && text !== null) n.textContent = String(text);
    return n;
  }

  function clear(node) {
    while (node.firstChild) node.removeChild(node.firstChild);
  }

  function tdCell(label, text, cls) {
    var td = el("td", cls || "");
    td.setAttribute("data-label", label);
    if (text !== undefined && text !== null) td.textContent = String(text);
    return td;
  }

  function fmtTime(iso) {
    if (!iso) return "—";
    var d = new Date(iso);
    if (isNaN(d.getTime()) || d.getFullYear() <= 1) return "—";
    var p = function (n) { return (n < 10 ? "0" : "") + n; };
    return d.getFullYear() + "-" + p(d.getMonth() + 1) + "-" + p(d.getDate()) + " " +
      p(d.getHours()) + ":" + p(d.getMinutes()) + ":" + p(d.getSeconds());
  }

  function withToken(url) {
    if (!state.token) return url;
    var sep = url.indexOf("?") >= 0 ? "&" : "?";
    return url + sep + "token=" + encodeURIComponent(state.token);
  }

  function adminPath(p) { return state.adminPrefix + p; }

  function toast(msg, isErr) {
    var t = $("toast");
    t.textContent = msg;
    t.classList.add("show");
    clearTimeout(toast._timer);
    toast._timer = setTimeout(function () { t.classList.remove("show"); }, 2200);
  }

  /* 带 token 的 fetch；401 时抛出可识别错误。 */
  function apiFetch(url, opts) {
    opts = opts || {};
    var headers = {};
    if (state.token) headers["Authorization"] = "Bearer " + state.token;
    opts.headers = headers;
    return fetch(url, opts).then(function (res) {
      return res.text().then(function (body) {
        var data = null;
        try { data = JSON.parse(body); } catch (e) { data = null; }
        return { res: res, body: body, data: data };
      });
    });
  }

  function errMessage(r, fallback) {
    if (r && r.data && typeof r.data.error === "string") return r.data.error;
    if (r && r.res) return fallback + "（HTTP " + r.res.status + "）";
    return fallback;
  }

  function banner(msg) {
    var b = $("banner");
    if (!msg) { b.hidden = true; b.textContent = ""; return; }
    b.hidden = false;
    b.textContent = msg;
  }

  /* ---------- 加载数据 ---------- */

  /* 加载数据；若上一次加载尚未结束，则排队再加载一次，避免保存 token 后的刷新被丢弃。 */
  function loadAll() {
    if (state.loading) { state.reloadQueued = true; return Promise.resolve(); }
    state.loading = true;
    $("btn-refresh").disabled = true;
    var p1 = apiFetch("/healthz").then(function (r) { state.health = (r.res.ok && r.data) ? r.data : null; });
    var p2 = apiFetch(adminPath("/v1/subscriptions")).then(function (r) {
      if (r.res.status === 401) throw new Error("401");
      if (!r.res.ok || !Array.isArray(r.data)) throw new Error(errMessage(r, "加载订阅列表失败"));
      state.subs = r.data;
      state.allUUID = (r.data[0] && typeof r.data[0].all_uuid === "string") ? r.data[0].all_uuid : "";
    });
    var p3 = apiFetch(adminPath("/v1/providers")).then(function (r) {
      if (r.res.status === 401) return; // p2 会统一报错
      state.providers = (r.res.ok && Array.isArray(r.data)) ? r.data : [];
    });
    var p4 = state.autoMatch ? apiFetch(adminPath("/v1/automatch")).then(function (r) {
      state.autoPairs = (r.res.ok && Array.isArray(r.data)) ? r.data : [];
    }) : Promise.resolve();
    return Promise.all([p1, p2, p3, p4]).then(function () {
      banner("");
      renderAll();
    }).catch(function (err) {
      if (err && err.message === "401") {
        banner("需要访问令牌：请在下方填写服务端配置的 token 后重新加载。");
      } else if (err && err.message && err.message !== "Failed to fetch") {
        banner(err.message);
      } else {
        banner("无法连接服务：请确认 v2sub 正在运行，且页面地址与 listen 一致。");
      }
      renderAll();
    }).then(function () {
      state.loading = false;
      $("btn-refresh").disabled = false;
      if (state.reloadQueued) {
        state.reloadQueued = false;
        return loadAll();
      }
    });
  }

  function refreshNow() {
    if (state.loading) return;
    state.loading = true;
    $("btn-refresh").disabled = true;
    apiFetch(adminPath("/v1/refresh"), { method: "POST" }).then(function (r) {
      if (r.res.status === 401) {
        banner("需要访问令牌：立即刷新接口受 token 保护，请填写正确的令牌。");
        return;
      }
      if (!r.res.ok) { toast(errMessage(r, "刷新失败"), true); return; }
      var h = r.data || {};
      if (h.status === "ok") toast("刷新完成");
      else toast("刷新完成，但上游状态降级：" + (h.last_error || "见 Provider 状态"), true);
    }).catch(function () {
      toast("刷新请求失败：无法连接服务", true);
    }).then(function () {
      state.loading = false;
      $("btn-refresh").disabled = false;
      return loadAll();
    });
  }

  function rotateUUID(name) {
    var isSingle = !!name;
    var endpoint = isSingle ? adminPath("/v1/uuid/rotate/" + encodeURIComponent(name)) : adminPath("/v1/uuid/rotate");
    var msg = isSingle
      ? "重置「" + name + "」的 UUID 会让它的旧订阅地址和二维码失效（其他订阅不受影响）。确定继续？"
      : "重置全部订阅 UUID 和「全部订阅」UUID，所有旧订阅地址和二维码都会失效，需重新导入客户端。确定继续？";
    if (!window.confirm(msg)) return;
    apiFetch(endpoint, { method: "POST" }).then(function (r) {
      if (r.res.status === 401) {
        banner("需要访问令牌：重置 UUID 受 token 保护，请填写正确的令牌。");
        return;
      }
      if (!r.res.ok) { toast(errMessage(r, "重置 UUID 失败"), true); return; }
      toast(isSingle ? "已重置该订阅 UUID，请重新复制地址或扫码" : "已重置全部 UUID，请重新复制订阅地址或扫码");
      return loadAll();
    }).catch(function () {
      toast("重置请求失败：无法连接服务", true);
    });
  }

  /* ---------- 渲染：概况 ---------- */

  function renderStats() {
    var box = $("stats");
    clear(box);
    var h = state.health || {};
    var subs = state.subs;
    var avail = subs.filter(function (s) { return s.available; }).length;
    var unavail = subs.length - avail;
    var add = function (label, value, cls) {
      var c = el("div", "stat");
      c.appendChild(el("div", "label", label));
      c.appendChild(el("div", "value" + (cls ? " " + cls : ""), value));
      box.appendChild(c);
    };
    add("", subs.length + " 个订阅");
    add("", avail + " 可用");
    if (unavail) add("", unavail + " 不可用");
    add("", "刷新 " + fmtTime(h.last_refresh_at));

    var pill = $("health-pill");
    pill.className = "pill";
    if (!state.health) {
      pill.classList.add("err");
      pill.textContent = "不可达";
    } else if (h.status === "ok") {
      pill.classList.add("ok");
      pill.textContent = "正常";
    } else {
      pill.classList.add("warn");
      pill.textContent = h.status === "starting" ? "启动中" : "降级";
    }
  }

  /* ---------- 渲染：订阅列表 ---------- */

  function renderSubs() {
    var box = $("subs");
    clear(box);
    if (!state.subs.length) {
      box.appendChild(el("p", "muted", "没有配置订阅。"));
      return;
    }
    var list = el("div", "sub-list");
    state.subs.forEach(function (s) {
      list.appendChild(subRow(s));
    });
    box.appendChild(list);
  }

  function iconBtn(glyph, action, name, title, disabled) {
    var b = el("button", "icon-btn", glyph);
    b.type = "button";
    b.dataset.action = action;
    if (name !== undefined) b.dataset.name = name;
    b.title = title;
    b.setAttribute("aria-label", title);
    if (disabled) { b.disabled = true; b.title = "当前不可用"; }
    return b;
  }

  function subRow(s) {
    var row = el("div", "sub-row" + (s.available ? "" : " unavailable"));
    row.dataset.name = s.name;

    // 一行主信息：状态点 + 名称/摘要 + 操作图标
    var main = el("div", "sub-main");
    main.appendChild(el("span", "sub-dot"));
    var info = el("div", "sub-info");
    info.appendChild(el("div", "sub-name", s.name));
    var sub = s.available
      ? (s.port ? "端口 " + s.port : "") + (s.ip ? " · " + s.ip : "") + " · v" + s.version
      : "不可用 · v" + s.version;
    if (s.available && s.stale) sub += " · 上游陈旧";
    info.appendChild(el("div", "sub-sub", sub));
    main.appendChild(info);

    var ops = el("div", "sub-ops");
    ops.appendChild(iconBtn("👁", "view", s.name, "查看订阅内容", !s.available));
    ops.appendChild(iconBtn("⧉", "copy-url", s.name, "复制订阅地址", !s.available));
    ops.appendChild(iconBtn("↻", "rotate-uuid", s.name, "重置「" + s.name + "」的 UUID"));
    main.appendChild(ops);
    row.appendChild(main);

    if (s.error) row.appendChild(el("div", "error-line", s.error));
    if (s.warning) row.appendChild(el("div", "warn-line", s.warning));

    row.appendChild(el("div", "sub-panel")).hidden = true;
    return row;
  }

  /* ---------- 订阅内容抓取与展示 ---------- */

  /* 复制给用户的订阅地址使用绝对地址，便于直接粘贴进 v2ray 客户端。 */
  function absURL(path) {
    return window.location.origin + path;
  }

  /* 每个订阅有自己的 UUID，路径形式为 /sub/<该订阅uuid>/<name>。 */
  function subUUID(name) {
    for (var i = 0; i < state.subs.length; i++) {
      if (state.subs[i].name === name) return state.subs[i].uuid || "";
    }
    return "";
  }

  function subPath(name, format) {
    var uuid = subUUID(name);
    var base = uuid ? state.subPrefix + "/" + encodeURIComponent(uuid) + "/" : state.subPrefix + "/";
    return base + encodeURIComponent(name) + (format === "json" ? "?format=json" : "");
  }

  /* all 链接用独立的 UUID，形如 /sub/<all-uuid>。 */
  function allPath(format) {
    var p = state.allUUID ? state.subPrefix + "/" + encodeURIComponent(state.allUUID) : state.subPrefix + "/all";
    return p + (format === "json" ? "?format=json" : "");
  }

  function subURL(name, format) {
    return absURL(withToken(subPath(name, format)));
  }

  function fetchSub(name, format) {
    var url = subPath(name, format);
    return apiFetch(url).then(function (r) {
      if (r.res.status === 401) throw new Error("需要访问令牌：请填写正确的 token 后重试。");
      if (!r.res.ok) throw new Error(errMessage(r, "获取订阅失败"));
      return format === "json" ? r.data : r.body;
    });
  }

  function fetchAll(format) {
    var url = allPath(format);
    return apiFetch(url).then(function (r) {
      if (r.res.status === 401) throw new Error("需要访问令牌：请填写正确的 token 后重试。");
      if (!r.res.ok) throw new Error(errMessage(r, "获取全部订阅失败"));
      return format === "json" ? r.data : r.body;
    });
  }

  function copyText(text, okMsg) {
    if (navigator.clipboard && window.isSecureContext) {
      navigator.clipboard.writeText(text).then(function () {
        toast(okMsg || "已复制");
      }).catch(function () { fallbackCopy(text, okMsg); });
    } else {
      fallbackCopy(text, okMsg);
    }
  }

  function fallbackCopy(text, okMsg) {
    var ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.left = "-9999px";
    document.body.appendChild(ta);
    ta.select();
    var ok = false;
    try { ok = document.execCommand("copy"); } catch (e) { ok = false; }
    document.body.removeChild(ta);
    toast(ok ? (okMsg || "已复制") : "复制失败：请手动选择文本复制", !ok);
  }

  /* 订阅内容展示面板（单个订阅 / 全部订阅共用） */
  function panel(container) {
    clear(container);
    container.hidden = false;
    return container;
  }

  function block(title, text, isPre) {
    var b = el("div", "panel-block");
    var h = el("h3", "block-head", title);
    if (isPre) {
      var cp = el("button", "link-btn", "复制");
      cp.type = "button";
      cp.title = "复制这段内容";
      cp.addEventListener("click", function () { copyText(text, "已复制"); });
      h.appendChild(cp);
    }
    b.appendChild(h);
    if (isPre) {
      b.appendChild(el("pre", "code", text));
    } else {
      b.appendChild(text);
    }
    return b;
  }

  function linkList(links) {
    var ul = el("ul", "link-list");
    links.forEach(function (link) {
      var li = el("li", "link-copy");
      li.title = "点击复制该节点链接";
      li.appendChild(el("span", "link-text", link));
      li.addEventListener("click", function () { copyText(link, "已复制链接"); });
      ul.appendChild(li);
    });
    return ul;
  }

  /* 二维码内容就是带 token 的订阅地址，手机扫码即可导入客户端。 */
  function qrImage(url) {
    var wrap = el("div", "qr-wrap");
    var img = el("img", "qr-img");
    img.src = "/qr?text=" + encodeURIComponent(url);
    img.alt = "订阅地址二维码";
    wrap.appendChild(img);
    wrap.appendChild(el("p", "muted small", "扫码导入客户端；二维码内含访问令牌，请勿转发给他人。"));
    return wrap;
  }

  function detailsBlock(title, text) {
    var d = el("details", "detail-fold");
    var sum = el("summary", "", title);
    d.appendChild(sum);
    d.appendChild(el("pre", "code", text));
    var cp = el("button", "link-btn", "复制");
    cp.type = "button";
    cp.style.marginTop = "6px";
    cp.addEventListener("click", function () { copyText(text, "已复制"); });
    d.appendChild(cp);
    return d;
  }

  function renderSubContent(row, name) {
    var pane = row.querySelector(".sub-panel");
    pane = panel(pane);
    pane.appendChild(el("p", "muted small", "加载中…"));
    Promise.all([
      fetchSub(name, "base64"),
      fetchSub(name, "json")
    ]).then(function (results) {
      var text = results[0];
      var json = results[1];
      clear(pane);
      // 订阅地址 + 二维码
      pane.appendChild(block("订阅地址", linkList([subURL(name, "base64")]), false));
      pane.appendChild(block("二维码", qrImage(subURL(name, "base64")), false));
      // 节点链接（客户端实际导入的协议链接），放在显眼位置
      var links = json && Array.isArray(json.link) ? json.link : (json && json.link ? [json.link] : []);
      if (links.length) {
        pane.appendChild(block("节点链接（点击复制）", linkList(links), false));
      }
      // 详细数据折叠，减少视觉噪音
      pane.appendChild(detailsBlock("Base64 订阅内容", text));
      pane.appendChild(detailsBlock("JSON 详情", JSON.stringify(json, null, 2)));
    }).catch(function (err) {
      clear(pane);
      pane.appendChild(el("div", "error-line", err.message || "获取订阅失败"));
    });
  }

  function renderAllContent() {
    var pane = $("all-view");
    pane.hidden = false;
    clear(pane);
    pane.appendChild(el("p", "muted small", "加载中…"));
    Promise.all([
      fetchAll("base64"),
      fetchAll("json")
    ]).then(function (results) {
      var text = results[0];
      var items = results[1];
      clear(pane);
      pane.appendChild(block("导入二维码", qrImage(absURL(withToken(allPath()))), false));
      pane.appendChild(block("Base64 订阅内容（GET /sub/all）", text, true));
      if (Array.isArray(items)) {
        var links = items.map(function (it) { return it.link; }).filter(Boolean);
        if (links.length) pane.appendChild(block("节点链接（" + links.length + " 个）", linkList(links), false));
        items.forEach(function (it) {
          pane.appendChild(block("JSON · " + it.name, JSON.stringify(it, null, 2), true));
        });
      } else {
        pane.appendChild(block("JSON（?format=json）", JSON.stringify(items, null, 2), true));
      }
    }).catch(function (err) {
      clear(pane);
      pane.appendChild(el("div", "error-line", err.message || "获取全部订阅失败"));
    });
  }

  function toggleAllView() {
    var pane = $("all-view");
    if (pane.hidden) {
      renderAllContent();
    } else {
      pane.hidden = true;
      clear(pane);
    }
  }

  /* ---------- 渲染：Provider 与 v2ray 状态 ---------- */

  function renderProviders() {
    var box = $("providers");
    clear(box);
    if (!state.providers.length) {
      box.appendChild(el("p", "muted", "没有配置 provider，或需要访问令牌。"));
      return;
    }
    var wrap = el("div", "table-wrap");
    var table = el("table");
    var thead = el("thead");
    var hr = el("tr");
    ["Provider", "状态", "上游地址", "最近成功拉取", "最近尝试", "HTTP", "最近错误", "下次刷新"].forEach(function (t) {
      hr.appendChild(el("th", "", t));
    });
    thead.appendChild(hr);
    table.appendChild(thead);
    var tbody = el("tbody");
    state.providers.forEach(function (p) {
      var tr = el("tr");
      tr.appendChild(tdCell("Provider", p.name));
      var pill;
      if (p.auth_error) pill = el("span", "pill err", "鉴权失败");
      else if (!p.has_data) pill = el("span", "pill err", "无数据");
      else if (p.stale) pill = el("span", "pill warn", "陈旧");
      else pill = el("span", "pill ok", "正常");
      var td1 = tdCell("状态"); td1.appendChild(pill); tr.appendChild(td1);
      tr.appendChild(tdCell("上游地址", p.url || "—", "break"));
      tr.appendChild(tdCell("最近拉取", fmtTime(p.fetched_at)));
      tr.appendChild(tdCell("最近尝试", fmtTime(p.last_attempt_at)));
      tr.appendChild(tdCell("HTTP", p.last_status_code || "—"));
      tr.appendChild(tdCell("最近错误", p.last_error || "—", "break"));
      tr.appendChild(tdCell("下次刷新", fmtTime(p.next_refresh_at)));
      tbody.appendChild(tr);
    });
    table.appendChild(tbody);
    wrap.appendChild(table);
    box.appendChild(wrap);
  }

  function renderV2Ray() {
    var box = $("v2ray");
    clear(box);
    var h = state.health;
    if (!h) {
      box.appendChild(el("p", "muted", "需要访问令牌，或服务未就绪。"));
      return;
    }
    var v = h.v2ray || {};
    var dl = el("dl", "kv");
    var kv = function (k, val) {
      dl.appendChild(el("dt", "", k));
      dl.appendChild(el("dd", "", val));
    };
    kv("状态", v.last_error ? "最近一次应用失败：" + v.last_error : (v.up_to_date === false ? "待更新" : "已同步"));
    kv("模式", v.mode || "—");
    kv("输出目录", v.output_dir || "—");
    kv("生成文件", (v.files && v.files.length) ? v.files.join("、") : "—");
    kv("最近应用", fmtTime(v.applied_at));
    if (h.last_refresh_error) kv("最近刷新错误", h.last_refresh_error);
    box.appendChild(dl);
  }

  function renderAutoPairs() {
    var card = $("automatch-card");
    if (!state.autoMatch) { card.hidden = true; return; }
    card.hidden = false;
    var box = $("automatch");
    clear(box);
    var pairs = state.autoPairs || [];
    if (!pairs.length) {
      box.appendChild(el("p", "muted", "暂无自动匹配项。开启后，STUN 规则的 targetPort 命中本机 v2ray/xray 监听端口会自动加入。"));
      return;
    }
    var wrap = el("div", "table-wrap");
    var table = el("table");
    var hr = el("tr");
    ["规则", "状态", "inbound tag", "targetPort", "公网地址", "原因", "操作"].forEach(function (t) {
      hr.appendChild(el("th", "", t));
    });
    var thead = el("thead"); thead.appendChild(hr); table.appendChild(thead);
    var tbody = el("tbody");
    pairs.forEach(function (p) {
      var tr = el("tr");
      tr.appendChild(tdCell("规则", p.rule_name || "—"));
      var status = p.removed ? el("span", "pill", "已移除")
        : p.matched ? el("span", "pill ok", "已匹配")
        : el("span", "pill warn", "失配");
      var td1 = tdCell("状态"); td1.appendChild(status); tr.appendChild(td1);
      tr.appendChild(tdCell("inbound", p.inbound_tag || "—"));
      tr.appendChild(tdCell("targetPort", p.target_port || "—"));
      tr.appendChild(tdCell("公网地址", p.public_addr || "—"));
      tr.appendChild(tdCell("原因", p.reason || "—", "break"));
      var td2 = tdCell("操作");
      if (!p.removed) {
        var rm = el("button", "link-btn", "移除");
        rm.type = "button";
        rm.dataset.action = "remove-automatch";
        rm.dataset.name = p.rule_name;
        td2.appendChild(rm);
      }
      tr.appendChild(td2);
      tbody.appendChild(tr);
    });
    table.appendChild(tbody); wrap.appendChild(table); box.appendChild(wrap);
  }

  function renderAll() {
    renderStats();
    renderSubs();
    renderAutoPairs();
    renderProviders();
    renderV2Ray();
  }

  /* ---------- 事件 ---------- */

  function saveToken() {
    var v = $("token-input").value.trim();
    var changed = v !== state.token;
    state.token = v;
    try {
      if (v) localStorage.setItem(TOKEN_KEY, v);
      else localStorage.removeItem(TOKEN_KEY);
    } catch (e) { /* 隐私模式下忽略持久化失败 */ }
    updateTokenHint();
    if (changed) {
      // 令牌变化后清空旧视图，避免显示上一个令牌下的数据或错误。
      state.subs = [];
      state.providers = [];
      state.health = null;
      renderAll();
    }
    loadAll();
  }

  function updateTokenHint() {
    var hint = $("token-hint");
    $("btn-clear-token").hidden = !state.token;
    if (state.token) {
      hint.textContent = "输入后按回车或离开输入框即保存。令牌仅存于本浏览器 localStorage，并以 Authorization: Bearer 发送；复制的订阅地址会附带 ?token= 便于导入客户端。";
    } else {
      hint.textContent = "未填写令牌。服务端未配置 token 时可留空；若已配置，列表与刷新需要令牌。输入后按回车或离开输入框即保存。";
    }
  }

  function onClick(ev) {
    var t = ev.target;
    if (!t || !t.dataset) return;
    var action = t.dataset.action;
    if (!action) return;
    var name = t.dataset.name;

    if (action === "view") {
      var row = t.closest(".sub-row");
      if (!row) return;
      var pane = row.querySelector(".sub-panel");
      if (!pane.hidden) {
        pane.hidden = true;
        clear(pane);
        return;
      }
      renderSubContent(row, name);
      return;
    }
    if (action === "copy-url") {
      copyText(subURL(name, "base64"), "已复制订阅地址");
      return;
    }
    if (action === "rotate-uuid") {
      rotateUUID(name);
      return;
    }
    if (action === "remove-automatch") {
      if (!window.confirm("从列表移除「" + name + "」？如果 targetPort 仍然匹配，下次刷新会自动加回。")) return;
      apiFetch(adminPath("/v1/automatch/" + encodeURIComponent(name)), { method: "DELETE" }).then(function (r) {
        if (r.res.status === 401) { banner("需要访问令牌：移除操作受 token 保护。"); return; }
        if (!r.res.ok) { toast(errMessage(r, "移除失败"), true); return; }
        toast("已移除自动匹配：" + name);
        return loadAll();
      }).catch(function () { toast("移除请求失败：无法连接服务", true); });
      return;
    }
    if (action === "view-all") {
      toggleAllView();
      return;
    }
    if (action === "copy-all-url") {
      copyText(absURL(withToken(allPath())), "已复制全部订阅地址");
      return;
    }
  }

  function init() {
    try { state.token = localStorage.getItem(TOKEN_KEY) || ""; } catch (e) { state.token = ""; }
    $("token-input").value = state.token;
    updateTokenHint();

    $("btn-clear-token").addEventListener("click", function () {
      $("token-input").value = "";
      saveToken();
    });
    $("token-input").addEventListener("change", saveToken);
    $("token-input").addEventListener("keydown", function (e) {
      if (e.key === "Enter") { e.preventDefault(); saveToken(); }
    });
    $("btn-refresh").addEventListener("click", refreshNow);
    $("btn-settings").addEventListener("click", function () {
      var card = $("settings-card");
      var open = card.hidden;
      card.hidden = !open;
      this.setAttribute("aria-expanded", open ? "true" : "false");
      if (open) $("token-input").focus();
    });
    $("btn-rotate-uuid").addEventListener("click", function () { rotateUUID(); });
    document.addEventListener("click", onClick);

    // Load non-sensitive route prefixes first so every later request uses the
    // configured admin/sub paths.
    apiFetch("/_config").then(function (r) {
      if (r.res.ok && r.data) {
        if (r.data.admin_prefix) state.adminPrefix = r.data.admin_prefix;
        if (r.data.sub_prefix) state.subPrefix = r.data.sub_prefix;
        state.autoMatch = !!r.data.auto_match;
      }
    }).catch(function () { /* fall back to defaults */ }).then(loadAll);
    // 定时静默刷新列表状态（不打断用户展开的面板）
    setInterval(function () {
      if (document.hidden || state.loading) return;
      if (document.querySelector(".sub-panel:not([hidden]), #all-view:not([hidden])")) return;
      loadAll();
    }, 30000);
  }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", init);
  else init();
})();
