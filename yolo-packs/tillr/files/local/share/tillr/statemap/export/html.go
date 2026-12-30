package export

import (
	"encoding/json"
	"fmt"
	"html"
	"math"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr/tools/statemap/check"
	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

// RenderHTML renders one self-contained, deterministic atlas file for the
// canonical machines. Each machine gets a diagram; the composition diagram links
// to them. ov is optional; when nil, counts are shown as unavailable.
func RenderHTML(machines []*spec.Machine, ov *Overlay) ([]byte, error) {
	for _, m := range machines {
		if res := check.Check(m); !res.OK {
			var lines []string
			for _, d := range res.Diagnostics {
				lines = append(lines, d.String())
			}
			return nil, fmt.Errorf("cannot render invalid spec %s:\n%s", m.Name, strings.Join(lines, "\n"))
		}
	}
	if diags := check.CheckComposition(machines); len(diags) > 0 {
		var lines []string
		for _, d := range diags {
			lines = append(lines, d.String())
		}
		return nil, fmt.Errorf("cannot render invalid composition:\n%s", strings.Join(lines, "\n"))
	}
	ms := sortedMachines(machines)
	overlayBy := make(map[string]OverlayMachine)
	if ov != nil {
		for _, om := range ov.Machines {
			overlayBy[om.Name] = om
		}
	}

	var b strings.Builder
	b.WriteString(atlasHead)
	b.WriteString("<h1>statemap atlas</h1>\n")
	fmt.Fprintf(&b, "<p class=\"meta\">graph <code>%s</code></p>\n", html.EscapeString(GraphDigest(ms)))
	b.WriteString(renderOverlaySummary(ov))
	b.WriteString("<nav><a href=\"#composition\">composition</a>")
	for i, m := range ms {
		fmt.Fprintf(&b, " · <a href=\"#diagram-m%d\">%s</a>", i, html.EscapeString(m.Name))
	}
	b.WriteString("</nav>\n")
	observed := make(map[string]int)
	for name, om := range overlayBy {
		if len(om.Traces) > 0 {
			observed[name] = len(om.Traces)
		}
	}
	b.WriteString(renderComposition(ms, observed))
	for i, m := range ms {
		om, hasOverlay := overlayBy[m.Name]
		var ovp *OverlayMachine
		if hasOverlay || ov != nil {
			ovp = &om
		}
		renderMachine(&b, m, i, ovp)
	}
	b.WriteString("<script>\n")
	b.WriteString(atlasScript)
	b.WriteString("</script>\n</body>\n</html>\n")
	return []byte(b.String()), nil
}

func renderOverlaySummary(ov *Overlay) string {
	if ov == nil {
		return "<p class=\"meta\">overlay: none (counts unavailable)</p>\n"
	}
	cnt := func(p *int) string {
		if p == nil {
			return "unavailable"
		}
		return strconv.Itoa(*p)
	}
	return fmt.Sprintf("<p class=\"meta\">snapshot captured %s · items %s · traced %s · observations %s</p>\n",
		html.EscapeString(ov.CapturedAt), cnt(ov.Items), cnt(ov.Traced), cnt(ov.Observations))
}

// layoutStates places states in columns by breadth-first depth from the initial states.
func layoutStates(m *spec.Machine) map[string][2]float64 {
	adj := make(map[string][]string)
	for _, tr := range m.Transitions {
		adj[tr.From] = append(adj[tr.From], tr.To)
	}
	layer := make(map[string]int)
	var queue []string
	for _, s := range m.States {
		if s.Initial {
			layer[s.Name] = 0
			queue = append(queue, s.Name)
		}
	}
	for i := 0; i < len(queue); i++ {
		cur := queue[i]
		for _, nx := range adj[cur] {
			if _, ok := layer[nx]; !ok {
				layer[nx] = layer[cur] + 1
				queue = append(queue, nx)
			}
		}
	}
	maxL := -1
	for _, l := range layer {
		if l > maxL {
			maxL = l
		}
	}
	for _, s := range m.States {
		if _, ok := layer[s.Name]; !ok {
			maxL++
			layer[s.Name] = maxL
		}
	}
	row := make(map[int]int)
	pos := make(map[string][2]float64)
	for _, s := range m.States {
		l := layer[s.Name]
		r := row[l]
		row[l] = r + 1
		pos[s.Name] = [2]float64{40 + float64(l)*230, 40 + float64(r)*80}
	}
	return pos
}

// edgePoints clips the segment between two node centers to the box boundaries.
func edgePoints(c1, c2 [2]float64, hw, hh float64) (p1, p2 [2]float64) {
	dx, dy := c2[0]-c1[0], c2[1]-c1[1]
	s := math.Inf(1)
	if dx != 0 {
		s = math.Min(s, hw/math.Abs(dx))
	}
	if dy != 0 {
		s = math.Min(s, hh/math.Abs(dy))
	}
	if math.IsInf(s, 1) {
		return c1, c2
	}
	p1 = [2]float64{c1[0] + dx*s, c1[1] + dy*s}
	p2 = [2]float64{c2[0] - dx*s, c2[1] - dy*s}
	return p1, p2
}

// viewBoxAttr fits the diagram's nodes, self-loops and labels into the initial
// view, so large graphs open fully visible at any size.
func viewBoxAttr(pos map[string][2]float64) string {
	maxX, maxY := nodeW, nodeH
	for _, p := range pos {
		maxX = math.Max(maxX, p[0]+nodeW)
		maxY = math.Max(maxY, p[1]+nodeH)
	}
	return fmt.Sprintf("viewBox=\"%s %s %s %s\"", f1(-40), f1(-80), f1(maxX+80), f1(maxY+120))
}

func f1(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }

const (
	nodeW = 170.0
	nodeH = 44.0
)

func renderMachine(b *strings.Builder, m *spec.Machine, idx int, om *OverlayMachine) {
	id := fmt.Sprintf("m%d", idx)
	pos := layoutStates(m)
	traces := "[]"
	var counts map[string]*int
	if om != nil {
		if tb, err := json.Marshal(om.Traces); err == nil {
			traces = string(tb)
		}
		counts = make(map[string]*int, len(om.Counts))
		for _, c := range om.Counts {
			counts[c.State] = c.Count
		}
	}
	fmt.Fprintf(b, "<section id=\"diagram-%s\" class=\"machine\">\n<h2>%s</h2>\n", id, html.EscapeString(m.Name))
	fmt.Fprintf(b, "<div class=\"diagram\" data-kind=\"machine\" data-traces=\"%s\">\n", html.EscapeString(traces))
	b.WriteString("<div class=\"toolbar\"><input type=\"search\" placeholder=\"filter states and events\" aria-label=\"filter states and events\"> ")
	b.WriteString("<select aria-label=\"observed trace\"><option value=\"\">no trace</option>")
	for i, tr := range om.tracesOrNil() {
		fmt.Fprintf(b, "<option value=\"%d\">%s</option>", i, html.EscapeString(tr.ID))
	}
	b.WriteString("</select> <button type=\"button\" class=\"fs\">Fullscreen</button> <button type=\"button\" class=\"reset\">Reset view</button></div>\n")
	b.WriteString("<div class=\"status\" aria-live=\"polite\"></div>\n")
	fmt.Fprintf(b, "<svg xmlns=\"http://www.w3.org/2000/svg\" role=\"img\" %s aria-label=\"%s state diagram\">\n", viewBoxAttr(pos), html.EscapeString(m.Name))
	fmt.Fprintf(b, "<defs><marker id=\"%s-arrow\" viewBox=\"0 0 10 10\" refX=\"10\" refY=\"5\" markerWidth=\"7\" markerHeight=\"7\" orient=\"auto-start-reverse\"><path d=\"M0,0 L10,5 L0,10 z\" fill=\"#345\"/></marker></defs>\n", id)
	b.WriteString("<g class=\"viewport\">\n")
	stateByName := make(map[string]spec.State, len(m.States))
	for _, s := range m.States {
		stateByName[s.Name] = s
	}
	for _, tr := range m.Transitions {
		fp, tp := pos[tr.From], pos[tr.To]
		var d string
		var lx, ly float64
		if tr.From == tr.To {
			cx, top := fp[0]+nodeW/2, fp[1]
			d = fmt.Sprintf("M%s,%s C%s,%s %s,%s %s,%s", f1(cx-20), f1(top), f1(cx-20), f1(top-60), f1(cx+20), f1(top-60), f1(cx+20), f1(top))
			lx, ly = cx, top-50
		} else {
			c1 := [2]float64{fp[0] + nodeW/2, fp[1] + nodeH/2}
			c2 := [2]float64{tp[0] + nodeW/2, tp[1] + nodeH/2}
			p1, p2 := edgePoints(c1, c2, nodeW/2, nodeH/2)
			d = fmt.Sprintf("M%s,%s L%s,%s", f1(p1[0]), f1(p1[1]), f1(p2[0]), f1(p2[1]))
			lx, ly = (c1[0]+c2[0])/2, (c1[1]+c2[1])/2
		}
		fmt.Fprintf(b, "<g class=\"edge\" data-from=\"%s\" data-to=\"%s\" data-label=\"%s\"><title>%s</title><path d=\"%s\" fill=\"none\" stroke=\"#345\" stroke-width=\"1.5\" marker-end=\"url(#%s-arrow)\"/><text x=\"%s\" y=\"%s\" class=\"elabel\" text-anchor=\"middle\">%s</text></g>\n",
			html.EscapeString(tr.From), html.EscapeString(tr.To), html.EscapeString(tr.Event),
			html.EscapeString(tr.Event+" "+tr.From+" -> "+tr.To), d, id, f1(lx), f1(ly), html.EscapeString(tr.Event))
	}
	for _, s := range m.States {
		p := pos[s.Name]
		classes := []string{"node"}
		if s.Initial {
			classes = append(classes, "initial")
		}
		if s.Terminal {
			classes = append(classes, "terminal")
		}
		if s.Held {
			classes = append(classes, "held")
		}
		initial := "0"
		if s.Initial {
			initial = "1"
		}
		countText := "count unavailable"
		if c, ok := counts[s.Name]; ok && c != nil {
			countText = "count " + strconv.Itoa(*c)
		}
		fmt.Fprintf(b, "<g class=\"%s\" data-name=\"%s\" data-initial=\"%s\"><title>%s</title><rect x=\"%s\" y=\"%s\" width=\"%s\" height=\"%s\" rx=\"6\"/><text x=\"%s\" y=\"%s\" text-anchor=\"middle\" class=\"nlabel\">%s</text><text x=\"%s\" y=\"%s\" text-anchor=\"middle\" class=\"count\">%s</text></g>\n",
			strings.Join(classes, " "), html.EscapeString(s.Name), initial, html.EscapeString(s.Name+" "+s.Rationale),
			f1(p[0]), f1(p[1]), f1(nodeW), f1(nodeH),
			f1(p[0]+nodeW/2), f1(p[1]+18), html.EscapeString(s.Name),
			f1(p[0]+nodeW/2), f1(p[1]+34), html.EscapeString(countText))
	}
	b.WriteString("</g>\n</svg>\n</div>\n</section>\n")
}

func (om *OverlayMachine) tracesOrNil() []OverlayTrace {
	if om == nil {
		return nil
	}
	return om.Traces
}

// renderComposition draws parent-to-child spawn edges between machines and lists slots.
func renderComposition(ms []*spec.Machine, observed map[string]int) string {
	index := make(map[string]int, len(ms))
	for i, m := range ms {
		index[m.Name] = i
	}
	type edge struct{ from, to, label string }
	var edges []edge
	incoming := make(map[string]bool)
	for _, m := range ms {
		for _, tr := range m.Transitions {
			if tr.Spawns == nil {
				continue
			}
			incoming[tr.Spawns.Machine] = true
			edges = append(edges, edge{m.Name, tr.Spawns.Machine, "spawns " + tr.Spawns.Slot + " entry=" + tr.Spawns.Entry})
		}
	}
	layer := make(map[string]int)
	var queue []string
	for _, m := range ms {
		if !incoming[m.Name] {
			layer[m.Name] = 0
			queue = append(queue, m.Name)
		}
	}
	for i := 0; i < len(queue); i++ {
		for _, e := range edges {
			if e.from == queue[i] {
				if _, ok := layer[e.to]; !ok {
					layer[e.to] = layer[e.from] + 1
					queue = append(queue, e.to)
				}
			}
		}
	}
	maxL := 0
	for _, l := range layer {
		if l > maxL {
			maxL = l
		}
	}
	row := make(map[int]int)
	pos := make(map[string][2]float64)
	for _, m := range ms {
		l, ok := layer[m.Name]
		if !ok {
			maxL++
			l = maxL
			layer[m.Name] = l
		}
		r := row[l]
		row[l] = r + 1
		pos[m.Name] = [2]float64{40 + float64(l)*230, 40 + float64(r)*80}
	}

	var b strings.Builder
	b.WriteString("<section id=\"composition\" class=\"machine\">\n<h2>Composition</h2>\n<div class=\"diagram\" data-kind=\"composition\">\n")
	b.WriteString("<div class=\"toolbar\"><input type=\"search\" placeholder=\"filter machines and edges\" aria-label=\"filter machines and edges\"> ")
	b.WriteString("<select aria-label=\"observed machine\"><option value=\"\">no trace</option>")
	for _, m := range ms {
		if n, ok := observed[m.Name]; ok {
			fmt.Fprintf(&b, "<option value=\"%s\">%s (%d traces)</option>", html.EscapeString(m.Name), html.EscapeString(m.Name), n)
		}
	}
	b.WriteString("</select> <button type=\"button\" class=\"fs\">Fullscreen</button> <button type=\"button\" class=\"reset\">Reset view</button></div>\n")
	b.WriteString("<div class=\"status\" aria-live=\"polite\"></div>\n")
	fmt.Fprintf(&b, "<svg xmlns=\"http://www.w3.org/2000/svg\" role=\"img\" %s aria-label=\"composition diagram\">\n", viewBoxAttr(pos))
	b.WriteString("<defs><marker id=\"comp-arrow\" viewBox=\"0 0 10 10\" refX=\"10\" refY=\"5\" markerWidth=\"7\" markerHeight=\"7\" orient=\"auto\"><path d=\"M0,0 L10,5 L0,10 z\" fill=\"#345\"/></marker></defs>\n<g class=\"viewport\">\n")
	for _, e := range edges {
		fp, tp := pos[e.from], pos[e.to]
		c1 := [2]float64{fp[0] + nodeW/2, fp[1] + nodeH/2}
		c2 := [2]float64{tp[0] + nodeW/2, tp[1] + nodeH/2}
		p1, p2 := edgePoints(c1, c2, nodeW/2, nodeH/2)
		fmt.Fprintf(&b, "<g class=\"edge\" data-from=\"%s\" data-to=\"%s\" data-label=\"%s\"><path d=\"M%s,%s L%s,%s\" fill=\"none\" stroke=\"#345\" stroke-width=\"1.5\" marker-end=\"url(#comp-arrow)\"/><text x=\"%s\" y=\"%s\" class=\"elabel\" text-anchor=\"middle\">%s</text></g>\n",
			html.EscapeString(e.from), html.EscapeString(e.to), html.EscapeString(e.label),
			f1(p1[0]), f1(p1[1]), f1(p2[0]), f1(p2[1]), f1((c1[0]+c2[0])/2), f1((c1[1]+c2[1])/2), html.EscapeString(e.label))
	}
	for _, m := range ms {
		p := pos[m.Name]
		// Machines with no incoming spawn edge are the roots of path following.
		initial, class := "0", "node"
		if !incoming[m.Name] {
			initial = "1"
		}
		if _, ok := observed[m.Name]; ok {
			class = "node observed"
		}
		fmt.Fprintf(&b, "<g class=\"%s\" data-name=\"%s\" data-initial=\"%s\"><a href=\"#diagram-m%d\"><title>%s</title><rect x=\"%s\" y=\"%s\" width=\"%s\" height=\"%s\" rx=\"6\"/><text x=\"%s\" y=\"%s\" text-anchor=\"middle\" class=\"nlabel\">%s</text></a></g>\n",
			class, html.EscapeString(m.Name), initial, index[m.Name], html.EscapeString(m.Name),
			f1(p[0]), f1(p[1]), f1(nodeW), f1(nodeH), f1(p[0]+nodeW/2), f1(p[1]+26), html.EscapeString(m.Name))
	}
	b.WriteString("</g>\n</svg>\n<ul class=\"slots\">\n")
	for _, m := range ms {
		for _, sl := range m.Slots {
			fmt.Fprintf(&b, "<li>%s slot <code>%s</code> → %s entry=%s outcomes=%s deadline=%s</li>\n",
				html.EscapeString(m.Name), html.EscapeString(sl.Name), html.EscapeString(sl.Machine), html.EscapeString(sl.Entry),
				html.EscapeString(strings.Join(sl.Outcomes, ",")), html.EscapeString(sl.Deadline))
		}
	}
	b.WriteString("</ul>\n</div>\n</section>\n")
	return b.String()
}

const atlasHead = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>statemap atlas</title>
<style>
body{font:14px/1.4 system-ui,sans-serif;margin:16px;color:#222}
nav{margin:12px 0}
.meta{color:#555}
.machine{margin-top:24px}
.toolbar{margin:4px 0}
.status{min-height:1.4em;color:#234;margin:4px 0}
.diagram{background:#fff}
.diagram svg{width:100%;height:520px;border:1px solid #ccc;background:#fafafa;display:block;touch-action:none;cursor:grab;user-select:none}
.diagram.fullscreen{position:fixed;top:0;left:0;right:0;bottom:0;z-index:1000;padding:8px;overflow:hidden}
.diagram.fullscreen svg{height:calc(100vh - 100px)}
.node rect{fill:#fff;stroke:#345;stroke-width:1.2}
.node.initial rect{stroke:#0a7d2c;stroke-width:2}
.node.terminal rect{stroke-width:3.5}
.node.held rect{fill:#fde9e9}
.node text.nlabel{font-size:12px}
.node text.count{font-size:10px;fill:#555}
.elabel{font-size:10px;fill:#333;paint-order:stroke;stroke:#fafafa;stroke-width:3px}
.dim{opacity:.2}
.node.path rect{fill:#cfe6ff}
.edge.path path{stroke:#1a5fb4;stroke-width:3}
.node.trace rect{fill:#ffe9a8}
.node.observed rect{stroke:#1a5fb4;stroke-dasharray:4 2}
.diagram select{max-width:24em}
</style>
</head>
<body>
`
