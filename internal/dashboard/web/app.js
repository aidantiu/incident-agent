/* gitops.ymnwri.com dashboard v3: eight tabs over /api/*. null means unknown and renders as an em dash.
   Server text is only ever written with textContent / append(string) / attributes, never innerHTML. */
(() => {
  "use strict";

  const POLL_MS = 15000;
  const STALE_MS = 60000;
  const LAG_MS = 90000; // snapshot generated_at behind the server clock by more than this
  const FETCH_TIMEOUT_MS = 10000;
  const DASH = "\u2014";
  const SVGNS = "http://www.w3.org/2000/svg";
  const TABS = ["overview", "cluster", "delivery", "service", "logs", "security", "agent", "checks"];
  const TAB_LABEL = {
    overview: "Overview",
    cluster: "Cluster",
    delivery: "Delivery",
    service: "Service",
    logs: "Logs",
    security: "Security",
    agent: "Agent",
    checks: "Checks",
  };

  const $ = (sel, root = document) => root.querySelector(sel);
  const byId = (id) => document.getElementById(id);

  /* ---------- value helpers ---------- */

  const isNum = (v) => typeof v === "number" && Number.isFinite(v);
  const numOrNull = (v) => (isNum(v) ? v : null);
  const strOrNull = (v) => (typeof v === "string" && v !== "" ? v : null);
  const boolOrNull = (v) => (typeof v === "boolean" ? v : null);
  const obj = (v) => (v && typeof v === "object" && !Array.isArray(v) ? v : {});
  const arr = (v) => (Array.isArray(v) ? v : null);
  const fixed = (v, d) => (isNum(v) ? v.toFixed(d) : null);
  const int = (v) => (isNum(v) ? Math.round(v).toLocaleString("en-US") : null);
  const clamp01 = (v) => Math.min(1, Math.max(0, v));
  const orDash = (v) => (v === null || v === undefined ? DASH : v);

  function h(tag, cls, kids) {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (kids !== undefined && kids !== null) {
      if (Array.isArray(kids)) e.append(...kids);
      else e.append(kids);
    }
    return e;
  }

  function setText(el, text) {
    if (el) el.textContent = text == null ? DASH : text;
  }

  /* Big number with an optional muted unit. text === null renders the em dash. */
  function setVal(el, text, unit, tone) {
    if (!el) return;
    el.textContent = "";
    if (text == null) {
      el.textContent = DASH;
      el.classList.add("null");
      delete el.dataset.tone;
      return;
    }
    el.classList.remove("null");
    el.append(text);
    if (unit) el.append(h("span", "unit", unit));
    if (tone) el.dataset.tone = tone;
    else delete el.dataset.tone;
  }
  /* f = {text, unit} | null */
  const setF = (el, f, tone) => (f ? setVal(el, f.text, f.unit, tone) : setVal(el, null));

  const setDot = (el, s) => {
    if (el) el.dataset.s = s || "off";
  };

  function setPill(el, text, tone) {
    if (!el) return;
    el.textContent = text == null ? DASH : text;
    el.dataset.tone = text == null ? "off" : tone || "off";
  }

  /* frac in 0..1 (clamped) or null */
  function setBar(el, frac, tone) {
    if (!el) return;
    el.firstElementChild.style.transform = "scaleX(" + (isNum(frac) ? clamp01(frac) : 0) + ")";
    if (isNum(frac) && tone) el.dataset.tone = tone;
    else delete el.dataset.tone;
  }

  function parseTime(s) {
    if (typeof s !== "string") return null;
    const t = Date.parse(s);
    return Number.isNaN(t) ? null : t;
  }

  function dur(sec, withSec) {
    if (!isNum(sec) || sec < 0) return null;
    sec = Math.floor(sec);
    const d = Math.floor(sec / 86400);
    const hh = Math.floor((sec % 86400) / 3600);
    const m = Math.floor((sec % 3600) / 60);
    const s = sec % 60;
    if (d) return d + "d " + hh + "h";
    if (hh) return hh + "h " + m + "m";
    if (m) return withSec ? m + "m " + s + "s" : m + "m";
    return s + "s";
  }
  const ago = (ms) => (dur(ms / 1000, true) || "0s") + " ago";
  const utcStamp = (ms) => new Date(ms).toISOString().slice(0, 16).replace("T", " ") + "Z";
  const mdHm = (ms) => new Date(ms).toISOString().slice(5, 16).replace("T", " ");
  const hms = (ms) => new Date(ms).toISOString().slice(11, 19);

  /* Time element that keeps counting: kind "ago" ("3h 5m ago") or "dur" ("3h 5m"). */
  function relTime(ms, kind) {
    const el = h("span");
    if (ms === null) {
      el.textContent = DASH;
      return el;
    }
    el.dataset.rel = String(ms);
    el.dataset.relKind = kind;
    el.dataset.tip = utcStamp(ms) + " UTC";
    el.textContent = relText(ms, kind);
    return el;
  }
  function relText(ms, kind) {
    const t = dur((Date.now() - ms) / 1000);
    return t === null ? DASH : kind === "ago" ? t + " ago" : t;
  }

  /* ---------- formatters: value -> {text, unit} ---------- */

  const errText = (p) => (p === 0 ? "0.00" : p < 0.01 ? "<0.01" : p.toFixed(2));
  const fPct = (v) => ({ text: v.toFixed(1), unit: "%" });
  const fTemp = (v) => ({ text: v.toFixed(1), unit: "\u00b0C" });
  const fRps = (v) => ({ text: v.toFixed(2), unit: "req/s" });
  const fErr = (p) => ({ text: errText(p), unit: "%" }); // p in percent
  const fMs = (ms) => (ms >= 1000 ? { text: (ms / 1000).toFixed(2), unit: "s" } : { text: String(Math.round(ms)), unit: "ms" });
  const fBps = (v) => {
    const units = ["bit/s", "kb/s", "Mb/s", "Gb/s"];
    let i = 0;
    while (v >= 1000 && i < units.length - 1) {
      v /= 1000;
      i++;
    }
    return { text: v >= 100 ? v.toFixed(0) : v.toFixed(1), unit: units[i] };
  };
  const joinF = (f) => (f.unit === "%" || f.unit === "\u00b0C" ? f.text + f.unit : f.text + " " + f.unit);
  const scaleSeries = (s, k) =>
    Array.isArray(s) ? s.map((p) => (Array.isArray(p) ? [p[0], isNum(p[1]) ? p[1] * k : null] : p)) : null;
  function lastVal(series) {
    if (!Array.isArray(series)) return null;
    for (let i = series.length - 1; i >= 0; i--) {
      const p = series[i];
      if (Array.isArray(p) && isNum(p[1])) return p[1];
    }
    return null;
  }
  function maxVal(series) {
    if (!Array.isArray(series)) return null;
    let m = null;
    for (const p of series) if (Array.isArray(p) && isNum(p[1]) && (m === null || p[1] > m)) m = p[1];
    return m;
  }

  /* ---------- tooltip: any element with data-tip ---------- */

  const tip = byId("tip");
  let tipTarget = null;
  let tipTimer = 0;
  let mouse = { x: 0, y: 0 };

  function placeTip(x, y) {
    const tw = tip.offsetWidth;
    const th = tip.offsetHeight;
    const left = Math.min(Math.max(8, x + 14), window.innerWidth - tw - 8);
    let top = y + 18;
    if (top + th > window.innerHeight - 8) top = Math.max(8, y - th - 12);
    tip.style.left = left + "px";
    tip.style.top = top + "px";
  }
  function showTip(text, x, y) {
    tip.textContent = text;
    tip.hidden = false;
    placeTip(x, y);
  }
  function hideTip() {
    clearTimeout(tipTimer);
    tip.hidden = true;
  }
  document.addEventListener("pointerover", (e) => {
    if (!(e.target instanceof Element) || e.target.closest("[data-tip-self]")) return;
    const t = e.target.closest("[data-tip]");
    if (t === tipTarget) return;
    tipTarget = t;
    hideTip();
    mouse = { x: e.clientX, y: e.clientY };
    if (t && t.dataset.tip) tipTimer = setTimeout(() => showTip(t.dataset.tip, mouse.x, mouse.y), 250);
  });
  document.addEventListener("pointermove", (e) => {
    mouse = { x: e.clientX, y: e.clientY };
    if (!tip.hidden && tipTarget) placeTip(e.clientX, e.clientY);
  });
  document.addEventListener("pointerout", (e) => {
    if (!e.relatedTarget) {
      tipTarget = null;
      hideTip();
    }
  });
  window.addEventListener("scroll", hideTip, true);

  /* ---------- sparklines and charts (inline SVG) ---------- */

  const svgEl = (name, attrs) => {
    const n = document.createElementNS(SVGNS, name);
    for (const k in attrs) n.setAttribute(k, attrs[k]);
    return n;
  };
  const seriesObserver = new ResizeObserver((entries) => {
    for (const e of entries) drawSeries(e.target);
  });

  function initSeries(el) {
    if (!el || el._init) return;
    el._init = true;
    el.setAttribute("data-tip-self", "");
    seriesObserver.observe(el);
    el.addEventListener("pointermove", (ev) => seriesHover(el, ev));
    el.addEventListener("pointerleave", () => seriesLeave(el));
    el.addEventListener("pointercancel", () => seriesLeave(el));
  }

  /* series: [[unix_s, value|null], ...]
     opts: {fmt(v) -> {text,unit}, zero, ref, refLabel, label, axes} */
  function setSeries(el, series, opts) {
    if (!el) return;
    initSeries(el);
    const pts = Array.isArray(series)
      ? series.filter((p) => Array.isArray(p) && isNum(p[0])).map((p) => [p[0], isNum(p[1]) ? p[1] : null])
      : [];
    el._s = { pts, opts: opts || {} };
    drawSeries(el);
  }

  function drawSeries(el) {
    const st = el._s;
    el.textContent = "";
    if (!st) return;
    const w = Math.round(el.clientWidth);
    const hgt = Math.round(el.clientHeight);
    const { pts, opts } = st;
    const axes = !!opts.axes;
    const vals = pts.filter((p) => p[1] !== null);
    st.vals = vals;
    st.scale = null;
    el.dataset.empty = vals.length < 2 ? "1" : "0";
    if (!w || !hgt) return;
    const fmt = opts.fmt || ((v) => ({ text: String(v), unit: "" }));

    const svg = svgEl("svg", { width: w, height: hgt, viewBox: "0 0 " + w + " " + hgt, role: "img" });
    el.append(svg);
    const padT = axes ? 10 : 4;
    const padB = axes ? 22 : 4;
    const padL = axes ? 0 : 3;
    const padR = axes ? 6 : 3;
    const plotH = hgt - padB;

    if (vals.length < 2) {
      svg.append(svgEl("line", { class: axes ? "gl" : "base", x1: 0, x2: w, y1: plotH, y2: plotH }));
      svg.setAttribute("aria-label", (opts.label || "series") + ": no data");
      return;
    }

    let lo = Infinity;
    let hi = -Infinity;
    for (const p of vals) {
      if (p[1] < lo) lo = p[1];
      if (p[1] > hi) hi = p[1];
    }
    const dataLo = lo;
    const dataHi = hi;
    if (opts.zero) lo = Math.min(lo, 0);
    if (isNum(opts.ref)) {
      lo = Math.min(lo, opts.ref);
      hi = Math.max(hi, opts.ref);
    }
    if (hi - lo < 1e-12) {
      const m = Math.abs(hi) > 1e-12 ? Math.abs(hi) * 0.1 : 1;
      hi += m;
      if (!opts.zero) lo -= m;
    } else if (axes) {
      hi += (hi - lo) * 0.08;
      if (!opts.zero) lo -= (hi - lo) * 0.08;
    }
    const t0 = pts[0][0];
    const t1 = pts[pts.length - 1][0];
    const span = t1 - t0 || 1;
    const x = (t) => padL + ((t - t0) / span) * (w - padL - padR);
    const y = (v) => padT + (1 - (v - lo) / (hi - lo)) * (plotH - padT);
    st.scale = { x, y, t0, span, w, hgt, plotH, padL, padR };

    const labels = [];
    if (axes) {
      for (const frac of [0, 0.5, 1]) {
        const v = lo + (hi - lo) * frac;
        const yy = y(v).toFixed(1);
        svg.append(svgEl("line", { class: "gl", x1: 0, x2: w, y1: yy, y2: yy }));
        if (frac > 0) {
          const t = svgEl("text", { class: "ax", x: 0, y: (y(v) - 5).toFixed(1) });
          t.textContent = joinF(fmt(v));
          labels.push(t);
        }
      }
      const hours = Math.round(span / 3600);
      for (const [anchor, xx, label] of [
        ["start", 0, hours ? "-" + hours + "h" : ""],
        ["middle", w / 2, hours > 1 ? "-" + hours / 2 + "h" : ""],
        ["end", w - padR, "now"],
      ]) {
        if (!label) continue;
        const t = svgEl("text", { class: "ax", x: xx, y: hgt - 4, "text-anchor": anchor });
        t.textContent = label;
        labels.push(t);
      }
    }
    if (isNum(opts.ref)) {
      const yr = y(opts.ref).toFixed(1);
      svg.append(svgEl("line", { class: "ref", x1: 0, x2: w, y1: yr, y2: yr }));
      if (axes && opts.refLabel) {
        const t = svgEl("text", { class: "ax reflab", x: w - padR, y: (y(opts.ref) - 5).toFixed(1), "text-anchor": "end" });
        t.textContent = opts.refLabel;
        labels.push(t);
      }
    }

    // Break the line at null gaps.
    let line = "";
    let area = "";
    let seg = [];
    const flush = () => {
      if (seg.length === 1) line += "M" + seg[0][0].toFixed(1) + " " + seg[0][1].toFixed(1) + "h0.01";
      else if (seg.length > 1) {
        const d = seg.map((q, i) => (i ? "L" : "M") + q[0].toFixed(1) + " " + q[1].toFixed(1)).join("");
        line += d;
        const base = plotH.toFixed(1);
        area += d + "L" + seg[seg.length - 1][0].toFixed(1) + " " + base + "L" + seg[0][0].toFixed(1) + " " + base + "Z";
      }
      seg = [];
    };
    for (const p of pts) {
      if (p[1] === null) flush();
      else seg.push([x(p[0]), y(p[1])]);
    }
    flush();
    if (area) svg.append(svgEl("path", { class: "ar", d: area }));
    svg.append(svgEl("path", { class: "ln", d: line }));
    const last = vals[vals.length - 1];
    svg.append(svgEl("circle", { class: "end", cx: x(last[0]).toFixed(1), cy: y(last[1]).toFixed(1), r: 2.5 }));
    svg.append(...labels);
    svg.setAttribute(
      "aria-label",
      (opts.label || "series") + ", last 6 hours: now " + joinF(fmt(last[1])) + ", min " + joinF(fmt(dataLo)) + ", max " + joinF(fmt(dataHi))
    );
  }

  function seriesHover(el, ev) {
    const st = el._s;
    const svg = el.firstElementChild;
    if (!st || !st.scale || !svg || st.vals.length < 2) return;
    const r = el.getBoundingClientRect();
    const px = ev.clientX - r.left;
    const { x, y, scale } = { x: st.scale.x, y: st.scale.y, scale: st.scale };
    let best = st.vals[0];
    let bd = Infinity;
    for (const p of st.vals) {
      const d = Math.abs(x(p[0]) - px);
      if (d < bd) {
        bd = d;
        best = p;
      }
    }
    for (const n of svg.querySelectorAll(".cur, .curd")) n.remove();
    const cx = x(best[0]).toFixed(1);
    svg.append(
      svgEl("line", { class: "cur", x1: cx, x2: cx, y1: 0, y2: scale.plotH }),
      svgEl("circle", { class: "curd", cx, cy: y(best[1]).toFixed(1), r: 3 })
    );
    const f = (st.opts.fmt || ((v) => ({ text: String(v), unit: "" })))(best[1]);
    showTip(new Date(best[0] * 1000).toISOString().slice(11, 16) + " UTC  " + joinF(f), ev.clientX, ev.clientY);
  }
  function seriesLeave(el) {
    hideTip();
    const svg = el.firstElementChild;
    if (svg) for (const n of svg.querySelectorAll(".cur, .curd")) n.remove();
  }

  /* A titled chart panel: header label + current value, then the chart box. */
  function chartPanel(label) {
    const val = h("span", "val md", DASH);
    val.classList.add("null");
    const box = h("div", "chartbox");
    const panel = h("section", "panel chart-p", [
      h("header", "ph", [h("h2", "meta", label), h("span", "ph-r", val)]),
      h("div", "pb", box),
    ]);
    return { panel, box, val };
  }

  /* ---------- rings-free gauges and shared small renderers ---------- */

  const HEALTH_TONE = { Healthy: "ok", Progressing: "info", Degraded: "err", Suspended: "warn", Missing: "warn", Unknown: "off" };
  const SYNC_TONE = { Synced: "ok", OutOfSync: "warn" };
  const PHASE_TONE = { Healthy: "ok", Progressing: "info", Paused: "warn", Degraded: "err" };

  function dotCell(tone, label, extra) {
    const s = h("span", "cell");
    const d = h("i", "dot");
    d.dataset.s = tone || "off";
    s.append(d, label == null ? DASH : label);
    if (extra) s.append(extra);
    return s;
  }
  const td = (kids, cls) => h("td", cls || "", kids);
  const tdText = (text, cls) => td(text == null ? DASH : text, cls);
  function setEmpty(table, emptyEl, rowsLen, text) {
    const none = rowsLen === 0 || rowsLen === null;
    table.hidden = none;
    emptyEl.hidden = !none;
    if (none) emptyEl.textContent = rowsLen === null ? DASH : text;
  }

  /* ---------- Overview ---------- */

  function renderNode(n) {
    n = obj(n);
    const ready = boolOrNull(n.ready);
    setText(byId("node-name"), strOrNull(n.name));
    setDot(byId("node-dot"), ready === null ? "off" : ready ? "ok" : "err");
    setPill(byId("node-ready"), ready === null ? null : ready ? "Ready" : "Not ready", ready ? "ok" : "err");

    const cpu = numOrNull(n.cpu_pct);
    const mem = numOrNull(n.mem_pct);
    const budget = numOrNull(n.mem_budget_pct) > 0 ? n.mem_budget_pct : null;
    const disk = numOrNull(n.disk_pct);
    const series = obj(n.series);

    const cpuTone = cpu === null ? null : cpu >= 90 ? "err" : cpu >= 75 ? "warn" : null;
    setVal(byId("n-cpu"), fixed(cpu, 1), "%", cpuTone);
    setBar(byId("n-cpu-bar"), cpu === null ? null : cpu / 100, cpuTone);
    const peak = maxVal(series.cpu_pct);
    setText(byId("n-cpu-sub"), "6h peak " + (peak === null ? DASH : peak.toFixed(1) + "%"));

    const memTone = mem === null ? null : mem >= 95 ? "err" : budget !== null && mem > budget ? "warn" : null;
    setVal(byId("n-mem"), fixed(mem, 1), "%", memTone);
    setBar(byId("n-mem-bar"), mem === null ? null : mem / 100, memTone);
    const mark = byId("n-mem-mark");
    mark.hidden = budget === null;
    if (budget !== null) mark.style.left = clamp01(budget / 100) * 100 + "%";
    setText(byId("n-mem-sub"), "budget " + (budget === null ? DASH : budget.toFixed(0) + "%"));

    const diskTone = disk === null ? null : disk >= 90 ? "err" : disk >= 80 ? "warn" : null;
    setVal(byId("n-disk"), fixed(disk, 1), "%", diskTone);
    setBar(byId("n-disk-bar"), disk === null ? null : disk / 100, diskTone);
    setText(byId("n-disk-sub"), "free " + (disk === null ? DASH : (100 - disk).toFixed(1) + "%"));

    const temp = numOrNull(n.temp_c);
    setText(byId("n-temp"), temp === null ? null : temp.toFixed(1) + " \u00b0C");
    setText(byId("n-uptime"), dur(numOrNull(n.uptime_s)));
    setText(byId("n-pods"), int(numOrNull(n.pods_running)));

    setSeries(byId("sp-cpu"), series.cpu_pct, { fmt: fPct, label: "Node CPU" });
    setSeries(byId("sp-mem"), series.mem_pct, { fmt: fPct, ref: budget, label: "Node memory" });
    const cl = lastVal(series.cpu_pct);
    const ml = lastVal(series.mem_pct);
    setText(byId("sp-cpu-v"), cl === null ? null : joinF(fPct(cl)));
    setText(byId("sp-mem-v"), ml === null ? null : joinF(fPct(ml)));
  }

  function renderEnv(root, e) {
    e = obj(e);
    const f = (k) => $('[data-f="' + k + '"]', root);
    const phase = strOrNull(e.rollout_phase);
    const tone = phase ? PHASE_TONE[phase] || "off" : "off";
    setDot(f("dot"), tone);
    setPill(f("phase"), phase, tone);
    const image = strOrNull(e.image);
    setText(f("image"), image);
    f("image").dataset.tip = image || "";
    const cw = numOrNull(e.canary_weight);
    setText(f("canary"), cw === null ? null : cw + "%");

    const series = obj(e.series);
    const rps = numOrNull(e.rps);
    setF(f("rps"), rps === null ? null : fRps(rps));
    const err = numOrNull(e.err_ratio);
    setF(f("err"), err === null ? null : fErr(err * 100), err !== null && err >= 0.05 ? "err" : err !== null && err >= 0.01 ? "warn" : null);
    const p95 = numOrNull(e.p95_s);
    setF(f("p95"), p95 === null ? null : fMs(p95 * 1000));

    const name = root.dataset.env;
    setSeries(f("sp-rps"), series.rps, { fmt: fRps, label: name + " requests per second" });
    setSeries(f("sp-err"), scaleSeries(series.err_ratio, 100), { fmt: fErr, zero: true, label: name + " 5xx ratio" });
    setSeries(f("sp-p95"), scaleSeries(series.p95_s, 1000), { fmt: fMs, label: name + " p95 latency" });

    const slo = numOrNull(e.slo_budget_remaining);
    const sloTone = slo === null ? null : slo >= 0.5 ? "ok" : slo >= 0.2 ? "warn" : "err";
    setVal(f("slo"), slo === null ? null : Math.round(slo * 100).toString(), "%", sloTone === "ok" ? null : sloTone);
    setBar(f("slo-bar"), slo, sloTone);
  }

  function envsByName(envs) {
    const m = {};
    if (Array.isArray(envs)) for (const e of envs) if (e && typeof e.name === "string") m[e.name] = e;
    return m;
  }

  /* Selected environment (header picker): Overview panel and Service tab follow it. */
  const ENVS = ["staging", "prod"];
  let ENV = (() => {
    try {
      const v = localStorage.getItem("env");
      if (ENVS.includes(v)) return v;
    } catch (_) {}
    return "staging";
  })();
  let lastEnvs = {};

  /* Header picker: a button showing the selected env + a listbox with both envs and their status dots. */
  function renderEnvPicker() {
    const tone = (name) => {
      const phase = strOrNull(obj(lastEnvs[name]).rollout_phase);
      return phase ? PHASE_TONE[phase] || "off" : "off";
    };
    for (const li of document.querySelectorAll("#env-list li")) {
      const name = li.dataset.env;
      const phase = strOrNull(obj(lastEnvs[name]).rollout_phase);
      li.setAttribute("aria-selected", String(name === ENV));
      setDot($(".dot", li), tone(name));
      $(".ph-t", li).textContent = phase || DASH;
    }
    byId("env-cur").textContent = ENV;
    setDot($(".dot", byId("env-btn")), tone(ENV));
    const phase = strOrNull(obj(lastEnvs[ENV]).rollout_phase);
    byId("env-btn").dataset.tip = "Environment \u00b7 " + ENV + " \u00b7 " + (phase || DASH);
  }

  const pickerBtn = byId("env-btn");
  const pickerList = byId("env-list");
  let pickerIdx = 0;
  function pickerOpts() {
    return [...pickerList.children];
  }
  function pickerMark(i) {
    const opts = pickerOpts();
    pickerIdx = (i + opts.length) % opts.length;
    opts.forEach((o, k) => o.setAttribute("data-active", k === pickerIdx ? "1" : "0"));
    pickerList.setAttribute("aria-activedescendant", opts[pickerIdx].id);
  }
  function pickerOpen() {
    pickerList.hidden = false;
    pickerBtn.setAttribute("aria-expanded", "true");
    pickerMark(ENVS.indexOf(ENV));
    pickerList.focus();
  }
  function pickerClose(refocus) {
    pickerList.hidden = true;
    pickerBtn.setAttribute("aria-expanded", "false");
    pickerList.removeAttribute("aria-activedescendant");
    if (refocus) pickerBtn.focus();
  }
  function pickerChoose(name) {
    setEnv(name);
    history.replaceState(null, "", hashFor(tab));
    pickerClose(true);
  }
  function initPicker() {
    pickerBtn.addEventListener("click", () => (pickerList.hidden ? pickerOpen() : pickerClose(true)));
    pickerBtn.addEventListener("keydown", (e) => {
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        if (pickerList.hidden) pickerOpen();
      }
    });
    pickerList.addEventListener("keydown", (e) => {
      if (e.key === "ArrowDown") pickerMark(pickerIdx + 1);
      else if (e.key === "ArrowUp") pickerMark(pickerIdx - 1);
      else if (e.key === "Home") pickerMark(0);
      else if (e.key === "End") pickerMark(pickerOpts().length - 1);
      else if (e.key === "Enter" || e.key === " ") pickerChoose(pickerOpts()[pickerIdx].dataset.env);
      else if (e.key === "Escape") pickerClose(true);
      else if (e.key === "Tab") pickerClose(false);
      else return;
      e.preventDefault();
      e.stopPropagation();
    });
    pickerList.addEventListener("click", (e) => {
      const li = e.target instanceof Element ? e.target.closest("li") : null;
      if (li) pickerChoose(li.dataset.env);
    });
    pickerList.addEventListener("pointermove", (e) => {
      const li = e.target instanceof Element ? e.target.closest("li") : null;
      if (li) pickerMark(pickerOpts().indexOf(li));
    });
    document.addEventListener("pointerdown", (e) => {
      if (!pickerList.hidden && e.target instanceof Node && !byId("env-picker").contains(e.target)) pickerClose(false);
    });
    pickerList.addEventListener("focusout", (e) => {
      if (!pickerList.hidden && !byId("env-picker").contains(e.relatedTarget)) pickerClose(false);
    });
  }
  function renderEnvPanel() {
    const root = byId("env-panel");
    root.dataset.env = ENV;
    $('[data-f="name"]', root).textContent = ENV;
    renderEnv(root, lastEnvs[ENV]);
    renderEnvPicker();
  }
  function renderOverviewEnvs(envs) {
    lastEnvs = envsByName(envs);
    renderEnvPanel();
  }
  function setEnv(name) {
    if (!ENVS.includes(name)) return;
    ENV = name;
    try {
      localStorage.setItem("env", name);
    } catch (_) {}
    renderEnvPanel();
    if (sources.service.data) guard("service", () => renderService(sources.service.data));
  }
  /* Hash for a tab: logs filters and the environment (when not the default) live in its query. */
  function hashFor(t) {
    const p = new URLSearchParams();
    if (t === "logs") {
      if (LOG.ns !== "all") p.set("ns", LOG.ns);
      if (LOG.level !== "any") p.set("level", LOG.level);
      if (LOG.q) p.set("q", LOG.q);
      if (LOG.range !== "1h") p.set("range", LOG.range);
    }
    if (ENV !== "staging") p.set("env", ENV);
    const s = p.toString();
    return "#" + t + (s ? "?" + s : "");
  }

  function renderOverviewApps(apps) {
    const ul = byId("apps");
    ul.textContent = "";
    const one = (text) => {
      const li = h("li", "empty", text);
      ul.append(li);
    };
    if (!Array.isArray(apps)) {
      one(DASH);
      setPill(byId("apps-sum"), null);
      return;
    }
    if (apps.length === 0) {
      one("No applications reported");
      setPill(byId("apps-sum"), "0", "off");
      return;
    }
    let ok = 0;
    let bad = false;
    const frag = document.createDocumentFragment();
    for (const a of apps) {
      const app = obj(a);
      const isOk = app.sync === "Synced" && app.health === "Healthy";
      if (isOk) ok++;
      if (app.health === "Degraded" || app.health === "Missing") bad = true;
      const li = h("li");
      const nm = h("span", "nm", strOrNull(app.name) || DASH);
      nm.dataset.tip = strOrNull(app.name) || "";
      const st = (label, tones) => {
        const s = h("span", "st");
        const d = h("i", "dot");
        const l = strOrNull(label);
        d.dataset.s = l ? tones[l] || "off" : "off";
        s.append(d, l || DASH);
        return s;
      };
      li.append(nm, st(app.sync, SYNC_TONE), st(app.health, HEALTH_TONE));
      frag.append(li);
    }
    ul.append(frag);
    setPill(byId("apps-sum"), ok + " / " + apps.length + " ok", ok === apps.length ? "ok" : bad ? "err" : "warn");
  }

  const SEV_TONE = { critical: "err", warning: "warn", info: "info" };

  function renderAlerts(alerts) {
    const body = byId("alerts");
    const empty = byId("alerts-empty");
    body.textContent = "";
    const list = arr(alerts);
    setEmpty(byId("alerts-table"), empty, list === null ? null : list.length, "No active alerts");
    if (list === null) {
      setPill(byId("alerts-sum"), null);
      return;
    }
    if (list.length === 0) {
      setPill(byId("alerts-sum"), "0 firing", "ok");
      return;
    }
    let worst = "info";
    const frag = document.createDocumentFragment();
    for (const a of list) {
      const al = obj(a);
      const sev = strOrNull(al.severity);
      const tone = sev ? SEV_TONE[sev] || "off" : "off";
      if (tone === "err") worst = "err";
      else if (tone === "warn" && worst !== "err") worst = "warn";
      const sevSpan = h("span", "sev");
      const d = h("i", "dot");
      d.dataset.s = tone;
      sevSpan.append(d, sev || DASH);
      const name = strOrNull(al.name);
      const ns = strOrNull(al.namespace);
      const tdName = td(name || DASH, "an");
      tdName.dataset.tip = name || "";
      const tdNs = td(ns || DASH, "ns");
      tdNs.dataset.tip = ns || "";
      const since = parseTime(al.since);
      frag.append(
        h("tr", "", [
          td(sevSpan),
          tdName,
          tdNs,
          td(since === null ? DASH : relTime(since, "dur"), "r"),
          tdText(int(numOrNull(al.count)), "r"),
        ])
      );
    }
    body.append(frag);
    setPill(byId("alerts-sum"), list.length + " firing", worst);
  }

  /* Agent panel (Overview and Agent tab share this builder). */
  function buildAgent(root, dotId, stateId) {
    const r = { dot: byId(dotId), state: byId(stateId) };
    const val = (cls) => h("div", "val " + cls, DASH);
    const kv = (label, node) => h("div", "", [h("dt", "meta", label), h("dd", "", node)]);
    r.version = h("span", "mono", DASH);
    r.onetap = h("span", "pill", DASH);
    r.tokens = h("span", "num", DASH);
    root.append(
      h("dl", "kv kv-3", [kv("Version", r.version), kv("One-tap", r.onetap), kv("Tokens 24h", r.tokens)])
    );
    const tile = (label, key) => {
      r[key] = val("lg");
      return h("div", "tile", [h("div", "meta", label), r[key]]);
    };
    root.append(
      h("div", "tiles", [tile("Analysed", "analysed"), tile("Degraded", "degraded"), tile("Published", "created"), tile("Publish failed", "failed")])
    );
    const tap = (label, tone, key) => {
      r[key] = h("span", "num", DASH);
      const d = h("i", "dot");
      d.dataset.s = tone;
      return h("div", "tap", [d, h("span", "meta", label), r[key]]);
    };
    root.append(
      h("div", "taps", [h("div", "meta", "Taps"), tap("Approved", "ok", "tapOk"), tap("Ignored", "info", "tapIg"), tap("Refused", "warn", "tapRe")])
    );
    r.incWhen = h("span", "meta muted", DASH);
    r.incBody = h("div", "inc-b", h("span", "muted", DASH));
    root.append(h("div", "incident", [h("div", "inc-h", [h("span", "meta", "Last incident"), r.incWhen]), r.incBody]));
    return r;
  }

  function fillAgent(r, a) {
    a = obj(a);
    const up = boolOrNull(a.up);
    setDot(r.dot, up === null ? "off" : up ? "ok" : "err");
    setText(r.state, up === null ? null : up ? "Up" : "Down");
    setText(r.version, strOrNull(a.version));
    const one = boolOrNull(a.one_tap);
    setPill(r.onetap, one === null ? null : one ? "On" : "Off", one ? "warn" : "off");
    setText(r.tokens, int(numOrNull(a.tokens_24h)));
    const inc = obj(a.incidents);
    const pub = obj(a.publish);
    const taps = obj(a.taps);
    const failed = numOrNull(pub.failed);
    setVal(r.analysed, int(numOrNull(inc.analysed)));
    setVal(r.degraded, int(numOrNull(inc.degraded)));
    setVal(r.created, int(numOrNull(pub.created)));
    setVal(r.failed, int(failed), null, failed !== null && failed > 0 ? "err" : null);
    setText(r.tapOk, int(numOrNull(taps.approved)));
    setText(r.tapIg, int(numOrNull(taps.ignored)));
    setText(r.tapRe, int(numOrNull(taps.refused)));

    r.incBody.textContent = "";
    r.incWhen.textContent = DASH;
    r.incWhen.removeAttribute("data-rel");
    const li = a.last_incident;
    if (li === null || li === undefined) {
      r.incBody.append(h("span", "muted", up === null ? DASH : "None recorded"));
      return;
    }
    const i = obj(li);
    const at = parseTime(i.at);
    if (at !== null) {
      r.incWhen.dataset.rel = String(at);
      r.incWhen.dataset.relKind = "ago";
      r.incWhen.dataset.tip = utcStamp(at) + " UTC";
      r.incWhen.textContent = relText(at, "ago");
    }
    r.incBody.append(
      h("div", "inc-cause", strOrNull(i.root_cause) || DASH),
      h("div", "inc-tags", [h("span", "pill", "env " + (strOrNull(i.env) || DASH)), h("span", "pill", "kind " + (strOrNull(i.kind) || DASH))])
    );
  }

  function buildEvals(root, dateId) {
    const r = { date: byId(dateId) };
    const gauge = (label, key) => {
      r[key] = h("div", "val xl", DASH);
      r[key + "Bar"] = h("div", "bar-track", h("i"));
      return h("div", "gauge", [h("div", "meta", label), r[key], r[key + "Bar"]]);
    };
    root.append(h("div", "ev-pair", [gauge("Strict top-1", "top1"), gauge("Verified citations", "cit")]));
    const kv = (label, key, cls, wide) => {
      r[key] = h("dd", cls || "", DASH);
      return h("div", wide ? "wide" : "", [h("dt", "meta", label), r[key]]);
    };
    root.append(h("dl", "kv kv-ev", [kv("Cases", "cases"), kv("Prompt", "prompt", "mono"), kv("Model", "model", "mono")]));
    return r;
  }

  function fillEvals(r, ev) {
    ev = obj(ev);
    const top1 = numOrNull(ev.strict_top1_pct);
    const cit = numOrNull(ev.verified_citations_pct);
    setVal(r.top1, fixed(top1, 1), "%");
    setBar(r.top1Bar, top1 === null ? null : top1 / 100);
    setVal(r.cit, fixed(cit, 1), "%");
    setBar(r.citBar, cit === null ? null : cit / 100);
    setText(r.cases, int(numOrNull(ev.cases)));
    setText(r.prompt, strOrNull(ev.prompt_version));
    const model = strOrNull(ev.model);
    setText(r.model, model);
    r.model.dataset.tip = model || "";
    setText(r.date, strOrNull(ev.date));
  }

  /* ---------- Checks: strip, badge, tab ---------- */

  const CHECK_RANK = { fail: 0, warn: 1, unknown: 2, ok: 3 };
  const CHECK_TONE = { ok: "ok", warn: "warn", fail: "err", unknown: "off" };

  function cleanChecks(list) {
    if (!Array.isArray(list)) return null;
    return list
      .map(obj)
      .map((c) => ({
        id: strOrNull(c.id),
        name: strOrNull(c.name) || strOrNull(c.id) || DASH,
        status: CHECK_RANK[c.status] !== undefined ? c.status : "unknown",
        detail: strOrNull(c.detail),
        lastOk: parseTime(c.last_ok),
        tab: TABS.includes(c.tab) ? c.tab : null,
      }))
      .sort((a, b) => CHECK_RANK[a.status] - CHECK_RANK[b.status] || a.name.localeCompare(b.name));
  }

  function renderStrip(checks) {
    const strip = byId("strip");
    strip.textContent = "";
    const list = cleanChecks(checks);
    const badge = byId("badge-checks");
    badge.hidden = true;
    if (list === null) {
      strip.append(h("span", "strip-t muted", DASH));
      return;
    }
    const bad = list.filter((c) => c.status !== "ok");
    const fails = list.filter((c) => c.status === "fail").length;
    const warns = list.filter((c) => c.status === "warn").length;
    if (fails || warns) {
      badge.hidden = false;
      badge.textContent = String(fails || warns);
      badge.dataset.tone = fails ? "err" : "warn";
    }
    if (list.length === 0) {
      strip.append(h("span", "strip-t muted", "No checks reported"));
      return;
    }
    if (bad.length === 0) {
      const t = h("span", "strip-t", [h("i", "dot"), " All " + list.length + " checks passing"]);
      t.style.overflow = "hidden";
      t.firstChild.dataset.s = "ok";
      t.dataset.tone = "ok";
      strip.append(t);
      return;
    }
    for (const c of bad.slice(0, 3)) {
      const a = h("a", "", [h("i", "dot"), h("span", "", c.name)]);
      a.href = "#checks";
      a.dataset.s = c.status;
      a.firstChild.dataset.s = CHECK_TONE[c.status];
      a.dataset.tip = c.status.toUpperCase() + " \u00b7 " + c.name + (c.detail ? "\n" + c.detail : "");
      strip.append(a);
    }
    if (bad.length > 3) {
      const more = h("a", "", h("span", "", "+" + (bad.length - 3) + " more"));
      more.href = "#checks";
      strip.append(more);
    }
    strip.append(h("span", "strip-t muted", list.length - bad.length + " ok"));
    const count = h("a", "strip-count", bad.length + (bad.length === 1 ? " issue" : " issues"));
    count.href = "#checks";
    count.dataset.s = fails ? "fail" : "warn";
    count.hidden = true;
    strip.append(count);
    fitStrip();
  }

  /* The strip yields space to the tabs: drop the "ok" count, then chips from the end, then only the issue count remains. */
  function fitStrip() {
    const strip = byId("strip");
    const count = $(".strip-count", strip);
    if (!count) return;
    const items = [...strip.children].filter((e) => e !== count);
    for (const e of items) e.hidden = false;
    count.hidden = true;
    for (let i = items.length - 1; i >= 0 && strip.scrollWidth > strip.clientWidth + 1; i--) {
      items[i].hidden = true;
      count.hidden = false;
    }
  }

  function renderChecksTab(d) {
    const list = cleanChecks(d.checks);
    const body = byId("checks");
    body.textContent = "";
    const sum = byId("checks-sum");
    sum.textContent = "";
    setEmpty(body.closest("table"), byId("checks-empty"), list === null ? null : list.length, "No checks reported");
    if (list === null) return;
    const counts = { ok: 0, warn: 0, fail: 0, unknown: 0 };
    const frag = document.createDocumentFragment();
    for (const c of list) {
      counts[c.status]++;
      const tr = h("tr");
      if (c.status === "fail") tr.dataset.bad = "err";
      else if (c.status === "warn") tr.dataset.bad = "warn";
      let where = h("span", "muted", DASH);
      if (c.tab) {
        where = h("a", "", TAB_LABEL[c.tab]);
        where.href = "#" + c.tab;
      }
      tr.append(
        td(dotCell(CHECK_TONE[c.status], c.status), "mono"),
        tdText(c.name, "nm"),
        tdText(c.detail, "t-wrap"),
        td(c.lastOk === null ? DASH : relTime(c.lastOk, "ago")),
        td(where, "r")
      );
      frag.append(tr);
    }
    body.append(frag);
    const pill = (label, n, tone) => {
      const p = h("span", "pill", n + " " + label);
      p.dataset.tone = n ? tone : "off";
      return p;
    };
    sum.append(pill("ok", counts.ok, "ok"), pill("warn", counts.warn, "warn"), pill("fail", counts.fail, "err"), pill("unknown", counts.unknown, "off"));
  }

  /* ---------- Cluster ---------- */

  const CL_CHARTS = [
    { key: "cpu_pct", label: "CPU", fmt: fPct, zero: true },
    { key: "mem_pct", label: "Memory", fmt: fPct, zero: false, ref: true },
    { key: "disk_pct", label: "Disk", fmt: fPct, zero: false },
    { key: "temp_c", label: "Temperature", fmt: fTemp, zero: false },
    { key: "net_rx_bps", label: "Network receive", fmt: fBps, zero: true },
    { key: "net_tx_bps", label: "Network transmit", fmt: fBps, zero: true },
  ];
  const clUI = {};
  let podsAll = null;

  function renderCluster(d) {
    const series = obj(d.series);
    const budget = snap.data && numOrNull(obj(snap.data.node).mem_budget_pct) > 0 ? snap.data.node.mem_budget_pct : null;
    for (const c of CL_CHARTS) {
      const ui = clUI[c.key];
      setSeries(ui.box, series[c.key], {
        fmt: c.fmt,
        zero: c.zero,
        axes: true,
        label: c.label,
        ref: c.ref ? budget : null,
        refLabel: c.ref && budget !== null ? "budget " + budget.toFixed(0) + "%" : null,
      });
      const v = lastVal(series[c.key]);
      setF(ui.val, v === null ? null : c.fmt(v));
    }
    podsAll = arr(d.pods);
    renderPods();
    renderTargets(d.targets);
  }

  const POD_TONE = { Running: "ok", Succeeded: "info", Pending: "warn", Failed: "err", Unknown: "off" };

  function podBad(p) {
    if (p.phase === "Failed" || p.phase === "Unknown") return "err";
    if ((p.phase === "Running" || p.phase === "Pending") && p.ready === false) return "err";
    if (isNum(p.restarts) && p.restarts >= 3) return "warn";
    return null;
  }

  function renderPods() {
    const body = byId("pods");
    body.textContent = "";
    const table = body.closest("table");
    if (podsAll === null) {
      setEmpty(table, byId("pods-empty"), null);
      setPill(byId("pods-sum"), null);
      return;
    }
    const q = byId("pod-filter").value.trim().toLowerCase();
    const rows = podsAll
      .map(obj)
      .map((p) => ({ ...p, bad: podBad(p) }))
      .filter((p) => !q || ((p.namespace || "") + "/" + (p.name || "")).toLowerCase().includes(q))
      .sort(
        (a, b) =>
          (a.bad === "err" ? 0 : a.bad === "warn" ? 1 : 2) - (b.bad === "err" ? 0 : b.bad === "warn" ? 1 : 2) ||
          (b.restarts || 0) - (a.restarts || 0) ||
          String(a.namespace).localeCompare(String(b.namespace)) ||
          String(a.name).localeCompare(String(b.name))
      );
    const notReady = podsAll.map(obj).filter((p) => podBad(p) === "err").length;
    setPill(byId("pods-sum"), podsAll.length + " pods" + (notReady ? " \u00b7 " + notReady + " not ready" : ""), notReady ? "err" : "ok");
    setEmpty(table, byId("pods-empty"), rows.length, q ? "No pods match the filter" : "No pods reported");
    const frag = document.createDocumentFragment();
    for (const p of rows) {
      const tr = h("tr");
      if (p.bad) tr.dataset.bad = p.bad;
      const name = strOrNull(p.name);
      const tdName = td(name || DASH, "mono");
      tdName.dataset.tip = name || "";
      const rdy = boolOrNull(p.ready);
      const restarts = numOrNull(p.restarts);
      const rs = td(restarts === null ? DASH : String(restarts), "r");
      if (restarts !== null && restarts >= 3) rs.style.color = "var(--warn)";
      tr.append(
        tdText(strOrNull(p.namespace), "mono"),
        tdName,
        td(dotCell(POD_TONE[p.phase] || "off", strOrNull(p.phase))),
        td(rdy === null ? DASH : dotCell(rdy ? "ok" : p.phase === "Succeeded" ? "off" : "err", rdy ? "yes" : "no")),
        rs,
        tdText(strOrNull(p.last_reason), "mono")
      );
      frag.append(tr);
    }
    body.append(frag);
  }

  function renderTargets(targets) {
    const body = byId("targets");
    body.textContent = "";
    const list = arr(targets);
    setEmpty(body.closest("table"), byId("targets-empty"), list === null ? null : list.length, "No targets reported");
    if (list === null) {
      setPill(byId("targets-sum"), null);
      return;
    }
    const rows = list.map(obj).sort((a, b) => (a.up === false ? 0 : 1) - (b.up === false ? 0 : 1) || String(a.job).localeCompare(String(b.job)));
    const down = rows.filter((t) => t.up === false).length;
    setPill(byId("targets-sum"), rows.length - down + " / " + rows.length + " up", down ? "warn" : "ok");
    const frag = document.createDocumentFragment();
    for (const t of rows) {
      const up = boolOrNull(t.up);
      const tr = h("tr");
      if (up === false) tr.dataset.bad = "warn";
      tr.append(tdText(strOrNull(t.job), "mono"), td(dotCell(up === null ? "off" : up ? "ok" : "err", up === null ? null : up ? "up" : "down"), "r"));
      frag.append(tr);
    }
    body.append(frag);
  }

  /* ---------- Delivery ---------- */

  function renderDelivery(d) {
    const body = byId("dapps");
    body.textContent = "";
    const apps = arr(d.apps);
    setEmpty(body.closest("table"), byId("dapps-empty"), apps === null ? null : apps.length, "No applications reported");
    const sums = byId("dapps-sum");
    const sync = byId("syncs");
    sync.textContent = "";
    if (apps === null) {
      setPill(sums, null);
      setText(byId("sync-total"), null);
      sync.append(h("p", "empty", DASH));
    } else {
      let ok = 0;
      let bad = false;
      const frag = document.createDocumentFragment();
      for (const a of apps.map(obj)) {
        const isOk = a.sync === "Synced" && a.health === "Healthy";
        if (isOk) ok++;
        if (a.health === "Degraded" || a.health === "Missing") bad = true;
        const tr = h("tr");
        if (!isOk) tr.dataset.bad = a.health === "Degraded" || a.health === "Missing" ? "err" : "warn";
        const sy = numOrNull(a.syncs_24h);
        tr.append(
          tdText(strOrNull(a.name), "nm"),
          td(dotCell(SYNC_TONE[a.sync] || "off", strOrNull(a.sync))),
          td(dotCell(HEALTH_TONE[a.health] || "off", strOrNull(a.health))),
          tdText(sy === null ? null : String(sy), "r")
        );
        frag.append(tr);
      }
      body.append(frag);
      setPill(sums, apps.length ? ok + " / " + apps.length + " ok" : "0", apps.length === 0 ? "off" : ok === apps.length ? "ok" : bad ? "err" : "warn");

      const withSyncs = apps.map(obj).filter((a) => isNum(a.syncs_24h));
      const active = withSyncs.filter((a) => a.syncs_24h > 0).sort((a, b) => b.syncs_24h - a.syncs_24h || String(a.name).localeCompare(String(b.name)));
      const total = withSyncs.reduce((s, a) => s + a.syncs_24h, 0);
      setText(byId("sync-total"), withSyncs.length ? total + (total === 1 ? " sync" : " syncs") : null);
      if (!withSyncs.length) sync.append(h("p", "empty", DASH));
      else if (!active.length) sync.append(h("p", "empty", "No syncs in the last 24 h"));
      else {
        const max = active[0].syncs_24h;
        for (const a of active) {
          const bar = h("div", "syncbar", h("i"));
          bar.firstChild.style.transform = "scaleX(" + a.syncs_24h / max + ")";
          const nm = h("span", "nm", strOrNull(a.name) || DASH);
          nm.dataset.tip = strOrNull(a.name) || "";
          sync.append(h("div", "syncrow", [nm, bar, h("span", "num r", String(a.syncs_24h))]));
        }
      }
    }
    const roll = byId("rollouts");
    roll.textContent = "";
    const rl = arr(d.rollouts);
    if (rl === null) {
      roll.append(h("p", "muted", DASH));
      return;
    }
    if (rl.length === 0) roll.append(h("p", "muted", "No rollouts reported"));
    for (const r of rl.map(obj)) {
      const phase = strOrNull(r.phase);
      const pill = h("span", "pill", phase || DASH);
      pill.dataset.tone = phase ? PHASE_TONE[phase] || "off" : "off";
      const image = strOrNull(r.image);
      const code = h("code", "image", image || DASH);
      code.dataset.tip = image || "";
      const cw = numOrNull(r.canary_weight);
      roll.append(h("div", "roll", [h("span", "meta", strOrNull(r.env) || DASH), pill, code, h("span", "meta", "canary " + (cw === null ? DASH : cw + "%"))]));
    }
  }

  /* ---------- Service ---------- */

  let svcUI = null;

  function buildService() {
    const col = h("div", "svc-col");
    col.append(byId("tpl-svc").content.cloneNode(true));
    byId("svc-cols").append(col);
    const f = (k) => $('[data-f="' + k + '"]', col);
    const charts = {};
    for (const [key, label] of [["rps", "Requests"], ["err", "5xx ratio"], ["p95", "p95 latency"]]) {
      charts[key] = chartPanel(label);
      f("charts").append(charts[key].panel);
    }
    svcUI = { f, charts };
  }

  function renderService(d) {
    const name = ENV;
    const { f, charts } = svcUI;
    f("name").textContent = name;
    {
      const e = obj(envsByName(d.envs)[name]);
      const series = obj(e.series);
      const rps = numOrNull(e.rps);
      const err = numOrNull(e.err_ratio);
      const p95 = numOrNull(e.p95_s);
      const slo = numOrNull(e.slo_budget_remaining);
      const burn = numOrNull(e.burn_rate_1h);
      setF(f("rps"), rps === null ? null : fRps(rps));
      setF(f("err"), err === null ? null : fErr(err * 100), err !== null && err >= 0.05 ? "err" : err !== null && err >= 0.01 ? "warn" : null);
      setF(f("p95"), p95 === null ? null : fMs(p95 * 1000));
      const sloTone = slo === null ? null : slo >= 0.5 ? "ok" : slo >= 0.2 ? "warn" : "err";
      setVal(f("slo"), slo === null ? null : Math.round(slo * 100).toString(), "%", sloTone === "ok" ? null : sloTone);
      setBar(f("slo-bar"), slo, sloTone);
      const burnTone = burn === null ? null : burn >= 14.4 ? "err" : burn >= 1 ? "warn" : null;
      setVal(f("burn"), fixed(burn, 1), "\u00d7", burnTone);
      setText(f("burn-sub"), burn === null ? "1.0\u00d7 spends the budget exactly on time" : burn < 1 ? "under budget pace" : "faster than budget pace");
      setDot(
        f("dot"),
        burnTone === "err" || sloTone === "err" ? "err" : burnTone === "warn" || sloTone === "warn" ? "warn" : burn === null && slo === null ? "off" : "ok"
      );
      setSeries(charts.rps.box, series.rps, { fmt: fRps, zero: true, axes: true, label: name + " requests per second" });
      setSeries(charts.err.box, scaleSeries(series.err_ratio, 100), { fmt: fErr, zero: true, axes: true, label: name + " 5xx ratio" });
      setSeries(charts.p95.box, scaleSeries(series.p95_s, 1000), { fmt: fMs, zero: true, axes: true, label: name + " p95 latency" });
      const lr = lastVal(series.rps);
      const le = lastVal(series.err_ratio);
      const lp = lastVal(series.p95_s);
      setF(charts.rps.val, lr === null ? null : fRps(lr));
      setF(charts.err.val, le === null ? null : fErr(le * 100));
      setF(charts.p95.val, lp === null ? null : fMs(lp * 1000));
    }
  }

  /* ---------- Logs ---------- */

  const LOG = { ns: "all", level: "any", q: "", range: "1h", auto: false, seq: 0, nsLoaded: false, lines: null };
  const logNs = byId("log-ns");
  const logLevel = byId("log-level");
  const logQ = byId("log-q");
  const logRange = byId("log-range");
  const logAuto = byId("log-auto");
  let logAbort = null;
  let logDebounce = 0;

  function applyLogQuery(qs) {
    const p = new URLSearchParams(qs || "");
    const ns = p.get("ns");
    const level = p.get("level");
    const range = p.get("range");
    if (ns !== null) LOG.ns = ns || "all";
    if (level !== null && ["any", "error", "warn"].includes(level)) LOG.level = level;
    if (range !== null && ["15m", "1h", "6h", "24h"].includes(range)) LOG.range = range;
    if (p.has("q")) LOG.q = (p.get("q") || "").slice(0, 200);
    syncLogControls();
  }
  /* All namespaces can only be searched up to 6 h (the server answers 400 for 24 h). */
  function limitLogRange() {
    const all = logNs.value === "all";
    const opt = [...logRange.options].find((o) => o.value === "24h");
    if (opt) {
      opt.disabled = all;
      opt.title = all ? "Pick a namespace to search 24 h" : "";
    }
    if (all && LOG.range === "24h") LOG.range = "6h";
  }
  function syncLogControls() {
    if (![...logNs.options].some((o) => o.value === LOG.ns)) {
      if (LOG.nsLoaded) LOG.ns = "all";
      else logNs.append(new Option(LOG.ns, LOG.ns));
    }
    logNs.value = LOG.ns;
    if (LOG.ns === "all" && LOG.range === "24h") LOG.range = "6h";
    limitLogRange();
    logLevel.value = LOG.level;
    logRange.value = LOG.range;
    if (document.activeElement !== logQ) logQ.value = LOG.q;
    logAuto.checked = LOG.auto;
  }
  function readLogControls() {
    limitLogRange();
    if (logNs.value === "all" && logRange.value === "24h") logRange.value = "6h";
    LOG.ns = logNs.value;
    LOG.level = logLevel.value;
    LOG.range = logRange.value;
    LOG.q = logQ.value.slice(0, 200);
    LOG.auto = logAuto.checked;
  }

  async function loadLogNamespaces() {
    try {
      const res = await fetch("/api/logs/namespaces", { cache: "no-store", credentials: "same-origin", redirect: "manual" });
      if (res.type === "opaqueredirect" || res.status === 401) return markExpired();
      if (!res.ok) throw new Error("HTTP " + res.status);
      const list = await res.json();
      if (!Array.isArray(list)) throw new Error("unexpected response");
      const keep = LOG.ns;
      logNs.textContent = "";
      logNs.append(new Option("All namespaces", "all"));
      for (const n of list) if (typeof n === "string" && n) logNs.append(new Option(n, n));
      LOG.nsLoaded = true;
      LOG.ns = keep;
      syncLogControls();
    } catch (_) {
      LOG.nsLoaded = false;
    }
  }

  function logUrl() {
    const p = new URLSearchParams();
    if (LOG.ns !== "all") p.set("ns", LOG.ns);
    p.set("level", LOG.level);
    if (LOG.q) p.set("q", LOG.q);
    p.set("range", LOG.range);
    return "/api/logs?" + p.toString();
  }
  function highlight(text, q) {
    const frag = document.createDocumentFragment();
    if (!q) {
      frag.append(text);
      return frag;
    }
    const lt = text.toLowerCase();
    const lq = q.toLowerCase();
    let i = 0;
    let n = 0;
    for (;;) {
      const j = n++ < 50 ? lt.indexOf(lq, i) : -1;
      if (j < 0) {
        frag.append(text.slice(i));
        break;
      }
      frag.append(text.slice(i, j), h("mark", "", text.slice(j, j + q.length)));
      i = j + q.length;
    }
    return frag;
  }

  /* A refusal from the server (HTTP 400): shown in the results area, not as a collector error. */
  function showLogMessage(msg) {
    const view = byId("log-view");
    view.textContent = "";
    const p = h("p", "empty", msg);
    p.setAttribute("role", "status");
    p.dataset.tone = "warn";
    view.append(p);
    setText(byId("log-meta"), null);
  }

  function renderLogs(d) {
    const view = byId("log-view");
    view.textContent = "";
    const lines = arr(d.lines);
    if (lines === null) {
      view.append(h("p", "empty", DASH));
      setText(byId("log-meta"), null);
      return;
    }
    const meta = lines.length + (lines.length === 1 ? " line" : " lines") + (d.truncated ? " \u00b7 newest 200 shown, narrow the filter" : "");
    setText(byId("log-meta"), meta);
    if (lines.length === 0) {
      view.append(h("p", "empty", "No log lines match these filters."));
      return;
    }
    const q = LOG.q;
    const frag = document.createDocumentFragment();
    for (const l of lines.map(obj)) {
      const at = parseTime(l.at);
      const ns = strOrNull(l.namespace);
      const app = strOrNull(l.app);
      const text = typeof l.line === "string" ? l.line : "";
      const lt = h("span", "lt num", at === null ? DASH : hms(at));
      if (at !== null) lt.dataset.tip = utcStamp(at) + " UTC";
      const lns = h("span", "ln-ns", ns || DASH);
      lns.dataset.tip = ns || "";
      const lapp = h("span", "ln-app", app || DASH);
      lapp.dataset.tip = app || "";
      const ltx = h("span", "ltx", highlight(text, q));
      ltx.addEventListener("click", () => {
        ltx.dataset.open = ltx.dataset.open === "1" ? "0" : "1";
      });
      frag.append(h("div", "logrow", [lt, lns, lapp, ltx]));
    }
    view.append(frag);
  }

  const logs = { name: "logs", label: "log lines", data: null, lastGoodAt: 0, error: null, inflight: false, render: renderLogs, custom: true };

  function reloadLogs() {
    readLogControls();
    history.replaceState(null, "", hashFor("logs"));
    if (logAbort) logAbort.abort();
    loadSource(logs, true);
  }

  /* ---------- Security ---------- */

  const SSH_TONE = { accepted: "ok", failed: "err", invalid: "warn" };

  function isPrivateAddr(a) {
    if (typeof a !== "string") return true;
    const m = a.match(/^(\d+)\.(\d+)\.(\d+)\.(\d+)$/);
    if (m) {
      const [o1, o2] = [Number(m[1]), Number(m[2])];
      return o1 === 10 || o1 === 127 || (o1 === 172 && o2 >= 16 && o2 <= 31) || (o1 === 192 && o2 === 168) || (o1 === 169 && o2 === 254) || (o1 === 100 && o2 >= 64 && o2 <= 127);
    }
    const l = a.toLowerCase();
    return l === "::1" || /^f[cd]/.test(l) || /^fe[89ab]/.test(l);
  }

  function renderSecurity(d) {
    const c = obj(d.ssh_counts);
    const c24 = obj(c["24h"]);
    const c7 = obj(c["7d"]);
    setVal(byId("sc-a24"), int(numOrNull(c24.accepted)));
    setVal(byId("sc-f24"), int(numOrNull(c24.failed)), null, numOrNull(c24.failed) > 0 ? "warn" : null);
    setVal(byId("sc-a7"), int(numOrNull(c7.accepted)));
    setVal(byId("sc-f7"), int(numOrNull(c7.failed)), null, numOrNull(c7.failed) > 0 ? "warn" : null);

    const ssh = arr(d.ssh);
    const body = byId("ssh");
    body.textContent = "";
    setEmpty(body.closest("table"), byId("ssh-empty"), ssh === null ? null : ssh.length, "No SSH events in the last 7 days");
    setText(byId("ssh-meta"), ssh === null ? null : ssh.length + " latest events");
    if (ssh !== null) {
      const frag = document.createDocumentFragment();
      for (const e of ssh.map(obj).sort((a, b) => (parseTime(b.at) || 0) - (parseTime(a.at) || 0))) {
        const at = parseTime(e.at);
        const res = strOrNull(e.result);
        const from = strOrNull(e.from);
        const tr = h("tr");
        if (res && res !== "accepted") tr.dataset.bad = "warn";
        const timeCell = td(at === null ? DASH : mdHm(at), "mono");
        if (at !== null) timeCell.dataset.tip = utcStamp(at) + " UTC \u00b7 " + ago(Date.now() - at);
        const fromCell = td(from || DASH, "mono");
        if (from && !isPrivateAddr(from)) {
          const t = h("span", "tag", "public");
          t.dataset.tip = "Public address";
          fromCell.append(t);
        }
        tr.append(timeCell, td(dotCell(res ? SSH_TONE[res] || "off" : "off", res)), tdText(strOrNull(e.user), "mono"), fromCell, tdText(strOrNull(e.method), "mono"));
        frag.append(tr);
      }
      body.append(frag);
    }

    const den = arr(d.denials);
    const db = byId("den");
    db.textContent = "";
    setEmpty(db.closest("table"), byId("den-empty"), den === null ? null : den.length, "No admission denials in the last 7 days");
    setPill(byId("den-sum"), den === null ? null : String(den.length), den && den.length ? "warn" : "ok");
    if (den !== null) {
      const frag = document.createDocumentFragment();
      for (const e of den.map(obj).sort((a, b) => (parseTime(b.at) || 0) - (parseTime(a.at) || 0))) {
        const at = parseTime(e.at);
        const tc = td(at === null ? DASH : mdHm(at), "mono");
        if (at !== null) tc.dataset.tip = utcStamp(at) + " UTC \u00b7 " + ago(Date.now() - at);
        frag.append(h("tr", "", [tc, tdText(strOrNull(e.policy), "mono"), tdText(strOrNull(e.resource), "mono t-wrap"), tdText(strOrNull(e.message), "t-wrap")]));
      }
      db.append(frag);
    }
  }

  /* ---------- Agent tab ---------- */

  const CI_TONE = { success: "ok", failure: "err", cancelled: "off", skipped: "off", timed_out: "err", neutral: "off" };

  function safeUrl(u) {
    try {
      const x = new URL(u);
      return x.protocol === "https:" ? x.href : null;
    } catch (_) {
      return null;
    }
  }

  function renderAgentTab(d) {
    fillAgent(agentUI.full, d.agent);
    fillEvals(evalsUI.full, d.evals);
    const ci = arr(d.ci);
    const body = byId("ci");
    body.textContent = "";
    setEmpty(body.closest("table"), byId("ci-empty"), ci === null ? null : ci.length, "No CI runs reported");
    if (ci === null) {
      setPill(byId("ci-sum"), null);
      return;
    }
    let failed = 0;
    const frag = document.createDocumentFragment();
    for (const r of ci.map(obj)) {
      const status = strOrNull(r.status);
      const concl = strOrNull(r.conclusion);
      const label = status === "completed" ? concl : status;
      const tone = status === "completed" ? CI_TONE[concl] || "off" : status ? "info" : "off";
      if (tone === "err") failed++;
      const tr = h("tr");
      if (tone === "err") tr.dataset.bad = "err";
      const at = parseTime(r.at);
      const url = strOrNull(r.url) ? safeUrl(r.url) : null;
      let link = h("span", "muted", DASH);
      if (url) {
        link = h("a", "", "open \u2197");
        link.href = url;
        link.target = "_blank";
        link.rel = "noopener noreferrer";
      }
      tr.append(tdText(strOrNull(r.repo), "mono"), tdText(strOrNull(r.workflow), "mono"), td(dotCell(tone, label)), td(at === null ? DASH : relTime(at, "ago")), td(link, "r"));
      frag.append(tr);
    }
    body.append(frag);
    setPill(byId("ci-sum"), ci.length + " runs" + (failed ? " \u00b7 " + failed + " failed" : ""), failed ? "err" : "ok");
  }

  /* ---------- sources: fetch, poll, status ---------- */

  const mkSource = (name, label, url, render) => ({ name, label, url, render, data: null, lastGoodAt: 0, error: null, inflight: false });
  const snap = mkSource("snapshot", "snapshot", "/api/snapshot", applySnapshot);
  snap.lagMs = null;
  const sources = {
    cluster: mkSource("cluster", "cluster data", "/api/cluster", renderCluster),
    delivery: mkSource("delivery", "delivery data", "/api/delivery", renderDelivery),
    service: mkSource("service", "service data", "/api/service", renderService),
    logs,
    security: mkSource("security", "security data", "/api/security", renderSecurity),
    agent: mkSource("agent", "agent data", "/api/agent", renderAgentTab),
    checks: mkSource("checks", "checks", "/api/checks", renderChecksTab),
  };
  logs.url = null; // built per request
  let expired = false;
  let tab = "overview";
  let pollTimer = 0;

  function markExpired() {
    expired = true;
  }

  function guard(name, fn) {
    try {
      fn();
    } catch (err) {
      console.error("render " + name + " failed", err);
    }
  }

  function applySnapshot(d) {
    guard("node", () => renderNode(d.node));
    guard("envs", () => renderOverviewEnvs(d.envs));
    guard("apps", () => renderOverviewApps(d.apps));
    guard("alerts", () => renderAlerts(d.alerts));
    guard("agent", () => fillAgent(agentUI.ov, d.agent));
    guard("evals", () => fillEvals(evalsUI.ov, d.evals));
    guard("checks", () => renderStrip(d.checks));
    guard("footer", () => renderFooter(d));
    byId("main").setAttribute("aria-busy", "false");
    // Cluster memory chart reads the budget from the snapshot.
    if (tab === "cluster" && sources.cluster.data) guard("cluster", () => renderCluster(sources.cluster.data));
  }

  function renderFooter(d) {
    const dot = byId("err-dot");
    const text = byId("err-text");
    const box = byId("errors");
    const errs = d ? d.errors : null;
    delete box.dataset.tone;
    box.dataset.tip = "";
    if (!Array.isArray(errs)) {
      setDot(dot, "off");
      text.textContent = "Collector errors " + DASH;
    } else if (errs.length === 0) {
      setDot(dot, "ok");
      text.textContent = "No collector errors";
    } else {
      const list = errs.filter((e) => typeof e === "string");
      setDot(dot, "warn");
      text.textContent = (list.length === 1 ? "1 collector error: " : list.length + " collector errors: ") + list.join(" \u00b7 ");
      box.dataset.tip = list.join("\n");
      box.dataset.tone = "warn";
    }
    const gen = d ? parseTime(d.generated_at) : null;
    setText(byId("foot-gen"), gen === null ? "snapshot " + DASH : "snapshot " + hms(gen) + " UTC");
  }

  async function loadSource(src, manual) {
    if (src.inflight && !manual) return;
    src.inflight = true;
    const ac = new AbortController();
    if (src === logs) logAbort = ac;
    const to = setTimeout(() => ac.abort(), FETCH_TIMEOUT_MS);
    const seq = src === logs ? ++LOG.seq : 0;
    if (src === logs) byId("log-view").style.opacity = "0.6";
    try {
      const res = await fetch(src === logs ? logUrl() : src.url, {
        signal: ac.signal,
        cache: "no-store",
        credentials: "same-origin",
        redirect: "manual",
        headers: { Accept: "application/json" },
      });
      if (src === logs && seq !== LOG.seq) return;
      if (res.type === "opaqueredirect" || res.status === 401) {
        markExpired();
        src.error = "session expired";
      } else if (res.status === 400 && src === logs) {
        let msg = "These filters are not valid.";
        try {
          const j = await res.json();
          if (j && typeof j.error === "string" && j.error) msg = j.error;
        } catch (_) {}
        if (seq !== LOG.seq) return;
        src.error = null;
        showLogMessage(msg);
      } else if (!res.ok) {
        throw new Error("HTTP " + res.status);
      } else {
        let d;
        try {
          d = await res.json();
        } catch (_) {
          throw new Error("invalid JSON");
        }
        if (src === logs && seq !== LOG.seq) return;
        if (!d || typeof d !== "object" || Array.isArray(d)) throw new Error("unexpected response");
        if (src === snap) {
          const srv = Date.parse(res.headers.get("Date") || "");
          const gen = parseTime(d.generated_at);
          src.lagMs = !Number.isNaN(srv) && gen !== null ? Math.max(0, srv - gen) : null;
        }
        src.data = d;
        src.lastGoodAt = Date.now();
        src.error = null;
        expired = false;
        guard(src.name, () => src.render(d));
      }
    } catch (err) {
      if (src === logs && seq !== LOG.seq) return;
      expired = false;
      src.error = err && err.name === "AbortError" ? "timed out" : err instanceof TypeError ? "network error" : (err && err.message) || "failed";
    } finally {
      clearTimeout(to);
      if (src !== logs || seq === LOG.seq) {
        src.inflight = false;
        if (src === logs) byId("log-view").style.opacity = "";
      }
      if (src === snap) refreshBtn.removeAttribute("aria-busy");
      updateStatus();
    }
  }

  const refreshBtn = byId("refresh");

  function activeSource() {
    return sources[tab] || null;
  }

  function pollAll() {
    refreshBtn.setAttribute("aria-busy", "true");
    loadSource(snap);
    const s = activeSource();
    if (s && (s !== logs || LOG.auto)) loadSource(s);
    clearTimeout(pollTimer);
    if (!document.hidden) pollTimer = setTimeout(pollAll, POLL_MS);
  }
  function refreshNow() {
    refreshBtn.setAttribute("aria-busy", "true");
    loadSource(snap, true);
    const s = activeSource();
    if (s) loadSource(s, true);
    clearTimeout(pollTimer);
    if (!document.hidden) pollTimer = setTimeout(pollAll, POLL_MS);
  }

  let shown = "";
  function updateStatus() {
    const now = Date.now();
    const age = snap.lastGoodAt ? now - snap.lastGoodAt : null;
    const lagging = snap.lagMs !== null && snap.lagMs > LAG_MS;
    let state;
    if (expired) state = "expired";
    else if (age === null) state = snap.error ? "error" : "connecting";
    else if (snap.error) state = "error";
    else if (age > STALE_MS || lagging) state = "stale";
    else state = "live";

    byId("live").dataset.state = state;
    const labels = { live: "Live", stale: "Stale", error: "Offline", expired: "Signed out", connecting: "Connecting" };
    setText(byId("live-label"), labels[state]);
    const dataAge = age === null ? null : age + (snap.lagMs || 0);
    byId("live-age").textContent = dataAge === null ? (state === "connecting" ? "" : "no data yet") : "updated " + ago(dataAge);

    const banner = byId("banner");
    const reload = byId("banner-reload");
    let msg = null;
    let tone = "warn";
    reload.hidden = true;
    if (state === "expired") {
      msg = "Session expired, reload to log in again.";
      tone = "err";
      reload.hidden = false;
    } else if (state === "error") {
      msg = "Snapshot unavailable (" + snap.error + ")." + (age === null ? " No data yet." : " Showing data from " + ago(age) + ".");
      tone = "err";
    } else if (state === "stale") {
      msg = lagging && age <= STALE_MS ? "Snapshot data is " + dur(snap.lagMs / 1000) + " old; the collector may be behind." : "Data is stale: last update " + ago(age) + ".";
    }
    banner.hidden = msg === null;
    if (msg !== null) {
      banner.dataset.tone = tone;
      byId("banner-text").textContent = msg;
      setDot(byId("banner-dot"), tone);
    }

    // Per-tab note for the active tab's own endpoint.
    const s = activeSource();
    const note = byId("vnote");
    let nmsg = null;
    let ntone = "warn";
    let dim = !!snap.data && state !== "live" && tab === "overview";
    if (s && !expired) {
      const sage = s.lastGoodAt ? now - s.lastGoodAt : null;
      if (s.error) {
        nmsg = "Could not load " + s.label + " (" + s.error + ")." + (sage === null ? " No data yet." : " Showing data from " + ago(sage) + ".");
        ntone = "err";
        dim = sage !== null;
      } else if (s.data && Array.isArray(s.data.errors) && s.data.errors.length) {
        nmsg = "Collector errors: " + s.data.errors.filter((e) => typeof e === "string").join(" \u00b7 ");
      }
    } else if (s && expired) dim = !!s.data;
    note.hidden = nmsg === null;
    if (nmsg !== null) {
      note.dataset.tone = ntone;
      note.textContent = nmsg;
    }
    byId("main").dataset.dim = dim ? "1" : "0";

    if (state !== shown) {
      shown = state;
      byId("sr-status").textContent = msg || (state === "live" ? "Dashboard is live" : labels[state]);
    }
  }

  /* ---------- clocks ---------- */

  const clockFmt = (tz) => new Intl.DateTimeFormat("en-GB", { timeZone: tz, hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23" });
  const utcClock = clockFmt("UTC");
  const mnlClock = clockFmt("Asia/Manila");

  function tick() {
    const now = new Date();
    byId("clock-utc").textContent = utcClock.format(now);
    byId("clock-mnl").textContent = mnlClock.format(now);
    for (const el of document.querySelectorAll("[data-rel]")) el.textContent = relText(Number(el.dataset.rel), el.dataset.relKind);
    updateStatus();
  }

  /* ---------- router ---------- */

  function route() {
    const raw = location.hash.replace(/^#/, "");
    const [name, qs] = raw.split("?");
    const next = TABS.includes(name) ? name : "overview";
    const changed = next !== tab || !document.body.dataset.tab;
    tab = next;
    document.body.dataset.tab = tab;
    for (const v of document.querySelectorAll(".view")) v.hidden = v.dataset.tab !== tab;
    for (const a of document.querySelectorAll("#tabs a")) {
      if (a.dataset.tab === tab) a.setAttribute("aria-current", "page");
      else a.removeAttribute("aria-current");
    }
    document.title = (tab === "overview" ? "" : TAB_LABEL[tab] + " \u00b7 ") + "gitops.ymnwri.com";
    if (changed) window.scrollTo(0, 0);
    hideTip();
    const envParam = new URLSearchParams(qs || "").get("env");
    if (ENVS.includes(envParam) && envParam !== ENV) setEnv(envParam);
    if (tab === "logs") {
      if (qs !== undefined) applyLogQuery(qs);
      if (!LOG.nsLoaded) loadLogNamespaces();
    }
    const s = activeSource();
    if (s) {
      if (tab === "logs") reloadLogsKeepHash();
      else loadSource(s, true);
      if (s.data) guard(s.name, () => s.render(s.data));
    }
    const want = hashFor(tab);
    if (location.hash !== want && (ENV !== "staging" || location.hash.includes("env="))) history.replaceState(null, "", want);
    updateStatus();
  }
  function reloadLogsKeepHash() {
    readLogControls();
    if (logAbort) logAbort.abort();
    loadSource(logs, true);
  }

  /* ---------- init ---------- */

  const agentUI = {};
  const evalsUI = {};

  function init() {
    // Overview environment panel (one panel, the header picker chooses which environment)
    const envRoot = byId("env-panel");
    envRoot.append(byId("tpl-env").content.cloneNode(true));
    for (const sp of envRoot.querySelectorAll(".spark")) initSeries(sp);
    initPicker();
    initSeries(byId("sp-cpu"));
    initSeries(byId("sp-mem"));
    agentUI.ov = buildAgent(byId("agent-ov"), "ag-dot", "ag-state");
    agentUI.full = buildAgent(byId("agent-full"), "ag2-dot", "ag2-state");
    evalsUI.ov = buildEvals(byId("evals-ov"), "ev-date");
    evalsUI.full = buildEvals(byId("evals-full"), "ev2-date");

    // Cluster chart panels
    const grid = byId("cl-charts");
    for (const c of CL_CHARTS) {
      clUI[c.key] = chartPanel(c.label);
      grid.append(clUI[c.key].panel);
    }
    buildService();

    // Logs controls
    for (const el of [logNs, logLevel, logRange]) el.addEventListener("change", reloadLogs);
    logAuto.addEventListener("change", () => {
      readLogControls();
      if (LOG.auto) reloadLogs();
    });
    logQ.addEventListener("input", () => {
      clearTimeout(logDebounce);
      logDebounce = setTimeout(reloadLogs, 350);
    });
    byId("log-form").addEventListener("submit", (e) => {
      e.preventDefault();
      clearTimeout(logDebounce);
      reloadLogs();
    });
    byId("pod-filter").addEventListener("input", renderPods);

    // Em dash state until the first snapshot lands.
    renderNode(null);
    renderOverviewEnvs(null);
    renderOverviewApps(null);
    renderAlerts(null);
    fillAgent(agentUI.ov, null);
    fillEvals(evalsUI.ov, null);
    fillAgent(agentUI.full, null);
    fillEvals(evalsUI.full, null);
    renderStrip(null);
    renderFooter(null);
    renderCluster({});
    renderService({});
    renderDelivery({});
    renderSecurity({});
    renderAgentTab({});
    renderChecksTab({});
    renderLogs({});

    refreshBtn.addEventListener("click", refreshNow);
    byId("banner-reload").addEventListener("click", () => location.reload());
    document.addEventListener("keydown", (e) => {
      if (e.ctrlKey || e.metaKey || e.altKey || e.repeat) return;
      const t = e.target;
      if (t && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName))) return;
      if (e.key === "r" || e.key === "R") {
        e.preventDefault();
        refreshNow();
      } else if (/^[1-8]$/.test(e.key)) {
        e.preventDefault();
        location.hash = "#" + TABS[Number(e.key) - 1];
      }
    });
    document.addEventListener("visibilitychange", () => {
      if (document.hidden) clearTimeout(pollTimer);
      else pollAll();
    });
    window.addEventListener("hashchange", route);
    new ResizeObserver(fitStrip).observe(byId("strip"));

    tick();
    setInterval(tick, 1000);
    route();
    loadSource(snap, true);
    pollTimer = setTimeout(pollAll, POLL_MS);
  }

  init();
})();
