/* gitops.ymnwri.com dashboard. Polls /api/snapshot; null means unknown and renders as an em dash. */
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

  function setText(el, text) {
    if (!el) return;
    el.textContent = text == null ? DASH : text;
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

  function setDot(el, s) {
    if (el) el.dataset.s = s || "off";
  }

  function setPill(el, text, tone) {
    if (!el) return;
    el.textContent = text == null ? DASH : text;
    el.dataset.tone = text == null ? "off" : tone || "off";
  }

  /* frac in 0..1 (clamped) or null */
  function setBar(el, frac, tone) {
    if (!el) return;
    const fill = el.firstElementChild;
    fill.style.transform = "scaleX(" + (isNum(frac) ? clamp01(frac) : 0) + ")";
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
    const h = Math.floor((sec % 86400) / 3600);
    const m = Math.floor((sec % 3600) / 60);
    const s = sec % 60;
    if (d) return d + "d " + h + "h";
    if (h) return h + "h " + m + "m";
    if (m) return withSec ? m + "m " + s + "s" : m + "m";
    return s + "s";
  }

  const utcStamp = (ms) => new Date(ms).toISOString().slice(0, 16).replace("T", " ") + "Z";

  /* ---------- clocks ---------- */

  const clockFmt = (tz) =>
    new Intl.DateTimeFormat("en-GB", {
      timeZone: tz,
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
      hourCycle: "h23",
    });
  const utcClock = clockFmt("UTC");
  const mnlClock = clockFmt("Asia/Manila");

  /* ---------- sparklines ---------- */

  const tip = byId("tip");
  const sparkObserver = new ResizeObserver((entries) => {
    for (const e of entries) drawSpark(e.target);
  });

  function initSpark(el) {
    if (!el || el._init) return;
    el._init = true;
    sparkObserver.observe(el);
    el.addEventListener("pointermove", (ev) => sparkHover(el, ev));
    el.addEventListener("pointerleave", () => sparkLeave(el));
    el.addEventListener("pointercancel", () => sparkLeave(el));
  }

  /* series: [[unix_s, value|null], ...]; opts: {fmt(v), zero, ref, label} */
  function setSpark(el, series, opts) {
    if (!el) return;
    initSpark(el);
    const pts = Array.isArray(series)
      ? series
          .filter((p) => Array.isArray(p) && isNum(p[0]))
          .map((p) => [p[0], isNum(p[1]) ? p[1] : null])
      : [];
    el._s = { pts, opts: opts || {} };
    drawSpark(el);
  }

  function svgEl(name, attrs) {
    const n = document.createElementNS(SVGNS, name);
    for (const k in attrs) n.setAttribute(k, attrs[k]);
    return n;
  }

  function drawSpark(el) {
    const st = el._s;
    el.textContent = "";
    if (!st) return;
    const w = Math.round(el.clientWidth);
    const h = Math.round(el.clientHeight);
    const { pts, opts } = st;
    const vals = pts.filter((p) => p[1] !== null);
    st.vals = vals;
    el.dataset.empty = vals.length < 2 ? "1" : "0";
    if (!w || !h) return;

    const svg = svgEl("svg", { width: w, height: h, viewBox: "0 0 " + w + " " + h, role: "img" });
    el.append(svg);
    const padY = 4;
    const padX = 3;

    if (vals.length < 2) {
      svg.append(svgEl("line", { class: "base", x1: 0, x2: w, y1: h - padY, y2: h - padY }));
      svg.setAttribute("aria-label", (opts.label || "series") + ": no data");
      st.scale = null;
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
    }
    const t0 = pts[0][0];
    const t1 = pts[pts.length - 1][0];
    const span = t1 - t0 || 1;
    const x = (t) => padX + ((t - t0) / span) * (w - 2 * padX);
    const y = (v) => padY + (1 - (v - lo) / (hi - lo)) * (h - 2 * padY);
    st.scale = { x, y, t0, t1, span, padX, w, h };

    if (isNum(opts.ref)) {
      const yr = y(opts.ref).toFixed(1);
      svg.append(svgEl("line", { class: "ref", x1: 0, x2: w, y1: yr, y2: yr }));
    }

    // Break the line at null gaps.
    let line = "";
    let area = "";
    let seg = [];
    const flush = () => {
      if (seg.length === 1) {
        const [px, py] = seg[0];
        line += "M" + px.toFixed(1) + " " + py.toFixed(1) + "h0.01";
      } else if (seg.length > 1) {
        const d = seg.map((q, i) => (i ? "L" : "M") + q[0].toFixed(1) + " " + q[1].toFixed(1)).join("");
        line += d;
        const base = (h - padY).toFixed(1);
        area +=
          d + "L" + seg[seg.length - 1][0].toFixed(1) + " " + base + "L" + seg[0][0].toFixed(1) + " " + base + "Z";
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

    const f = opts.fmt || String;
    svg.setAttribute(
      "aria-label",
      (opts.label || "series") +
        ", last 6 hours: now " + f(last[1]) + ", min " + f(dataLo) + ", max " + f(dataHi)
    );
  }

  function sparkHover(el, ev) {
    const st = el._s;
    if (!st || !st.scale || !st.vals || st.vals.length < 2) return;
    const svg = el.firstElementChild;
    if (!svg) return;
    const r = el.getBoundingClientRect();
    const px = ev.clientX - r.left;
    const { x, y } = st.scale;
    let best = st.vals[0];
    let bd = Infinity;
    for (const p of st.vals) {
      const d = Math.abs(x(p[0]) - px);
      if (d < bd) {
        bd = d;
        best = p;
      }
    }
    let cur = svg.querySelector(".cur");
    let dot = svg.querySelector(".curd");
    if (!cur) {
      cur = svgEl("line", { class: "cur", y1: 0, y2: st.scale.h });
      dot = svgEl("circle", { class: "curd", r: 3 });
      svg.append(cur, dot);
    }
    const cx = x(best[0]).toFixed(1);
    cur.setAttribute("x1", cx);
    cur.setAttribute("x2", cx);
    dot.setAttribute("cx", cx);
    dot.setAttribute("cy", y(best[1]).toFixed(1));
    const f = st.opts.fmt || String;
    tip.textContent = new Date(best[0] * 1000).toISOString().slice(11, 16) + " UTC  " + f(best[1]);
    tip.hidden = false;
    const tw = tip.offsetWidth;
    const left = Math.min(Math.max(8, ev.clientX - tw / 2), window.innerWidth - tw - 8);
    tip.style.left = left + "px";
    tip.style.top = Math.max(8, r.top - 30) + "px";
  }

  function sparkLeave(el) {
    tip.hidden = true;
    const svg = el.firstElementChild;
    if (!svg) return;
    for (const n of svg.querySelectorAll(".cur, .curd")) n.remove();
  }

  const lastVal = (series) => {
    if (!Array.isArray(series)) return null;
    for (let i = series.length - 1; i >= 0; i--) {
      const p = series[i];
      if (Array.isArray(p) && isNum(p[1])) return p[1];
    }
    return null;
  };
  const maxVal = (series) => {
    if (!Array.isArray(series)) return null;
    let m = null;
    for (const p of series) if (Array.isArray(p) && isNum(p[1]) && (m === null || p[1] > m)) m = p[1];
    return m;
  };

  /* ---------- formatters (value -> display string with unit) ---------- */

  const fPct = (v) => v.toFixed(1) + "%";
  const fRps = (v) => v.toFixed(2) + " req/s";
  const fErr = (v) => errText(v) + "%";
  const fP95 = (v) => {
    const t = p95Text(v);
    return t.text + " " + t.unit;
  };
  function errText(ratio) {
    const p = ratio * 100;
    if (p === 0) return "0.00";
    if (p < 0.01) return "<0.01";
    return p.toFixed(2);
  }
  function p95Text(s) {
    return s < 1 ? { text: String(Math.round(s * 1000)), unit: "ms" } : { text: s.toFixed(2), unit: "s" };
  }

  /* ---------- panel renderers ---------- */

  function renderNode(n) {
    n = obj(n);
    const ready = boolOrNull(n.ready);
    setText(byId("node-name"), strOrNull(n.name));
    setDot(byId("node-dot"), ready === null ? "off" : ready ? "ok" : "err");
    setPill(byId("node-ready"), ready === null ? null : ready ? "Ready" : "Not ready", ready ? "ok" : "err");

    const cpu = numOrNull(n.cpu_pct);
    const mem = numOrNull(n.mem_pct);
    const budget = numOrNull(n.mem_budget_pct);
    const disk = numOrNull(n.disk_pct);
    const series = obj(n.series);

    setVal(byId("n-cpu"), fixed(cpu, 1), "%", cpu !== null && cpu >= 90 ? "err" : cpu !== null && cpu >= 75 ? "warn" : null);
    setBar(byId("n-cpu-bar"), cpu === null ? null : cpu / 100, cpu >= 90 ? "err" : cpu >= 75 ? "warn" : null);
    const peak = maxVal(series.cpu_pct);
    setText(byId("n-cpu-sub"), peak === null ? "6h peak " + DASH : "6h peak " + peak.toFixed(1) + "%");

    const memTone = mem === null ? null : mem >= 95 ? "err" : budget !== null && mem > budget ? "warn" : null;
    setVal(byId("n-mem"), fixed(mem, 1), "%", memTone);
    setBar(byId("n-mem-bar"), mem === null ? null : mem / 100, memTone);
    const mark = byId("n-mem-mark");
    mark.hidden = budget === null;
    if (budget !== null) mark.style.left = clamp01(budget / 100) * 100 + "%";
    setText(byId("n-mem-sub"), budget === null ? "budget " + DASH : "budget " + budget.toFixed(0) + "%");

    const diskTone = disk === null ? null : disk >= 90 ? "err" : disk >= 80 ? "warn" : null;
    setVal(byId("n-disk"), fixed(disk, 1), "%", diskTone);
    setBar(byId("n-disk-bar"), disk === null ? null : disk / 100, diskTone);
    setText(byId("n-disk-sub"), disk === null ? "free " + DASH : "free " + (100 - disk).toFixed(1) + "%");

    const temp = numOrNull(n.temp_c);
    setText(byId("n-temp"), temp === null ? null : temp.toFixed(1) + " \u00b0C");
    setText(byId("n-uptime"), dur(numOrNull(n.uptime_s)));
    setText(byId("n-pods"), int(numOrNull(n.pods_running)));

    setSpark(byId("sp-cpu"), series.cpu_pct, { fmt: fPct, label: "Node CPU" });
    setSpark(byId("sp-mem"), series.mem_pct, { fmt: fPct, ref: budget, label: "Node memory" });
    const cl = lastVal(series.cpu_pct);
    const ml = lastVal(series.mem_pct);
    setText(byId("sp-cpu-v"), cl === null ? null : fPct(cl));
    setText(byId("sp-mem-v"), ml === null ? null : fPct(ml));
  }

  const PHASE_TONE = { Healthy: "ok", Progressing: "info", Paused: "warn", Degraded: "err" };

  function renderEnv(root, e) {
    e = obj(e);
    const f = (k) => $('[data-f="' + k + '"]', root);
    const phase = strOrNull(e.rollout_phase);
    const tone = phase ? PHASE_TONE[phase] || "off" : "off";
    setDot(f("dot"), phase ? (tone === "off" ? "off" : tone) : "off");
    setPill(f("phase"), phase, tone);

    const image = strOrNull(e.image);
    const img = f("image");
    setText(img, image);
    img.title = image || "";
    const cw = numOrNull(e.canary_weight);
    setText(f("canary"), cw === null ? null : cw + "%");

    const series = obj(e.series);
    const rps = numOrNull(e.rps);
    setVal(f("rps"), fixed(rps, 2), "req/s");
    const err = numOrNull(e.err_ratio);
    setVal(f("err"), err === null ? null : errText(err), "%", err !== null && err >= 0.05 ? "err" : err !== null && err >= 0.01 ? "warn" : null);
    const p95 = numOrNull(e.p95_s);
    if (p95 === null) setVal(f("p95"), null);
    else {
      const t = p95Text(p95);
      setVal(f("p95"), t.text, t.unit);
    }

    const name = root.dataset.env;
    setSpark(f("sp-rps"), series.rps, { fmt: fRps, label: name + " requests per second" });
    setSpark(f("sp-err"), Array.isArray(series.err_ratio) ? series.err_ratio.map((p) => (Array.isArray(p) ? [p[0], isNum(p[1]) ? p[1] * 100 : null] : p)) : null, {
      fmt: (v) => (v === 0 ? "0.00%" : v < 0.01 ? "<0.01%" : v.toFixed(2) + "%"),
      zero: true,
      label: name + " 5xx ratio",
    });
    setSpark(f("sp-p95"), series.p95_s, { fmt: fP95, label: name + " p95 latency" });

    const slo = numOrNull(e.slo_budget_remaining);
    const sloTone = slo === null ? null : slo >= 0.5 ? "ok" : slo >= 0.2 ? "warn" : "err";
    setVal(f("slo"), slo === null ? null : Math.round(slo * 100).toString(), "%", sloTone === "ok" ? null : sloTone);
    setBar(f("slo-bar"), slo, sloTone);
  }

  function renderEnvs(envs) {
    const list = Array.isArray(envs) ? envs : [];
    for (const name of ["staging", "prod"]) {
      renderEnv(byId("env-" + name), list.find((e) => e && e.name === name));
    }
  }

  const SYNC_TONE = { Synced: "ok", OutOfSync: "warn" };
  const HEALTH_TONE = { Healthy: "ok", Progressing: "info", Degraded: "err", Suspended: "warn", Missing: "warn", Unknown: "off" };

  function appCell(label, tones) {
    const s = document.createElement("span");
    s.className = "st";
    const d = document.createElement("i");
    d.className = "dot";
    const l = strOrNull(label);
    d.dataset.s = l ? tones[l] || "off" : "off";
    s.append(d, l || DASH);
    return s;
  }

  function renderApps(apps) {
    const ul = byId("apps");
    ul.textContent = "";
    if (!Array.isArray(apps)) {
      const li = document.createElement("li");
      li.className = "empty";
      li.textContent = DASH;
      ul.append(li);
      setPill(byId("apps-sum"), null);
      return;
    }
    if (apps.length === 0) {
      const li = document.createElement("li");
      li.className = "empty";
      li.textContent = "No applications reported";
      ul.append(li);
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
      const li = document.createElement("li");
      li.dataset.ok = isOk ? "1" : "0";
      const nm = document.createElement("span");
      nm.className = "nm";
      nm.textContent = strOrNull(app.name) || DASH;
      nm.title = strOrNull(app.name) || "";
      li.append(nm, appCell(app.sync, SYNC_TONE), appCell(app.health, HEALTH_TONE));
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
    byId("alerts-table").hidden = !Array.isArray(alerts) || alerts.length === 0;
    if (!Array.isArray(alerts)) {
      empty.hidden = false;
      empty.textContent = DASH;
      setPill(byId("alerts-sum"), null);
      return;
    }
    if (alerts.length === 0) {
      empty.hidden = false;
      empty.textContent = "No active alerts";
      setPill(byId("alerts-sum"), "0 firing", "ok");
      return;
    }
    empty.hidden = true;
    let worst = "info";
    const frag = document.createDocumentFragment();
    for (const a of alerts) {
      const al = obj(a);
      const sev = strOrNull(al.severity);
      const tone = sev ? SEV_TONE[sev] || "off" : "off";
      if (tone === "err") worst = "err";
      else if (tone === "warn" && worst !== "err") worst = "warn";
      const tr = document.createElement("tr");
      const tdSev = document.createElement("td");
      const s = document.createElement("span");
      s.className = "sev";
      const d = document.createElement("i");
      d.className = "dot";
      d.dataset.s = tone;
      s.append(d, sev || DASH);
      tdSev.append(s);
      const tdName = document.createElement("td");
      tdName.className = "an";
      const nm = document.createElement("span");
      nm.className = "t";
      nm.textContent = strOrNull(al.name) || DASH;
      const nm2 = document.createElement("span");
      nm2.className = "n2";
      nm2.textContent = strOrNull(al.namespace) || DASH;
      tdName.append(nm, nm2);
      tdName.title = strOrNull(al.name) || "";
      const tdNs = document.createElement("td");
      tdNs.className = "ns";
      tdNs.textContent = strOrNull(al.namespace) || DASH;
      tdNs.title = strOrNull(al.namespace) || "";
      const tdSince = document.createElement("td");
      tdSince.className = "r";
      const since = parseTime(al.since);
      if (since === null) tdSince.textContent = DASH;
      else {
        tdSince.dataset.rel = String(since);
        tdSince.dataset.relKind = "dur";
        tdSince.title = "since " + utcStamp(since);
        tdSince.textContent = dur((Date.now() - since) / 1000) || DASH;
      }
      const tdCount = document.createElement("td");
      tdCount.className = "r";
      tdCount.textContent = int(numOrNull(al.count)) || DASH;
      tr.append(tdSev, tdName, tdNs, tdSince, tdCount);
      frag.append(tr);
    }
    body.append(frag);
    setPill(byId("alerts-sum"), alerts.length + " firing", worst);
  }

  function renderAgent(a) {
    a = obj(a);
    const up = boolOrNull(a.up);
    setDot(byId("ag-dot"), up === null ? "off" : up ? "ok" : "err");
    setText(byId("ag-state"), up === null ? null : up ? "Up" : "Down");
    setText(byId("ag-version"), strOrNull(a.version));
    const one = boolOrNull(a.one_tap);
    setPill(byId("ag-onetap"), one === null ? null : one ? "On" : "Off", one ? "warn" : "off");
    setText(byId("ag-tokens"), int(numOrNull(a.tokens_24h)));

    const inc = obj(a.incidents);
    const pub = obj(a.publish);
    const taps = obj(a.taps);
    const failed = numOrNull(pub.failed);
    setVal(byId("ag-analysed"), int(numOrNull(inc.analysed)));
    setVal(byId("ag-degraded"), int(numOrNull(inc.degraded)));
    setVal(byId("ag-created"), int(numOrNull(pub.created)));
    setVal(byId("ag-failed"), int(failed), null, failed !== null && failed > 0 ? "err" : null);
    setText(byId("ag-tap-ok"), int(numOrNull(taps.approved)));
    setText(byId("ag-tap-ig"), int(numOrNull(taps.ignored)));
    setText(byId("ag-tap-re"), int(numOrNull(taps.refused)));

    const body = byId("inc-body");
    const when = byId("inc-when");
    body.textContent = "";
    delete when.dataset.rel;
    const li = a.last_incident;
    if (li === null || li === undefined) {
      const s = document.createElement("span");
      s.className = "muted";
      s.textContent = up === null ? DASH : "None recorded";
      body.append(s);
      setText(when, null);
      return;
    }
    const i = obj(li);
    const at = parseTime(i.at);
    if (at === null) setText(when, null);
    else {
      when.dataset.rel = String(at);
      when.dataset.relKind = "ago";
      when.title = utcStamp(at);
      when.textContent = (dur((Date.now() - at) / 1000) || DASH) + " ago";
    }
    const cause = document.createElement("div");
    cause.className = "inc-cause";
    cause.textContent = strOrNull(i.root_cause) || DASH;
    const tags = document.createElement("div");
    tags.className = "inc-tags";
    for (const [k, v] of [["env", i.env], ["kind", i.kind]]) {
      const p = document.createElement("span");
      p.className = "pill";
      p.textContent = k + " " + (strOrNull(v) || DASH);
      tags.append(p);
    }
    body.append(cause, tags);
  }

  function renderEvals(ev) {
    ev = obj(ev);
    const top1 = numOrNull(ev.strict_top1_pct);
    const cit = numOrNull(ev.verified_citations_pct);
    setVal(byId("ev-top1"), fixed(top1, 1), "%");
    setBar(byId("ev-top1-bar"), top1 === null ? null : top1 / 100);
    setVal(byId("ev-cit"), fixed(cit, 1), "%");
    setBar(byId("ev-cit-bar"), cit === null ? null : cit / 100);
    setText(byId("ev-cases"), int(numOrNull(ev.cases)));
    setText(byId("ev-prompt"), strOrNull(ev.prompt_version));
    const model = strOrNull(ev.model);
    setText(byId("ev-model"), model);
    byId("ev-model").title = model || "";
    setText(byId("ev-date"), strOrNull(ev.date));
  }

  function renderFooter(d) {
    const dot = byId("err-dot");
    const text = byId("err-text");
    const box = byId("errors");
    const errs = d ? d.errors : null;
    if (!Array.isArray(errs)) {
      setDot(dot, "off");
      text.textContent = "Collector errors " + DASH;
      box.title = "";
      delete box.dataset.tone;
    } else if (errs.length === 0) {
      setDot(dot, "ok");
      text.textContent = "No collector errors";
      box.title = "";
      delete box.dataset.tone;
    } else {
      const list = errs.filter((e) => typeof e === "string");
      setDot(dot, "warn");
      text.textContent = (list.length === 1 ? "1 collector error: " : list.length + " collector errors: ") + list.join(" \u00b7 ");
      box.title = list.join("\n");
      box.dataset.tone = "warn";
    }
    const gen = d ? parseTime(d.generated_at) : null;
    setText(byId("foot-gen"), gen === null ? "snapshot " + DASH : "snapshot " + new Date(gen).toISOString().slice(11, 19) + " UTC");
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
    safe("footer", () => renderFooter(d));
    byId("grid").setAttribute("aria-busy", "false");
  }

  function ago(ms) {
    return (dur(ms / 1000, true) || "0s") + " ago";
  }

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

    const live = byId("live");
    live.dataset.state = state;
    const labels = { live: "Live", stale: "Stale", error: "Offline", expired: "Signed out", connecting: "Connecting" };
    setText(byId("live-label"), labels[state]);
    // Age of the data itself: time since we fetched it plus how old it already was when served.
    const dataAge = age === null ? null : age + (S.lagMs || 0);
    byId("live-age").textContent = dataAge === null ? (state === "connecting" ? "" : "no data yet") : "updated " + ago(dataAge);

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
      msg = lagging && age <= STALE_MS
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

  function tickClocks() {
    const now = new Date();
    byId("clock-utc").textContent = utcClock.format(now);
    byId("clock-mnl").textContent = mnlClock.format(now);
    // Relative times that are not refreshed by polling.
    for (const el of document.querySelectorAll("[data-rel]")) {
      const t = Number(el.dataset.rel);
      const text = dur((now.getTime() - t) / 1000);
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
        const now = Date.now();
        const srv = Date.parse(res.headers.get("Date") || "");
        const gen = parseTime(d.generated_at);
        S.lagMs = !Number.isNaN(srv) && gen !== null ? Math.max(0, srv - gen) : null;
        S.lastGoodAt = now;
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
    for (const name of ["staging", "prod"]) {
      const root = byId("env-" + name);
      root.append(tpl.content.cloneNode(true));
      const h = $("h2", root);
      h.id = "h-env-" + name;
      $('[data-f="name"]', root).textContent = name;
      for (const sp of root.querySelectorAll(".spark")) initSpark(sp);
    }
    initSpark(byId("sp-cpu"));
    initSpark(byId("sp-mem"));

    // Show the empty (em dash) state until the first snapshot lands.
    applySnapshotEmpty();
    tickClocks();
    setInterval(tickClocks, 1000);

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

  function applySnapshotEmpty() {
    renderNode(null);
    renderEnvs(null);
    renderApps(null);
    renderAlerts(null);
    renderAgent(null);
    renderEvals(null);
    renderFooter(null);
  }

  init();
})();
