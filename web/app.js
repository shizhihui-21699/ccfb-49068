'use strict';

/* ============================================================
 * 安康床位轮候 —— 原生 JavaScript 单页前端（无构建、无外部依赖）
 * 后端：Go net/http + JSON 持久化，见 ../domain.go / api.go
 * ============================================================ */

const api = {
  async request(path, options = {}) {
    const opts = { headers: {}, ...options };
    if (opts.body !== undefined) {
      opts.headers['Content-Type'] = 'application/json; charset=utf-8';
      opts.body = typeof opts.body === 'string' ? opts.body : JSON.stringify(opts.body);
    }
    const resp = await fetch(path, opts);
    let data = null;
    try { data = await resp.json(); } catch (_) { /* 非 JSON */ }
    if (!resp.ok) {
      const msg = (data && data.error) || `请求失败（HTTP ${resp.status}）`;
      const err = new Error(msg);
      err.status = resp.status;
      throw err;
    }
    return data;
  },
  get(path) { return this.request(path); },
  post(path, body) { return this.request(path, { method: 'POST', body: body ?? {} }); },
  put(path, body) { return this.request(path, { method: 'PUT', body }); },
};

let S = null; // 服务端全量快照
const ui = {
  queueQuery: '',
  queueCare: 'all',
  queueStatus: 'waiting',
  auditType: 'all',
  matchReport: null,
  matchBedId: null,
  matchOrder: 'care_first',
};

/* ---------------- 工具 ---------------- */

const $ = (sel, root = document) => root.querySelector(sel);
const $$ = (sel, root = document) => Array.from(root.querySelectorAll(sel));

function esc(v) {
  return String(v ?? '').replace(/[&<>"']/g, (c) => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
  }[c]));
}

