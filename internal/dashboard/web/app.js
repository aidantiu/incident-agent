/* gitops.ymnwri.com dashboard (bento). Polls /api/snapshot; null means unknown and renders as an em dash.
   Everything from the snapshot is written with textContent / attributes, never innerHTML. */
(() => {
  "use strict";

  const POLL_MS = 15000;
  const STALE_MS = 60000;
  const LAG_MS = 90000; // snapshot generated_at behind the server clock by more than this
  const FETCH_TIMEOUT_MS = 10000;
  const DASH = "\u2014";
  const SVGNS = "http://www.w3.org/2000/svg";

  const $ = (sel, root = document) => root.querySelector(sel);
  const byId = (id) => document.getElementById(id);

  /* ---------- value helpers ---------- */

  const isNum = (v) => typeof v === "number" && Number.isFinite(v);
  const numOrNull = (v) => (isNum(v) ? v : null);
  const strOrNull = (v) => (typeof v === "string" && v !== "" ? v : null);
  const boolOrNull = (v) => (typeof v === "boolean" ? v : null);
  const obj = (v) => (v && typeof v === "object" && !Array.isArray(v) ? v : {});
  const fixed = (v, d) => (isNum(v) ? v.toFixed(d) : null);
  const int = (v) => (isNum(v) ? Math.round(v).toLocaleString("en-US") : null);
  const clamp01 = (v) => Math.min(1, Math.max(0, v));
  const orDash = (v) => (v === null || v === undefined ? DASH : v);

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
    if (unit) {
      const u = document.createElement("span");
      u.className = "unit";
      u.textContent = unit;
      el.append(u);
    }
    if (tone) el.dataset.tone = tone;
    else delete el.dataset.tone;
  }

  const setDot = (el, s) => {
    if (el) el.dataset.s = s || "off";
  };
  const setTip = (el, lines) => {
    if (el) el.dataset.tip = Array.isArray(lines) ? lines.join("\n") : lines || "";
  };

  function parseTime(s) {
    if (typeof s !== "string") return null;
    const t = Date.parse(s);
    return Number.isNaN(t) ? null : t;
  }

  function dur(sec, withSec) {
    if (!isNum(sec) || sec < 0) return null;
    sec = Math.floor(sec);
    const d = Math.floor(sec / 86400);
    const h = Math.floor((sec % 86400) / 3600);
    const m = Math.floor((sec % 3600) / 60);
    const s = sec % 60;
    if (d) return d + "d " + h + "h";
    if (h) return h + "h " + m + "m";
    if (m) return withSec ? m + "m " + s + "s" : m + "m";
    return s + "s";
  }

  const coarse = (sec) => {
    const d = dur(sec);
    return d === null ? null : d.split(" ")[0];
  };
  const utcStamp = (ms) => new Date(ms).toISOString().slice(0, 16).replace("T", " ") + "Z";
  const hhmm = (ms) => new Date(ms).toISOString().slice(11, 16);

  /* ---------- tooltip (any element with data-tip) ---------- */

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
    if (t && t.dataset.tip) {
      tipTimer = setTimeout(() => showTip(t.dataset.tip, mouse.x, mouse.y), t.classList.contains("sq") ? 0 : 300);
    }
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

  /* ---------- clocks ---------- */

  const clockFmt = (tz) =>
    new Intl.DateTimeFormat("en-GB", { timeZone: tz, hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
  const utcClock = clockFmt("UTC");
  const mnlClock = clockFmt("Asia/Manila");

  /* ---------- rings ---------- */

  const R = 42;
  const CIRC = 2 * Math.PI * R;

  function svgEl(name, attrs) {
    const n = document.createElementNS(SVGNS, name);
    for (const k in attrs) n.setAttribute(k, attrs[k]);
    return n;
  }

  function initRing(el) {
    if (el._r) return;
    const svg = svgEl("svg", { viewBox: "0 0 100 100", "aria-hidden": "true" });
    svg.append(svgEl("circle", { class: "rt", cx: 50, cy: 50, r: R }));
    const arc = svgEl("circle", {
      class: "ra",
      cx: 50,
      cy: 50,
      r: R,
      transform: "rotate(-90 50 50)",
      "stroke-dasharray": CIRC.toFixed(2),
      "stroke-dashoffset": CIRC.toFixed(2),
    });
    const mark = svgEl("line", { class: "rm" });
    mark.setAttribute("visibility", "hidden");
    svg.append(arc, mark);
    el.prepend(svg);
    el._r = { arc, mark };
  }

  /* frac 0..1 or null; mark = budget fraction for the tick; label = accessible text */
  function setRing(el, frac, tone, mark, label) {
    initRing(el);
    const { arc, mark: tick } = el._r;
    const f = isNum(frac) ? clamp01(frac) : 0;
    arc.setAttribute("stroke-dashoffset", (CIRC * (1 - f)).toFixed(2));
    arc.setAttribute("visibility", isNum(frac) && f > 0 ? "visible" : "hidden");
    if (isNum(frac) && tone) el.dataset.tone = tone;
    else delete el.dataset.tone;
    if (isNum(mark)) {
      const a = clamp01(mark) * 2 * Math.PI - Math.PI / 2;
      tick.setAttribute("x1", (50 + 36 * Math.cos(a)).toFixed(2));
      tick.setAttribute("y1", (50 + 36 * Math.sin(a)).toFixed(2));
      tick.setAttribute("x2", (50 + 49 * Math.cos(a)).toFixed(2));
      tick.setAttribute("y2", (50 + 49 * Math.sin(a)).toFixed(2));
      tick.setAttribute("visibility", "visible");
    } else {
      tick.setAttribute("visibility", "hidden");
    }
    if (label) el.setAttribute("aria-label", label);
  }

  /* ---------- traffic chart ---------- */

  const ENVS = ["staging", "prod"];
  const errFmt = (p) => (p === 0 ? "0.00" : p < 0.01 ? "<0.01" : p.toFixed(2));
  const METRICS = {
    rps: { field: "rps", series: "rps", k: 1, name: "Requests", fmt: (v) => ({ text: v.toFixed(2), unit: "req/s" }) },
    err: { field: "err_ratio", series: "err_ratio", k: 100, name: "5xx ratio", fmt: (v) => ({ text: errFmt(v), unit: "%" }) },
    p95: {
      field: "p95_s",
      series: "p95_s",
      k: 1000,
      name: "p95 latency",
      fmt: (v) => (v >= 1000 ? { text: (v / 1000).toFixed(2), unit: "s" } : { text: String(Math.round(v)), unit: "ms" }),
    },
  };
  let metric = "rps";
  let envsData = {};
  const chartEl = byId("chart");

  const chartObserver = new ResizeObserver(() => drawChart());
  chartObserver.observe(chartEl);

  function chartSeries(name) {
    const m = METRICS[metric];
    const raw = obj(obj(envsData[name]).series)[m.series];
    if (!Array.isArray(raw)) return [];
    return raw
      .filter((p) => Array.isArray(p) && isNum(p[0]))
      .map((p) => [p[0], isNum(p[1]) ? p[1] * m.k : null]);
  }

  function renderLegend() {
    const m = METRICS[metric];
    for (const name of ENVS) {
      const v = numOrNull(obj(envsData[name])[m.field]);
      const el = $(".val", byId("lg-" + name));
      if (v === null) setVal(el, null);
      else {
        const f = m.fmt(v * m.k);
        setVal(el, f.text, f.unit);
      }
    }
  }

  function drawChart() {
    const el = chartEl;
    el.textContent = "";
    const w = Math.round(el.clientWidth);
    const h = Math.round(el.clientHeight);
    const m = METRICS[metric];
    const lines = ENVS.map((name) => ({ name, pts: chartSeries(name) }));
    const all = [];
    for (const l of lines) for (const p of l.pts) if (p[1] !== null) all.push(p);
    const useful = lines.some((l) => l.pts.filter((p) => p[1] !== null).length >= 2);
    el.dataset.empty = useful ? "0" : "1";
    el._c = null;
    if (!w || !h || !useful) return;

    let t0 = Infinity;
    let t1 = -Infinity;
    let hi = 0;
    for (const p of all) {
      if (p[0] < t0) t0 = p[0];
      if (p[0] > t1) t1 = p[0];
      if (p[1] > hi) hi = p[1];
    }
    const ymax = hi > 0 ? hi * 1.15 : 1;
    const span = t1 - t0 || 1;
    const padR = 6;
    const bottom = 24;
    const plotH = h - bottom;
    const x = (t) => ((t - t0) / span) * (w - padR);
    const y = (v) => 6 + (1 - v / ymax) * (plotH - 6);

    const svg = svgEl("svg", { width: w, height: h, viewBox: "0 0 " + w + " " + h, role: "img" });
    el.append(svg);

    // grid + y labels (labels go on top of the lines)
    const labels = [];
    for (const frac of [0, 0.5, 1]) {
      const v = ymax * frac;
      const yy = y(v).toFixed(1);
      svg.append(svgEl("line", { class: "gl", x1: 0, x2: w, y1: yy, y2: yy }));
      if (frac > 0) {
        const t = svgEl("text", { class: "ax", x: 0, y: (y(v) - 6).toFixed(1) });
        t.textContent = m.fmt(v).text;
        labels.push(t);
      }
    }
    // x labels
    const hours = Math.round(span / 3600);
    const xl = [
      ["start", 0, hours ? "-" + hours + "h" : ""],
      ["middle", w / 2, hours > 1 ? "-" + hours / 2 + "h" : ""],
      ["end", w - padR, "now"],
    ];
    for (const [anchor, xx, label] of xl) {
      if (!label) continue;
      const t = svgEl("text", { class: "ax", x: xx, y: h - 4, "text-anchor": anchor });
      t.textContent = label;
      svg.append(t);
    }

    const defs = svgEl("defs", {});
    svg.append(defs);
    for (const l of [...lines].reverse()) {
      let line = "";
      let area = "";
      let seg = [];
      const base = plotH.toFixed(1);
      const flush = () => {
        if (seg.length === 1) line += "M" + seg[0][0].toFixed(1) + " " + seg[0][1].toFixed(1) + "h0.01";
        else if (seg.length > 1) {
          const d = seg.map((q, i) => (i ? "L" : "M") + q[0].toFixed(1) + " " + q[1].toFixed(1)).join("");
          line += d;
          area += d + "L" + seg[seg.length - 1][0].toFixed(1) + " " + base + "L" + seg[0][0].toFixed(1) + " " + base + "Z";
        }
        seg = [];
      };
      for (const p of l.pts) {
        if (p[1] === null) flush();
        else seg.push([x(p[0]), y(p[1])]);
      }
      flush();
      if (!line) continue;
      const gid = "cg-" + l.name;
      const g = svgEl("linearGradient", { id: gid, x1: 0, y1: 0, x2: 0, y2: 1 });
      g.append(
        svgEl("stop", { class: "st", "data-e": l.name, offset: "0", "stop-opacity": "0.28" }),
        svgEl("stop", { class: "st", "data-e": l.name, offset: "1", "stop-opacity": "0" })
      );
      defs.append(g);
      if (area) svg.append(svgEl("path", { d: area, fill: "url(#" + gid + ")" }));
      svg.append(svgEl("path", { class: "ln", "data-e": l.name, d: line }));
    }
    svg.append(...labels);
    for (const l of lines) {
      const last = [...l.pts].reverse().find((p) => p[1] !== null);
      if (last)
        svg.append(svgEl("circle", { class: "curd", "data-e": l.name, cx: x(last[0]).toFixed(1), cy: y(last[1]).toFixed(1), r: 4 }));
    }
    el._c = { lines, x, y, t0, t1, span, w, h, plotH, padR };
    el.setAttribute("aria-label", m.name + " for staging and prod, last 6 hours");
    svg.setAttribute("aria-label", m.name + " for staging and prod, last 6 hours");
  }

  chartEl.addEventListener("pointermove", (ev) => {
    const c = chartEl._c;
    const svg = chartEl.firstElementChild;
    if (!c || !svg) return;
    const r = chartEl.getBoundingClientRect();
    const px = Math.min(Math.max(0, ev.clientX - r.left), c.w - c.padR);
    const tt = c.t0 + (px / (c.w - c.padR)) * c.span;
    const m = METRICS[metric];
    const rows = [];
    let snapX = null;
    let nearest = Infinity;
    for (const l of c.lines) {
      let best = null;
      let bd = Infinity;
      for (const p of l.pts) {
        if (p[1] === null) continue;
        const d = Math.abs(p[0] - tt);
        if (d < bd) {
          bd = d;
          best = p;
        }
      }
      if (best && bd <= 900) {
        const f = m.fmt(best[1]);
        rows.push([l.name, best, f.text + " " + f.unit]);
        if (bd < nearest) {
          nearest = bd;
          snapX = c.x(best[0]);
        }
      }
    }
    for (const n of svg.querySelectorAll(".cur, .hv")) n.remove();
    if (!rows.length) {
      hideTip();
      return;
    }
    svg.append(svgEl("line", { class: "cur", x1: snapX.toFixed(1), x2: snapX.toFixed(1), y1: 0, y2: c.plotH }));
    for (const [name, p] of rows) {
      svg.append(svgEl("circle", { class: "curd hv", "data-e": name, cx: c.x(p[0]).toFixed(1), cy: c.y(p[1]).toFixed(1), r: 4 }));
    }
    const when = hhmm((c.t0 + (snapX / (c.w - c.padR)) * c.span) * 1000) + " UTC";
    showTip([when, ...rows.map((q) => q[0] + "  " + q[2])].join("\n"), ev.clientX, r.top + 16);
  });
  const chartLeave = () => {
    hideTip();
    const svg = chartEl.firstElementChild;
    if (svg) for (const n of svg.querySelectorAll(".cur, .hv")) n.remove();
  };
  chartEl.addEventListener("pointerleave", chartLeave);
  chartEl.addEventListener("pointercancel", chartLeave);

  for (const b of document.querySelectorAll(".seg button")) {
    b.addEventListener("click", () => {
      metric = b.dataset.m;
      for (const o of document.querySelectorAll(".seg button")) o.setAttribute("aria-pressed", String(o === b));
      renderLegend();
      drawChart();
    });
  }

  /* ---------- tile renderers ---------- */

  function renderNode(n) {
    n = obj(n);
    const ready = boolOrNull(n.ready);
    const name = strOrNull(n.name);
    setDot(byId("node-dot"), ready === null ? "off" : ready ? "ok" : "err");

    const cpu = numOrNull(n.cpu_pct);
    const mem = numOrNull(n.mem_pct);
    const budget = numOrNull(n.mem_budget_pct) > 0 ? n.mem_budget_pct : null;
    const disk = numOrNull(n.disk_pct);
    const temp = numOrNull(n.temp_c);
    const up = dur(numOrNull(n.uptime_s));
    const pods = numOrNull(n.pods_running);
    const series = obj(n.series);

    const memTone = mem === null ? null : mem >= 95 ? "err" : budget !== null && mem > budget ? "warn" : null;
    setRing(byId("r-mem"), mem === null ? null : mem / 100, memTone, budget === null ? null : budget / 100, "Memory " + orDash(fixed(mem, 1)) + " percent");
    setVal(byId("n-mem"), mem === null ? null : Math.round(mem).toString(), "%", memTone);
    const cpuTone = cpu === null ? null : cpu >= 90 ? "err" : cpu >= 75 ? "warn" : null;
    setVal(byId("n-cpu"), fixed(cpu, 1), "%", cpuTone);

    const parts = [];
    parts.push(temp === null ? DASH : temp.toFixed(0) + " \u00b0C");
    parts.push(up === null ? DASH : up);
    parts.push(pods === null ? DASH : pods + (pods === 1 ? " pod" : " pods"));
    setText(byId("n-line"), parts.join(" \u00b7 "));

    const peak = maxOf(series.cpu_pct);
    setTip(byId("t-node"), [
      orDash(name) + " \u00b7 " + (ready === null ? DASH : ready ? "Ready" : "Not ready"),
      "CPU " + orDash(fixed(cpu, 1)) + "%  (6h peak " + orDash(fixed(peak, 1)) + "%)",
      "Memory " + orDash(fixed(mem, 1)) + "%  (budget " + orDash(budget) + "%)",
      "Disk " + orDash(fixed(disk, 1)) + "%",
      "Temp " + orDash(fixed(temp, 1)) + " \u00b0C",
      "Uptime " + orDash(up),
      "Pods running " + orDash(int(pods)),
    ]);
  }

  function maxOf(series) {
    if (!Array.isArray(series)) return null;
    let m = null;
    for (const p of series) if (Array.isArray(p) && isNum(p[1]) && (m === null || p[1] > m)) m = p[1];
    return m;
  }

  const PHASE_TONE = { Healthy: "ok", Progressing: "info", Paused: "warn", Degraded: "err" };

  function renderEnv(root, e) {
    e = obj(e);
    const f = (k) => $('[data-f="' + k + '"]', root);
    const phase = strOrNull(e.rollout_phase);
    setDot(f("dot"), phase ? PHASE_TONE[phase] || "off" : "off");
    setText(f("phase"), phase);

    const slo = numOrNull(e.slo_budget_remaining);
    const tone = slo === null ? null : slo >= 0.5 ? null : slo >= 0.2 ? "warn" : "err";
    setRing(f("ring"), slo, tone, null, root.dataset.env + " SLO budget left " + (slo === null ? "unknown" : Math.round(slo * 100) + " percent"));
    setVal(f("slo"), slo === null ? null : Math.round(slo * 100).toString(), "%", tone);

    const image = strOrNull(e.image);
    setText(f("image"), image);
    const rps = numOrNull(e.rps);
    const err = numOrNull(e.err_ratio);
    const p95 = numOrNull(e.p95_s);
    const p95t = p95 === null ? null : METRICS.p95.fmt(p95 * 1000);
    const parts = [];
    if (rps !== null) parts.push(rps.toFixed(2) + " req/s");
    if (p95t !== null) parts.push(p95t.text + " " + p95t.unit);
    setText(f("line"), parts.length ? parts.join(" \u00b7 ") : null);

    const cw = numOrNull(e.canary_weight);
    setTip(root, [
      root.dataset.env + " \u00b7 " + orDash(phase),
      "Image " + orDash(image),
      "Canary " + (cw === null ? DASH : cw + "%"),
      "Requests " + (rps === null ? DASH : rps.toFixed(2) + " req/s"),
      "5xx " + (err === null ? DASH : errFmt(err * 100) + "%"),
      "p95 " + (p95t === null ? DASH : p95t.text + " " + p95t.unit),
      "SLO budget left " + (slo === null ? DASH : Math.round(slo * 100) + "%"),
    ]);
  }

  function renderEnvs(envs) {
    envsData = {};
    if (Array.isArray(envs)) for (const e of envs) if (e && typeof e.name === "string") envsData[e.name] = e;
    for (const name of ENVS) renderEnv(byId("env-" + name), envsData[name]);
    renderLegend();
    drawChart();
  }

  const HEALTH_TONE = { Healthy: "ok", Progressing: "info", Degraded: "err", Suspended: "warn", Missing: "warn", Unknown: "off" };

  function renderApps(apps) {
    const box = byId("matrix");
    const big = byId("apps-big");
    const changedEl = byId("apps-changed");
    box.textContent = "";
    changedEl.hidden = true;
    if (!Array.isArray(apps)) {
      setVal(big, null);
      setTip(byId("t-apps"), "");
      return;
    }
    let ok = 0;
    let bad = false;
    const changed = [];
    const frag = document.createDocumentFragment();
    for (const a of apps) {
      const app = obj(a);
      const name = strOrNull(app.name) || DASH;
      const isOk = app.sync === "Synced" && app.health === "Healthy";
      if (isOk) ok++;
      if (app.health === "Degraded" || app.health === "Missing") bad = true;
      let tone = HEALTH_TONE[app.health] || "off";
      if (tone === "ok" && app.sync !== "Synced") tone = "warn";
      const syncs = numOrNull(app.syncs_24h);
      const sq = document.createElement("span");
      sq.className = "sq";
      sq.setAttribute("role", "img");
      sq.dataset.s = tone;
      const detail = orDash(strOrNull(app.sync)) + " \u00b7 " + orDash(strOrNull(app.health));
      const lines = [name, detail];
      if (syncs !== null) lines.push(syncs + (syncs === 1 ? " sync" : " syncs") + " in 24h");
      if (syncs !== null && syncs > 0) {
        sq.dataset.ch = "1";
        changed.push(name);
      }
      sq.dataset.tip = lines.join("\n");
      sq.setAttribute("aria-label", lines.join(", "));
      frag.append(sq);
    }
    box.append(frag);
    setVal(big, ok + "/" + apps.length, null, apps.length === 0 ? null : ok === apps.length ? null : bad ? "err" : "warn");
    if (apps.length === 0) setVal(big, "0");
    if (changed.length) {
      changedEl.hidden = false;
      changedEl.textContent = changed.length + " changed today";
      changedEl.dataset.tip = changed.join("\n");
    }
    setTip(byId("t-apps"), "");
  }

  const SEV_RANK = { critical: 0, warning: 1, info: 2 };
  const SEV_TONE = { critical: "err", warning: "warn", info: "info" };

  function renderAlerts(alerts) {
    const big = byId("al-big");
    const chips = byId("al-chips");
    chips.textContent = "";
    if (!Array.isArray(alerts)) {
      setVal(big, null);
      setTip(byId("t-alerts"), "");
      return;
    }
    const list = alerts.map(obj).sort((a, b) => (SEV_RANK[a.severity] ?? 9) - (SEV_RANK[b.severity] ?? 9));
    let worst = null;
    for (const a of list) {
      const t = SEV_TONE[a.severity];
      if (t === "err") worst = "err";
      else if (t === "warn" && worst !== "err") worst = "warn";
    }
    setVal(big, String(list.length), null, list.length === 0 ? "ok" : worst);
    const tipLines = [];
    const frag = document.createDocumentFragment();
    list.forEach((a, i) => {
      const name = strOrNull(a.name) || DASH;
      const since = parseTime(a.since);
      const ageTxt = since === null ? DASH : dur((Date.now() - since) / 1000) || DASH;
      const line = (strOrNull(a.severity) || DASH) + " \u00b7 " + name + "\n" + orDash(strOrNull(a.namespace)) + " \u00b7 " + ageTxt + (isNum(a.count) ? " \u00b7 \u00d7" + a.count : "");
      tipLines.push(line);
      if (i >= 3) return;
      const li = document.createElement("li");
      li.className = "pill";
      li.dataset.tip = line;
      const d = document.createElement("i");
      d.className = "dot";
      d.dataset.s = SEV_TONE[a.severity] || "off";
      const sp = document.createElement("span");
      sp.textContent = name;
      li.append(d, sp);
      frag.append(li);
    });
    if (list.length > 3) {
      const more = document.createElement("li");
      more.className = "pill more";
      more.textContent = "+" + (list.length - 3) + " more";
      frag.append(more);
    }
    chips.append(frag);
    setTip(byId("t-alerts"), list.length ? tipLines.join("\n\n") : "");
  }

  function renderAgent(a) {
    a = obj(a);
    const up = boolOrNull(a.up);
    setDot(byId("ag-dot"), up === null ? "off" : up ? "ok" : "err");
    const inc = obj(a.incidents);
    const pub = obj(a.publish);
    const taps = obj(a.taps);
    setVal(byId("ag-analysed"), int(numOrNull(inc.analysed)));

    const one = boolOrNull(a.one_tap);
    const pill = byId("ag-onetap");
    pill.textContent = one === null ? DASH : one ? "One-tap on" : "One-tap off";
    pill.dataset.tone = one ? "warn" : "off";

    const last = byId("ag-last");
    last.textContent = "";
    const li = a.last_incident;
    if (li === null || li === undefined) {
      last.textContent = up === null ? DASH : "No incidents recorded";
    } else {
      const i = obj(li);
      const at = parseTime(i.at);
      const rel = document.createElement("span");
      if (at === null) rel.textContent = DASH;
      else {
        rel.dataset.rel = String(at);
        rel.dataset.relKind = "ago";
        rel.textContent = (coarse((Date.now() - at) / 1000) || DASH) + " ago";
      }
      last.append(rel, " \u00b7 " + orDash(strOrNull(i.env)) + " \u00b7 " + orDash(strOrNull(i.root_cause)));
    }
    setTip(byId("t-agent"), [
      "Agent " + (up === null ? DASH : up ? "up" : "down") + " \u00b7 " + orDash(strOrNull(a.version)),
      "Analysed " + orDash(int(numOrNull(inc.analysed))) + " \u00b7 degraded " + orDash(int(numOrNull(inc.degraded))),
      "Published " + orDash(int(numOrNull(pub.created))) + " \u00b7 failed " + orDash(int(numOrNull(pub.failed))),
      "Taps approved " + orDash(int(numOrNull(taps.approved))) + " \u00b7 ignored " + orDash(int(numOrNull(taps.ignored))) + " \u00b7 refused " + orDash(int(numOrNull(taps.refused))),
      "Tokens 24h " + orDash(int(numOrNull(a.tokens_24h))),
      li ? "Last incident " + orDash(parseTime(obj(li).at) === null ? null : utcStamp(parseTime(obj(li).at))) : "",
    ].filter(Boolean));
  }

  function renderEvals(ev) {
    ev = obj(ev);
    const top1 = numOrNull(ev.strict_top1_pct);
    const cit = numOrNull(ev.verified_citations_pct);
    setRing(byId("r-top1"), top1 === null ? null : top1 / 100, null, null, "Strict top-1 " + (top1 === null ? "unknown" : top1.toFixed(1) + " percent"));
    setRing(byId("r-cit"), cit === null ? null : cit / 100, null, null, "Verified citations " + (cit === null ? "unknown" : cit.toFixed(1) + " percent"));
    setVal(byId("ev-top1"), fixed(top1, 1));
    setVal(byId("ev-cit"), fixed(cit, 1));
    setTip(byId("t-evals"), [
      "Strict top-1 " + orDash(fixed(top1, 1)) + "%",
      "Verified citations " + orDash(fixed(cit, 1)) + "%",
      "Cases " + orDash(int(numOrNull(ev.cases))),
      "Run " + orDash(strOrNull(ev.date)),
      "Prompt " + orDash(strOrNull(ev.prompt_version)),
      "Model " + orDash(strOrNull(ev.model)),
    ]);
  }

  function renderLogs(logs) {
    const ul = byId("logs");
    const count = byId("lg-count");
    ul.textContent = "";
    const empty = (dotTone, text) => {
      const li = document.createElement("li");
      li.className = "empty";
      if (dotTone) {
        const d = document.createElement("i");
        d.className = "dot";
        d.dataset.s = dotTone;
        li.append(d);
      }
      li.append(text);
      ul.append(li);
    };
    if (!Array.isArray(logs)) {
      count.textContent = "";
      empty(null, DASH);
      return;
    }
    count.textContent = logs.length ? String(logs.length) : "";
    if (logs.length === 0) {
      empty("ok", "No errors in the last hour");
      return;
    }
    const rows = logs
      .map(obj)
      .map((l) => ({ env: strOrNull(l.env), at: parseTime(l.at), line: typeof l.line === "string" ? l.line : "" }))
      .sort((a, b) => (b.at ?? 0) - (a.at ?? 0))
      .slice(0, 5);
    const frag = document.createDocumentFragment();
    for (const r of rows) {
      const li = document.createElement("li");
      const t = document.createElement("time");
      t.className = "num";
      if (r.at === null) t.textContent = DASH;
      else {
        t.dataset.rel = String(r.at);
        t.dataset.relKind = "dur";
        t.textContent = dur((Date.now() - r.at) / 1000) || DASH;
      }
      const d = document.createElement("i");
      d.className = "dot";
      if (r.env === "staging" || r.env === "prod") d.dataset.e = r.env;
      const l = document.createElement("span");
      l.className = "l";
      l.textContent = r.line;
      const text = r.line.length > 600 ? r.line.slice(0, 600) + "\u2026" : r.line;
      li.dataset.tip = (r.env || DASH) + " \u00b7 " + (r.at === null ? DASH : utcStamp(r.at)) + "\n" + text;
      li.append(t, d, l);
      frag.append(li);
    }
    ul.append(frag);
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
      text.textContent = DASH;
    } else if (errs.length === 0) {
      setDot(dot, "ok");
      text.textContent = "All collectors ok";
    } else {
      const list = errs.filter((e) => typeof e === "string");
      setDot(dot, "warn");
      text.textContent = list.length === 1 ? list[0] : list.length + " collector errors";
      box.dataset.tip = list.join("\n");
      box.dataset.tone = "warn";
    }
  }

  /* ---------- state: polling, staleness, banner ---------- */

  let data = null;
  const S = {
    lastGoodAt: 0, // Date.now() of the last good response
    lagMs: null, // server clock (Date header) minus snapshot generated_at
    error: null, // string for the last failed attempt, null if it succeeded
    expired: false,
    inflight: false,
    timer: 0,
    shown: "",
  };

  function applySnapshot(d) {
    data = d;
    const safe = (name, fn) => {
      try {
        fn();
      } catch (err) {
        console.error("render " + name + " failed", err);
      }
    };
    safe("node", () => renderNode(d.node));
    safe("envs", () => renderEnvs(d.envs));
    safe("apps", () => renderApps(d.apps));
    safe("alerts", () => renderAlerts(d.alerts));
    safe("agent", () => renderAgent(d.agent));
    safe("evals", () => renderEvals(d.evals));
    safe("logs", () => renderLogs(d.logs));
    safe("footer", () => renderFooter(d));
    byId("grid").setAttribute("aria-busy", "false");
  }

  const ago = (ms) => (dur(ms / 1000, true) || "0s") + " ago";

  function updateStatus() {
    const now = Date.now();
    const age = S.lastGoodAt ? now - S.lastGoodAt : null;
    const lagging = S.lagMs !== null && S.lagMs > LAG_MS;
    let state;
    if (S.expired) state = "expired";
    else if (age === null) state = S.error ? "error" : "connecting";
    else if (S.error) state = "error";
    else if (age > STALE_MS || lagging) state = "stale";
    else state = "live";

    byId("live").dataset.state = state;
    const labels = { live: "Live", stale: "Stale", error: "Offline", expired: "Signed out", connecting: "Connecting" };
    const lab = byId("live-label");
    lab.hidden = state === "live" || state === "connecting";
    lab.textContent = labels[state];
    // Age of the data itself: time since we fetched it plus how old it already was when served.
    const dataAge = age === null ? null : age + (S.lagMs || 0);
    byId("live-pre").hidden = dataAge === null;
    byId("live-age").textContent = dataAge === null ? (state === "connecting" ? "connecting" : "no data yet") : ago(dataAge);

    byId("grid").dataset.dim = data && state !== "live" ? "1" : "0";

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
      msg = "Snapshot unavailable (" + S.error + ")." + (age === null ? " No data yet." : " Showing data from " + ago(age) + ".");
      tone = "err";
    } else if (state === "stale") {
      msg =
        lagging && age <= STALE_MS
          ? "Snapshot data is " + dur(S.lagMs / 1000) + " old; the collector may be behind."
          : "Data is stale: last update " + ago(age) + ".";
    }
    banner.hidden = msg === null;
    if (msg !== null) {
      banner.dataset.tone = tone;
      byId("banner-text").textContent = msg;
      setDot(byId("banner-dot"), tone);
    }

    if (state !== S.shown) {
      S.shown = state;
      byId("sr-status").textContent = msg || (state === "live" ? "Dashboard is live" : labels[state]);
    }
  }

  function tick() {
    const now = new Date();
    byId("clock-utc").textContent = utcClock.format(now) + " UTC";
    byId("clock-mnl").textContent = mnlClock.format(now) + " MNL";
    // Relative times that polling does not refresh.
    for (const el of document.querySelectorAll("[data-rel]")) {
      const sec = (now.getTime() - Number(el.dataset.rel)) / 1000;
      const text = el.dataset.relKind === "ago" ? coarse(sec) : dur(sec);
      el.textContent = text === null ? DASH : el.dataset.relKind === "ago" ? text + " ago" : text;
    }
    updateStatus();
  }

  const refreshBtn = byId("refresh");

  function schedule() {
    clearTimeout(S.timer);
    if (document.hidden) return;
    S.timer = setTimeout(poll, POLL_MS);
  }

  async function poll() {
    if (S.inflight) return;
    S.inflight = true;
    clearTimeout(S.timer);
    refreshBtn.setAttribute("aria-busy", "true");
    const ac = new AbortController();
    const to = setTimeout(() => ac.abort(), FETCH_TIMEOUT_MS);
    try {
      const res = await fetch("/api/snapshot", {
        signal: ac.signal,
        cache: "no-store",
        credentials: "same-origin",
        redirect: "manual",
        headers: { Accept: "application/json" },
      });
      if (res.type === "opaqueredirect" || res.status === 401) {
        S.expired = true;
        S.error = "session expired";
      } else if (!res.ok) {
        throw new Error("HTTP " + res.status);
      } else {
        let d;
        try {
          d = await res.json();
        } catch (_) {
          throw new Error("invalid JSON");
        }
        if (!d || typeof d !== "object" || Array.isArray(d)) throw new Error("unexpected response");
        const srv = Date.parse(res.headers.get("Date") || "");
        const gen = parseTime(d.generated_at);
        S.lagMs = !Number.isNaN(srv) && gen !== null ? Math.max(0, srv - gen) : null;
        S.lastGoodAt = Date.now();
        S.error = null;
        S.expired = false;
        applySnapshot(d);
      }
    } catch (err) {
      S.expired = false;
      S.error = err && err.name === "AbortError" ? "timed out" : err instanceof TypeError ? "network error" : (err && err.message) || "failed";
    } finally {
      clearTimeout(to);
      S.inflight = false;
      refreshBtn.removeAttribute("aria-busy");
      updateStatus();
      schedule();
    }
  }

  /* ---------- wiring ---------- */

  function init() {
    const tpl = byId("tpl-env");
    for (const name of ENVS) {
      const root = byId("env-" + name);
      root.append(tpl.content.cloneNode(true));
      $('[data-f="name"]', root).textContent = name;
      initRing($('[data-f="ring"]', root));
    }
    for (const id of ["r-mem", "r-top1", "r-cit"]) initRing(byId(id));

    // Em dash state until the first snapshot lands.
    renderNode(null);
    renderEnvs(null);
    renderApps(null);
    renderAlerts(null);
    renderAgent(null);
    renderEvals(null);
    renderLogs(null);
    renderFooter(null);
    tick();
    setInterval(tick, 1000);

    refreshBtn.addEventListener("click", poll);
    byId("banner-reload").addEventListener("click", () => location.reload());
    document.addEventListener("keydown", (e) => {
      if (e.key !== "r" && e.key !== "R") return;
      if (e.ctrlKey || e.metaKey || e.altKey || e.repeat) return;
      const t = e.target;
      if (t && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName))) return;
      e.preventDefault();
      poll();
    });
    document.addEventListener("visibilitychange", () => {
      if (document.hidden) clearTimeout(S.timer);
      else poll();
    });
    poll();
  }

  init();
})();
