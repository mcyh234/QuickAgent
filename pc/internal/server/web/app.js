(() => {
  'use strict';

  const PROVIDER_PRESETS = {
    openai: { name: 'OpenAI', base_url: 'https://api.openai.com/v1', model: 'gpt-4o', models: ['gpt-4o', 'gpt-4o-mini'] },
    gemini: { name: 'Gemini (OpenAI 兼容)', base_url: 'https://generativelanguage.googleapis.com/v1beta/openai', model: 'gemini-2.5-flash', models: ['gemini-2.5-flash', 'gemini-2.5-pro'] },
    deepseek: { name: 'DeepSeek', base_url: 'https://api.deepseek.com/v1', model: 'deepseek-chat', models: ['deepseek-chat', 'deepseek-reasoner'] },
    qwen: { name: '通义千问 (DashScope)', base_url: 'https://dashscope.aliyuncs.com/compatible-mode/v1', model: 'qwen-vl-max', models: ['qwen-vl-max', 'qwen-vl-plus'] },
    openrouter: { name: 'OpenRouter', base_url: 'https://openrouter.ai/api/v1', model: 'google/gemini-2.5-flash', models: ['google/gemini-2.5-flash', 'openai/gpt-4o'] },
  };

  const STREAM_PRESETS = {
    ultra: { fps: 15, quality: 90, scale: 1.0 },
    balanced: { fps: 15, quality: 82, scale: 0.85 },
    smooth: { fps: 24, quality: 72, scale: 0.70 },
  };

  const state = {
    activeView: 'hosting',
    version: '',
    httpPort: 18920,
    udpPort: 18921,
    lanIPs: [],
    settings: null,
    editSettings: null,
    editProviderIdx: 0,
    devices: [],
    stats: { total: 0, today: 0, pending: 0, favorites: 0, tag_counts: {} },
    records: [],
    selectedId: null,
    filter: 'all',
    tagFilter: '',
    query: '',
    batchMode: false,
    batchSelected: new Set(),
    zoom: 1,
    cropMode: false,
    cropRect: null,
    draggingCrop: false,
    cropStart: null,

    // Desktop & Theme preferences
    desktopNative: false,
    topmost: false,
    themeMode: localStorage.getItem('qa_theme_mode') || 'dark',
    accent: localStorage.getItem('qa_accent') || 'blue',
    frameStyle: localStorage.getItem('qa_frame_style') || 'sleek',
    motion: localStorage.getItem('qa_motion') || 'full',
    displayMode: localStorage.getItem('qa_display_mode') || 'fit', // 'fit' | 'native' | 'zen'
    nativeZoom: Number(localStorage.getItem('qa_native_zoom') || '100'),

    // Hosting Studio state
    hosting: { active: false, config: { fps: 15, quality: 88, scale: 1.0 } },
    hostTool: 'touch',
    brushColor: '#EA4335',
    brushWidth: 8,
    brushEraser: false,
    strokes: [],
    activeStroke: null,
    brushPendingPts: [],
    brushFlushTimer: null,
    touchDown: false,
    lastTouchSend: 0,
    hostSelecting: false,
    hostSelStart: null,
    hostSelRect: null,
    lastAspectKey: '',

    // Demo animation showcase state
    demoScene: 0,
    demoTimer: null,

    // Hosting right drawer state
    drawerMode: null,
    drawerSolveRecordId: null,
    lastTranslateImg: null,
    translateLang: 'auto',
    translateAbort: null,
    pendingHostingReqId: null,
  };

  const $ = (id) => document.getElementById(id);

  // --- Utilities ---
  async function api(path, opts = {}) {
    const res = await fetch(path, {
      headers: { 'Content-Type': 'application/json', ...(opts.headers || {}) },
      ...opts,
    });
    const ct = res.headers.get('content-type') || '';
    const data = ct.includes('application/json') ? await res.json() : await res.text();
    if (!res.ok) {
      throw new Error((data && data.error) || (typeof data === 'string' ? data : `HTTP ${res.status}`));
    }
    return data;
  }

  function toast(msg, ms = 3000) {
    if (!msg) return;
    const el = document.createElement('div');
    el.className = 'toast';
    el.textContent = msg;
    $('toastStack').appendChild(el);
    setTimeout(() => {
      el.style.opacity = '0';
      el.style.transform = 'translateY(8px) scale(0.96)';
      el.style.transition = 'opacity 0.22s, transform 0.22s';
      setTimeout(() => el.remove(), 240);
    }, ms);
  }

  async function copyTextReliable(text) {
    if (!text) return;
    try { await api('/api/clipboard/text', { method: 'POST', body: JSON.stringify({ text }) }); } catch (_) {}
    try { await navigator.clipboard.writeText(text); } catch (_) {}
  }

  function escapeHtml(s) {
    return String(s || '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
  }

  function formatTime(ts) {
    if (!ts) return '';
    const d = new Date(ts * 1000);
    const now = new Date();
    const pad = (n) => String(n).padStart(2, '0');
    if (d.toDateString() === now.toDateString()) return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  function sourceText(src) {
    return {
      'phone-crop': '手机框选', 'phone-full': '手机全屏', 'phone-remote': '远程截屏',
      'phone-mirror': '手机同步', 'phone-file': '手机上传', 'hosting-crop': '托管框选', 'pc-upload': '电脑上传',
    }[src] || '截图';
  }

  function statusBadge(st) {
    const [label, cls] = {
      done: ['已完成', 'badge-done'], solving: ['解题中…', 'badge-solving'],
      uploaded: ['待分析', 'badge-uploaded'], error: ['失败', 'badge-error'], stopped: ['已停止', 'badge-stopped'],
    }[st] || [st, 'badge-stopped'];
    return `<span class="badge ${cls}">${label}</span>`;
  }

  // --- Theme & Native Desktop Window Synchronization ---
  const sysDarkQuery = window.matchMedia('(prefers-color-scheme: dark)');

  function resolvedTheme() {
    if (state.themeMode === 'system') return sysDarkQuery.matches ? 'dark' : 'light';
    return state.themeMode === 'light' ? 'light' : 'dark';
  }

  function applyAppearance(syncNative = true) {
    const actual = resolvedTheme();
    document.documentElement.dataset.theme = actual;
    document.documentElement.dataset.accent = state.accent;
    document.documentElement.dataset.frame = state.frameStyle;
    document.documentElement.dataset.motion = state.motion;

    document.querySelectorAll('[data-theme-mode]').forEach((b) => b.classList.toggle('active', b.dataset.themeMode === state.themeMode));
    document.querySelectorAll('[data-accent-pick]').forEach((b) => b.classList.toggle('active', b.dataset.accentPick === state.accent));
    document.querySelectorAll('[data-frame-style]').forEach((b) => b.classList.toggle('active', b.dataset.frameStyle === state.frameStyle));
    $('chkMotionSmooth').checked = state.motion !== 'reduced';

    if (syncNative) {
      const caption = actual === 'dark' ? '#111318' : '#f8f9fa';
      fetch('/api/desktop/theme', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ dark: actual === 'dark', caption }),
      }).catch(() => {});
    }
    requestAnimationFrame(layoutPhoneStage);
  }

  async function initDesktopBridge() {
    try {
      const info = await api('/api/desktop/state');
      state.desktopNative = !!info.native;
      state.topmost = !!info.topmost;
      $('btnPinWindow').classList.toggle('hidden', !state.desktopNative);
      $('btnPinWindow').classList.toggle('active', state.topmost);
    } catch (_) {}
  }

  // --- Popovers ---
  function closePopovers(exceptId = '') {
    ['streamPopover', 'themePopover'].forEach((id) => {
      if (id !== exceptId) $(id).classList.add('hidden');
    });
    if (exceptId !== 'streamPopover') $('btnStreamPopover').classList.remove('active');
    if (exceptId !== 'themePopover') $('btnThemeStudio').classList.remove('active');
  }

  function togglePopover(popId, btnId) {
    const pop = $(popId);
    const willOpen = pop.classList.contains('hidden');
    closePopovers(willOpen ? popId : '');
    if (willOpen) {
      pop.classList.remove('hidden');
      $(btnId).classList.add('active');
    }
  }

  // --- Offline Markdown + LaTeX Renderer ---
  const LATEX_SYMS = {
    alpha: 'α', beta: 'β', gamma: 'γ', delta: 'δ', epsilon: 'ε', varepsilon: 'ε',
    zeta: 'ζ', eta: 'η', theta: 'θ', lambda: 'λ', mu: 'μ', nu: 'ν', xi: 'ξ',
    pi: 'π', rho: 'ρ', sigma: 'σ', tau: 'τ', phi: 'φ', varphi: 'φ', chi: 'χ', psi: 'ψ', omega: 'ω',
    Gamma: 'Γ', Delta: 'Δ', Theta: 'Θ', Lambda: 'Λ', Pi: 'Π', Sigma: 'Σ', Phi: 'Φ', Psi: 'Ψ', Omega: 'Ω',
    times: '×', div: '÷', pm: '±', mp: '∓', cdot: '·', leq: '≤', le: '≤', geq: '≥', ge: '≥',
    neq: '≠', ne: '≠', approx: '≈', equiv: '≡', sim: '∼', propto: '∝', infty: '∞',
    partial: '∂', nabla: '∇', sum: '∑', prod: '∏', int: '∫', iint: '∬', oint: '∮',
    rightarrow: '→', to: '→', leftarrow: '←', Rightarrow: '⇒', Leftarrow: '⇐', Leftrightarrow: '⇔', iff: '⇔',
    in: '∈', notin: '∉', subset: '⊂', subseteq: '⊆', supset: '⊃', cup: '∪', cap: '∩', emptyset: '∅',
    forall: '∀', exists: '∃', neg: '¬', land: '∧', lor: '∨', therefore: '∴', because: '∵',
    angle: '∠', triangle: '△', perp: '⊥', parallel: '∥', circ: '°', degree: '°',
    ldots: '…', cdots: '⋯', vdots: '⋮', ddots: '⋱', quad: '  ', qquad: '    ',
    sin: 'sin', cos: 'cos', tan: 'tan', cot: 'cot', sec: 'sec', csc: 'csc',
    log: 'log', ln: 'ln', exp: 'exp', lim: 'lim', max: 'max', min: 'min', det: 'det', rank: 'rank',
  };

  function readGroup(str, idx) {
    while (idx < str.length && str[idx] === ' ') idx++;
    if (idx >= str.length) return ['', idx];
    if (str[idx] === '{') {
      let depth = 0, start = idx + 1;
      for (let i = idx; i < str.length; i++) {
        if (str[i] === '\\') { i++; continue; }
        if (str[i] === '{') depth++;
        else if (str[i] === '}') { depth--; if (depth === 0) return [str.slice(start, i), i + 1]; }
      }
      return [str.slice(start), str.length];
    }
    if (str[idx] === '\\') {
      const m = str.slice(idx).match(/^\\[a-zA-Z]+/);
      if (m) return [m[0], idx + m[0].length];
    }
    return [str[idx], idx + 1];
  }

  function renderLatexExpr(tex) {
    if (!tex) return '';
    let s = String(tex).trim();
    s = s.replace(/\\begin\{(pmatrix|bmatrix|vmatrix|Bmatrix|Vmatrix|matrix|cases|aligned)\}([\s\S]*?)\\end\{\1\}/g, (_, env, body) => {
      const rows = body.trim().split(/\\\\/).filter((r) => r.trim() !== '');
      const htmlRows = rows.map((row) => `<tr>${row.split('&').map((c) => `<td>${renderLatexExpr(c.trim())}</td>`).join('')}</tr>`).join('');
      const delims = { pmatrix: ['(', ')'], bmatrix: ['[', ']'], vmatrix: ['|', '|'], Bmatrix: ['{', '}'], Vmatrix: ['‖', '‖'], cases: ['{', ''] }[env] || ['', ''];
      return `<span class="math-delim">${delims[0]}</span><table class="math-matrix">${htmlRows}</table><span class="math-delim">${delims[1]}</span>`;
    });
    let out = '', i = 0;
    while (i < s.length) {
      if (s[i] === '<') {
        const close = s.indexOf('</table>', i);
        if (s.startsWith('<span class="math-delim">', i) && close > i) {
          const endSpan = s.indexOf('</span>', close);
          if (endSpan > 0) { out += s.slice(i, endSpan + 7); i = endSpan + 7; continue; }
        }
        out += '&lt;'; i++; continue;
      }
      if (s[i] === '\\') {
        const m = s.slice(i).match(/^\\([a-zA-Z]+|[{}\\,;!% ])/);
        if (!m) { out += '\\'; i++; continue; }
        const cmd = m[1]; i += m[0].length;
        if (cmd === 'frac' || cmd === 'dfrac' || cmd === 'tfrac') {
          const [num, i1] = readGroup(s, i); const [den, i2] = readGroup(s, i1); i = i2;
          out += `<span class="math-frac"><span class="math-frac-num">${renderLatexExpr(num)}</span><span class="math-frac-den">${renderLatexExpr(den)}</span></span>`;
        } else if (cmd === 'sqrt') {
          let opt = '';
          if (s[i] === '[') { const endB = s.indexOf(']', i); if (endB > i) { opt = `<sup>${escapeHtml(s.slice(i + 1, endB))}</sup>`; i = endB + 1; } }
          const [body, i1] = readGroup(s, i); i = i1;
          out += `<span class="math-sqrt">${opt}√<span class="math-sqrt-body">${renderLatexExpr(body)}</span></span>`;
        } else if (cmd === 'boxed') {
          const [body, i1] = readGroup(s, i); i = i1;
          out += `<span class="math-boxed">${renderLatexExpr(body)}</span>`;
        } else if (cmd === 'text' || cmd === 'mathrm' || cmd === 'mathbf' || cmd === 'operatorname') {
          const [body, i1] = readGroup(s, i); i = i1;
          out += cmd === 'mathbf' ? `<strong>${escapeHtml(body)}</strong>` : escapeHtml(body);
        } else if (cmd === 'left' || cmd === 'right' || cmd === 'displaystyle' || cmd === 'textstyle') {
        } else if (cmd === '{' || cmd === '}' || cmd === '%') out += cmd;
        else if (cmd === ',' || cmd === ';' || cmd === ' ') out += ' ';
        else if (cmd === '\\') out += '<br/>';
        else if (LATEX_SYMS[cmd]) out += LATEX_SYMS[cmd];
        else out += escapeHtml(cmd);
        continue;
      }
      if (s[i] === '^' || s[i] === '_') {
        const tag = s[i] === '^' ? 'sup' : 'sub';
        const [grp, i1] = readGroup(s, i + 1); i = i1;
        out += `<${tag}>${renderLatexExpr(grp)}</${tag}>`;
        continue;
      }
      if (s[i] === '{' || s[i] === '}') { i++; continue; }
      out += escapeHtml(s[i]); i++;
    }
    return out;
  }

  function renderMarkdown(md) {
    if (!md) return '';
    const ph = [];
    const stash = (html) => { const k = `@@QA_PH_${ph.length}@@`; ph.push(html); return k; };
    let text = String(md).replace(/\r\n/g, '\n');
    text = text.replace(/```([a-zA-Z0-9_-]*)\n([\s\S]*?)```/g, (_, l, c) => stash(`<pre><code class="lang-${escapeHtml(l)}">${escapeHtml(c.replace(/\n$/, ''))}</code></pre>`));
    text = text.replace(/\$\$([\s\S]+?)\$\$/g, (_, e) => stash(`<div class="math-display">${renderLatexExpr(e)}</div>`));
    text = text.replace(/\\\[([\s\S]+?)\\\]/g, (_, e) => stash(`<div class="math-display">${renderLatexExpr(e)}</div>`));
    text = text.replace(/`([^`\n]+)`/g, (_, c) => stash(`<code>${escapeHtml(c)}</code>`));
    text = text.replace(/\\\((.+?)\\\)/g, (_, e) => stash(`<span class="math-inline">${renderLatexExpr(e)}</span>`));
    text = text.replace(/\$([^\n$]+?)\$/g, (_, e) => stash(`<span class="math-inline">${renderLatexExpr(e)}</span>`));

    const lines = text.split('\n'), out = [];
    const fmt = (s) => escapeHtml(s).replace(/\*\*(.+?)\*\*/g, '<strong>$1</strong>').replace(/\*(.+?)\*/g, '<em>$1</em>');
    let i = 0;
    while (i < lines.length) {
      const line = lines[i];
      if (!line.trim()) { i++; continue; }
      if (/^@@QA_PH_\d+@@$/.test(line.trim())) { out.push(line.trim()); i++; continue; }
      const hm = line.match(/^(#{1,4})\s+(.+)$/);
      if (hm) { out.push(`<h${hm[1].length}>${fmt(hm[2])}</h${hm[1].length}>`); i++; continue; }
      if (/^[-*_]{3,}\s*$/.test(line)) { out.push('<hr/>'); i++; continue; }
      if (line.includes('|') && i + 1 < lines.length && /^\s*\|?[\s:-]+\|[\s|:-]*$/.test(lines[i + 1])) {
        const pr = (row) => row.trim().replace(/^\||\|$/g, '').split('|').map((c) => c.trim());
        const headers = pr(line); i += 2;
        const rows = [];
        while (i < lines.length && lines[i].includes('|') && lines[i].trim() !== '') { rows.push(pr(lines[i])); i++; }
        out.push(`<table><thead><tr>${headers.map((h) => `<th>${fmt(h)}</th>`).join('')}</tr></thead><tbody>${rows.map((r) => `<tr>${r.map((c) => `<td>${fmt(c)}</td>`).join('')}</tr>`).join('')}</tbody></table>`);
        continue;
      }
      if (line.startsWith('>')) {
        const ql = []; while (i < lines.length && lines[i].startsWith('>')) { ql.push(lines[i].replace(/^>\s?/, '')); i++; }
        out.push(`<blockquote>${ql.map(fmt).join('<br/>')}</blockquote>`); continue;
      }
      if (/^\s*[-*+]\s+/.test(line)) {
        const items = []; while (i < lines.length && /^\s*[-*+]\s+/.test(lines[i])) { items.push(`<li>${fmt(lines[i].replace(/^\s*[-*+]\s+/, ''))}</li>`); i++; }
        out.push(`<ul>${items.join('')}</ul>`); continue;
      }
      if (/^\s*\d+\.\s+/.test(line)) {
        const items = []; while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i])) { items.push(`<li>${fmt(lines[i].replace(/^\s*\d+\.\s+/, ''))}</li>`); i++; }
        out.push(`<ol>${items.join('')}</ol>`); continue;
      }
      const pl = [];
      while (i < lines.length && lines[i].trim() !== '' && !/^(#{1,4}\s|>|\s*[-*+]\s|\s*\d+\.\s|@@QA_PH_\d+@@$)/.test(lines[i])) { pl.push(fmt(lines[i])); i++; }
      out.push(`<p>${pl.join('<br/>')}</p>`);
    }
    return out.join('\n').replace(/@@QA_PH_(\d+)@@/g, (_, idx) => ph[Number(idx)] || '');
  }

  // --- Segmented Tab Indicator & View Switching ---
  function updateViewTabIndicator() {
    const activeBtn = state.activeView === 'hosting' ? $('tabHosting') : $('tabRecords');
    const ind = $('viewTabIndicator');
    if (!activeBtn || !ind) return;
    ind.style.width = `${activeBtn.offsetWidth}px`;
    ind.style.transform = `translateX(${activeBtn.offsetLeft - 3}px)`;
  }

  function updateRailIndicator() {
    const dock = $('edgeDock');
    const ind = $('railIndicator');
    const activeBtn = dock ? dock.querySelector('.rail-btn.active') : null;
    if (!activeBtn || !ind) return;
    ind.style.transform = `translateY(${activeBtn.offsetTop - 6}px)`;
  }

  function switchView(view) {
    state.activeView = view;
    $('hostingView').classList.toggle('hidden', view !== 'hosting');
    $('recordsView').classList.toggle('hidden', view !== 'records');
    $('tabHosting').classList.toggle('active', view === 'hosting');
    $('tabHosting').setAttribute('aria-selected', String(view === 'hosting'));
    $('tabRecords').classList.toggle('active', view === 'records');
    $('tabRecords').setAttribute('aria-selected', String(view === 'records'));
    $('btnStreamPopover').classList.toggle('hidden', view !== 'hosting');
    updateViewTabIndicator();
    if (view === 'hosting') {
      requestAnimationFrame(() => {
        layoutPhoneStage();
        updateRailIndicator();
      });
    }
  }

  // --- Interactive Demo Showcase (示范动画) ---
  function setDemoScene(idx) {
    state.demoScene = ((idx % 4) + 4) % 4;
    $('demoStage').dataset.scene = String(state.demoScene);
    document.querySelectorAll('[data-demo-scene]').forEach((el) => {
      el.classList.toggle('active', Number(el.dataset.demoScene) === state.demoScene);
    });
    document.querySelectorAll('[data-pick-scene]').forEach((btn) => {
      btn.classList.toggle('active', Number(btn.dataset.pickScene) === state.demoScene);
    });
  }

  function restartDemoCycle() {
    clearInterval(state.demoTimer);
    state.demoTimer = setInterval(() => {
      if (!state.hosting.active && state.activeView === 'hosting' && state.motion !== 'reduced') {
        setDemoScene(state.demoScene + 1);
      }
    }, 4500);
  }

  // --- Precision Full-Resolution Adaptive Phone Framing ---
  function applyDisplayMode(mode) {
    state.displayMode = mode;
    localStorage.setItem('qa_display_mode', mode);
    const isZen = mode === 'zen';
    $('app').classList.toggle('zen-mode', isZen);
    $('btnExitZen').classList.toggle('hidden', !isZen);
    $('nativeZoomSection').classList.toggle('hidden', mode !== 'native');
    $('phoneZone').classList.toggle('native-scroll', mode === 'native');

    document.querySelectorAll('[data-display-mode]').forEach((b) => {
      b.classList.toggle('active', b.dataset.displayMode === mode);
    });
    updateStreamChipLabel();
    requestAnimationFrame(layoutPhoneStage);
  }

  function layoutPhoneStage() {
    if (state.activeView !== 'hosting') return;
    const zone = $('phoneZone');
    const box = $('phoneScreenBox');
    const img = $('hostingImg');
    if (!zone || !box) return;

    const zoneW = zone.clientWidth;
    const zoneH = zone.clientHeight;
    if (zoneW < 100 || zoneH < 100) return;

    // Reserve minimal breathing space & width for the floating side rail (66px + 12px gap)
    const railReserve = 86;
    const padX = 28;
    const padY = state.displayMode === 'zen' ? 12 : 18;
    const availW = Math.max(240, zoneW - railReserve - padX);
    const availH = Math.max(320, zoneH - padY);

    const frameBorder = state.frameStyle === 'sleek' ? 8 : (state.frameStyle === 'minimal' ? 3 : 0);

    if (!state.hosting.active) {
      // Sleek balanced phone proportion for idle interactive showcase
      const targetH = Math.min(availH, 680);
      const targetW = Math.min(availW, Math.max(340, Math.round(targetH * 0.56)));
      box.style.width = `${targetW}px`;
      box.style.height = `${Math.max(460, targetH)}px`;
      return;
    }

    // Active casting: determine exact real screen pixel dimensions (supports Portrait & Landscape!)
    const h = state.hosting;
    let fw = img && img.naturalWidth > 20 ? img.naturalWidth : (h.frame_width || h.screen_width || 1080);
    let fh = img && img.naturalHeight > 20 ? img.naturalHeight : (h.frame_height || h.screen_height || 2400);
    const ar = fw / fh;

    let contentW, contentH;
    if (state.displayMode === 'native') {
      // True 1:1 physical pixel mapping (zero resampling blur!)
      const dpr = window.devicePixelRatio || 1;
      const zoomFactor = Math.max(0.5, Math.min(2.0, state.nativeZoom / 100));
      contentW = (fw / dpr) * zoomFactor;
      contentH = (fh / dpr) * zoomFactor;
    } else {
      // Fit Full Screen: maximize full available viewport height/width with exact aspect ratio
      const maxCW = availW - frameBorder;
      const maxCH = availH - frameBorder;
      if (maxCW / maxCH > ar) {
        contentH = maxCH;
        contentW = contentH * ar;
      } else {
        contentW = maxCW;
        contentH = contentW / ar;
      }
    }

    box.style.width = `${Math.round(contentW + frameBorder)}px`;
    box.style.height = `${Math.round(contentH + frameBorder)}px`;
    syncBrushCanvasSize();
  }

  function updateStreamChipLabel() {
    const cfg = (state.hosting && state.hosting.config) || { fps: 15, quality: 88, scale: 1.0 };
    const pct = Math.round((cfg.scale || 1.0) * 100);
    if (state.displayMode === 'native') {
      $('streamChipLabel').textContent = `1:1 · ${state.nativeZoom}%`;
    } else if (pct >= 100) {
      $('streamChipLabel').textContent = '原画 100%';
    } else {
      $('streamChipLabel').textContent = `清晰 ${pct}%`;
    }
  }

  // --- Header & Unified Single Status Pill (STRICTLY ONE STATUS DOT!) ---
  function populateModelSelect(sel) {
    const prev = sel.value;
    sel.innerHTML = '';
    if (!state.settings || !state.settings.providers) return;
    state.settings.providers.forEach((p, idx) => {
      const models = Array.from(new Set([p.model, ...(p.models || [])].filter(Boolean)));
      models.forEach((m) => {
        const opt = document.createElement('option');
        opt.value = JSON.stringify({ provider_id: p.id, model: m });
        opt.textContent = m;
        opt.title = `${p.name || '接口'}: ${m}`;
        if (!prev && idx === state.settings.active_provider && m === p.model) opt.selected = true;
        sel.appendChild(opt);
      });
    });
    if (prev && Array.from(sel.options).some((o) => o.value === prev)) sel.value = prev;
  }

  function getSelectedModelFrom(selectId) {
    try { const v = $(selectId).value; if (v) return JSON.parse(v); } catch (_) {}
    return { provider_id: '', model: '' };
  }

  function renderUnifiedStatus() {
    const h = state.hosting || {};
    const dot = $('unifiedStatusDot');
    const title = $('unifiedStatusTitle');
    const meta = $('unifiedStatusMeta');
    const onlineDevs = state.devices.filter((d) => d.online);

    if (h.active) {
      dot.className = 'status-dot live';
      title.textContent = `${h.device_name || 'Android'} · 托管中`;
      const rw = h.frame_width || h.screen_width;
      const rh = h.frame_height || h.screen_height;
      const resStr = rw && rh ? `${rw}×${rh}` : '连接画面中';
      const fpsStr = h.measured_fps ? `${h.measured_fps.toFixed(0)} FPS` : `${(h.config && h.config.fps) || 15} FPS`;
      meta.textContent = `${resStr} · ${fpsStr}`;
      meta.classList.remove('hidden');
      $('popStreamMetrics').textContent = `${resStr} · ${fpsStr}`;
    } else if (onlineDevs.length > 0) {
      dot.className = 'status-dot online';
      title.textContent = `${onlineDevs[0].device_name} · 已就绪`;
      if (onlineDevs.length > 1) {
        meta.textContent = `共 ${onlineDevs.length} 台`;
        meta.classList.remove('hidden');
      } else {
        meta.classList.add('hidden');
      }
      $('popStreamMetrics').textContent = '就绪 · 未投屏';
    } else if (state.devices.length > 0) {
      dot.className = 'status-dot offline';
      title.textContent = `${state.devices[0].device_name} · 离线`;
      meta.classList.add('hidden');
      $('popStreamMetrics').textContent = '设备离线';
    } else {
      dot.className = 'status-dot';
      title.textContent = '未连接设备';
      meta.classList.add('hidden');
      $('popStreamMetrics').textContent = '等待配对';
    }

    // Update idle primary CTA cleanly (zero duplicate buttons)
    const hasOnline = onlineDevs.length > 0;
    $('btnEmptyStartLabel').textContent = hasOnline ? `发起托管 · ${onlineDevs[0].device_name}` : '连接并配对手机';
    $('idleSubtitle').textContent = hasOnline
      ? '手机已在线，点击下方按钮立即全分辨率直投桌面'
      : '手机与电脑连入同一 Wi-Fi 后运行脚本即可自动配对';
  }

  function renderHeader() {
    $('tabRecordsCount').textContent = state.stats.total || state.records.length;
    renderUnifiedStatus();
    populateModelSelect($('quickModelSelect'));
    populateModelSelect($('hostingModelSelect'));
    requestAnimationFrame(updateViewTabIndicator);
  }

  // ===================== HOSTING STUDIO RENDERING & INTERACTION =====================
  function syncStreamPresetHighlight(cfg) {
    const scalePct = Math.round((cfg.scale || 1.0) * 100);
    let matched = '';
    if (scalePct === 100 && cfg.quality >= 88) matched = 'ultra';
    else if (scalePct === 85 && cfg.quality >= 80 && cfg.quality <= 85) matched = 'balanced';
    else if (cfg.fps >= 22 && scalePct <= 75) matched = 'smooth';
    document.querySelectorAll('[data-stream-preset]').forEach((b) => {
      b.classList.toggle('active', b.dataset.streamPreset === matched);
    });
  }

  function renderHostingState() {
    const h = state.hosting || {};
    const cfg = h.config || { fps: 15, quality: 88, scale: 1.0 };

    $('rngFps').value = cfg.fps || 15;
    $('valFps').textContent = `${cfg.fps || 15} FPS`;
    $('rngQuality').value = cfg.quality || 88;
    $('valQuality').textContent = `${cfg.quality || 88}%`;
    const scalePct = Math.round((cfg.scale || 1.0) * 100);
    $('rngScale').value = scalePct;
    $('valScale').textContent = `${scalePct}%`;
    syncStreamPresetHighlight(cfg);
    updateStreamChipLabel();
    renderUnifiedStatus();

    const img = $('hostingImg');
    const canvas = $('brushCanvas');

    if (h.active) {
      $('btnStopHostingPC').classList.remove('hidden');
      $('hostingEmpty').classList.add('hidden');
      img.classList.remove('hidden');
      canvas.classList.remove('hidden');
      if (!img.dataset.streaming) {
        img.dataset.streaming = '1';
        img.src = `/api/hosting/mjpeg?t=${Date.now()}`;
      }
    } else {
      $('btnStopHostingPC').classList.add('hidden');
      $('hostingEmpty').classList.remove('hidden');
      img.classList.add('hidden');
      canvas.classList.add('hidden');
      if (img.dataset.streaming) {
        delete img.dataset.streaming;
        img.removeAttribute('src');
      }
    }

    if (h.pending_request && h.pending_request.request_id) {
      state.pendingHostingReqId = h.pending_request.request_id;
      const req = h.pending_request;
      $('hostingReqText').textContent = `手机「${req.device_name}」(${req.phone_ip || '局域网'}) 请求进入局域网托管模式`;
      $('hostingRequestModal').classList.remove('hidden');
    } else {
      state.pendingHostingReqId = null;
      $('hostingRequestModal').classList.add('hidden');
    }

    layoutPhoneStage();
  }

  function setHostTool(tool) {
    state.hostTool = tool;
    document.querySelectorAll('[data-host-tool]').forEach((b) => {
      b.classList.toggle('active', b.dataset.hostTool === tool);
    });
    updateRailIndicator();
    $('brushPanel').classList.toggle('hidden', tool !== 'brush');
    const c = $('brushCanvas');
    c.classList.remove('tool-touch', 'tool-select', 'tool-brush');
    if (tool === 'touch') c.classList.add('tool-touch');
    else if (tool === 'brush') c.classList.add('tool-brush');
    else c.classList.add('tool-select');
  }

  function syncBrushCanvasSize() {
    const canvas = $('brushCanvas');
    const box = $('phoneScreenBox');
    if (!canvas || !box || canvas.classList.contains('hidden')) return;
    const rect = canvas.getBoundingClientRect();
    const w = Math.round(rect.width);
    const h = Math.round(rect.height);
    if (w > 20 && h > 20) {
      if (canvas.width !== w || canvas.height !== h) {
        canvas.width = w;
        canvas.height = h;
      }
      redrawBrushCanvas();
    }
  }

  function redrawBrushCanvas() {
    const canvas = $('brushCanvas');
    const ctx = canvas.getContext('2d');
    const w = canvas.width, h = canvas.height;
    ctx.clearRect(0, 0, w, h);
    const ref = Math.min(w, h) || 360;
    const all = state.activeStroke ? [...state.strokes, state.activeStroke] : state.strokes;
    for (const st of all) {
      if (!st.points || st.points.length === 0) continue;
      ctx.save();
      ctx.lineCap = 'round';
      ctx.lineJoin = 'round';
      ctx.lineWidth = Math.max(2, (st.width || 0.01) * ref);
      if (st.eraser) {
        ctx.globalCompositeOperation = 'destination-out';
        ctx.strokeStyle = 'rgba(0,0,0,1)';
      } else {
        ctx.globalCompositeOperation = 'source-over';
        ctx.strokeStyle = st.color || '#EA4335';
      }
      ctx.beginPath();
      const p0 = st.points[0];
      ctx.moveTo(p0.x * w, p0.y * h);
      if (st.points.length === 1) {
        ctx.lineTo(p0.x * w + 0.1, p0.y * h + 0.1);
      } else {
        for (let i = 1; i < st.points.length; i++) {
          const prev = st.points[i - 1], curr = st.points[i];
          ctx.quadraticCurveTo(prev.x * w, prev.y * h, ((prev.x + curr.x) / 2) * w, ((prev.y + curr.y) / 2) * h);
        }
        const last = st.points[st.points.length - 1];
        ctx.lineTo(last.x * w, last.y * h);
      }
      ctx.stroke();
      ctx.restore();
    }
  }

  function sendBrushEvent(ev) {
    fetch('/api/hosting/brush', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(ev),
    }).catch(() => {});
  }

  function flushBrushMove() {
    if (!state.activeStroke || state.brushPendingPts.length === 0) return;
    const pts = state.brushPendingPts.splice(0, state.brushPendingPts.length);
    sendBrushEvent({
      type: 'move',
      stroke_id: state.activeStroke.id,
      color: state.activeStroke.color,
      width: state.activeStroke.width,
      eraser: state.activeStroke.eraser,
      points: pts,
    });
  }

  function sendTouch(ev) {
    fetch('/api/hosting/touch', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(ev),
    }).catch(() => {});
  }

  function canvasNormCoords(e) {
    const rect = $('brushCanvas').getBoundingClientRect();
    const x = Math.max(0, Math.min(1, (e.clientX - rect.left) / rect.width));
    const y = Math.max(0, Math.min(1, (e.clientY - rect.top) / rect.height));
    return { x, y, px: e.clientX - rect.left, py: e.clientY - rect.top, rect };
  }

  async function cropCurrentHostedRegion(normRect) {
    const resp = await fetch(`/api/hosting/snapshot?t=${Date.now()}`);
    if (!resp.ok) throw new Error('尚未获取到手机画面帧');
    const blob = await resp.blob();
    const bmp = await createImageBitmap(blob);
    const sx = Math.max(0, Math.round(normRect.x * bmp.width));
    const sy = Math.max(0, Math.round(normRect.y * bmp.height));
    const sw = Math.min(bmp.width - sx, Math.round(normRect.w * bmp.width));
    const sh = Math.min(bmp.height - sy, Math.round(normRect.h * bmp.height));
    if (sw < 12 || sh < 12) { bmp.close(); throw new Error('选区太小，请重新框选'); }
    const c = document.createElement('canvas');
    c.width = sw; c.height = sh;
    c.getContext('2d').drawImage(bmp, sx, sy, sw, sh, 0, 0, sw, sh);
    bmp.close();
    const dataUrl = c.toDataURL('image/png');
    const pngBlob = await new Promise((resolve) => c.toBlob(resolve, 'image/png'));
    return { dataUrl, pngBlob, width: sw, height: sh };
  }

  function openHostDrawer(mode, title) {
    state.drawerMode = mode;
    $('hostDrawer').classList.remove('hidden');
    $('drawerTitle').textContent = title;
    $('drawerTranslatePane').classList.toggle('hidden', mode !== 'translate');
    $('drawerOcrPane').classList.toggle('hidden', mode !== 'ocr');
    $('drawerSolvePane').classList.toggle('hidden', mode !== 'solve');
    $('btnDrawerOpenRecord').classList.toggle('hidden', mode !== 'solve');
    requestAnimationFrame(layoutPhoneStage);
  }

  function closeHostDrawer() {
    state.drawerMode = null;
    $('hostDrawer').classList.add('hidden');
    requestAnimationFrame(layoutPhoneStage);
  }

  async function handleHostedSelectionDone(normRect) {
    const tool = state.hostTool;
    try {
      const cropped = await cropCurrentHostedRegion(normRect);

      if (tool === 'screenshot') {
        const fl = $('screenFlash');
        fl.classList.remove('hidden');
        setTimeout(() => fl.classList.add('hidden'), 300);

        const res = await api('/api/clipboard/image', {
          method: 'POST',
          body: JSON.stringify({ image_base64: cropped.dataUrl, save_record: false }),
        });
        try {
          if (navigator.clipboard && window.ClipboardItem) {
            await navigator.clipboard.write([new ClipboardItem({ 'image/png': cropped.pngBlob })]);
          }
        } catch (_) {}
        toast(`已复制选区截图 (${cropped.width}×${cropped.height}) 到剪贴板${res.clipboard_native ? '' : ''}`);
        return;
      }

      const ov = getSelectedModelFrom('hostingModelSelect');

      if (tool === 'ocr') {
        openHostDrawer('ocr', '文字识字 (OCR)');
        $('ocrPreviewImg').src = cropped.dataUrl;
        $('ocrStatusPill').textContent = '正在识别文字…';
        $('ocrStatusPill').className = 'badge badge-solving';
        $('ocrResultTextarea').value = '';
        $('ocrMetaText').textContent = '';

        const res = await api('/api/hosting/ocr', {
          method: 'POST',
          body: JSON.stringify({ image_base64: cropped.dataUrl, provider_id: ov.provider_id, model: ov.model }),
        });
        $('ocrResultTextarea').value = res.text || '';
        $('ocrStatusPill').textContent = '已自动写入剪贴板';
        $('ocrStatusPill').className = 'badge badge-done';
        $('ocrMetaText').textContent = `${((res.elapsed_ms || 0) / 1000).toFixed(2)}s · ${res.model || ''}`;
        try { await navigator.clipboard.writeText(res.text || ''); } catch (_) {}
        toast('已提取选区文字并写入剪贴板');
        return;
      }

      if (tool === 'translate') {
        state.lastTranslateImg = cropped.dataUrl;
        runHostedTranslate(cropped.dataUrl, state.translateLang);
        return;
      }

      if (tool === 'solve') {
        openHostDrawer('solve', '快速解题');
        $('hsPreviewImg').src = cropped.dataUrl;
        $('hsAnswerBody').innerHTML = '<p class="muted">正在调用模型流式解题…</p>';
        $('hsHeroAnswer').classList.add('hidden');
        $('hsReasoningBox').classList.add('hidden');
        $('hsFollowupList').innerHTML = '';

        const res = await api('/api/hosting/solve', {
          method: 'POST',
          body: JSON.stringify({
            image_base64: cropped.dataUrl,
            mode: 'solve',
            provider_id: ov.provider_id,
            model: ov.model,
          }),
        });
        if (res.record) {
          state.drawerSolveRecordId = res.record.id;
          state.records = [res.record, ...state.records.filter((r) => r.id !== res.record.id)];
          renderHostingSolveDrawer();
        }
      }
    } catch (e) {
      toast('操作失败：' + e.message);
    }
  }

  async function runHostedTranslate(dataUrl, targetLang) {
    if (!dataUrl) return;
    if (state.translateAbort) state.translateAbort.abort();
    const ctrl = new AbortController();
    state.translateAbort = ctrl;

    openHostDrawer('translate', '快速翻译');
    $('trPreviewImg').src = dataUrl;
    $('trResultBody').innerHTML = '<p class="muted">正在实时翻译…</p>';
    $('trMetaText').textContent = '';

    const ov = getSelectedModelFrom('hostingModelSelect');
    try {
      const resp = await fetch('/api/hosting/translate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          image_base64: dataUrl,
          target_lang: targetLang,
          provider_id: ov.provider_id,
          model: ov.model,
        }),
        signal: ctrl.signal,
      });
      if (!resp.ok) {
        const err = await resp.json().catch(() => ({}));
        throw new Error(err.error || `HTTP ${resp.status}`);
      }
      const reader = resp.body.getReader();
      const dec = new TextDecoder();
      let buf = '', acc = '';
      while (true) {
        const { done, value } = await reader.read();
        if (done) break;
        buf += dec.decode(value, { stream: true });
        const events = buf.split('\n\n');
        buf = events.pop() || '';
        for (const block of events) {
          let evType = 'message', dataStr = '';
          for (const line of block.split('\n')) {
            if (line.startsWith('event:')) evType = line.slice(6).trim();
            else if (line.startsWith('data:')) dataStr += line.slice(5).trim();
          }
          if (!dataStr) continue;
          const payload = JSON.parse(dataStr);
          if (evType === 'delta') {
            acc += payload.content || '';
            $('trResultBody').innerHTML = renderMarkdown(acc);
            $('trResultBody').dataset.rawText = acc;
          } else if (evType === 'done') {
            if (payload.text) acc = payload.text;
            $('trResultBody').innerHTML = renderMarkdown(acc);
            $('trResultBody').dataset.rawText = acc;
            $('trMetaText').textContent = `${((payload.elapsed_ms || 0) / 1000).toFixed(2)}s · ${payload.model || ''}`;
          } else if (evType === 'error') {
            $('trResultBody').innerHTML = `<div class="status-banner error">${escapeHtml(payload.error)}</div>`;
          }
        }
      }
    } catch (e) {
      if (e.name !== 'AbortError') {
        $('trResultBody').innerHTML = `<div class="status-banner error">翻译失败：${escapeHtml(e.message)}</div>`;
      }
    }
  }

  function renderHostingSolveDrawer() {
    if (state.drawerMode !== 'solve' || !state.drawerSolveRecordId) return;
    const rec = state.records.find((r) => r.id === state.drawerSolveRecordId);
    if (!rec) return;

    $('hsPreviewImg').src = rec.image_url;
    const solving = rec.status === 'solving';
    $('btnHsStop').classList.toggle('hidden', !solving);

    const banner = $('hsStatusBanner');
    if (rec.error) {
      banner.className = 'status-banner error';
      banner.textContent = rec.error;
      banner.classList.remove('hidden');
    } else if (solving) {
      banner.className = 'status-banner info';
      banner.textContent = `正在使用 ${rec.model || '视觉模型'} 解题中…`;
      banner.classList.remove('hidden');
    } else {
      banner.classList.add('hidden');
    }

    if (rec.short_answer) {
      $('hsHeroAnswer').classList.remove('hidden');
      $('hsHeroAnswerVal').innerHTML = renderLatexExpr(rec.short_answer);
    } else {
      $('hsHeroAnswer').classList.add('hidden');
    }

    if (rec.reasoning) {
      $('hsReasoningBox').classList.remove('hidden');
      $('hsReasoningContent').textContent = rec.reasoning;
      $('hsReasoningHint').textContent = `(${rec.reasoning.length} 字)`;
    } else {
      $('hsReasoningBox').classList.add('hidden');
    }

    $('hsAnswerBody').innerHTML = rec.answer ? renderMarkdown(rec.answer) : (solving ? '<p class="muted">等待首字输出…</p>' : '');

    const fl = $('hsFollowupList');
    if (!rec.follow_ups || rec.follow_ups.length === 0) {
      fl.innerHTML = '<div class="muted">解答有疑问？在下方直接继续提问。</div>';
    } else {
      fl.innerHTML = rec.follow_ups.map((m) => `
        <div class="fu-msg ${m.role}">
          <div class="fu-role">${m.role === 'user' ? '我的提问' : 'AI 解答'}</div>
          <div class="markdown-body">${m.content ? renderMarkdown(m.content) : '<span class="muted">思考中…</span>'}</div>
        </div>
      `).join('');
    }
  }

  // ===================== RECORDS VIEW RENDERING =====================
  function getSelectedRecord() {
    return state.records.find((r) => r.id === state.selectedId) || null;
  }

  function filteredRecords() {
    const q = state.query.trim().toLowerCase();
    return state.records.filter((r) => {
      if (state.filter === 'pending' && !['uploaded', 'error', 'stopped'].includes(r.status)) return false;
      if (state.filter === 'done' && r.status !== 'done') return false;
      if (state.filter === 'favorite' && !r.favorite) return false;
      if (state.tagFilter && !(r.tags || []).includes(state.tagFilter)) return false;
      if (q) {
        const hay = `${r.title} ${r.short_answer || ''} ${r.answer || ''} ${r.note || ''} ${r.device_name || ''} ${(r.tags || []).join(' ')}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
  }

  function renderSidebar() {
    $('statTotal').textContent = state.stats.total || 0;
    $('statToday').textContent = state.stats.today || 0;
    $('statPending').textContent = state.stats.pending || 0;
    $('statFav').textContent = state.stats.favorites || 0;
    $('tabRecordsCount').textContent = state.stats.total || state.records.length;

    const tags = Object.entries(state.stats.tag_counts || {}).sort((a, b) => b[1] - a[1]);
    const tagRow = $('tagFilterRow');
    if (tags.length > 0) {
      tagRow.classList.remove('hidden');
      tagRow.innerHTML = `<button class="m3-chip ${state.tagFilter === '' ? 'active' : ''}" data-tag-filter="">全部标签</button>` +
        tags.map(([t, c]) => `<button class="m3-chip ${state.tagFilter === t ? 'active' : ''}" data-tag-filter="${escapeHtml(t)}">#${escapeHtml(t)} (${c})</button>`).join('');
    } else {
      tagRow.classList.add('hidden');
    }

    $('batchBar').classList.toggle('hidden', !state.batchMode);
    $('batchCount').textContent = state.batchSelected.size;

    const list = filteredRecords();
    const container = $('recordList');
    if (list.length === 0) {
      container.innerHTML = '<div class="empty-list">没有匹配的截图记录</div>';
      return;
    }
    container.innerHTML = list.map((r) => `
      <div class="record-card ${r.id === state.selectedId ? 'active' : ''}" data-rec-id="${escapeHtml(r.id)}">
        ${state.batchMode ? `<input type="checkbox" class="card-batch-chk" data-batch-id="${escapeHtml(r.id)}" ${state.batchSelected.has(r.id) ? 'checked' : ''} />` : ''}
        <img class="record-thumb" src="${escapeHtml(r.image_url)}" loading="lazy" alt="" />
        <div class="record-info">
          <div class="record-title">${escapeHtml(r.title)}</div>
          ${r.short_answer ? `<div class="record-short">答案: ${escapeHtml(r.short_answer)}</div>` : ''}
          <div class="record-meta">${statusBadge(r.status)}<span>${escapeHtml(sourceText(r.source))}</span><span>${formatTime(r.created_at)}</span></div>
        </div>
        <button class="card-fav ${r.favorite ? 'on' : ''}" data-fav-id="${escapeHtml(r.id)}">${r.favorite ? '★' : '☆'}</button>
      </div>
    `).join('');
  }

  function renderDetail() {
    const rec = getSelectedRecord();
    if (!rec) {
      $('welcomePanel').classList.remove('hidden');
      $('recordWorkspace').classList.add('hidden');
      return;
    }
    $('welcomePanel').classList.add('hidden');
    $('recordWorkspace').classList.remove('hidden');

    const img = $('previewImage');
    if (img.dataset.url !== rec.image_url) {
      img.src = rec.image_url;
      img.dataset.url = rec.image_url;
      state.zoom = 1; applyZoom(); exitCropMode();
    }
    const dim = rec.image_width && rec.image_height ? `${rec.image_width}×${rec.image_height}` : '';
    $('imgMetaBadge').textContent = `${sourceText(rec.source)}${rec.device_name ? ' · ' + rec.device_name : ''}${dim ? ' · ' + dim : ''}`;

    if (document.activeElement !== $('recTitleInput')) $('recTitleInput').value = rec.title || '';
    if (document.activeElement !== $('recNoteInput')) $('recNoteInput').value = rec.note || '';
    $('btnRecFav').textContent = rec.favorite ? '★' : '☆';
    $('btnRecFav').style.color = rec.favorite ? '#fbbc04' : '';
    $('recTagChips').innerHTML = (rec.tags || []).map((t) => `<span class="tag-chip">#${escapeHtml(t)} <button data-remove-tag="${escapeHtml(t)}">×</button></span>`).join('');

    const solving = rec.status === 'solving';
    $('btnStopSolve').classList.toggle('hidden', !solving);

    const banner = $('statusBanner');
    if (rec.error) { banner.className = 'status-banner error'; banner.textContent = rec.error; banner.classList.remove('hidden'); }
    else if (solving) { banner.className = 'status-banner info'; banner.textContent = `正在使用 ${rec.model || '视觉模型'} 流式解题中…`; banner.classList.remove('hidden'); }
    else if (rec.status === 'uploaded' && !rec.answer) { banner.className = 'status-banner info'; banner.textContent = '截图已就绪，点击上方「快速解题」即可分析。'; banner.classList.remove('hidden'); }
    else banner.classList.add('hidden');

    if (rec.short_answer) { $('heroAnswer').classList.remove('hidden'); $('heroAnswerValue').innerHTML = renderLatexExpr(rec.short_answer); }
    else $('heroAnswer').classList.add('hidden');

    if (rec.reasoning) { $('reasoningBox').classList.remove('hidden'); $('reasoningContent').textContent = rec.reasoning; $('reasoningHint').textContent = `(${rec.reasoning.length} 字)`; }
    else $('reasoningBox').classList.add('hidden');

    $('answerContent').innerHTML = rec.answer ? renderMarkdown(rec.answer) : (solving ? '<p class="muted">等待模型首字输出…</p>' : '');

    const metrics = [];
    if (rec.model) metrics.push(`模型: ${rec.model}`);
    if (rec.first_token_ms) metrics.push(`首字: ${(rec.first_token_ms / 1000).toFixed(2)}s`);
    if (rec.elapsed_ms) metrics.push(`耗时: ${(rec.elapsed_ms / 1000).toFixed(2)}s`);
    if (rec.prompt_tokens || rec.completion_tokens) metrics.push(`Tokens: 入 ${rec.prompt_tokens || 0} / 出 ${rec.completion_tokens || 0}`);
    $('metricsBar').classList.toggle('hidden', metrics.length === 0);
    $('metricsBar').textContent = metrics.join('  ·  ');

    const fuList = $('followupList');
    if (!rec.follow_ups || rec.follow_ups.length === 0) {
      fuList.innerHTML = '<div class="muted">有不懂的步骤？在下方直接追问，AI 会结合原图继续讲解。</div>';
    } else {
      fuList.innerHTML = rec.follow_ups.map((m) => `
        <div class="fu-msg ${m.role}">
          <div class="fu-role">${m.role === 'user' ? '我的追问' : `AI 追答${m.model ? ' · ' + escapeHtml(m.model) : ''}`}</div>
          <div class="markdown-body">${m.content ? renderMarkdown(m.content) : '<span class="muted">思考中…</span>'}</div>
        </div>
      `).join('');
    }
  }

  // ===================== MODALS (PAIRING & BIDIRECTIONAL SYNC) =====================
  function renderPairModal() {
    if (!state.settings) return;
    $('pairServerName').textContent = state.settings.server_name || '-';
    const primaryIP = state.lanIPs[0] || '192.168.1.x';
    $('pairLanUrls').textContent = state.lanIPs.length ? state.lanIPs.map((ip) => `http://${ip}:${state.httpPort}`).join('\n') : `http://127.0.0.1:${state.httpPort}`;
    $('pairUdpPort').textContent = String(state.udpPort);
    $('pairPinCode').textContent = state.settings.pair_pin || '------';
    $('chkAutoPair').checked = !!state.settings.auto_pair;
    $('chkRequirePin').checked = !!state.settings.require_pin;
    $('phoneManualPairCmd').textContent = `su -c "sh /sdcard/QuickAgent.sh pair ${primaryIP}:${state.httpPort}${state.settings.require_pin ? ' ' + state.settings.pair_pin : ''}"`;

    const list = $('deviceList');
    if (state.devices.length === 0) {
      list.innerHTML = '<div class="muted">尚无已配对手机。请确保手机与电脑处于同一局域网并运行 QuickAgent.sh。</div>';
      return;
    }
    // Use clean text tags instead of extra status dots (strict single-dot rule!)
    list.innerHTML = state.devices.map((d) => `
      <div class="device-row">
        <div class="device-row-left">
          <span class="device-state-tag ${d.online ? 'on' : 'off'}">${d.online ? '在线' : '离线'}</span>
          <div>
            <strong>${escapeHtml(d.device_name)}</strong>
            <div class="muted mono">${escapeHtml(d.last_ip || '-')}${d.android_version ? ' · Android ' + escapeHtml(d.android_version) : ''} · 截图 ${d.capture_count || 0} 次</div>
          </div>
        </div>
        <div class="device-row-actions">
          ${d.online ? `<button class="btn-filled btn-xs" data-dev-host="${escapeHtml(d.device_id)}">托管</button>` : ''}
          ${d.online ? `<button class="btn-tonal btn-xs" data-dev-capture="${escapeHtml(d.device_id)}">截屏解题</button>` : ''}
          <button class="btn-danger-tonal btn-xs" data-dev-delete="${escapeHtml(d.device_id)}">解绑</button>
        </div>
      </div>
    `).join('');
  }

  function renderSettingsModal() {
    const s = state.editSettings;
    if (!s) return;
    $('setServerName').value = s.server_name || '';
    $('setDefaultMode').value = s.default_mode || 'solve';
    $('chkAutoSyncConfig').checked = !!s.auto_sync_config;
    $('chkAutoSolveUploads').checked = !!s.auto_solve_uploads;
    $('chkMirrorDirect').checked = !!s.mirror_direct_to_pc;

    if (!s.providers || s.providers.length === 0) {
      s.providers = [{ id: 'p1', name: '默认接口', base_url: 'https://api.openai.com/v1', api_key: '', model: 'gpt-4o', models: [], stream_usage: true }];
    }
    if (state.editProviderIdx >= s.providers.length) state.editProviderIdx = 0;

    $('providerTabs').innerHTML = s.providers.map((p, idx) => `
      <button class="prov-tab ${idx === state.editProviderIdx ? 'active' : ''}" data-prov-idx="${idx}">
        ${idx === s.active_provider ? '✓ ' : ''}${escapeHtml(p.name || `供应商 ${idx + 1}`)}
      </button>
    `).join('');

    const cur = s.providers[state.editProviderIdx];
    $('provName').value = cur.name || '';
    $('provBaseUrl').value = cur.base_url || '';
    $('provApiKey').value = cur.api_key || '';
    $('provModel').value = cur.model || '';
    $('provStreamUsage').checked = cur.stream_usage !== false;
    $('btnDeleteProvider').disabled = s.providers.length <= 1;

    renderModelPills();
  }

  function renderModelPills() {
    const cur = state.editSettings?.providers?.[state.editProviderIdx];
    if (!cur) return;
    const kw = ($('provModelFilter').value || '').trim().toLowerCase();
    const models = Array.from(new Set([cur.model, ...(cur.models || [])].filter(Boolean)));
    const filtered = kw ? models.filter((m) => m.toLowerCase().includes(kw)) : models;
    const grid = $('provModelPills');
    if (filtered.length === 0) {
      grid.innerHTML = '<span class="muted">暂无匹配模型，点击「拉取模型」获取完整列表</span>';
      return;
    }
    grid.innerHTML = filtered.slice(0, 80).map((m) =>
      `<button class="mpill ${m === cur.model ? 'active' : ''}" data-pick-model="${escapeHtml(m)}">${escapeHtml(m)}</button>`
    ).join('');
  }

  function syncCurrentProviderEdits() {
    if (!state.editSettings) return;
    const cur = state.editSettings.providers[state.editProviderIdx];
    if (cur) {
      cur.name = $('provName').value.trim();
      cur.base_url = $('provBaseUrl').value.trim();
      cur.api_key = $('provApiKey').value.trim();
      cur.model = $('provModel').value.trim();
      cur.stream_usage = $('provStreamUsage').checked;
    }
    state.editSettings.active_provider = state.editProviderIdx;
    state.editSettings.server_name = $('setServerName').value.trim();
    state.editSettings.default_mode = $('setDefaultMode').value;
    state.editSettings.auto_sync_config = $('chkAutoSyncConfig').checked;
    state.editSettings.auto_solve_uploads = $('chkAutoSolveUploads').checked;
    state.editSettings.mirror_direct_to_pc = $('chkMirrorDirect').checked;
  }

  // ===================== SSE & BOOTSTRAP =====================
  async function bootstrap() {
    const data = await api('/api/bootstrap');
    state.version = data.version;
    state.httpPort = data.http_port;
    state.udpPort = data.udp_port;
    state.lanIPs = data.lan_ips || [];
    state.settings = data.settings;
    state.devices = data.devices || [];
    state.stats = data.stats || state.stats;
    state.records = data.records || [];
    state.hosting = data.hosting || state.hosting;
    state.strokes = data.strokes || [];
    if (state.records.length > 0 && !state.selectedId) state.selectedId = state.records[0].id;
    renderHeader();
    renderHostingState();
    renderSidebar();
    renderDetail();
    requestAnimationFrame(() => {
      updateViewTabIndicator();
      updateRailIndicator();
      layoutPhoneStage();
    });
  }

  function connectSSE() {
    const es = new EventSource('/api/events');

    es.addEventListener('hosting_request', (ev) => {
      const { hosting, toast: msg } = JSON.parse(ev.data);
      if (hosting) state.hosting = hosting;
      renderHostingState();
      if (msg) toast(msg, 5500);
    });

    es.addEventListener('hosting_updated', (ev) => {
      const { hosting, strokes, toast: msg } = JSON.parse(ev.data);
      if (hosting) state.hosting = hosting;
      if (strokes) state.strokes = strokes;
      renderHostingState();
      if (msg) toast(msg);
    });

    es.addEventListener('record_created', (ev) => {
      const { record, stats, toast: msg } = JSON.parse(ev.data);
      if (stats) state.stats = stats;
      state.records = [record, ...state.records.filter((r) => r.id !== record.id)];
      if (record.source !== 'hosting-crop') state.selectedId = record.id;
      renderSidebar();
      renderDetail();
      if (state.drawerSolveRecordId === record.id) renderHostingSolveDrawer();
      if (msg) toast(msg);
    });

    es.addEventListener('record_updated', (ev) => {
      const { record, stats } = JSON.parse(ev.data);
      if (stats) state.stats = stats;
      const idx = state.records.findIndex((r) => r.id === record.id);
      if (idx >= 0) state.records[idx] = record;
      else state.records.unshift(record);
      renderSidebar();
      if (state.selectedId === record.id) renderDetail();
      if (state.drawerSolveRecordId === record.id) renderHostingSolveDrawer();
    });

    es.addEventListener('record_delta', (ev) => {
      const { id, content, reasoning } = JSON.parse(ev.data);
      const rec = state.records.find((r) => r.id === id);
      if (!rec) return;
      rec.answer = (rec.answer || '') + (content || '');
      rec.reasoning = (rec.reasoning || '') + (reasoning || '');
      if (state.selectedId === id) {
        if (rec.reasoning) {
          $('reasoningBox').classList.remove('hidden');
          $('reasoningContent').textContent = rec.reasoning;
          $('reasoningHint').textContent = `(${rec.reasoning.length} 字)`;
        }
        $('answerContent').innerHTML = renderMarkdown(rec.answer);
      }
      if (state.drawerSolveRecordId === id && state.drawerMode === 'solve') {
        if (rec.reasoning) {
          $('hsReasoningBox').classList.remove('hidden');
          $('hsReasoningContent').textContent = rec.reasoning;
          $('hsReasoningHint').textContent = `(${rec.reasoning.length} 字)`;
        }
        $('hsAnswerBody').innerHTML = renderMarkdown(rec.answer);
        const sb = $('hsScrollBody');
        if (sb.scrollHeight - sb.scrollTop - sb.clientHeight < 140) sb.scrollTop = sb.scrollHeight;
      }
    });

    es.addEventListener('followup_delta', (ev) => {
      const { record_id, followup_id, content } = JSON.parse(ev.data);
      const rec = state.records.find((r) => r.id === record_id);
      if (!rec || !rec.follow_ups) return;
      const msg = rec.follow_ups.find((m) => m.id === followup_id);
      if (!msg) return;
      msg.content = (msg.content || '') + (content || '');
      if (state.selectedId === record_id) renderDetail();
      if (state.drawerSolveRecordId === record_id) renderHostingSolveDrawer();
    });

    es.addEventListener('record_deleted', (ev) => {
      const { ids, stats } = JSON.parse(ev.data);
      if (stats) state.stats = stats;
      const rm = new Set(ids || []);
      state.records = state.records.filter((r) => !rm.has(r.id));
      rm.forEach((id) => state.batchSelected.delete(id));
      if (rm.has(state.selectedId)) state.selectedId = state.records[0]?.id || null;
      renderSidebar();
      renderDetail();
    });

    es.addEventListener('device_updated', (ev) => {
      const { devices, stats, toast: msg } = JSON.parse(ev.data);
      if (devices) state.devices = devices;
      if (stats) state.stats = stats;
      renderHeader();
      if (!$('pairModal').classList.contains('hidden')) renderPairModal();
      if (msg) toast(msg);
    });

    es.addEventListener('settings_updated', (ev) => {
      const { settings, toast: msg } = JSON.parse(ev.data);
      if (settings) {
        state.settings = settings;
        renderHeader();
        if (!$('pairModal').classList.contains('hidden')) renderPairModal();
        if (!$('settingsModal').classList.contains('hidden')) {
          state.editSettings = JSON.parse(JSON.stringify(settings));
          renderSettingsModal();
        }
      }
      if (msg) toast(msg);
    });

    es.addEventListener('toast', (ev) => toast(JSON.parse(ev.data).message));
  }

  // ===================== ACTIONS =====================
  async function triggerSolve(mode, customPrompt = '', recordId = null, modelSelId = 'quickModelSelect') {
    const id = recordId || state.selectedId;
    if (!id) return;
    const ov = getSelectedModelFrom(modelSelId);
    try {
      await api(`/api/records/${encodeURIComponent(id)}/solve`, {
        method: 'POST',
        body: JSON.stringify({ mode, prompt: customPrompt, provider_id: ov.provider_id, model: ov.model }),
      });
    } catch (e) { toast('启动解题失败：' + e.message); }
  }

  async function uploadFile(file) {
    if (!file || !file.type.startsWith('image/')) return toast('请选择图片文件');
    const reader = new FileReader();
    reader.onload = async () => {
      try {
        const ov = getSelectedModelFrom('quickModelSelect');
        const autoSolve = state.settings ? !!state.settings.auto_solve_uploads : true;
        const mode = (state.settings && state.settings.default_mode) || 'solve';
        await api('/api/records/upload', {
          method: 'POST',
          body: JSON.stringify({
            image_base64: reader.result,
            mode: mode === 'upload_only' ? 'solve' : mode,
            auto_solve: autoSolve,
            provider_id: ov.provider_id,
            model: ov.model,
          }),
        });
        switchView('records');
        toast(autoSolve ? '图片已上传，正在快速解题…' : '图片已保存到记录列表');
      } catch (e) { toast('上传失败：' + e.message); }
    };
    reader.readAsDataURL(file);
  }

  async function remoteCapture(deviceId, autoSolve) {
    const dev = deviceId ? state.devices.find((d) => d.device_id === deviceId) : state.devices.find((d) => d.online);
    if (!dev) return toast('当前没有在线的已配对手机');
    toast(`正在远程截取 ${dev.device_name} 屏幕…`);
    try {
      await api(`/api/devices/${encodeURIComponent(dev.device_id)}/capture`, {
        method: 'POST',
        body: JSON.stringify({ auto_solve: autoSolve, mode: (state.settings && state.settings.default_mode) || 'solve' }),
      });
      switchView('records');
    } catch (e) { toast('远程截屏失败：' + e.message); }
  }

  async function startHostingFromPC(deviceId = '') {
    try {
      const res = await api('/api/hosting/start', { method: 'POST', body: JSON.stringify({ device_id: deviceId }) });
      if (res.hosting) state.hosting = res.hosting;
      switchView('hosting');
      renderHostingState();
      toast('已启动手机超清托管');
    } catch (e) {
      toast('发起托管失败：' + e.message);
    }
  }

  async function patchCurrentRecord(patch) {
    if (!state.selectedId) return;
    try { await api(`/api/records/${encodeURIComponent(state.selectedId)}`, { method: 'PATCH', body: JSON.stringify(patch) }); }
    catch (e) { toast('保存失败：' + e.message); }
  }

  function applyZoom() {
    const img = $('previewImage');
    if (state.zoom === 1) { img.style.width = ''; img.style.maxWidth = '100%'; img.style.maxHeight = '100%'; }
    else { img.style.maxWidth = 'none'; img.style.maxHeight = 'none'; img.style.width = `${Math.round(img.naturalWidth * state.zoom)}px`; }
  }

  function enterCropMode() {
    state.cropMode = true; state.cropRect = null; state.zoom = 1; applyZoom();
    $('cropToolbar').classList.remove('hidden'); $('imageWrapper').classList.add('crop-active'); $('cropSelection').classList.add('hidden');
  }
  function exitCropMode() {
    state.cropMode = false; state.cropRect = null; state.draggingCrop = false;
    $('cropToolbar').classList.add('hidden'); $('imageWrapper').classList.remove('crop-active'); $('cropSelection').classList.add('hidden');
  }

  async function submitCrop(asNew) {
    const rec = getSelectedRecord();
    if (!rec || !state.cropRect || state.cropRect.w < 12 || state.cropRect.h < 12) return toast('请先拖动框选足够大的区域');
    const img = $('previewImage');
    const sx = Math.max(0, Math.round(state.cropRect.x * (img.naturalWidth / img.clientWidth)));
    const sy = Math.max(0, Math.round(state.cropRect.y * (img.naturalHeight / img.clientHeight)));
    const sw = Math.min(img.naturalWidth - sx, Math.round(state.cropRect.w * (img.naturalWidth / img.clientWidth)));
    const sh = Math.min(img.naturalHeight - sy, Math.round(state.cropRect.h * (img.naturalHeight / img.clientHeight)));
    const c = document.createElement('canvas'); c.width = sw; c.height = sh;
    c.getContext('2d').drawImage(img, sx, sy, sw, sh, 0, 0, sw, sh);
    try {
      const res = await api(`/api/records/${encodeURIComponent(rec.id)}/crop`, {
        method: 'POST', body: JSON.stringify({ image_base64: c.toDataURL('image/png'), as_new: asNew, auto_solve: true, mode: 'solve' }),
      });
      exitCropMode();
      if (res.record) state.selectedId = res.record.id;
    } catch (e) { toast('裁剪失败：' + e.message); }
  }

  // ===================== EVENT BINDING =====================
  function bindEvents() {
    // Segmented view switcher
    document.querySelectorAll('[data-view]').forEach((b) => b.addEventListener('click', () => {
      closePopovers();
      switchView(b.dataset.view);
    }));

    // Popovers
    $('btnStreamPopover').addEventListener('click', (e) => { e.stopPropagation(); togglePopover('streamPopover', 'btnStreamPopover'); });
    $('btnThemeStudio').addEventListener('click', (e) => { e.stopPropagation(); togglePopover('themePopover', 'btnThemeStudio'); });
    document.addEventListener('click', (e) => {
      if (!e.target.closest('.m3-popover') && !e.target.closest('#btnStreamPopover') && !e.target.closest('#btnThemeStudio')) {
        closePopovers();
      }
    });

    // Native Pin Always-on-Top
    $('btnPinWindow').addEventListener('click', async () => {
      try {
        const res = await api('/api/desktop/pin', { method: 'POST', body: '{}' });
        state.topmost = !!res.topmost;
        $('btnPinWindow').classList.toggle('active', state.topmost);
        toast(state.topmost ? '窗口已置顶' : '已取消窗口置顶');
      } catch (_) {}
    });

    // Theme Studio Controls
    sysDarkQuery.addEventListener('change', () => { if (state.themeMode === 'system') applyAppearance(true); });
    document.querySelectorAll('[data-theme-mode]').forEach((b) => {
      b.addEventListener('click', () => {
        state.themeMode = b.dataset.themeMode;
        localStorage.setItem('qa_theme_mode', state.themeMode);
        applyAppearance(true);
      });
    });
    document.querySelectorAll('[data-accent-pick]').forEach((b) => {
      b.addEventListener('click', () => {
        state.accent = b.dataset.accentPick;
        localStorage.setItem('qa_accent', state.accent);
        applyAppearance(false);
      });
    });
    document.querySelectorAll('[data-frame-style]').forEach((b) => {
      b.addEventListener('click', () => {
        state.frameStyle = b.dataset.frameStyle;
        localStorage.setItem('qa_frame_style', state.frameStyle);
        applyAppearance(false);
      });
    });
    $('chkMotionSmooth').addEventListener('change', (e) => {
      state.motion = e.target.checked ? 'full' : 'reduced';
      localStorage.setItem('qa_motion', state.motion);
      applyAppearance(false);
    });

    // Display Mode & Native Zoom
    document.querySelectorAll('[data-display-mode]').forEach((b) => {
      b.addEventListener('click', () => applyDisplayMode(b.dataset.displayMode));
    });
    $('btnExitZen').addEventListener('click', () => applyDisplayMode('fit'));
    $('rngNativeZoom').value = String(state.nativeZoom);
    $('valNativeZoom').textContent = `${state.nativeZoom}%`;
    $('rngNativeZoom').addEventListener('input', (e) => {
      state.nativeZoom = Number(e.target.value);
      localStorage.setItem('qa_native_zoom', String(state.nativeZoom));
      $('valNativeZoom').textContent = `${state.nativeZoom}%`;
      updateStreamChipLabel();
      layoutPhoneStage();
    });

    // Ctrl+Wheel smooth zoom in native mode
    $('phoneZone').addEventListener('wheel', (e) => {
      if (!e.ctrlKey || !state.hosting.active) return;
      e.preventDefault();
      if (state.displayMode !== 'native') applyDisplayMode('native');
      const delta = e.deltaY < 0 ? 10 : -10;
      state.nativeZoom = Math.max(50, Math.min(200, state.nativeZoom + delta));
      localStorage.setItem('qa_native_zoom', String(state.nativeZoom));
      $('rngNativeZoom').value = String(state.nativeZoom);
      $('valNativeZoom').textContent = `${state.nativeZoom}%`;
      updateStreamChipLabel();
      layoutPhoneStage();
    }, { passive: false });

    // Demo Scene Interactive Tabs
    $('demoTabs').addEventListener('click', (e) => {
      const btn = e.target.closest('[data-pick-scene]');
      if (!btn) return;
      setDemoScene(Number(btn.dataset.pickScene));
      restartDemoCycle();
    });

    // Escape key: exit zen mode / close popovers & modals
    window.addEventListener('keydown', (e) => {
      if (e.key !== 'Escape') return;
      if (state.displayMode === 'zen') { applyDisplayMode('fit'); return; }
      closePopovers();
      ['sendTextModal', 'pairModal', 'settingsModal', 'lightbox'].forEach((id) => $(id).classList.add('hidden'));
    });

    // Global uploads & paste
    $('fileUploadInput').addEventListener('change', (e) => { if (e.target.files[0]) uploadFile(e.target.files[0]); e.target.value = ''; });
    $('welcomeUploadInput').addEventListener('change', (e) => { if (e.target.files[0]) uploadFile(e.target.files[0]); e.target.value = ''; });
    window.addEventListener('paste', (e) => {
      const items = e.clipboardData?.items || [];
      for (const item of items) {
        if (item.type.startsWith('image/')) { e.preventDefault(); uploadFile(item.getAsFile()); break; }
      }
    });
    let dragCounter = 0;
    window.addEventListener('dragenter', (e) => { e.preventDefault(); dragCounter++; $('dropOverlay').classList.remove('hidden'); });
    window.addEventListener('dragover', (e) => e.preventDefault());
    window.addEventListener('dragleave', () => { dragCounter = Math.max(0, dragCounter - 1); if (dragCounter === 0) $('dropOverlay').classList.add('hidden'); });
    window.addEventListener('drop', (e) => { e.preventDefault(); dragCounter = 0; $('dropOverlay').classList.add('hidden'); if (e.dataTransfer?.files?.[0]) uploadFile(e.dataTransfer.files[0]); });

    // Hosting Approval Modal
    $('btnApproveHosting').addEventListener('click', async () => {
      try {
        const res = await api('/api/hosting/approve', { method: 'POST', body: JSON.stringify({ request_id: state.pendingHostingReqId || '' }) });
        if (res.hosting) state.hosting = res.hosting;
        $('hostingRequestModal').classList.add('hidden');
        switchView('hosting');
        renderHostingState();
      } catch (e) { toast('同意失败：' + e.message); }
    });
    $('btnRejectHosting').addEventListener('click', async () => {
      await api('/api/hosting/reject', { method: 'POST', body: '{}' }).catch(() => {});
      $('hostingRequestModal').classList.add('hidden');
    });

    // Stream Sliders & Presets
    let cfgDebounce = null;
    const pushHostingConfig = (immediate = false) => {
      const fps = Number($('rngFps').value);
      const quality = Number($('rngQuality').value);
      const scale = Number($('rngScale').value) / 100;
      $('valFps').textContent = `${fps} FPS`;
      $('valQuality').textContent = `${quality}%`;
      $('valScale').textContent = `${Math.round(scale * 100)}%`;
      if (state.hosting) state.hosting.config = { fps, quality, scale };
      syncStreamPresetHighlight({ fps, quality, scale });
      updateStreamChipLabel();
      clearTimeout(cfgDebounce);
      const send = () => api('/api/hosting/config', { method: 'POST', body: JSON.stringify({ fps, quality, scale }) }).catch(() => {});
      if (immediate) send();
      else cfgDebounce = setTimeout(send, 140);
    };
    $('rngFps').addEventListener('input', () => pushHostingConfig(false));
    $('rngQuality').addEventListener('input', () => pushHostingConfig(false));
    $('rngScale').addEventListener('input', () => pushHostingConfig(false));

    document.querySelectorAll('[data-stream-preset]').forEach((b) => {
      b.addEventListener('click', () => {
        const pr = STREAM_PRESETS[b.dataset.streamPreset];
        if (!pr) return;
        $('rngFps').value = String(pr.fps);
        $('rngQuality').value = String(pr.quality);
        $('rngScale').value = String(Math.round(pr.scale * 100));
        pushHostingConfig(true);
      });
    });

    // Single Idle Primary CTA: Start Hosting if online, else open Pairing Sheet
    $('btnEmptyStartHosting').addEventListener('click', () => {
      const online = state.devices.find((d) => d.online);
      if (online) startHostingFromPC(online.device_id);
      else openPair();
    });
    $('btnStopHostingPC').addEventListener('click', async () => {
      await api('/api/hosting/stop', { method: 'POST', body: '{}' }).catch(() => {});
      state.strokes = [];
      redrawBrushCanvas();
    });

    // Periodic refresh of measured FPS & actual frame size (handles phone screen rotation!)
    setInterval(async () => {
      if (state.hosting.active) {
        try {
          const data = await api('/api/hosting/state');
          if (data.hosting) {
            state.hosting = data.hosting;
            renderUnifiedStatus();
            const img = $('hostingImg');
            const key = `${img.naturalWidth}x${img.naturalHeight}`;
            if (key !== state.lastAspectKey && img.naturalWidth > 20) {
              state.lastAspectKey = key;
              layoutPhoneStage();
            }
          }
        } catch (_) {}
      }
    }, 1800);

    // ResizeObserver keeps phone frame pixel-perfect at all times
    $('hostingImg').addEventListener('load', () => {
      state.lastAspectKey = `${$('hostingImg').naturalWidth}x${$('hostingImg').naturalHeight}`;
      layoutPhoneStage();
    });
    if (window.ResizeObserver) {
      new ResizeObserver(() => {
        layoutPhoneStage();
        updateViewTabIndicator();
      }).observe($('phoneZone'));
    }
    window.addEventListener('resize', () => { layoutPhoneStage(); updateViewTabIndicator(); });

    // Side Tool Rail
    document.querySelectorAll('[data-host-tool]').forEach((b) => {
      b.addEventListener('click', () => setHostTool(b.dataset.hostTool));
    });

    // Hardware Keys Rail & Native Send-Text Modal
    document.querySelectorAll('[data-phone-key]').forEach((b) => {
      b.addEventListener('click', () => {
        api('/api/hosting/key', { method: 'POST', body: JSON.stringify({ key_name: b.dataset.phoneKey }) }).catch((e) => toast(e.message));
      });
    });
    $('btnSendPhoneText').addEventListener('click', () => {
      $('phoneTextInput').value = '';
      $('sendTextModal').classList.remove('hidden');
      setTimeout(() => $('phoneTextInput').focus(), 40);
    });
    const confirmSendText = () => {
      const txt = $('phoneTextInput').value.trim();
      if (!txt) return;
      $('sendTextModal').classList.add('hidden');
      api('/api/hosting/key', { method: 'POST', body: JSON.stringify({ text: txt }) })
        .then(() => toast('已发送文本到手机'))
        .catch((e) => toast(e.message));
    };
    $('btnConfirmSendText').addEventListener('click', confirmSendText);
    $('phoneTextInput').addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); confirmSendText(); } });

    // Brush Panel Controls
    $('brushColors').addEventListener('click', (e) => {
      const sw = e.target.closest('[data-color]');
      if (!sw) return;
      state.brushColor = sw.dataset.color;
      state.brushEraser = false;
      $('btnBrushEraser').classList.remove('active-eraser');
      $('brushCustomColor').value = state.brushColor;
      $('brushColors').querySelectorAll('.cswatch').forEach((s) => s.classList.toggle('active', s === sw));
    });
    $('brushCustomColor').addEventListener('input', (e) => {
      state.brushColor = e.target.value;
      state.brushEraser = false;
      $('btnBrushEraser').classList.remove('active-eraser');
    });
    $('brushWidthRange').addEventListener('input', (e) => {
      state.brushWidth = Number(e.target.value);
      $('brushWidthVal').textContent = `${state.brushWidth}px`;
    });
    $('btnBrushEraser').addEventListener('click', () => {
      state.brushEraser = !state.brushEraser;
      $('btnBrushEraser').classList.toggle('active-eraser', state.brushEraser);
    });
    $('btnBrushUndo').addEventListener('click', () => {
      state.strokes.pop();
      redrawBrushCanvas();
      sendBrushEvent({ type: 'undo' });
    });
    $('btnBrushClear').addEventListener('click', () => {
      state.strokes = [];
      redrawBrushCanvas();
      sendBrushEvent({ type: 'clear' });
    });

    // Pointer Interaction on Hosted Screen Canvas
    const canvas = $('brushCanvas');
    canvas.addEventListener('pointerdown', (e) => {
      if (!state.hosting.active) return;
      closePopovers();
      canvas.setPointerCapture(e.pointerId);
      syncBrushCanvasSize();
      const pos = canvasNormCoords(e);

      if (state.hostTool === 'touch') {
        state.touchDown = true;
        sendTouch({ action: 'down', x: pos.x, y: pos.y });
        return;
      }

      if (state.hostTool === 'brush') {
        const ref = Math.min(pos.rect.width, pos.rect.height) || 360;
        const normW = Math.max(0.004, state.brushWidth / ref);
        const st = {
          id: 'st_' + Date.now() + '_' + Math.floor(Math.random() * 1000),
          color: state.brushColor,
          width: normW,
          eraser: state.brushEraser,
          points: [{ x: pos.x, y: pos.y }],
        };
        state.activeStroke = st;
        state.brushPendingPts = [];
        redrawBrushCanvas();
        sendBrushEvent({
          type: 'start', stroke_id: st.id, color: st.color, width: st.width, eraser: st.eraser,
          points: [{ x: pos.x, y: pos.y }],
        });
        return;
      }

      state.hostSelecting = true;
      state.hostSelStart = pos;
      state.hostSelRect = { x: pos.px, y: pos.py, w: 0, h: 0 };
      const box = $('hostSelectionBox');
      box.classList.remove('hidden');
      const labels = { screenshot: '截图进剪贴板', ocr: '提取文字', solve: '快速解题', translate: '快速翻译' };
      $('hostSelectionLabel').textContent = labels[state.hostTool] || '框选';
      updateHostSelectionBox();
    });

    canvas.addEventListener('pointermove', (e) => {
      if (!state.hosting.active) return;
      const pos = canvasNormCoords(e);

      if (state.hostTool === 'touch' && state.touchDown) {
        const now = performance.now();
        if (now - state.lastTouchSend >= 16) {
          state.lastTouchSend = now;
          sendTouch({ action: 'move', x: pos.x, y: pos.y });
        }
        return;
      }

      if (state.hostTool === 'brush' && state.activeStroke) {
        const pt = { x: pos.x, y: pos.y };
        state.activeStroke.points.push(pt);
        state.brushPendingPts.push(pt);
        redrawBrushCanvas();
        if (!state.brushFlushTimer) {
          state.brushFlushTimer = setTimeout(() => {
            state.brushFlushTimer = null;
            flushBrushMove();
          }, 18);
        }
        return;
      }

      if (state.hostSelecting && state.hostSelStart) {
        state.hostSelRect = {
          x: Math.min(state.hostSelStart.px, pos.px),
          y: Math.min(state.hostSelStart.py, pos.py),
          w: Math.abs(pos.px - state.hostSelStart.px),
          h: Math.abs(pos.py - state.hostSelStart.py),
        };
        updateHostSelectionBox();
      }
    });

    const endPointer = (e) => {
      if (!state.hosting.active) return;
      const pos = canvasNormCoords(e);

      if (state.hostTool === 'touch' && state.touchDown) {
        state.touchDown = false;
        sendTouch({ action: 'up', x: pos.x, y: pos.y });
        return;
      }

      if (state.hostTool === 'brush' && state.activeStroke) {
        if (state.brushFlushTimer) { clearTimeout(state.brushFlushTimer); state.brushFlushTimer = null; }
        flushBrushMove();
        const finished = state.activeStroke;
        state.strokes.push(finished);
        state.activeStroke = null;
        redrawBrushCanvas();
        sendBrushEvent({ type: 'end', stroke_id: finished.id });
        return;
      }

      if (state.hostSelecting) {
        state.hostSelecting = false;
        $('hostSelectionBox').classList.add('hidden');
        const r = state.hostSelRect;
        const rect = pos.rect;
        if (r && r.w >= 14 && r.h >= 14 && rect.width > 0 && rect.height > 0) {
          handleHostedSelectionDone({
            x: Math.max(0, r.x / rect.width),
            y: Math.max(0, r.y / rect.height),
            w: Math.min(1, r.w / rect.width),
            h: Math.min(1, r.h / rect.height),
          });
        }
      }
    };
    canvas.addEventListener('pointerup', endPointer);
    canvas.addEventListener('pointercancel', endPointer);

    function updateHostSelectionBox() {
      const r = state.hostSelRect;
      if (!r) return;
      const box = $('hostSelectionBox');
      box.style.left = `${r.x}px`;
      box.style.top = `${r.y}px`;
      box.style.width = `${r.w}px`;
      box.style.height = `${r.h}px`;
    }

    // Hosting Right Drawer Controls
    $('btnCloseDrawer').addEventListener('click', closeHostDrawer);
    $('btnDrawerOpenRecord').addEventListener('click', () => {
      if (state.drawerSolveRecordId) {
        state.selectedId = state.drawerSolveRecordId;
        switchView('records');
        renderSidebar();
        renderDetail();
      }
    });
    $('trLangChips').addEventListener('click', (e) => {
      const btn = e.target.closest('[data-lang]');
      if (!btn) return;
      state.translateLang = btn.dataset.lang;
      $('trLangChips').querySelectorAll('[data-lang]').forEach((b) => b.classList.toggle('active', b === btn));
      if (state.lastTranslateImg) runHostedTranslate(state.lastTranslateImg, state.translateLang);
    });
    $('btnCopyTrans').addEventListener('click', async () => {
      const txt = $('trResultBody').dataset.rawText || $('trResultBody').textContent;
      await copyTextReliable(txt);
      toast('已复制译文到剪贴板');
    });
    $('btnCopyOcrAgain').addEventListener('click', async () => {
      await copyTextReliable($('ocrResultTextarea').value);
      toast('已复制文字到剪贴板');
    });
    document.querySelectorAll('[data-hs-mode]').forEach((btn) => {
      btn.addEventListener('click', () => triggerSolve(btn.dataset.hsMode, '', state.drawerSolveRecordId, 'hostingModelSelect'));
    });
    $('btnHsStop').addEventListener('click', async () => {
      if (state.drawerSolveRecordId) await api(`/api/records/${encodeURIComponent(state.drawerSolveRecordId)}/stop`, { method: 'POST' });
    });
    $('btnHsCopyAns').addEventListener('click', async () => {
      const rec = state.records.find((r) => r.id === state.drawerSolveRecordId);
      if (rec) { await copyTextReliable(rec.short_answer || rec.answer || ''); toast('已复制核心答案'); }
    });
    $('btnHsCopyAll').addEventListener('click', async () => {
      const rec = state.records.find((r) => r.id === state.drawerSolveRecordId);
      if (rec) { await copyTextReliable(rec.answer || ''); toast('已复制完整解答'); }
    });
    const sendHsFollowup = async () => {
      const q = $('hsFollowupInput').value.trim();
      if (!q || !state.drawerSolveRecordId) return;
      $('hsFollowupInput').value = '';
      const ov = getSelectedModelFrom('hostingModelSelect');
      await api(`/api/records/${encodeURIComponent(state.drawerSolveRecordId)}/followup`, {
        method: 'POST', body: JSON.stringify({ question: q, provider_id: ov.provider_id, model: ov.model }),
      }).catch((e) => toast(e.message));
    };
    $('btnHsSendFollowup').addEventListener('click', sendHsFollowup);
    $('hsFollowupInput').addEventListener('keydown', (e) => { if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); sendHsFollowup(); } });

    // Modals
    $('btnExportAll').addEventListener('click', () => { window.location.href = '/api/records/export'; });
    const openPair = () => { closePopovers(); renderPairModal(); $('pairModal').classList.remove('hidden'); };
    const openSettings = () => {
      closePopovers();
      state.editSettings = JSON.parse(JSON.stringify(state.settings));
      state.editProviderIdx = state.editSettings.active_provider || 0;
      $('provModelFilter').value = '';
      renderSettingsModal();
      $('settingsModal').classList.remove('hidden');
    };
    $('btnOpenPair').addEventListener('click', openPair);
    $('btnOpenSettings').addEventListener('click', openSettings);
    $('btnWelcomeSettings').addEventListener('click', openSettings);
    document.querySelectorAll('[data-close-modal]').forEach((b) => b.addEventListener('click', () => $(b.dataset.closeModal).classList.add('hidden')));
    document.querySelectorAll('.modal-backdrop').forEach((bd) => {
      bd.addEventListener('click', (e) => { if (e.target === bd && bd.id !== 'hostingRequestModal') bd.classList.add('hidden'); });
    });

    // Pair modal events
    const savePairToggles = async () => {
      try {
        state.settings = await api('/api/settings', { method: 'PUT', body: JSON.stringify({ ...state.settings, auto_pair: $('chkAutoPair').checked, require_pin: $('chkRequirePin').checked }) });
        renderPairModal(); toast('配对策略已更新');
      } catch (e) { toast(e.message); }
    };
    $('chkAutoPair').addEventListener('change', savePairToggles);
    $('chkRequirePin').addEventListener('change', savePairToggles);
    $('btnRotatePin').addEventListener('click', async () => {
      const res = await api('/api/settings/rotate-pin', { method: 'POST' });
      state.settings.pair_pin = res.pair_pin; renderPairModal(); toast('已刷新配对码');
    });
    $('btnCopyStartCmd').addEventListener('click', async () => { await copyTextReliable($('phoneStartCmd').textContent); toast('已复制启动命令'); });
    $('btnCopyPairCmd').addEventListener('click', async () => { await copyTextReliable($('phoneManualPairCmd').textContent); toast('已复制手动配对命令'); });
    $('deviceList').addEventListener('click', async (e) => {
      const hostBtn = e.target.closest('[data-dev-host]');
      if (hostBtn) { $('pairModal').classList.add('hidden'); startHostingFromPC(hostBtn.dataset.devHost); return; }
      const capBtn = e.target.closest('[data-dev-capture]');
      if (capBtn) { $('pairModal').classList.add('hidden'); remoteCapture(capBtn.dataset.devCapture, true); return; }
      const delBtn = e.target.closest('[data-dev-delete]');
      if (delBtn) { await api(`/api/devices/${encodeURIComponent(delBtn.dataset.devDelete)}`, { method: 'DELETE' }); toast('已解除设备配对'); }
    });

    // Bidirectional Sync Buttons
    $('btnSyncPull').addEventListener('click', async () => {
      try {
        const res = await api('/api/sync/providers/pull', { method: 'POST', body: '{}' });
        state.settings = res.settings;
        state.editSettings = JSON.parse(JSON.stringify(res.settings));
        renderSettingsModal(); renderHeader();
        toast(`已从 ${res.device_name || '手机'} 拉取模型配置`);
      } catch (e) { toast('拉取失败：' + e.message); }
    });
    $('btnSyncPush').addEventListener('click', async () => {
      syncCurrentProviderEdits();
      try {
        state.settings = await api('/api/settings', { method: 'PUT', body: JSON.stringify(state.editSettings) });
        const res = await api('/api/sync/providers/push', { method: 'POST', body: '{}' });
        toast(`已推送供应商配置到 ${res.device_name || '手机'}`);
      } catch (e) { toast('推送失败：' + e.message); }
    });
    $('btnSyncBi').addEventListener('click', async () => {
      syncCurrentProviderEdits();
      try {
        state.settings = await api('/api/settings', { method: 'PUT', body: JSON.stringify(state.editSettings) });
        const res = await api('/api/sync/providers/bidirectional', { method: 'POST', body: '{}' });
        state.settings = res.settings;
        state.editSettings = JSON.parse(JSON.stringify(res.settings));
        renderSettingsModal(); renderHeader();
        toast(`已与 ${res.device_name || '手机'} 完成双向同步`);
      } catch (e) { toast('双向同步失败：' + e.message); }
    });

    // Provider Presets & Editor
    document.querySelectorAll('[data-preset]').forEach((btn) => {
      btn.addEventListener('click', () => {
        syncCurrentProviderEdits();
        const pr = PROVIDER_PRESETS[btn.dataset.preset];
        state.editSettings.providers.push({
          id: 'prov_' + Date.now(), name: pr.name, base_url: pr.base_url,
          api_key: '', model: pr.model, models: [...pr.models], stream_usage: true,
        });
        state.editProviderIdx = state.editSettings.providers.length - 1;
        state.editSettings.active_provider = state.editProviderIdx;
        renderSettingsModal();
      });
    });
    $('btnAddProvider').addEventListener('click', () => {
      syncCurrentProviderEdits();
      state.editSettings.providers.push({
        id: 'prov_' + Date.now(), name: `自定义接口 ${state.editSettings.providers.length + 1}`,
        base_url: 'https://api.openai.com/v1', api_key: '', model: '', models: [], stream_usage: true,
      });
      state.editProviderIdx = state.editSettings.providers.length - 1;
      state.editSettings.active_provider = state.editProviderIdx;
      renderSettingsModal();
    });
    $('providerTabs').addEventListener('click', (e) => {
      const tab = e.target.closest('[data-prov-idx]');
      if (!tab) return;
      syncCurrentProviderEdits();
      state.editProviderIdx = Number(tab.dataset.provIdx);
      state.editSettings.active_provider = state.editProviderIdx;
      renderSettingsModal();
    });
    $('btnDeleteProvider').addEventListener('click', () => {
      if (state.editSettings.providers.length <= 1) return;
      state.editSettings.providers.splice(state.editProviderIdx, 1);
      state.editProviderIdx = Math.max(0, state.editProviderIdx - 1);
      state.editSettings.active_provider = state.editProviderIdx;
      renderSettingsModal();
    });
    $('provModelFilter').addEventListener('input', renderModelPills);
    $('provModelPills').addEventListener('click', (e) => {
      const pill = e.target.closest('[data-pick-model]');
      if (!pill) return;
      const m = pill.dataset.pickModel;
      $('provModel').value = m;
      state.editSettings.providers[state.editProviderIdx].model = m;
      renderModelPills();
    });
    $('btnFetchModels').addEventListener('click', async () => {
      syncCurrentProviderEdits();
      const cur = state.editSettings.providers[state.editProviderIdx];
      $('btnFetchModels').disabled = true; $('btnFetchModels').textContent = '拉取中…';
      try {
        const res = await api('/api/providers/models', { method: 'POST', body: JSON.stringify(cur) });
        cur.models = res.models || [];
        if (!cur.model && cur.models.length > 0) cur.model = cur.models[0];
        renderSettingsModal();
        toast(`成功拉取 ${cur.models.length} 个模型`);
      } catch (e) { toast('拉取模型失败：' + e.message); }
      finally { $('btnFetchModels').disabled = false; $('btnFetchModels').textContent = '拉取模型'; }
    });
    $('btnSaveSettings').addEventListener('click', async () => {
      syncCurrentProviderEdits();
      try {
        state.settings = await api('/api/settings', { method: 'PUT', body: JSON.stringify(state.editSettings) });
        $('settingsModal').classList.add('hidden');
        renderHeader();
        toast('设置已保存');
      } catch (e) { toast('保存失败：' + e.message); }
    });

    // Records View events
    $('searchInput').addEventListener('input', (e) => { state.query = e.target.value; renderSidebar(); });
    $('filterPills').addEventListener('click', (e) => {
      const btn = e.target.closest('[data-filter]'); if (!btn) return;
      state.filter = btn.dataset.filter;
      $('filterPills').querySelectorAll('[data-filter]').forEach((b) => b.classList.toggle('active', b === btn));
      renderSidebar();
    });
    $('tagFilterRow').addEventListener('click', (e) => { const b = e.target.closest('[data-tag-filter]'); if (b) { state.tagFilter = b.dataset.tagFilter; renderSidebar(); } });
    $('btnBatchToggle').addEventListener('click', () => { state.batchMode = !state.batchMode; state.batchSelected.clear(); $('btnBatchToggle').classList.toggle('active', state.batchMode); renderSidebar(); });
    $('batchSelectAll').addEventListener('change', (e) => { state.batchSelected.clear(); if (e.target.checked) filteredRecords().forEach((r) => state.batchSelected.add(r.id)); renderSidebar(); });
    $('btnBatchExport').addEventListener('click', () => {
      if (state.batchSelected.size === 0) return toast('请先勾选需要导出的记录');
      window.location.href = `/api/records/export?ids=${encodeURIComponent(Array.from(state.batchSelected).join(','))}`;
    });
    $('btnBatchDelete').addEventListener('click', async () => {
      if (state.batchSelected.size === 0 || !confirm(`确定删除选中的 ${state.batchSelected.size} 条记录？`)) return;
      await api('/api/records/batch-delete', { method: 'POST', body: JSON.stringify({ ids: Array.from(state.batchSelected) }) });
      state.batchSelected.clear(); toast('已批量删除');
    });
    $('recordList').addEventListener('click', async (e) => {
      const favBtn = e.target.closest('[data-fav-id]');
      if (favBtn) { e.stopPropagation(); const r = state.records.find((x) => x.id === favBtn.dataset.favId); if (r) await api(`/api/records/${encodeURIComponent(r.id)}`, { method: 'PATCH', body: JSON.stringify({ favorite: !r.favorite }) }); return; }
      const chk = e.target.closest('[data-batch-id]');
      if (chk) { e.stopPropagation(); if (chk.checked) state.batchSelected.add(chk.dataset.batchId); else state.batchSelected.delete(chk.dataset.batchId); $('batchCount').textContent = state.batchSelected.size; return; }
      const card = e.target.closest('[data-rec-id]');
      if (card) { state.selectedId = card.dataset.recId; renderSidebar(); renderDetail(); }
    });

    document.querySelectorAll('[data-solve-mode]').forEach((b) => b.addEventListener('click', () => triggerSolve(b.dataset.solveMode, $('customPromptInput').value.trim())));
    $('btnCustomSolve').addEventListener('click', () => triggerSolve('solve', $('customPromptInput').value.trim()));
    $('customPromptInput').addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); triggerSolve('solve', $('customPromptInput').value.trim()); } });
    $('btnStopSolve').addEventListener('click', async () => { if (state.selectedId) await api(`/api/records/${encodeURIComponent(state.selectedId)}/stop`, { method: 'POST' }); });
    $('btnCopyAnswer').addEventListener('click', async () => { const r = getSelectedRecord(); if (r) { await copyTextReliable(r.short_answer || r.answer || ''); toast('已复制答案'); } });
    $('btnCopyMarkdown').addEventListener('click', async () => { const r = getSelectedRecord(); if (r) { await copyTextReliable(r.answer || ''); toast('已复制全文'); } });

    const sendFollowUp = async () => {
      const q = $('followupInput').value.trim(); if (!q || !state.selectedId) return;
      $('followupInput').value = '';
      const ov = getSelectedModelFrom('quickModelSelect');
      await api(`/api/records/${encodeURIComponent(state.selectedId)}/followup`, { method: 'POST', body: JSON.stringify({ question: q, provider_id: ov.provider_id, model: ov.model }) }).catch((e) => toast(e.message));
    };
    $('btnSendFollowup').addEventListener('click', sendFollowUp);
    $('followupInput').addEventListener('keydown', (e) => { if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); sendFollowUp(); } });

    $('recTitleInput').addEventListener('change', () => patchCurrentRecord({ title: $('recTitleInput').value }));
    $('recNoteInput').addEventListener('change', () => patchCurrentRecord({ note: $('recNoteInput').value }));
    $('btnRecFav').addEventListener('click', () => { const r = getSelectedRecord(); if (r) patchCurrentRecord({ favorite: !r.favorite }); });
    $('btnRecExport').addEventListener('click', () => { const r = getSelectedRecord(); if (r) window.location.href = `/api/records/export?ids=${encodeURIComponent(r.id)}`; });
    $('btnRecDelete').addEventListener('click', async () => { const r = getSelectedRecord(); if (r && confirm(`确定删除「${r.title}」？`)) { await api(`/api/records/${encodeURIComponent(r.id)}`, { method: 'DELETE' }); toast('记录已删除'); } });

    const addTag = (tag) => { const r = getSelectedRecord(); tag = tag.trim(); if (r && tag) patchCurrentRecord({ tags: Array.from(new Set([...(r.tags || []), tag])) }); };
    $('tagInput').addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); addTag($('tagInput').value); $('tagInput').value = ''; } });
    document.querySelectorAll('.qtag').forEach((b) => b.addEventListener('click', () => addTag(b.dataset.tag)));
    $('recTagChips').addEventListener('click', (e) => { const rm = e.target.closest('[data-remove-tag]'); const r = getSelectedRecord(); if (rm && r) patchCurrentRecord({ tags: (r.tags || []).filter((t) => t !== rm.dataset.removeTag) }); });

    $('btnZoomIn').addEventListener('click', () => { state.zoom = Math.min(3, state.zoom + 0.25); applyZoom(); });
    $('btnZoomOut').addEventListener('click', () => { state.zoom = Math.max(0.4, state.zoom - 0.25); applyZoom(); });
    $('btnZoomReset').addEventListener('click', () => { state.zoom = 1; applyZoom(); });
    $('btnLightbox').addEventListener('click', () => { const r = getSelectedRecord(); if (r) { $('lightboxImg').src = r.image_url; $('lightbox').classList.remove('hidden'); } });
    $('lightbox').addEventListener('click', () => $('lightbox').classList.add('hidden'));

    $('btnCropToggle').addEventListener('click', () => state.cropMode ? exitCropMode() : enterCropMode());
    $('btnCropCancel').addEventListener('click', exitCropMode);
    $('btnCropSolveNew').addEventListener('click', () => submitCrop(true));
    $('btnCropReplaceSolve').addEventListener('click', () => submitCrop(false));

    const wrapper = $('imageWrapper');
    wrapper.addEventListener('mousedown', (e) => {
      if (!state.cropMode) return;
      const rect = wrapper.getBoundingClientRect();
      state.draggingCrop = true; state.cropStart = { x: e.clientX - rect.left, y: e.clientY - rect.top };
      state.cropRect = { x: state.cropStart.x, y: state.cropStart.y, w: 0, h: 0 };
      $('cropSelection').classList.remove('hidden'); updateRecCropBox();
    });
    window.addEventListener('mousemove', (e) => {
      if (!state.draggingCrop) return;
      const rect = wrapper.getBoundingClientRect();
      const cx = Math.max(0, Math.min(rect.width, e.clientX - rect.left));
      const cy = Math.max(0, Math.min(rect.height, e.clientY - rect.top));
      state.cropRect = { x: Math.min(state.cropStart.x, cx), y: Math.min(state.cropStart.y, cy), w: Math.abs(cx - state.cropStart.x), h: Math.abs(cy - state.cropStart.y) };
      updateRecCropBox();
    });
    window.addEventListener('mouseup', () => { state.draggingCrop = false; });
    function updateRecCropBox() {
      const el = $('cropSelection'); if (!state.cropRect) return;
      el.style.left = `${state.cropRect.x}px`; el.style.top = `${state.cropRect.y}px`;
      el.style.width = `${state.cropRect.w}px`; el.style.height = `${state.cropRect.h}px`;
    }
  }

  // --- Boot ---
  applyAppearance(true);
  applyDisplayMode(state.displayMode === 'zen' ? 'fit' : state.displayMode);
  bindEvents();
  setDemoScene(0);
  restartDemoCycle();
  initDesktopBridge();
  bootstrap().then(connectSSE).catch((e) => toast('初始化失败：' + e.message));
})();