function fmtDate(iso) {
  if (!iso) return '—';
  const d = new Date(iso);
  if (isNaN(d)) return '—';
  const p = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`;
}
function fmtDateTime(iso) {
  if (!iso) return '—';
  const d = new Date(iso);
  if (isNaN(d)) return '—';
  const p = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
}
function daysSince(iso) {
  if (!iso) return 0;
  return Math.max(0, Math.floor((Date.now() - new Date(iso).getTime()) / 86400000));
}
function tenureText(days) {
  if (days < 30) return `${days} 天`;
  if (days < 365) return `${(days / 30.44).toFixed(1)} 个月`;
  return `${(days / 365.25).toFixed(1)} 年`;
}
function carePill(level) {
  const label = { 1: '1级 · 自理', 2: '2级 · 半失能', 3: '3级 · 失能' }[level] || `${level}级`;
  return `<span class="pill care-badge care-${level}">${label}</span>`;
}
function statusPill(status) {
  const map = {
    waiting: ['pill-teal', '轮候中'],
    yielded: ['pill-amber', '已让位退出'],
    admitted: ['pill-green', '已入住'],
    discharged: ['pill-gray', '已出院'],
    deceased: ['pill-red', '病故'],
    vacant: ['pill-green pill-dot', '空床'],
    occupied: ['pill-gray pill-dot', '在住'],
    maintenance: ['pill-amber', '维护中'],
    active: ['pill-teal pill-dot', '进行中'],
    fulfilled: ['pill-green', '已履行'],
    dissolved: ['pill-red', '已终止'],
  };
  const [cls, text] = map[status] || ['pill-gray', status];
  return `<span class="pill ${cls}">${text}</span>`;
}
const ACTIVITY_LABEL = {
  elder_registered: '登记', elder_yielded: '让位', elder_reapplied: '重新申请',
  elder_deceased: '病故', bed_created: '新增床位', bed_vacated: '腾床',
  allocation_confirmed: '分配', yield_created: '发起让位链', yield_link_added: '追加让位',
  chain_death: '链病故处理', chain_allocated: '链分配', policy_updated: '策略变更', system: '系统',
};
function eventTag(type) {
  return `<span class="ev-type-tag">${ACTIVITY_LABEL[type] || type}</span>`;
}

/* ---------------- 图标（内联 SVG，随 currentColor 着色） ---------------- */

function svgIcon(inner, size = 21) {
  return `<svg viewBox="0 0 24 24" width="${size}" height="${size}" fill="none"
    stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${inner}</svg>`;
}
const iconBed = () => svgIcon(`<path d="M2.5 17.5v-5a2 2 0 0 1 2-2h15a2 2 0 0 1 2 2v5"/><path d="M2.5 17.5h19"/><path d="M2.5 17.5V20"/><path d="M21.5 17.5V20"/><path d="M6.5 10.5V8.5a1 1 0 0 1 1-1h3.5a1 1 0 0 1 1 1v2"/><circle cx="7.2" cy="13" r="1.5"/>`);
const iconUsers = () => svgIcon(`<circle cx="9" cy="8" r="3.2"/><path d="M3.5 19.5a5.5 5.5 0 0 1 11 0"/><path d="M15.8 5.1a3.2 3.2 0 0 1 0 5.9"/><path d="M17.6 14.4a5.5 5.5 0 0 1 2.9 5.1"/>`);
const iconQueue = () => svgIcon(`<path d="M8.5 6h12"/><path d="M8.5 12h12"/><path d="M8.5 18h12"/><circle cx="3.6" cy="6" r="1.4"/><circle cx="3.6" cy="12" r="1.4"/><circle cx="3.6" cy="18" r="1.4"/>`);
const iconCheck = () => svgIcon(`<circle cx="12" cy="12" r="9"/><path d="m8.2 12.4 2.6 2.6 5-5.2"/>`);

function toast(message, kind = 'success') {
  const root = $('#toast-root');
  const el = document.createElement('div');
  el.className = `toast ${kind}`;
  el.innerHTML = `<span>${esc(message)}</span>`;
  root.appendChild(el);
  setTimeout(() => {
    el.style.opacity = '0';
    el.style.transition = 'opacity .25s';
    setTimeout(() => el.remove(), 280);
  }, 3800);
}

/* ---------------- 弹窗 ---------------- */

function openModal({ title, sub = '', body = '', foot = '', narrow = false }) {
  $('#modal-root').innerHTML = `
    <div class="modal-backdrop" data-act="modal-backdrop">
      <div class="modal ${narrow ? 'narrow' : ''}" role="dialog" aria-modal="true">
        <div class="modal-head">
          <div>
            <h3>${title}</h3>
            ${sub ? `<div class="sub">${sub}</div>` : ''}
          </div>
          <button class="modal-close" data-act="close-modal" aria-label="关闭">×</button>
        </div>
        <div class="modal-body" id="modal-body">${body}</div>
        ${foot ? `<div class="modal-foot" id="modal-foot">${foot}</div>` : ''}
      </div>
    </div>`;
}
function closeModal() {
  $('#modal-root').innerHTML = '';
  ui.matchReport = null;
  ui.matchBedId = null;
}
function confirmDialog({ title, body, confirmText = '确认', danger = false }) {
  return new Promise((resolve) => {
    openModal({
      title, narrow: true,
      body: `<p style="margin:0;font-size:14px;line-height:1.7">${body}</p>`,
      foot: `
        <button class="btn btn-outline" data-act="confirm-cancel">取消</button>
        <button class="btn ${danger ? 'btn-danger' : 'btn-primary'}" data-act="confirm-yes">${esc(confirmText)}</button>`,
    });
    window.__confirmResolve = resolve;
  });
}

/* ---------------- 数据派生 ---------------- */

function elderMap() {
  const m = new Map();
  S.elders.forEach((e) => m.set(e.id, e));
  return m;
}
function bedMap() {
  const m = new Map();
  S.beds.forEach((b) => m.set(b.id, b));
  return m;
}
function chainMap() {
  const m = new Map();
  S.chains.forEach((c) => m.set(c.id, c));
  return m;
}
// 普通队列顺序（与后端 QueueOrder 同口径：登记日升序）
function queueOrder() {
  return S.elders
    .filter((e) => e.status === 'waiting')
    .slice()
    .sort((a, b) => new Date(a.registered_at) - new Date(b.registered_at) || a.id.localeCompare(b.id));
}
function activeChains() {
  return S.chains.filter((c) => c.status === 'active');
}
function chainMemberIds(ch) {
  return new Set(ch.members.map((m) => m.elder_id));
}
// 可作为兄弟姐妹受让人的老人：轮候中、不在任何活跃链上、登记满一年（前端预筛，后端强制校验）
function eligibleRecipients(excludeId) {
  const members = new Set();
  activeChains().forEach((c) => chainMemberIds(c).forEach((id) => members.add(id)));
  return queueOrder().filter((e) => e.id !== excludeId && !members.has(e.id) && daysSince(e.registered_at) >= 365);
}
function vacantBeds() {
  return S.beds.filter((b) => b.status === 'vacant')
    .sort((a, b) => daysSince(b.vacated_at) - daysSince(a.vacated_at)); // 空置越久越靠前
}
function isStalled(b) {
  return b.status === 'vacant' && daysSince(b.vacated_at) >= S.policy.stall_threshold_days;
}

/* ---------------- 路由与渲染 ---------------- */

const ROUTES = ['dashboard', 'queue', 'beds', 'chains', 'audit', 'policy'];
function currentRoute() {
  const h = location.hash.replace(/^#\//, '').split('?')[0];
  return ROUTES.includes(h) ? h : 'dashboard';
}
function render() {
  const route = currentRoute();
  $$('#nav a').forEach((a) => a.classList.toggle('active', a.dataset.route === route));
  const view = $('#view');
  switch (route) {
    case 'queue': view.innerHTML = viewQueue(); paintQueueRows(); break;
    case 'beds': view.innerHTML = viewBeds(); break;
    case 'chains': view.innerHTML = viewChains(); break;
    case 'audit': view.innerHTML = viewAudit(); paintAudit(); break;
    case 'policy': view.innerHTML = viewPolicy(); break;
    default: view.innerHTML = viewDashboard(); break;
  }
  window.scrollTo({ top: 0 });
}
function renderSafe() {
  try {
    render();
  } catch (err) {
    console.error('render failed:', err);
    $('#view').innerHTML = `<div class="card"><h3>页面渲染出错</h3><p class="muted">${esc(err.message)}</p>
      <p><button class="btn btn-primary" type="button" onclick="location.reload()">刷新页面</button></p></div>`;
  }
}
window.addEventListener('hashchange', renderSafe);

async function refresh() {
  S = await api.get('/api/state');
  render();
}
async function runAction(path, body) {
  const data = await api.post(path, body);
  if (data && data.state) S = data.state;
  return data;
}

/* ============================================================
 * 视图：总览
 * ============================================================ */

function viewDashboard() {
  const vacant = S.beds.filter((b) => b.status === 'vacant');
  const stalled = vacant.filter(isStalled);
  const occupied = S.beds.filter((b) => b.status === 'occupied');
  const waiting = S.elders.filter((e) => e.status === 'waiting');
  const chains = activeChains();
  const cutoff = Date.now() - 30 * 86400000;
  const recentAlloc = S.events.filter((ev) =>
    (ev.type === 'allocation_confirmed' || ev.type === 'chain_allocated') &&
    new Date(ev.at).getTime() >= cutoff).length;

  const bedRows = vacant.slice().sort((a, b) => daysSince(b.vacated_at) - daysSince(a.vacated_at))
    .map((b) => {
      const d = daysSince(b.vacated_at);
      const st = isStalled(b);
      return `
      <div class="bed-card ${st ? 'stalled' : 'vacant'}">
        <div class="flex" style="justify-content:space-between">
          <div class="bed-code">${esc(b.code)}</div>
          ${st ? '<span class="pill pill-amber pill-dot">久置</span>' : '<span class="pill pill-green">空床</span>'}
        </div>
        <div class="bed-meta">${carePill(b.tier)}<span class="pill pill-gray">${esc(b.room)}</span></div>
        <div class="bed-info">
          <span>收费档 ${b.tier} 级 · ${b.fee_monthly} 元/月</span>
          <span>已空出 <b style="color:${st ? 'var(--accent)' : 'var(--ink)'}">${d} 天</b>${st ? `（≥ 院长阈值 ${S.policy.stall_threshold_days} 天，建议放宽匹配）` : ''}</span>
        </div>
        <div class="bed-foot">
          <button class="btn btn-primary btn-sm" data-act="open-match" data-id="${b.id}">匹配并分配</button>
        </div>
      </div>`;
    }).join('');

  const latest = S.events.slice().reverse().slice(0, 9).map((ev) => `
    <li class="t-${ev.type}">
      <div class="ev-head">${eventTag(ev.type)}<span class="ev-title">${esc(ev.title)}</span><span class="ev-time">${fmtDateTime(ev.at)}</span></div>
      ${ev.detail ? `<div class="ev-detail">${esc(ev.detail)}</div>` : ''}
    </li>`).join('');

  return `
  <div class="page-head">
    <div>
      <h2>总览</h2>
      <p class="sub">床位空出即按登记位次扫描：护理等级够不上收费档的老人跳过但原位次保留；每一次判定都有审计记录，可直接向家属出示。</p>
    </div>
    <div class="page-actions">
      <button class="btn btn-outline" data-act="open-rules">规则口径</button>
      <a class="btn btn-primary" href="#/beds">前往床位分配</a>
    </div>
  </div>

  <div class="grid grid-4">
    <div class="card stat accent-teal">
      <div class="stat-icon">${iconBed()}</div>
      <span class="stat-label">空床</span>
      <span class="stat-value">${vacant.length}</span>
      <span class="stat-foot">其中久置无合适人选 <b>${stalled.length}</b> 张</span>
    </div>
    <div class="card stat accent-blue">
      <div class="stat-icon">${iconUsers()}</div>
      <span class="stat-label">在住老人 / 床位</span>
      <span class="stat-value">${occupied.length}<span style="font-size:18px;color:var(--ink-faint)">/${S.beds.length}</span></span>
      <span class="stat-foot">床位使用率 ${Math.round(occupied.length / S.beds.length * 100)}%</span>
    </div>
    <div class="card stat accent-amber">
      <div class="stat-icon">${iconQueue()}</div>
      <span class="stat-label">普通轮候老人</span>
      <span class="stat-value">${waiting.length}</span>
      <span class="stat-foot">另有让位链 ${chains.length} 条进行中</span>
    </div>
    <div class="card stat accent-red">
      <div class="stat-icon">${iconCheck()}</div>
      <span class="stat-label">近 30 天分配</span>
      <span class="stat-value">${recentAlloc}</span>
      <span class="stat-foot">含普通队列与让位链通道</span>
    </div>
  </div>

  <div class="grid grid-2 dash-main-grid section-gap">
    <section class="card">
      <div class="card-head-row">
        <h3>待处理空床 ${stalled.length ? `<span class="pill pill-amber">${stalled.length} 张久置</span>` : ''}</h3>
        <a class="btn btn-ghost btn-sm" href="#/beds">全部床位 →</a>
      </div>
      ${vacant.length ? `<div class="bed-grid">${bedRows}</div>` : '<div class="empty">当前没有空床</div>'}
    </section>
    <section class="card">
      <div class="card-head-row">
        <h3>最新动态</h3>
        <a class="btn btn-ghost btn-sm" href="#/audit">审计日志 →</a>
      </div>
      <ul class="timeline">${latest || '<li><span class="muted">暂无事件</span></li>'}</ul>
    </section>
  </div>

  <section class="card section-gap">
    <div class="card-head-row">
      <h3>这套工具如何回答家属的五个问题</h3>
      <button class="btn btn-secondary btn-sm" data-act="open-rules">查看完整规则口径</button>
    </div>
    <div class="grid grid-3">
      ${ruleMini('① 等级不够就跳过？', '扫描按登记位次逐人判定，护理等级够不上空床收费档的老人被跳过，但位次不变；后续空床仍按原位次参与。')}
      ${ruleMini('② 让位后又回来？', '主动让位后 180 天内重新申请，一律按新登记日重排，原登记位次作废。')}
      ${ruleMini('③ 让给兄弟姐妹？', '受让人必须已在轮候名单、且登记满 365 天，系统强制校验，不满足无法发起。')}
      ${ruleMini('④ 链上有人病故？', '默认回退到链上最近在世节点承接，锚定发起人登记位次不变；也可由院长改为链终止、名额回大队列。')}
      ${ruleMini('⑤ 久置床先放宽什么？', '等级轴与年限轴的放宽先后由院长在策略页设定；匹配报告同时给出两种顺序的结果对比。')}
      ${ruleMini('⑥ 凭什么公开可信？', '每次扫描逐行记录判定与原因，分配保留“跳过了谁、为什么”的审计链，日志不可手工篡改。')}
    </div>
  </section>`;
}
function ruleMini(title, body) {
  return `<div style="border:1px solid var(--line);border-radius:12px;padding:14px;background:var(--surface-2)">
    <div style="font-weight:800;margin-bottom:6px;font-size:14px">${title}</div>
    <div class="small muted">${body}</div></div>`;
}

/* ============================================================
 * 视图：轮候名单
 * ============================================================ */

function viewQueue() {
  return `
  <div class="page-head">
    <div>
      <h2>轮候名单</h2>
      <p class="sub">位次 = 当前登记日升序（主动让位后半年内重新申请会按新登记日重排）。扫描跳过时不改变本表位次。</p>
    </div>
    <div class="page-actions">
      <button class="btn btn-primary" data-act="open-register-elder">＋ 登记新老人</button>
    </div>
  </div>

  <div class="card">
    <div class="toolbar">
      <input class="input search" data-queue-search placeholder="搜索姓名 / 编号 / 家属电话…" value="${esc(ui.queueQuery)}" />
      <select class="input" data-queue-care>
        <option value="all" ${ui.queueCare === 'all' ? 'selected' : ''}>全部护理等级</option>
        <option value="1" ${ui.queueCare === '1' ? 'selected' : ''}>1级 · 自理</option>
        <option value="2" ${ui.queueCare === '2' ? 'selected' : ''}>2级 · 半失能</option>
        <option value="3" ${ui.queueCare === '3' ? 'selected' : ''}>3级 · 失能</option>
      </select>
      <select class="input" data-queue-status>
        <option value="waiting" ${ui.queueStatus === 'waiting' ? 'selected' : ''}>轮候中</option>
        <option value="yielded" ${ui.queueStatus === 'yielded' ? 'selected' : ''}>已让位退出</option>
        <option value="admitted" ${ui.queueStatus === 'admitted' ? 'selected' : ''}>已入住</option>
        <option value="deceased" ${ui.queueStatus === 'deceased' ? 'selected' : ''}>病故</option>
        <option value="discharged" ${ui.queueStatus === 'discharged' ? 'selected' : ''}>已出院</option>
        <option value="all" ${ui.queueStatus === 'all' ? 'selected' : ''}>全部状态</option>
      </select>
      <span class="faint small" id="queue-count"></span>
    </div>
    <div class="table-wrap">
      <table class="data">
        <thead><tr>
          <th>位次</th><th>老人</th><th>护理等级</th><th>登记日期 / 年限</th>
          <th>家属联系</th><th>状态 / 标记</th><th style="text-align:right">操作</th>
        </tr></thead>
        <tbody id="queue-tbody"></tbody>
      </table>
    </div>
  </div>`;
}

function paintQueueRows() {
  const tb = $('#queue-tbody');
  if (!tb) return;
  ui.queueCare = ($('[data-queue-care]')?.value) || ui.queueCare;
  ui.queueStatus = ($('[data-queue-status]')?.value) || ui.queueStatus;
  const q = ui.queueQuery.trim();
  const order = queueOrder();
  const posById = new Map(order.map((e, i) => [e.id, i + 1]));

  let list = S.elders.slice().sort((a, b) => new Date(a.registered_at) - new Date(b.registered_at) || a.id.localeCompare(b.id));
  if (ui.queueStatus !== 'all') list = list.filter((e) => e.status === ui.queueStatus);
  if (ui.queueCare !== 'all') list = list.filter((e) => String(e.care_level) === ui.queueCare);
  if (q) {
    list = list.filter((e) => [e.name, e.id, e.phone, e.family_name, e.family_relation].some((v) => (v || '').includes(q)));
  }
  $('#queue-count').textContent = `共 ${list.length} 人`;

  if (!list.length) {
    tb.innerHTML = `<tr><td colspan="7"><div class="empty"><div class="empty-icon">📋</div>没有符合筛选条件的老人</div></td></tr>`;
    return;
  }

  tb.innerHTML = list.map((e) => {
    const pos = posById.get(e.id);
    const tenure = daysSince(e.registered_at);
    const bed = e.admitted_bed_id ? bedMap().get(e.admitted_bed_id) : null;
    const chain = e.chain_id ? chainMap().get(e.chain_id) : null;
    let marks = statusPill(e.status);
    if (chain) marks += ` <span class="pill pill-blue">链持权人 ${esc(chain.id)}</span>`;
    if (e.reapply_count > 0) marks += ` <span class="pill pill-amber">让位后重排 ×${e.reapply_count}</span>`;
    if (e.last_yielded_at && e.status === 'yielded') {
      const d = daysSince(e.last_yielded_at);
      marks += ` <span class="pill pill-gray">让位 ${d} 天前${d <= 180 ? '（半年内）' : '（超半年）'}</span>`;
    }
    const actions = [];
    if (e.status === 'waiting') {
      if (e.chain_id) {
        actions.push(`<a class="btn btn-ghost btn-xs" href="#/chains">查看链</a>`);
      } else {
        actions.push(`<button class="btn btn-secondary btn-xs" data-act="open-yield" data-id="${e.id}">主动让位</button>`);
      }
      actions.push(`<button class="btn btn-outline btn-xs" data-act="decease-elder" data-id="${e.id}">病故登记</button>`);
    } else if (e.status === 'yielded') {
      actions.push(`<button class="btn btn-primary btn-xs" data-act="reapply" data-id="${e.id}">重新申请</button>`);
    } else if (e.status === 'admitted' && bed) {
      actions.push(`<span class="tiny muted nowrap">${esc(bed.code)}</span>`);
    }
    return `
    <tr class="row-${e.status}">
      <td class="rank-cell">${pos ? `#${pos}` : '—'}<span class="rank-sub">${pos ? '原位次' : '已离队'}</span></td>
      <td class="name-cell">${esc(e.name)}<span class="sub">${esc(e.id)} · ${esc(e.gender)} · ${e.age} 岁</span></td>
      <td>${carePill(e.care_level)}</td>
      <td class="nowrap">${fmtDate(e.registered_at)}<span class="sub small faint">登记 ${tenureText(tenure)}（${tenure} 天）</span></td>
      <td><div>${esc(e.family_name || '—')} <span class="faint small">${esc(e.family_relation || '')}</span></div><div class="small mono faint">${esc(e.phone || '')}</div></td>
      <td>${marks}</td>
      <td><div class="row-actions">${actions.join('')}</div></td>
    </tr>`;
  }).join('');
}

/* ============================================================
 * 视图：床位分配
 * ============================================================ */

function viewBeds() {
  const vacant = vacantBeds();
  const occupied = S.beds.filter((b) => b.status === 'occupied');
  const vCards = vacant.map((b) => {
    const d = daysSince(b.vacated_at);
    const stalled = isStalled(b);
    return `
    <div class="bed-card ${stalled ? 'stalled' : 'vacant'}">
      <div class="flex" style="justify-content:space-between">
        <div class="bed-code">${esc(b.code)}</div>
        ${stalled ? '<span class="pill pill-amber">久置</span>' : '<span class="pill pill-green">空床</span>'}
      </div>
      <div class="bed-meta">${carePill(b.tier)}<span class="pill pill-gray">${esc(b.room)}</span></div>
      <div class="bed-info">
        <span>收费档 ${b.tier} 级 · ${b.fee_monthly} 元/月</span>
        <span>已空出 <b style="color:${stalled ? 'var(--accent)' : 'var(--ink)'}">${d} 天</b>${stalled ? ` · 超阈值 ${S.policy.stall_threshold_days} 天` : ''}</span>
      </div>
      <div class="bed-foot">
        <button class="btn btn-primary btn-sm" data-act="open-match" data-id="${b.id}">匹配并分配</button>
      </div>
    </div>`;
  }).join('');

  const oCards = occupied.map((b) => {
    const occ = b.occupant_id ? elderMap().get(b.occupant_id) : null;
    return `
    <div class="bed-card occupied">
      <div class="flex" style="justify-content:space-between">
        <div class="bed-code">${esc(b.code)}</div>${statusPill('occupied')}
      </div>
      <div class="bed-meta">${carePill(b.tier)}<span class="pill pill-gray">${esc(b.room)}</span></div>
      <div class="bed-info">
        <span>住客：<b>${occ ? esc(occ.name) : '—'}</b> ${occ ? `· ${occ.age}岁 · ${CareLabelJS(occ.care_level)}` : ''}</span>
        <span>${b.fee_monthly} 元/月</span>
      </div>
      <div class="bed-foot">
        <button class="btn btn-warn btn-sm" data-act="vacate-bed" data-id="${b.id}">办理空出</button>
      </div>
    </div>`;
  }).join('');

  return `
  <div class="page-head">
    <div>
      <h2>床位分配</h2>
      <p class="sub">空床可运行严格扫描与院长放宽阶梯对比；确认分配时服务端会按同一档位复核，保证“看到的判定”就是“执行的分配”。</p>
    </div>
    <div class="page-actions">
      <button class="btn btn-primary" data-act="open-add-bed">＋ 新增床位</button>
    </div>
  </div>

  <h3 style="margin:6px 0 12px">空床（${vacant.length}）</h3>
  <div class="bed-grid mb-0">${vCards || '<div class="empty card">暂无空床</div>'}</div>

  <h3 class="section-gap" style="margin-bottom:12px">在住（${occupied.length}）</h3>
  <div class="bed-grid">${oCards || '<div class="empty card">暂无在住床位</div>'}</div>`;
}
function CareLabelJS(level) {
  return { 1: '1级自理', 2: '2级半失能', 3: '3级失能' }[level] || `${level}级`;
}

/* ============================================================
 * 视图：让位链
 * ============================================================ */

function viewChains() {
  const chains = S.chains.slice().sort((a, b) => {
    const rank = { active: 0, fulfilled: 1, dissolved: 2 };
    return rank[a.status] - rank[b.status] || new Date(b.created_at) - new Date(a.created_at);
  });
  const cards = chains.map((ch) => {
    const em = elderMap();
    const nodes = ch.members.map((m, i) => {
      const isHolder = ch.status === 'active' && m.elder_id === ch.holder_elder_id;
      const cls = ['chain-node', isHolder ? 'holder' : '', m.alive ? '' : 'dead'].join(' ');
      const care = em.get(m.elder_id);
      const tenure = care ? daysSince(care.registered_at) : 0;
      return `
      <div class="${cls}">
        <div class="node-role">${esc(m.role)}${isHolder ? ' · 当前持权' : ''}</div>
        <div class="node-name">${esc(m.name)}</div>
        <div class="node-meta">
          <span>${care ? carePill(care.care_level) : ''}</span>
          <span>登记 ${fmtDate(care?.registered_at)}（${tenureText(tenure)}）</span>
          ${m.alive ? '' : `<span class="pill pill-red">${fmtDate(m.died_at)} 病故</span>`}
        </div>
        ${ch.status === 'active' && m.alive ? `<div class="node-actions">
          <button class="btn btn-outline btn-xs" data-act="chain-death" data-chain="${ch.id}" data-elder="${m.elder_id}">标记病故</button>
        </div>` : ''}
      </div>
      ${i < ch.members.length - 1 ? `<div class="chain-arrow"><span class="arrow-line">→</span><span class="arrow-rel">${esc(ch.members[i + 1].relation_to_prev || '亲属')}</span></div>` : ''}`;
    }).join('');

    const deaths = (ch.death_records || []).slice().reverse().map((r) => `
      <div class="death-record ${r.result}">
        <b>病故位次计算 · ${fmtDateTime(r.at)} · ${ACTIVITY_LABEL.chain_death}</b><br/>
        ${esc(r.message)}
      </div>`).join('');

    return `
    <section class="card chain-card">
      <div class="card-head-row">
        <h3>让位链 ${esc(ch.id)} ${statusPill(ch.status)}</h3>
        <div class="flex">
          ${ch.status === 'active' ? `
            <button class="btn btn-secondary btn-sm" data-act="open-chain-link" data-id="${ch.id}">＋ 追加让位</button>
            <button class="btn btn-primary btn-sm" data-act="chain-allocate" data-id="${ch.id}">链权分配空床</button>
          ` : ''}
        </div>
      </div>
      <div class="chain-meta-bar">
        <span class="pill pill-teal">链权锚点：${esc(ch.anchor_name)} 登记日 ${fmtDate(ch.anchor_registered_at)}</span>
        <span class="pill pill-gray">发起时普通队列第 ${ch.anchor_position} 位（锚定位次永不随传递/病故重排）</span>
        <span class="pill pill-gray">创建于 ${fmtDateTime(ch.created_at)}</span>
      </div>
      <div class="chain-flow">${nodes}</div>
      ${ch.resolution_note ? `<div class="callout ${ch.status === 'fulfilled' ? 'callout-ok' : 'callout-danger'}"><strong>链处理结果</strong>${esc(ch.resolution_note)}</div>` : ''}
      ${deaths}
    </section>`;
  }).join('');

  return `
  <div class="page-head">
    <div>
      <h2>让位链与亲属承接</h2>
      <p class="sub">老人可把自己的轮候位次主张让给已在名单且登记满一年的兄弟姐妹；受让后可继续传递成链。链上病故的位次算法由院方策略决定，系统逐次计算并留痕。</p>
    </div>
    <div class="page-actions">
      <button class="btn btn-primary" data-act="open-chain-new">＋ 发起让位链</button>
      <button class="btn btn-outline" data-act="open-rules">病故规则说明</button>
    </div>
  </div>
  <div class="callout callout-info">
    <strong>病故时“后面几位的位次怎么算”——本工具采用的口径</strong>
    默认策略（<code>revert_nearest_living</code>）：当前链尾持权人病故，链权沿链回退给最近的在世节点承接，整条链的优先级仍锚定发起人登记日与快照位次，后面的人不整体后移、不重新排队；若回退路径上的人也相继病故，则逐次回退，直到无人可承接时链终止、名额回归普通轮候按登记日扫描。院长也可在策略页切换为“任一成员病故即链终止、名额回大队列”。
  </div>
  ${cards || '<div class="card empty"><div class="empty-icon">🔗</div>还没有让位链。可在“轮候名单”中对某位老人点“主动让位 → 让位给兄弟姐妹”，或直接点上方按钮发起。</div>'}`;
}

/* ============================================================
 * 视图：审计日志
 * ============================================================ */

function viewAudit() {
  const types = [...new Set(S.events.map((e) => e.type))];
  const opts = ['all', ...types].map((t) =>
    `<option value="${t}" ${ui.auditType === t ? 'selected' : ''}>${t === 'all' ? '全部事件' : (ACTIVITY_LABEL[t] || t)}</option>`).join('');
  return `
  <div class="page-head">
    <div>
      <h2>审计日志</h2>
      <p class="sub">登记、跳过、分配、让位、病故处理与策略变更全部留痕；分配事件中保存“选中者之前跳过了谁、为什么”。</p>
    </div>
    <div class="page-actions">
      <select class="input" style="width:auto" data-audit-type>${opts}</select>
    </div>
  </div>
  <div class="card">
    <ul class="timeline" id="audit-timeline"></ul>
  </div>`;
}
function paintAudit() {
  const ul = $('#audit-timeline');
  if (!ul) return;
  let evs = S.events.slice().reverse();
  if (ui.auditType !== 'all') evs = evs.filter((e) => e.type === ui.auditType);
  ul.innerHTML = evs.map((ev) => `
    <li class="t-${ev.type}">
      <div class="ev-head">
        ${eventTag(ev.type)}
        <span class="ev-title">${esc(ev.title)}</span>
        <span class="ev-time">#${ev.seq} · ${fmtDateTime(ev.at)}</span>
      </div>
      ${ev.detail ? `<div class="ev-detail">${esc(ev.detail)}</div>` : ''}
    </li>`).join('') || '<li><span class="muted">没有匹配的事件</span></li>';
}

/* ============================================================
 * 视图：院方策略
 * ============================================================ */

const RULES_HTML = `
<ol class="rule-list">
  <li><b>等级匹配与跳过保留位次：</b>空床按普通队列登记日顺序扫描；老人护理等级低于空床收费档（如 1/2 级老人对应 3 级护理档床）即判定“够不上”，该老人被跳过，但<b>不删除、不重排、不前移</b>，仍为原位次，后续空床继续按此位次参与。扫描逐行记录原因，可直接向家属出示。</li>
  <li><b>主动让位后的半年重排：</b>老人自愿让位退出轮候并记录让位日期；自让位之日起 <b>180 天内</b>重新申请的，以重新申请日为<b>新登记日</b>重新排队，原登记位次不再保留（超过半年再申请同样按新登记日登记）。</li>
  <li><b>让位给兄弟姐妹的硬前提：</b>受让人必须<b>已在轮候名单</b>且<b>登记满 365 天（一年）</b>，每一次链上传递都由后端强制校验；关系由经办人据实登记（兄妹/姐弟/姐妹/兄弟）。不满足条件时系统拒绝发起。</li>
  <li><b>让位链中途病故的位次算法：</b>链的优先级始终锚定发起人登记日与发起时快照位次。默认“回退承接”：持权人（链尾）病故 → 沿链向前找<b>最近的在世节点</b>承接，锚定位次不变，后面几位不整体后移；中间节点（已完成传递）病故不影响当前持权人；回退路径上的人相继病故则逐次回退；<b>整条链无在世成员时链终止，名额回归普通轮候队列</b>按登记日扫描。院长可切换为“任一成员病故即链终止”。每次处理都生成计算记录。</li>
  <li><b>久置空床的放宽取舍归院长：</b>空床空置超过阈值（默认 30 天）判定“久无人合适”。匹配引擎有两个放宽轴——<b>护理等级轴</b>（门槛逐档下调：3 级档→允许 2 级→允许 1 级）与<b>登记年限轴</b>（365 天→约 182 天→0 天）。院长在本页设定默认先后顺序：选“等级优先”则先救回队列最前面被等级卡住的多年老人；选“年限优先”则先放行登记较短但等级匹配的新失能老人。匹配弹窗同时给出两种顺序的完整阶梯与候选人，由院长最终拍板，确认动作再经服务端复核。</li>
  <li><b>可审计、可演示、可重置：</b>所有操作写入 <code>data/bedqueue.json</code> 并追加审计事件；策略变更本身也留痕。策略页可一键重置为内置演示数据（含僵局床位 B010 与四节点让位链 C001）。</li>
</ol>`;

function viewPolicy() {
  const p = S.policy;
  return `
  <div class="page-head">
    <div>
      <h2>院方策略（院长决策权）</h2>
      <p class="sub">“空床久无人合适时，先放宽等级还是先放宽登记年限”由院长在此设定；系统按设定生成放宽阶梯，同时保留两种顺序的对比供决策。</p>
    </div>
  </div>

  <div class="grid grid-2 policy-grid">
    <div class="card">
      <form data-form="save-policy">
        <h3 style="margin-top:0">匹配放宽顺序</h3>
        <label class="policy-option ${p.relax_order === 'care_first' ? 'selected' : ''}">
          <input type="radio" name="relax_order" value="care_first" ${p.relax_order === 'care_first' ? 'checked' : ''} />
          <span>
            <span class="opt-title">先放宽护理等级（等级优先）</span>
            <div class="opt-desc">先把护理门槛下调一档（如 3 级收费档允许 2 级老人），年限门槛不动。受益者通常是队列最前面、登记多年却被等级卡住的老人——直接回应“排在前面被跳过”的家属质疑。</div>
          </span>
        </label>
        <label class="policy-option ${p.relax_order === 'tenure_first' ? 'selected' : ''}">
          <input type="radio" name="relax_order" value="tenure_first" ${p.relax_order === 'tenure_first' ? 'checked' : ''} />
          <span>
            <span class="opt-title">先放宽登记年限（年限优先）</span>
            <div class="opt-desc">先下调登记年限门槛（365→约半年→0 天），护理标准不动。受益者通常是登记时间较短但护理等级确实匹配的新入住需求（如新近失能老人）。</div>
          </span>
        </label>

        <h3 class="section-gap">阈值参数</h3>
        <div class="form-grid">
          <div class="field">
            <label>空床“久置”阈值（天）</label>
            <input class="input" type="number" name="stall_threshold_days" min="1" max="3650" value="${p.stall_threshold_days}" required />
            <div class="hint">空置超过该天数的床位在总览与床位页标记“久置”。</div>
          </div>
          <div class="field">
            <label>严格匹配的登记年限门槛（天）</label>
            <input class="input" type="number" name="strict_min_tenure_days" min="0" max="3650" value="${p.strict_min_tenure_days}" required />
            <div class="hint">现行严格扫描的年限轴；放宽阶梯按 基数→一半→0 逐级下调。0 表示不设年限门槛（仅按题述等级规则）。</div>
          </div>
        </div>

        <h3>让位链病故处理规则</h3>
        <label class="policy-option ${p.chain_death_policy === 'revert_nearest_living' ? 'selected' : ''}">
          <input type="radio" name="chain_death_policy" value="revert_nearest_living" ${p.chain_death_policy === 'revert_nearest_living' ? 'checked' : ''} />
          <span>
            <span class="opt-title">回退最近在世节点承接（推荐默认）</span>
            <div class="opt-desc">持权人病故则链权沿链回退给最近的在世兄弟姐妹，锚定发起人登记位次不变；无人承接时链终止、名额回大队列。</div>
          </span>
        </label>
        <label class="policy-option ${p.chain_death_policy === 'dissolve_to_queue' ? 'selected' : ''}">
          <input type="radio" name="chain_death_policy" value="dissolve_to_queue" ${p.chain_death_policy === 'dissolve_to_queue' ? 'checked' : ''} />
          <span>
            <span class="opt-title">任一成员病故即终止链</span>
            <div class="opt-desc">链上任何人病故，整条链立即失效，名额回归普通轮候按登记日分配；链上后续受让位次一并失效，各自独立队列位次不受影响。</div>
          </span>
        </label>

        <div class="flex mt-16">
          <button class="btn btn-primary" type="submit">保存院方策略</button>
          <button class="btn btn-outline" type="button" data-act="reset-data">重置演示数据</button>
        </div>
      </form>
    </div>

    <div>
      <div class="card">
        <h3>规则与口径（验收说明）</h3>
        ${RULES_HTML}
      </div>
    </div>
  </div>`;
}

function viewRulesModal() {
  openModal({
    title: '规则口径与算法说明',
    sub: '本工具对题目中六条业务规则的实现口径',
    body: RULES_HTML,
    foot: `<button class="btn btn-primary" data-act="close-modal">我知道了</button>`,
    narrow: false,
  });
}

/* ============================================================
 * 弹窗：登记 / 新增床位 / 让位 / 腾床 / 链操作
 * ============================================================ */

function openRegisterElderModal() {
  openModal({
    title: '登记新老人',
    sub: '登记日默认为今天；如为补登记可选择实际登记日期（影响排队位次与年限）。',
    narrow: true,
    body: `
      <form data-form="register-elder">
        <div class="form-grid">
          <div class="field"><label>姓名 *</label><input class="input" name="name" required placeholder="老人姓名" /></div>
          <div class="field"><label>性别</label>
            <select class="input" name="gender"><option>女</option><option>男</option></select></div>
          <div class="field"><label>年龄</label><input class="input" type="number" name="age" min="0" max="130" required value="80" /></div>
          <div class="field"><label>护理等级 *</label>
            <select class="input" name="care_level">
              <option value="1">1级 · 自理</option>
              <option value="2" selected>2级 · 半失能</option>
              <option value="3">3级 · 失能</option>
            </select></div>
          <div class="field"><label>联系电话</label><input class="input" name="phone" placeholder="家属或老人电话" /></div>
          <div class="field"><label>登记日期</label><input class="input" type="date" name="registered_at" />
            <div class="hint">留空=今天。补登记历史日期会按该日期进入队列排序。</div></div>
          <div class="field"><label>家属联系人</label><input class="input" name="family_name" placeholder="如 周明" /></div>
          <div class="field"><label>与老人关系</label><input class="input" name="family_relation" placeholder="如 儿子 / 女儿" /></div>
        </div>
        <div class="field"><label>备注</label><textarea class="input" name="note" rows="2" placeholder="健康情况、特殊需求等（可选）"></textarea></div>
        <div class="modal-foot" style="padding:0;border:none;background:transparent;margin-top:6px">
          <button type="button" class="btn btn-outline" data-act="close-modal">取消</button>
          <button type="submit" class="btn btn-primary">登记并入队</button>
        </div>
      </form>`,
  });
}

function openAddBedModal() {
  openModal({
    title: '新增床位',
    narrow: true,
    body: `
      <form data-form="add-bed">
        <div class="form-grid">
          <div class="field"><label>床位号 *</label><input class="input" name="code" required placeholder="如 4号楼-401-1" /></div>
          <div class="field"><label>房间/房型</label><input class="input" name="room" placeholder="如 4号楼401（双人间）" /></div>
          <div class="field"><label>收费档（护理档）*</label>
            <select class="input" name="tier">
              <option value="1">1级收费档（自理）</option>
              <option value="2">2级收费档（半失能）</option>
              <option value="3" selected>3级收费档（失能护理）</option>
            </select></div>
          <div class="field"><label>月收费（元）</label><input class="input" type="number" name="fee_monthly" min="0" value="3000" required /></div>
        </div>
        <div class="modal-foot" style="padding:0;border:none;background:transparent;margin-top:6px">
          <button type="button" class="btn btn-outline" data-act="close-modal">取消</button>
          <button type="submit" class="btn btn-primary">创建空床</button>
        </div>
      </form>`,
  });
}

function openYieldModal(elderId) {
  const e = elderMap().get(elderId);
  if (!e) return;
  const recips = eligibleRecipients(elderId);
  const recipOpts = recips.map((r) =>
    `<option value="${r.id}">${esc(r.id)} ${esc(r.name)}（${CareLabelJS(r.care_level)}，登记 ${tenureText(daysSince(r.registered_at))}）</option>`).join('');
  openModal({
    title: `主动让位：${esc(e.name)}（${e.id}）`,
    sub: `当前普通队列第 ${queueOrder().findIndex((x) => x.id === elderId) + 1} 位 · ${CareLabelJS(e.care_level)}`,
    narrow: true,
    body: `
      <form data-form="yield" data-id="${e.id}">
        <div class="callout callout-warn" style="margin-top:0">
          <strong>规则提示</strong>
          仅主动让位：老人退出轮候，<b>180 天内重新申请按新登记日重排</b>。<br/>
          让位给兄弟姐妹：受让人必须已在轮候名单且登记满一年，并生成一条可追溯的让位链。
        </div>
        <label class="policy-option selected" style="margin-bottom:10px">
          <input type="radio" name="mode" value="only" checked />
          <span><span class="opt-title">仅主动让位（退出轮候）</span>
          <div class="opt-desc">不指定受让人；该老人进入“已让位退出”列表，可随时重新申请。</div></span>
        </label>
        <label class="policy-option" style="margin-bottom:10px">
          <input type="radio" name="mode" value="sibling" />
          <span><span class="opt-title">让位给兄弟姐妹（建立让位链）</span>
          <div class="opt-desc">链权锚定 ${esc(e.name)} 的登记位次；受让人须登记满 365 天。</div></span>
        </label>
        <div id="sibling-fields" style="display:none">
          <div class="field"><label>受让兄弟姐妹 *</label>
            <select class="input" name="recipient_id">
              <option value="">请选择已在名单且登记满一年的老人…</option>${recipOpts}
            </select>
            <div class="hint">若下拉为空，说明暂无符合“在名单且登记满一年”的兄弟姐妹。</div>
          </div>
          <div class="field"><label>亲属关系 *</label>
            <select class="input" name="relation">
              <option value="兄妹">兄妹</option><option value="姐弟">姐弟</option>
              <option value="姐妹">姐妹</option><option value="兄弟">兄弟</option>
              <option value="哥哥">哥哥</option><option value="弟弟">弟弟</option>
              <option value="姐姐">姐姐</option><option value="妹妹">妹妹</option>
            </select></div>
        </div>
        <div class="field"><label>让位说明（可选）</label><textarea class="input" name="note" rows="2" placeholder="如：老人随子女异地居住，自愿让出"></textarea></div>
        <div class="modal-foot" style="padding:0;border:none;background:transparent;margin-top:6px">
          <button type="button" class="btn btn-outline" data-act="close-modal">取消</button>
          <button type="submit" class="btn btn-warn">确认让位</button>
        </div>
      </form>`,
  });
  // 模式切换显隐
  const form = $('form[data-form="yield"]');
  form.addEventListener('change', (ev) => {
    if (ev.target.name === 'mode') {
      $('#sibling-fields').style.display = ev.target.value === 'sibling' ? '' : 'none';
      form.querySelectorAll('.policy-option').forEach((lab) => lab.classList.remove('selected'));
      ev.target.closest('.policy-option').classList.add('selected');
    }
  });
}

function openVacateModal(bedId) {
  const b = bedMap().get(bedId);
  if (!b) return;
  const occ = b.occupant_id ? elderMap().get(b.occupant_id) : null;
  openModal({
    title: `办理床位空出：${esc(b.code)}`,
    sub: occ ? `当前住客：${esc(occ.name)}（${occ.id}）` : '',
    narrow: true,
    body: `
      <form data-form="vacate" data-id="${b.id}">
        <div class="field"><label>空出原因 *</label>
          <select class="input" name="reason">
            <option value="discharge">出院 / 离院</option>
            <option value="deceased">原住客病故（联动病故登记与让位链处理）</option>
            <option value="other">其他腾退</option>
          </select></div>
        <div class="callout callout-info">空出后床位状态变为“空床”并记录空出时间，可立即在床位页运行匹配；若选“病故”，系统会同时登记住客病故并处理其所在让位链。</div>
        <div class="modal-foot" style="padding:0;border:none;background:transparent;margin-top:6px">
          <button type="button" class="btn btn-outline" data-act="close-modal">取消</button>
          <button type="submit" class="btn btn-warn">确认空出</button>
        </div>
      </form>`,
  });
}

function openChainNewModal() {
  const members = new Set();
  activeChains().forEach((c) => chainMemberIds(c).forEach((id) => members.add(id)));
  const grantors = queueOrder().filter((e) => !members.has(e.id));
  const gOpts = grantors.map((e) => `<option value="${e.id}">${e.id} ${esc(e.name)}（第 ${queueOrder().findIndex((x) => x.id === e.id) + 1} 位，${CareLabelJS(e.care_level)}）</option>`).join('');
  const recips = eligibleRecipients('').map((r) =>
    `<option value="${r.id}">${r.id} ${esc(r.name)}（${CareLabelJS(r.care_level)}，登记 ${tenureText(daysSince(r.registered_at))}）</option>`).join('');
  openModal({
    title: '发起让位链',
    sub: '发起人须在普通轮候中；首位受让人须已在轮候名单且登记满一年。',
    narrow: true,
    body: `
      <form data-form="chain-new">
        <div class="field"><label>让出老人（发起人）*</label>
          <select class="input" name="grantor_id" required><option value="">请选择…</option>${gOpts}</select></div>
        <div class="field"><label>受让兄弟姐妹 *</label>
          <select class="input" name="recipient_id" required><option value="">请选择…</option>${recips}</select>
          <div class="hint">仅列出登记满 365 天且不在进行中让位链上的轮候老人。</div></div>
        <div class="field"><label>亲属关系 *</label>
          <select class="input" name="relation">
            <option value="兄妹">兄妹</option><option value="姐弟">姐弟</option>
            <option value="姐妹">姐妹</option><option value="兄弟">兄弟</option>
            <option value="哥哥">哥哥</option><option value="弟弟">弟弟</option>
            <option value="姐姐">姐姐</option><option value="妹妹">妹妹</option>
          </select></div>
        <div class="modal-foot" style="padding:0;border:none;background:transparent;margin-top:6px">
          <button type="button" class="btn btn-outline" data-act="close-modal">取消</button>
          <button type="submit" class="btn btn-primary">建立让位链</button>
        </div>
      </form>`,
  });
}

function openChainLinkModal(chainId) {
  const ch = chainMap().get(chainId);
  if (!ch) return;
  const used = chainMemberIds(ch);
  const recips = eligibleRecipients(ch.holder_elder_id).filter((e) => !used.has(e.id));
  const opts = recips.map((r) =>
    `<option value="${r.id}">${r.id} ${esc(r.name)}（${CareLabelJS(r.care_level)}，登记 ${tenureText(daysSince(r.registered_at))}）</option>`).join('');
  const holder = elderMap().get(ch.holder_elder_id);
  openModal({
    title: `追加让位 · 链 ${ch.id}`,
    sub: `当前持权人：${holder ? holder.name : ch.holder_elder_id}；链锚点：${ch.anchor_name} 第 ${ch.anchor_position} 位`,
    narrow: true,
    body: `
      <form data-form="chain-link" data-id="${ch.id}">
        <div class="field"><label>下一受让人（兄弟姐妹）*</label>
          <select class="input" name="recipient_id" required><option value="">请选择…</option>${opts}</select>
          <div class="hint">须已在轮候名单且登记满一年，且不在本链/其他进行中链上。</div></div>
        <div class="field"><label>与当前持权人的亲属关系 *</label>
          <select class="input" name="relation">
            <option value="兄妹">兄妹</option><option value="姐弟">姐弟</option>
            <option value="姐妹">姐妹</option><option value="兄弟">兄弟</option>
            <option value="哥哥">哥哥</option><option value="弟弟">弟弟</option>
            <option value="姐姐">姐姐</option><option value="妹妹">妹妹</option>
          </select></div>
        <div class="modal-foot" style="padding:0;border:none;background:transparent;margin-top:6px">
          <button type="button" class="btn btn-outline" data-act="close-modal">取消</button>
          <button type="submit" class="btn btn-secondary">追加传递</button>
        </div>
      </form>`,
  });
}

function openChainAllocateModal(chainId) {
  const ch = chainMap().get(chainId);
  const holder = elderMap().get(ch.holder_elder_id);
  const beds = vacantBeds();
  const opts = beds.map((b) => {
    const ok = holder && holder.care_level >= b.tier;
    return `<option value="${b.id}" ${ok ? '' : 'data-mismatch="1"'}>
      ${esc(b.code)} · ${b.tier}级收费档 · ${b.fee_monthly}元/月 ${ok ? '（等级匹配）' : `（持权人${CareLabelJS(holder?.care_level || 0)}不够档）`}
    </option>`;
  }).join('');
  openModal({
    title: `链权分配空床 · ${ch.id}`,
    sub: `持权人 ${holder ? holder.name : ''}（${holder ? CareLabelJS(holder.care_level) : ''}）；链权锚定 ${ch.anchor_name} 第 ${ch.anchor_position} 位`,
    narrow: true,
    body: `
      <form data-form="chain-allocate" data-id="${ch.id}">
        <div class="callout callout-warn">链通道仍执行护理等级校验：持权人等级够不上床位收费档时后端会拒绝，需改选匹配床位或走普通匹配的放宽流程。</div>
        <div class="field"><label>选择空床 *</label>
          <select class="input" name="bed_id" required>${opts || '<option value="">当前无空床</option>'}</select></div>
        <div class="modal-foot" style="padding:0;border:none;background:transparent;margin-top:6px">
          <button type="button" class="btn btn-outline" data-act="close-modal">取消</button>
          <button type="submit" class="btn btn-primary">确认链分配</button>
        </div>
      </form>`,
  });
}

/* ============================================================
 * 匹配报告弹窗（核心审计体验）
 * ============================================================ */

async function openMatchModal(bedId) {
  ui.matchBedId = bedId;
  ui.matchOrder = S.policy.relax_order || 'care_first';
  openModal({
    title: '床位匹配与跳过审计',
    sub: '正在运行扫描…',
    body: `<div style="text-align:center;padding:40px"><span class="spinner dark"></span><div class="muted small mt-12">正在按队列位次逐人判定…</div></div>`,
  });
  try {
    const report = await api.post(`/api/beds/${bedId}/match`);
    ui.matchReport = report;
    paintMatchModal();
  } catch (err) {
    $('#modal-body').innerHTML = `<div class="callout callout-danger">${esc(err.message)}</div>`;
  }
}

function decisionBadge(d) {
  const map = {
    selected: ['decision-selected', '✓ 选中'],
    skip_care: ['decision-skip_care', '等级跳过·位次保留'],
    skip_tenure: ['decision-skip_tenure', '年限不足·位次保留'],
    skip_both: ['decision-skip_both', '双重不符·跳过'],
    chain_hold: ['decision-chain_hold', '让位链通道'],
    behind: ['decision-behind', '排在选中者后'],
  };
  const [cls, text] = map[d] || ['decision-behind', d];
  return `<span class="decision ${cls}">${text}</span>`;
}

function scanTable(scan) {
  const rows = scan.rows.map((r) => `
    <tr class="${r.decision === 'selected' ? 'row-selected' : ''}">
      <td class="rank-cell" style="font-size:15px">#${r.position}</td>
      <td><b>${esc(r.name)}</b><span class="sub small faint">${esc(r.elder_id)}</span></td>
      <td>${carePill(r.care_level)}</td>
      <td class="nowrap small">${r.tenure_days} 天</td>
      <td>${decisionBadge(r.decision)}</td>
      <td class="small muted" style="min-width:260px">${esc(r.reason)}</td>
    </tr>`).join('');
  return `
    <div class="table-wrap" style="max-height:340px">
      <table class="data scan-table">
        <thead><tr><th>位次</th><th>老人</th><th>护理</th><th>登记</th><th>判定</th><th>判定依据（可向家属出示）</th></tr></thead>
        <tbody>${rows}</tbody>
      </table>
    </div>`;
}

function ladderPanel(order) {
  const report = ui.matchReport;
  const stages = report.ladders[order] || [];
  let recommendedDone = false;
  const cards = stages.map((stg, idx) => {
    const isRec = stg.has_candidate && !recommendedDone;
    if (isRec) recommendedDone = true;
    let candidate = '';
    if (stg.has_candidate) {
      const s = stg.scan;
      candidate = `
        <div class="stage-candidate-row">
          <span class="who">${esc(s.selected_name)}</span>
          ${carePill(s.rows.find((r) => r.elder_id === s.selected_id)?.care_level || 0)}
          <span class="small muted">队列第 ${s.rows.find((r) => r.elder_id === s.selected_id)?.position} 位</span>
          ${isRec ? '<span class="pill pill-green">本顺序首个可行档 · 建议</span>' : ''}
          <button class="btn btn-primary btn-sm" data-act="allocate-stage"
            data-bed="${report.bed.id}" data-elder="${s.selected_id}"
            data-care="${stg.care_relax}" data-tenure="${stg.min_tenure_days}"
            data-label="${esc(stg.label)}">确认分配此人</button>
        </div>`;
    } else {
      candidate = `<div class="stage-result faint">本档仍无同时满足两道门槛的人选。</div>`;
    }
    return `
    <div class="stage-card ${stg.has_candidate ? 'candidate' : ''}">
      <div class="stage-head">
        <span class="stage-label">${idx === 0 ? '① 严格档' : `第 ${idx + 1} 档`} · ${esc(stg.label)}</span>
        ${stg.axis !== 'base' ? `<span class="pill ${stg.axis === 'care' ? 'pill-amber' : 'pill-blue'}">${stg.axis === 'care' ? '放宽等级' : '放宽年限'}</span>` : ''}
      </div>
      ${candidate}
    </div>`;
  }).join('');
  return `<div>${cards}</div>`;
}

function paintMatchModal() {
  const r = ui.matchReport;
  if (!r) return;
  const b = r.bed;
  const stalledCallout = r.stalled
    ? `<div class="callout callout-warn"><strong>该床已空置 ${r.vacant_days} 天，超过院长设定的 ${S.policy.stall_threshold_days} 天久置阈值</strong>
       严格条件下无人合适。下方给出院长两种取舍顺序的逐级放宽结果——先放宽等级通常命中队首被等级卡住的老人；先放宽年限通常命中登记较短但等级匹配的老人。</div>`
    : `<div class="callout callout-info">该床空置 ${r.vacant_days} 天。先看严格扫描；如严格档已有选中者，可直接在严格表中分配（严格表上方结论以扫描结果为准）。</div>`;

  $('#modal-root .modal-head h3').textContent = `匹配分配 · ${b.code}`;
  $('#modal-root .modal-head .sub').textContent =
    `${b.room} · ${b.tier}级收费档（${b.fee_monthly} 元/月）· 空出 ${r.vacant_days} 天`;
  $('#modal-body').innerHTML = `
    ${stalledCallout}
    <div class="match-section">
      <h4>严格扫描（现行院方政策：护理≥${b.tier}级档 · 登记满 ${r.strict.min_tenure_days} 天）
        ${r.strict.selected_id ? `<span class="pill pill-green">首位合适：${esc(r.strict.selected_name)}</span>` : '<span class="pill pill-amber">无合适人选</span>'}
      </h4>
      ${scanTable(r.strict)}
      ${r.strict.selected_id ? `<div class="mt-12 flex" style="justify-content:flex-end">
        <button class="btn btn-primary" data-act="allocate-stage" data-bed="${b.id}" data-elder="${r.strict.selected_id}"
          data-care="0" data-tenure="${r.strict.min_tenure_days}" data-label="严格匹配">按严格结果分配 ${esc(r.strict.selected_name)}</button>
      </div>` : ''}
    </div>
    <div class="match-section">
      <h4>院长放宽策略对比（两种取舍顺序）</h4>
      <div class="ladder-tabs">
        <button class="ladder-tab ${ui.matchOrder === 'care_first' ? 'active' : ''}" data-act="match-tab" data-order="care_first">
          先放宽等级${r.preferred_order === 'care_first' ? ' · 院方默认' : ''}
        </button>
        <button class="ladder-tab ${ui.matchOrder === 'tenure_first' ? 'active' : ''}" data-act="match-tab" data-order="tenure_first">
          先放宽登记年限${r.preferred_order === 'tenure_first' ? ' · 院方默认' : ''}
        </button>
      </div>
      ${ladderPanel(ui.matchOrder)}
    </div>
    <div class="callout callout-info small">
      分配动作会把所选档位参数回传服务端重新扫描复核：只有该档位下的首位合适人选才能分配成功；事件审计将保存被跳过者的位次与原因。放宽档位的分配会标注“政策放宽”。
    </div>`;
  const foot = $('#modal-foot');
  if (!foot) {
    const modal = $('.modal');
    const f = document.createElement('div');
    f.className = 'modal-foot';
    f.id = 'modal-foot';
    f.innerHTML = `<button class="btn btn-outline" data-act="goto-policy">调整院方默认顺序</button><button class="btn btn-outline" data-act="close-modal">关闭</button>`;
    modal.appendChild(f);
  } else {
    foot.innerHTML = `<button class="btn btn-outline" data-act="goto-policy">调整院方默认顺序</button><button class="btn btn-outline" data-act="close-modal">关闭</button>`;
  }
}

/* ============================================================
 * 全局事件委托
 * ============================================================ */

document.addEventListener('click', async (ev) => {
  const btn = ev.target.closest('[data-act]');
  if (!btn) return;
  const act = btn.dataset.act;
  try {
    switch (act) {
      case 'close-modal':
        closeModal();
        if (window.__confirmResolve) { window.__confirmResolve(false); window.__confirmResolve = null; }
        break;
      case 'modal-backdrop':
        if (ev.target === btn) {
          closeModal();
          if (window.__confirmResolve) { window.__confirmResolve(false); window.__confirmResolve = null; }
        }
        break;
      case 'confirm-yes': {
        const resolve = window.__confirmResolve;
        window.__confirmResolve = null;
        closeModal();
        if (resolve) resolve(true);
        break;
      }
      case 'confirm-cancel':
        closeModal();
        if (window.__confirmResolve) { window.__confirmResolve(false); window.__confirmResolve = null; }
        break;
      case 'open-rules':
        viewRulesModal();
        break;
      case 'goto-policy':
        closeModal();
        location.hash = '#/policy';
        break;
      case 'open-register-elder':
        openRegisterElderModal();
        break;
      case 'open-add-bed':
        openAddBedModal();
        break;
      case 'open-yield':
        openYieldModal(btn.dataset.id);
        break;
      case 'reapply': {
        const e = elderMap().get(btn.dataset.id);
        const ok = await confirmDialog({
          title: '确认重新申请',
          body: `老人 <b>${esc(e.name)}</b> 重新进入轮候。按规则，主动让位后半年内重新申请将<b>以今天为新登记日重排位次</b>。确认办理？`,
          confirmText: '确认重新申请',
        });
        if (!ok) break;
        await runAction(`/api/elders/${e.id}/reapply`);
        toast(`${e.name} 已按新登记日重新排队`);
        render();
        break;
      }
      case 'decease-elder': {
        const e = elderMap().get(btn.dataset.id);
        const ok = await confirmDialog({
          title: '病故登记',
          body: `确认登记 <b>${esc(e.name)}（${e.id}）</b> 病故？<br/>若该老人是某条让位链成员，系统将立即按院方病故策略计算链上位次并留痕；该老人不再参与任何匹配。`,
          confirmText: '确认病故登记', danger: true,
        });
        if (!ok) break;
        const data = await runAction(`/api/elders/${e.id}/decease`, {});
        const recs = data.result || [];
        toast(recs.length ? `已登记病故，并处理 ${recs.length} 条让位链位次` : '已登记病故');
        render();
        break;
      }
      case 'vacate-bed':
        openVacateModal(btn.dataset.id);
        break;
      case 'open-match':
        await openMatchModal(btn.dataset.id);
        break;
      case 'match-tab':
        ui.matchOrder = btn.dataset.order;
        paintMatchModal();
        break;
      case 'allocate-stage': {
        const { bed, elder, care, tenure, label } = btn.dataset;
        const e = elderMap().get(elder);
        const b = bedMap().get(bed);
        const ok = await confirmDialog({
          title: '确认分配床位',
          body: `将 <b>${esc(e?.name || elder)}</b> 分配到 <b>${esc(b?.code || bed)}</b>？<br/>匹配档位：${esc(label)}。<br/>系统将按该档位重新扫描复核首位人选，并把跳过记录写入审计。`,
          confirmText: '确认分配',
        });
        if (!ok) break;
        await runAction(`/api/beds/${bed}/allocate`, {
          elder_id: elder, care_relax: Number(care), min_tenure_days: Number(tenure),
        });
        closeModal();
        toast(`已分配：${e?.name} 入住 ${b?.code}，审计已记录`);
        render();
        break;
      }
      case 'open-chain-new':
        openChainNewModal();
        break;
      case 'open-chain-link':
        openChainLinkModal(btn.dataset.id);
        break;
      case 'chain-allocate':
        openChainAllocateModal(btn.dataset.id);
        break;
      case 'chain-death': {
        const { chain, elder } = btn.dataset;
        const e = elderMap().get(elder);
        const ch = chainMap().get(chain);
        const ok = await confirmDialog({
          title: '链上成员病故处理',
          body: `确认登记 <b>${esc(e?.name)}</b>（链 ${esc(chain)} · ${esc(ch?.members.find((m) => m.elder_id === elder)?.role || '')}）病故？<br/>
                 系统将按当前院方策略（${S.policy.chain_death_policy === 'revert_nearest_living' ? '回退最近在世节点承接，锚定位次不变' : '链立即终止、名额回普通队列'}）自动计算后面几位的位次并生成审计记录。`,
          confirmText: '确认病故并计算位次', danger: true,
        });
        if (!ok) break;
        const data = await runAction(`/api/chains/${chain}/death`, { elder_id: elder });
        const recs = data.result || [];
        const last = recs[recs.length - 1];
        toast(last ? `位次处理完成：${last.result === 'reverted' ? '已回退承接' : last.result === 'dissolved' ? '链已终止，名额回队' : '持权人不变'}` : '已处理');
        render();
        break;
      }
      case 'reset-data': {
        const ok = await confirmDialog({
          title: '重置演示数据',
          body: '将清空当前全部操作记录并恢复内置演示数据（12 张床位、16 位老人、僵局床 B010 与让位链 C001、默认策略）。确定？',
          confirmText: '重置', danger: true,
        });
        if (!ok) break;
        const data = await api.post('/api/admin/reset');
        S = data.state;
        closeModal();
        render();
        toast('演示数据已重置');
        break;
      }
      default:
        break;
    }
  } catch (err) {
    toast(err.message || '操作失败', 'error');
  }
});

// 表单提交委托
document.addEventListener('submit', async (ev) => {
  const form = ev.target.closest('form[data-form]');
  if (!form) return;
  ev.preventDefault();
  const kind = form.dataset.form;
  const fd = new FormData(form);
  const val = (k) => (fd.get(k) || '').toString().trim();
  try {
    switch (kind) {
      case 'register-elder': {
        const body = {
          name: val('name'), gender: val('gender'), age: Number(val('age')),
          care_level: Number(val('care_level')), phone: val('phone'),
          family_name: val('family_name'), family_relation: val('family_relation'),
          registered_at: val('registered_at'), note: val('note'),
        };
        await runAction('/api/elders', body);
        closeModal();
        toast(`已登记 ${body.name} 并入队`);
        if (currentRoute() !== 'queue') location.hash = '#/queue'; else render();
        break;
      }
      case 'add-bed': {
        const body = { code: val('code'), room: val('room'), tier: Number(val('tier')), fee_monthly: Number(val('fee_monthly')) };
        await runAction('/api/beds', body);
        closeModal();
        toast(`床位 ${body.code} 已创建为空床`);
        render();
        break;
      }
      case 'yield': {
        const id = form.dataset.id;
        const mode = val('mode');
        if (mode === 'only') {
          await runAction(`/api/elders/${id}/yield`, { note: val('note') });
          closeModal();
          toast('已确认主动让位，老人退出轮候');
        } else {
          const recipientId = val('recipient_id');
          const relation = val('relation');
          if (!recipientId) throw new Error('请选择受让兄弟姐妹');
          await runAction('/api/chains', { grantor_id: id, recipient_id: recipientId, relation });
          closeModal();
          toast('让位链已建立，受让人获得链权');
          location.hash = '#/chains';
        }
        render();
        break;
      }
      case 'vacate': {
        const id = form.dataset.id;
        await runAction(`/api/beds/${id}/vacate`, { reason: val('reason') });
        closeModal();
        toast('床位已空出，可启动匹配');
        render();
        break;
      }
      case 'chain-new': {
        await runAction('/api/chains', {
          grantor_id: val('grantor_id'), recipient_id: val('recipient_id'), relation: val('relation'),
        });
        closeModal();
        toast('让位链已建立');
        render();
        break;
      }
      case 'chain-link': {
        const id = form.dataset.id;
        await runAction(`/api/chains/${id}/links`, { recipient_id: val('recipient_id'), relation: val('relation') });
        closeModal();
        toast('已追加让位，链权传递给新受让人');
        render();
        break;
      }
      case 'chain-allocate': {
        const id = form.dataset.id;
        const bedId = val('bed_id');
        if (!bedId) throw new Error('当前没有可分配的空床');
        await runAction(`/api/chains/${id}/allocate`, { bed_id: bedId });
        closeModal();
        toast('让位链分配完成');
        render();
        break;
      }
      case 'save-policy': {
        const body = {
          relax_order: val('relax_order'),
          stall_threshold_days: Number(val('stall_threshold_days')),
          strict_min_tenure_days: Number(val('strict_min_tenure_days')),
          chain_death_policy: val('chain_death_policy'),
        };
        const data = await api.put('/api/policy', body);
        S = data.state;
        // 单选卡片选中态刷新
        render();
        toast('院方策略已保存并记入审计');
        break;
      }
      default:
        break;
    }
  } catch (err) {
    toast(err.message || '提交失败', 'error');
  }
});

// 队列筛选
document.addEventListener('input', (ev) => {
  if (ev.target.matches('[data-queue-search]')) {
    ui.queueQuery = ev.target.value;
    paintQueueRows();
  }
});
document.addEventListener('change', (ev) => {
  if (ev.target.matches('[data-queue-care]')) { ui.queueCare = ev.target.value; paintQueueRows(); }
  if (ev.target.matches('[data-queue-status]')) { ui.queueStatus = ev.target.value; paintQueueRows(); }
  if (ev.target.matches('[data-audit-type]')) { ui.auditType = ev.target.value; paintAudit(); }
});

// 单选卡片视觉联动（策略页 / 让位弹窗内的 radio）
document.addEventListener('change', (ev) => {
  if (ev.target.matches('input[type="radio"]')) {
    const opt = ev.target.closest('.policy-option');
    const group = ev.target.name;
    if (opt && group) {
      document.querySelectorAll(`input[name="${group}"]`).forEach((r) => {
        r.closest('.policy-option')?.classList.toggle('selected', r.checked);
      });
    }
  }
});

// 时钟
function tickClock() {
  const el = $('#clock');
  if (!el) return;
  const d = new Date();
  const p = (n) => String(n).padStart(2, '0');
  el.textContent = `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}
setInterval(tickClock, 1000);
tickClock();

/* ---------------- 启动 ---------------- */

async function init() {
  try {
    S = await api.get('/api/state');
    renderSafe();
  } catch (err) {
    $('#view').innerHTML = `<div class="card"><h3>无法连接后端服务</h3><p class="muted">${esc(err.message)}</p>
      <p class="small">请在项目目录运行 <code>go run .</code> 后刷新页面（默认 http://127.0.0.1:8080）。</p></div>`;
  }
}
init();
