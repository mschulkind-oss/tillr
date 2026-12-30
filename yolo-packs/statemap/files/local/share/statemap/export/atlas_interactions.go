package export

// atlasScript is the embedded offline interaction layer for the atlas. It runs
// with no network access and reads only the rendered DOM. Every lookup keyed by
// a state or machine name uses Map, so identifiers such as "constructor" or
// "__proto__" cannot reach Object.prototype.
const atlasScript = `(function () {
  "use strict";
  var MIN_K = 0.2, MAX_K = 20;
  var diagrams = document.querySelectorAll(".diagram");
  Array.prototype.forEach.call(diagrams, setup);

  function setup(root) {
    var kind = root.dataset.kind;
    var svg = root.querySelector("svg");
    var vp = svg.querySelector(".viewport");
    var status = root.querySelector(".status");
    var fsBtn = root.querySelector(".fs");
    var search = root.querySelector('input[type="search"]');
    var sel = root.querySelector("select");
    var traces = [];
    try { traces = JSON.parse(root.dataset.traces || "[]"); } catch (err) { traces = []; }
    var view = { k: 1, x: 0, y: 0 };
    var drag = null;

    // The viewBox is the initial fit; pixels per viewBox unit follow the layout.
    function unit() {
      var r = svg.getBoundingClientRect(), vb = svg.viewBox.baseVal;
      var s = Math.min(r.width / vb.width, r.height / vb.height);
      return s > 0 && isFinite(s) ? s : 1;
    }
    function origin() {
      var r = svg.getBoundingClientRect(), vb = svg.viewBox.baseVal, s = unit();
      return { left: r.left + (r.width - vb.width * s) / 2, top: r.top + (r.height - vb.height * s) / 2 };
    }
    function apply() {
      vp.setAttribute("transform", "translate(" + view.x + " " + view.y + ") scale(" + view.k + ")");
    }
    function reset() { view.k = 1; view.x = 0; view.y = 0; apply(); }

    svg.addEventListener("wheel", function (e) {
      e.preventDefault();
      var f = e.deltaY < 0 ? 1.1 : 1 / 1.1;
      var k = view.k * f;
      if (k < MIN_K || k > MAX_K) return;
      var s = unit(), o = origin(), vb = svg.viewBox.baseVal;
      var ux = (e.clientX - o.left) / s + vb.x;
      var uy = (e.clientY - o.top) / s + vb.y;
      view.x = ux - (ux - view.x) * f;
      view.y = uy - (uy - view.y) * f;
      view.k = k;
      apply();
    }, { passive: false });

    svg.addEventListener("pointerdown", function (e) {
      drag = { x: e.clientX, y: e.clientY, vx: view.x, vy: view.y, moved: false };
      root.dataset.dragged = "0";
    });
    window.addEventListener("pointermove", function (e) {
      if (!drag) return;
      var dx = e.clientX - drag.x, dy = e.clientY - drag.y;
      if (Math.abs(dx) + Math.abs(dy) > 3) { drag.moved = true; root.dataset.dragged = "1"; }
      if (drag.moved) {
        var s = unit();
        view.x = drag.vx + dx / s;
        view.y = drag.vy + dy / s;
        apply();
      }
    });
    window.addEventListener("pointerup", function () { drag = null; });
    window.addEventListener("pointercancel", function () { drag = null; });

    function setFullscreen(on) {
      root.classList.toggle("fullscreen", on);
      fsBtn.textContent = on ? "Exit fullscreen" : "Fullscreen";
    }
    fsBtn.addEventListener("click", function () { setFullscreen(!root.classList.contains("fullscreen")); });
    root.querySelector(".reset").addEventListener("click", reset);
    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape" && root.classList.contains("fullscreen")) setFullscreen(false);
    });

    search.addEventListener("input", function () {
      var t = search.value.trim().toLowerCase();
      var hit = new Map();
      Array.prototype.forEach.call(svg.querySelectorAll(".node"), function (n) {
        var ok = t === "" || n.dataset.name.toLowerCase().indexOf(t) >= 0;
        hit.set(n.dataset.name, ok);
        n.classList.toggle("dim", !ok);
      });
      Array.prototype.forEach.call(svg.querySelectorAll(".edge"), function (ed) {
        var ok = t === "" || ed.dataset.label.toLowerCase().indexOf(t) >= 0 ||
          hit.get(ed.dataset.from) === true || hit.get(ed.dataset.to) === true;
        ed.classList.toggle("dim", !ok);
      });
    });

    function clearMarks() {
      Array.prototype.forEach.call(svg.querySelectorAll(".path,.trace"), function (el) {
        el.classList.remove("path");
        el.classList.remove("trace");
      });
    }

    // Breadth-first search from the initial nodes over the rendered edges.
    // prev is a Map: state names such as "constructor" are plain keys.
    function shortestPath(target) {
      var edges = Array.prototype.map.call(svg.querySelectorAll(".edge"), function (ed) {
        return { from: ed.dataset.from, to: ed.dataset.to, el: ed };
      });
      var prev = new Map();
      var queue = [];
      Array.prototype.forEach.call(svg.querySelectorAll(".node"), function (n) {
        if (n.dataset.initial === "1") { prev.set(n.dataset.name, null); queue.push(n.dataset.name); }
      });
      for (var i = 0; i < queue.length; i++) {
        for (var j = 0; j < edges.length; j++) {
          if (edges[j].from === queue[i] && !prev.has(edges[j].to)) {
            prev.set(edges[j].to, queue[i]);
            queue.push(edges[j].to);
          }
        }
      }
      if (!prev.has(target)) return null;
      var names = [];
      for (var cur = target; cur !== null; cur = prev.get(cur)) names.unshift(cur);
      return { names: names, edges: edges };
    }

    svg.addEventListener("click", function (e) {
      if (root.dataset.dragged === "1") { root.dataset.dragged = "0"; e.preventDefault(); return; }
      var g = e.target.closest ? e.target.closest(".node") : null;
      if (!g) return;
      e.preventDefault();
      clearMarks();
      if (sel) sel.value = "";
      var p = shortestPath(g.dataset.name);
      var what = kind === "composition" ? "machine" : "state";
      if (!p) { status.textContent = "no path from an initial " + what + " to " + g.dataset.name; return; }
      p.names.forEach(function (n) {
        Array.prototype.forEach.call(svg.querySelectorAll(".node"), function (m) {
          if (m.dataset.name === n) m.classList.add("path");
        });
      });
      for (var i = 0; i + 1 < p.names.length; i++) {
        for (var j = 0; j < p.edges.length; j++) {
          if (p.edges[j].from === p.names[i] && p.edges[j].to === p.names[i + 1]) { p.edges[j].el.classList.add("path"); break; }
        }
      }
      status.textContent = "path: " + p.names.join(" -> ");
    });

    if (sel) {
      sel.addEventListener("change", function () {
        clearMarks();
        if (sel.value === "") { status.textContent = ""; return; }
        if (kind === "composition") {
          var found = false;
          Array.prototype.forEach.call(svg.querySelectorAll(".node"), function (m) {
            if (m.dataset.name === sel.value) { m.classList.add("trace"); found = true; }
          });
          status.textContent = found ? "observed machine " + sel.value + " (sparse; no transitions inferred)" : "";
          return;
        }
        var tr = traces[Number(sel.value)];
        if (!tr) { status.textContent = ""; return; }
        var parts = [];
        tr.steps.forEach(function (st) {
          parts.push(st.seq + " " + st.state);
          Array.prototype.forEach.call(svg.querySelectorAll(".node"), function (m) {
            if (m.dataset.name === st.state) m.classList.add("trace");
          });
        });
        status.textContent = "trace " + tr.id + ": " + parts.join(" -> ");
      });
    }
  }
})();
`
