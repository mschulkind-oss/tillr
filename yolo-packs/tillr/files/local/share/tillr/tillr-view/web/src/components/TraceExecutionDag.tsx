import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import dagre from "@dagrejs/dagre";
import {
  Background,
  Controls,
  Handle,
  MarkerType,
  MiniMap,
  Position,
  ReactFlow,
  ReactFlowProvider,
  useReactFlow,
  type Edge,
  type Node,
  type NodeProps,
} from "@xyflow/react";
import "@xyflow/react/dist/style.css";

import {
  formatBytesCompact,
  formatEstUSD,
  formatTokensCompact,
  formatTraceDuration,
  type TraceDag,
  type TraceDagNode,
  type TraceRunDetailData,
  type TraceSpan,
  type TraceSpendHighlight,
} from "../models/traceTypes";

export interface TraceExecutionDagProps {
  dag: TraceDag;
  itemTotalTokens: number;
  spendHighlight: TraceSpendHighlight | null;
  selectedRunId: string | null;
  onSelectRun: (runId: string) => void;
  runDetail?: TraceRunDetailData | null;
  runLoading?: boolean;
  onJumpToDrilldown?: () => void;
}

// Heavy nodes carry at least this share of item cost; quiet nodes are cached or below the light share.
const HEAVY_COST_SHARE = 25;
const QUIET_COST_SHARE = 5;

type NodeWeight = "heavy" | "normal" | "quiet";

type DagFlowData = {
  dagNode: TraceDagNode;
  weight: NodeWeight;
  selected: boolean;
  dimmed: boolean;
  highlighted: boolean;
  onSelect: (node: TraceDagNode) => void;
};

const NODE_WIDTH = 248;
const NODE_HEIGHT = 108;
const FOCUS_ZOOM = 0.95;
const LARGE_DAG_NODE_THRESHOLD = 6;

function nodeWeight(node: TraceDagNode): NodeWeight {
  if (node.cost_share >= HEAVY_COST_SHARE) return "heavy";
  if (node.reused_from_attempt || (!node.expensive && node.cost_share < QUIET_COST_SHARE)) {
    return "quiet";
  }
  return "normal";
}

// A node matches a spend highlight when its model matches and, for a seat row, its seat matches.
function matchesSpend(node: TraceDagNode, highlight: TraceSpendHighlight): boolean {
  if (node.model !== highlight.model) return false;
  return highlight.seat === null || node.seat === highlight.seat;
}

function TraceStageNode({ data }: NodeProps<Node<DagFlowData>>) {
  const { dagNode, weight, selected, dimmed, highlighted, onSelect } = data;
  const clickable = Boolean(dagNode.run_id);

  return (
    <div
      className="trace-dag-node"
      data-selected={selected ? "true" : undefined}
      data-expensive={dagNode.expensive ? "true" : "false"}
      data-weight={weight}
      data-highlighted={highlighted ? "true" : undefined}
      data-dimmed={dimmed ? "true" : undefined}
      data-status={dagNode.status}
      role={clickable ? "button" : undefined}
      tabIndex={clickable ? 0 : undefined}
      onClick={() => clickable && onSelect(dagNode)}
      onKeyDown={(e) => {
        if (clickable && (e.key === "Enter" || e.key === " ")) {
          e.preventDefault();
          onSelect(dagNode);
        }
      }}
    >
      <Handle type="target" position={Position.Left} className="trace-dag-handle" />
      <div className="trace-dag-node__top">
        <span className="trace-dag-node__stage">
          {dagNode.stage}
          {dagNode.seat && dagNode.seat !== dagNode.stage ? ` · ${dagNode.seat}` : ""}
        </span>
        <span className="trace-dag-node__attempt trace-mono">a{dagNode.attempt}</span>
      </div>
      <div className="trace-dag-node__badges">
        <span
          className="trace-badge"
          data-tone={dagNode.model ? (dagNode.expensive ? "expensive" : "cheap") : "neutral"}
        >
          {dagNode.model || dagNode.backend || "unrecorded"}
        </span>
        <span className="trace-badge" data-tone="neutral">
          {dagNode.status}
        </span>
        {dagNode.reused_from_attempt ? (
          <span className="trace-badge" data-tone="neutral">
            cached from a{dagNode.reused_from_attempt}
          </span>
        ) : null}
      </div>
      <div className="trace-dag-node__stats trace-mono">
        <span>{formatTraceDuration(dagNode.wall_ms)}</span>
        <span>{dagNode.turns}t</span>
        <span className="trace-dag-node__cost">
          {formatEstUSD(dagNode.est_cost_usd)}
          <span className="trace-dag-node__share" data-weight={weight}>
            {dagNode.cost_share.toFixed(0)}%
          </span>
        </span>
      </div>
      <Handle type="source" position={Position.Right} className="trace-dag-handle" />
    </div>
  );
}

const NODE_TYPES = { traceStage: TraceStageNode };

function layoutDag(
  dag: TraceDag,
  selectedNodeId: string | null,
  expensiveOnly: boolean,
  spendHighlight: TraceSpendHighlight | null,
  onSelectNode: (node: TraceDagNode) => void,
): { nodes: Node<DagFlowData>[]; edges: Edge[] } {
  const g = new dagre.graphlib.Graph();
  g.setDefaultEdgeLabel(() => ({}));
  g.setGraph({ rankdir: "LR", nodesep: 28, ranksep: 56, marginx: 20, marginy: 20 });

  const nodeById = new Map<string, TraceDagNode>();
  for (const n of dag.nodes) {
    nodeById.set(n.id, n);
    g.setNode(n.id, { width: NODE_WIDTH, height: NODE_HEIGHT });
  }
  for (const e of dag.edges) {
    g.setEdge(e.source, e.target);
  }
  dagre.layout(g);

  const highlightedIds = new Set(
    spendHighlight ? dag.nodes.filter((n) => matchesSpend(n, spendHighlight)).map((n) => n.id) : [],
  );

  const nodes: Node<DagFlowData>[] = dag.nodes.map((n) => {
    const pos = g.node(n.id) ?? { x: 0, y: 0 };
    const selected = Boolean(n.run_id && n.id === selectedNodeId);
    const highlighted = highlightedIds.has(n.id);
    const dimmed =
      (expensiveOnly && !n.expensive) || (spendHighlight !== null && !highlighted);
    return {
      id: n.id,
      type: "traceStage",
      position: { x: pos.x - NODE_WIDTH / 2, y: pos.y - NODE_HEIGHT / 2 },
      data: {
        dagNode: n,
        weight: nodeWeight(n),
        selected,
        dimmed,
        highlighted,
        onSelect: onSelectNode,
      },
      draggable: false,
    };
  });

  const edges: Edge[] = dag.edges.map((e) => {
    const src = nodeById.get(e.source);
    const dst = nodeById.get(e.target);
    const edgeDimmed =
      (expensiveOnly && !(src?.expensive || dst?.expensive)) ||
      (spendHighlight !== null && !(highlightedIds.has(e.source) || highlightedIds.has(e.target)));
    const stroke = e.kind === "retry" ? "var(--state-moving)" : "var(--ink-3)";
    return {
      id: e.id,
      source: e.source,
      target: e.target,
      animated: e.kind === "retry" && !edgeDimmed,
      style: {
        stroke,
        strokeWidth: 1.5,
        strokeDasharray: e.kind === "retry" ? "4 3" : undefined,
        opacity: edgeDimmed ? 0.2 : 1,
      },
      markerEnd: {
        type: MarkerType.ArrowClosed,
        color: stroke,
      },
    };
  });

  return { nodes, edges };
}

function pct(part: number, total: number): number {
  if (total <= 0 || part <= 0) return 0;
  return Math.min(100, Math.round((part / total) * 100));
}

interface ToolTotal {
  name: string;
  calls: number;
  duration_ms: number;
}

// Groups a run's tool_call spans by tool name, longest total duration first.
function topToolTotals(spans: TraceSpan[], limit: number): ToolTotal[] {
  const byName = new Map<string, ToolTotal>();
  for (const span of spans) {
    if (span.kind !== "tool_call") continue;
    const total = byName.get(span.name) ?? { name: span.name, calls: 0, duration_ms: 0 };
    total.calls += 1;
    total.duration_ms += span.duration_ms;
    byName.set(span.name, total);
  }
  return [...byName.values()]
    .sort((a, b) => b.duration_ms - a.duration_ms || a.name.localeCompare(b.name))
    .slice(0, limit);
}

interface DagInspectorDrawerProps {
  selectedNode: TraceDagNode | null;
  runDetail?: TraceRunDetailData | null;
  runLoading?: boolean;
  itemTotalTokens: number;
  stageAttemptCount: number;
  jumpLabel: string;
  onJumpToDrilldown: () => void;
  onCollapse?: () => void;
}

function DagInspectorDrawer({
  selectedNode,
  runDetail,
  runLoading,
  itemTotalTokens,
  stageAttemptCount,
  jumpLabel,
  onJumpToDrilldown,
  onCollapse,
}: DagInspectorDrawerProps) {
  const matchingRun =
    selectedNode && runDetail && runDetail.run_id === selectedNode.run_id ? runDetail : null;
  const tb = matchingRun?.time_breakdown;
  const wallTotal = tb?.total_wall_ms || selectedNode?.wall_ms || 0;
  const modelPct = tb ? pct(tb.model_think_ms, wallTotal) : 0;
  const toolPct = tb ? pct(tb.tool_wait_ms, wallTotal) : 0;
  const overheadPct = tb ? Math.max(0, 100 - modelPct - toolPct) : 0;
  const topReads = matchingRun ? matchingRun.context_reads.slice(0, 5) : [];
  const topTools = matchingRun ? topToolTotals(matchingRun.spans, 2) : [];
  const tokenShare = selectedNode ? pct(selectedNode.total_tokens, itemTotalTokens) : 0;

  return (
    <aside className="trace-dag-inspector" aria-label="Node inspector">
      <div className="trace-dag-inspector__head">
        <h3>Node inspector</h3>
        {onCollapse ? (
          <button
            type="button"
            className="trace-dag-btn"
            onClick={onCollapse}
            aria-label="Collapse node inspector"
          >
            Hide
          </button>
        ) : null}
      </div>

      {!selectedNode ? (
        <p className="trace-empty">
          Click any node in the DAG to inspect its timing, cost, and top context reads.
        </p>
      ) : (
        <div className="trace-dag-inspector__body">
          <div className="trace-dag-inspector__identity">
            <div className="trace-dag-inspector__stage-row">
              <strong>{selectedNode.stage}</strong>
              <span className="trace-badge trace-mono" data-tone="neutral">
                a{selectedNode.attempt}
              </span>
              {selectedNode.seat ? (
                <span className="trace-badge" data-tone="neutral">
                  {selectedNode.seat}
                </span>
              ) : null}
              <span className="trace-badge" data-tone="neutral">
                {selectedNode.status}
              </span>
              {selectedNode.reused_from_attempt ? (
                <span className="trace-badge" data-tone="neutral">
                  cached from a{selectedNode.reused_from_attempt}
                </span>
              ) : null}
            </div>
            <div className="trace-dag-inspector__model-row">
              <span
                className="trace-badge"
                data-tone={
                  selectedNode.model
                    ? selectedNode.expensive
                      ? "expensive"
                      : "cheap"
                    : "neutral"
                }
              >
                {selectedNode.model || selectedNode.backend || "unrecorded"}
              </span>
              {selectedNode.backend && selectedNode.model ? (
                <span className="trace-muted trace-mono">{selectedNode.backend}</span>
              ) : null}
            </div>
          </div>

          <dl className="trace-dag-inspector__metrics">
            <div>
              <dt>Wall time</dt>
              <dd className="trace-mono">{formatTraceDuration(selectedNode.wall_ms)}</dd>
            </div>
            <div>
              <dt>Turns</dt>
              <dd className="trace-mono">{selectedNode.turns}</dd>
            </div>
            <div>
              <dt>
                Est. cost <span className="trace-est-tag">est.</span>
              </dt>
              <dd
                className="trace-mono"
                data-tone={selectedNode.expensive ? "expensive" : "cheap"}
              >
                {formatEstUSD(selectedNode.est_cost_usd)}
                <span className="trace-dag-inspector__sub">
                  {selectedNode.cost_share.toFixed(1)}% of item
                </span>
              </dd>
            </div>
            <div>
              <dt>Tokens</dt>
              <dd className="trace-mono">
                {formatTokensCompact(selectedNode.total_tokens)}
                <span className="trace-dag-inspector__sub">
                  in {formatTokensCompact(selectedNode.input_tokens)} · out{" "}
                  {formatTokensCompact(selectedNode.output_tokens)}
                </span>
              </dd>
            </div>
          </dl>

          <section className="trace-dag-inspector__section trace-run-profile" aria-label="Run profile">
            <h4>Run profile</h4>
            <ul className="trace-run-profile__share trace-mono">
              <li>
                <span>Item cost share</span>
                <span>{selectedNode.cost_share.toFixed(1)}%</span>
              </li>
              <li>
                <span>Item token share</span>
                <span>{tokenShare}%</span>
              </li>
            </ul>
            {tb ? (
              <>
                <div className="trace-time-bar" aria-hidden="true">
                  {modelPct > 0 ? (
                    <span
                      className="trace-time-bar__seg"
                      data-kind="model"
                      style={{ width: `${modelPct}%` }}
                    />
                  ) : null}
                  {toolPct > 0 ? (
                    <span
                      className="trace-time-bar__seg"
                      data-kind="tool"
                      style={{ width: `${toolPct}%` }}
                    />
                  ) : null}
                  {overheadPct > 0 ? (
                    <span
                      className="trace-time-bar__seg"
                      data-kind="overhead"
                      style={{ width: `${overheadPct}%` }}
                    />
                  ) : null}
                </div>
                <ul className="trace-dag-inspector__time-list trace-mono">
                  <li className="trace-time-chip" data-kind="model">
                    <span>Model think</span>
                    <span>
                      {formatTraceDuration(tb.model_think_ms)} ({modelPct}%)
                    </span>
                  </li>
                  <li className="trace-time-chip" data-kind="tool">
                    <span>Tool wait</span>
                    <span>
                      {formatTraceDuration(tb.tool_wait_ms)} ({toolPct}%)
                    </span>
                  </li>
                  <li className="trace-time-chip" data-kind="overhead">
                    <span>Overhead</span>
                    <span>
                      {formatTraceDuration(tb.overhead_ms)} ({overheadPct}%)
                    </span>
                  </li>
                </ul>
              </>
            ) : runLoading ? (
              <p className="trace-dag-inspector__hint">Loading run timing…</p>
            ) : (
              <p className="trace-dag-inspector__hint">
                Timing breakdown unavailable for this node.
              </p>
            )}
          </section>

          <section className="trace-dag-inspector__section trace-run-profile__tools">
            <h4>Top tools</h4>
            {matchingRun ? (
              topTools.length > 0 ? (
                <ul className="trace-run-profile__tool-list trace-mono">
                  {topTools.map((tool) => (
                    <li key={tool.name}>
                      <span>{tool.name}</span>
                      <span>
                        {formatTraceDuration(tool.duration_ms)} · {tool.calls}{" "}
                        {tool.calls === 1 ? "call" : "calls"}
                      </span>
                    </li>
                  ))}
                </ul>
              ) : (
                <p className="trace-dag-inspector__hint">No tool calls recorded in this run.</p>
              )
            ) : runLoading ? (
              <p className="trace-dag-inspector__hint">Loading tool calls…</p>
            ) : (
              <p className="trace-dag-inspector__hint">Tool calls unavailable for this node.</p>
            )}
          </section>

          <section className="trace-dag-inspector__section trace-run-profile__repeat">
            <h4>Repeat runs</h4>
            <p className="trace-dag-inspector__hint trace-mono">
              a{selectedNode.attempt} of {stageAttemptCount}{" "}
              {stageAttemptCount === 1 ? "attempt" : "attempts"} for {selectedNode.stage}
              {selectedNode.reused_from_attempt
                ? ` · reused from a${selectedNode.reused_from_attempt}`
                : ""}
            </p>
          </section>

          <section className="trace-dag-inspector__section">
            <h4>Top context reads</h4>
            {matchingRun ? (
              topReads.length > 0 ? (
                <ul className="trace-dag-inspector__reads">
                  {topReads.map((read) => (
                    <li key={read.path}>
                      <span className="trace-dag-inspector__read-path trace-mono" title={read.path}>
                        {read.path}
                      </span>
                      <span className="trace-dag-inspector__read-meta trace-mono">
                        ×{read.read_count} · {formatBytesCompact(read.bytes_read)}
                        {read.pct_of_file !== null ? ` (${read.pct_of_file.toFixed(0)}%)` : ""}
                      </span>
                    </li>
                  ))}
                </ul>
              ) : (
                <p className="trace-dag-inspector__hint">No file reads recorded in this run.</p>
              )
            ) : runLoading ? (
              <p className="trace-dag-inspector__hint">Loading context reads…</p>
            ) : (
              <p className="trace-dag-inspector__hint">Context read manifest unavailable.</p>
            )}
          </section>

          <div className="trace-dag-inspector__footer">
            <button
              type="button"
              className="trace-dag-btn trace-dag-btn--primary"
              onClick={onJumpToDrilldown}
            >
              {jumpLabel}
            </button>
          </div>
        </div>
      )}
    </aside>
  );
}

interface DagFlowSurfaceProps {
  nodes: Node<DagFlowData>[];
  edges: Edge[];
  selectedNodeId: string | null;
  expensiveOnly: boolean;
  expensiveCount: number;
  totalNodes: number;
  isModal: boolean;
  inspectorOpen?: boolean;
  onToggleExpensiveOnly: () => void;
  onOpenModal?: () => void;
  onCloseModal?: () => void;
  onToggleInspector?: () => void;
  expandButtonRef?: React.RefObject<HTMLButtonElement | null>;
  closeButtonRef?: React.RefObject<HTMLButtonElement | null>;
  inspectorSlot?: React.ReactNode;
}

function DagFlowSurface({
  nodes,
  edges,
  selectedNodeId,
  expensiveOnly,
  expensiveCount,
  totalNodes,
  isModal,
  inspectorOpen,
  onToggleExpensiveOnly,
  onOpenModal,
  onCloseModal,
  onToggleInspector,
  expandButtonRef,
  closeButtonRef,
  inspectorSlot,
}: DagFlowSurfaceProps) {
  const reactFlow = useReactFlow();
  const initializedKeyRef = useRef<string | null>(null);

  const dagKey = useMemo(() => nodes.map((n) => n.id).join("|"), [nodes]);

  const selectedFlowNode = useMemo(() => {
    if (!selectedNodeId) return null;
    return nodes.find((n) => n.id === selectedNodeId) ?? null;
  }, [nodes, selectedNodeId]);

  const focusNode = useCallback(
    (target: Node<DagFlowData> | null, duration: number) => {
      if (!target) return;
      reactFlow.setCenter(
        target.position.x + NODE_WIDTH / 2,
        target.position.y + NODE_HEIGHT / 2,
        { zoom: FOCUS_ZOOM, duration },
      );
    },
    [reactFlow],
  );

  const handleFocusSelected = useCallback(() => {
    focusNode(selectedFlowNode ?? nodes[0] ?? null, 220);
  }, [focusNode, selectedFlowNode, nodes]);

  const handleFitAll = useCallback(() => {
    reactFlow.fitView({ padding: 0.16, maxZoom: 1.1, duration: 220 });
  }, [reactFlow]);

  const applyInitialViewport = useCallback(() => {
    if (nodes.length > LARGE_DAG_NODE_THRESHOLD && (selectedFlowNode ?? nodes[0])) {
      focusNode(selectedFlowNode ?? nodes[0], 0);
    } else {
      reactFlow.fitView({ padding: 0.2, maxZoom: 1.0, duration: 0 });
    }
  }, [nodes, selectedFlowNode, focusNode, reactFlow]);

  useEffect(() => {
    if (initializedKeyRef.current === dagKey) return;
    initializedKeyRef.current = dagKey;
    const frame = window.requestAnimationFrame(() => {
      applyInitialViewport();
    });
    return () => window.cancelAnimationFrame(frame);
  }, [dagKey, applyInitialViewport]);

  const miniMapNodeColor = useCallback((node: Node<DagFlowData>) => {
    if (node.data.selected) return "var(--accent)";
    if (node.data.dimmed) return "var(--line)";
    return node.data.dagNode.expensive ? "var(--state-cause)" : "var(--state-pass)";
  }, []);

  return (
    <>
      <div className={isModal ? "trace-dag-modal__head" : "trace-panel__head"}>
        <div className="trace-dag-head__title">
          {isModal ? (
            <h2 id="trace-dag-modal-title">Execution DAG</h2>
          ) : (
            <h2>Execution DAG</h2>
          )}
          <span className="trace-panel__meta trace-mono">
            {totalNodes} {totalNodes === 1 ? "node" : "nodes"}
            {expensiveCount > 0 ? ` · ${expensiveCount} expensive` : ""}
          </span>
        </div>

        <div className="trace-dag-toolbar" role="toolbar" aria-label="Execution DAG controls">
          <button
            type="button"
            className="trace-dag-btn"
            onClick={handleFocusSelected}
            disabled={!selectedFlowNode && nodes.length === 0}
          >
            Focus selected
          </button>
          <button type="button" className="trace-dag-btn" onClick={handleFitAll}>
            Fit all
          </button>
          <button
            type="button"
            className="trace-dag-btn"
            data-active={expensiveOnly ? "true" : undefined}
            aria-pressed={expensiveOnly}
            onClick={onToggleExpensiveOnly}
          >
            Expensive only
          </button>
          {isModal ? (
            <>
              <button
                type="button"
                className="trace-dag-btn"
                data-active={inspectorOpen ? "true" : undefined}
                aria-pressed={inspectorOpen}
                onClick={onToggleInspector}
              >
                Inspector
              </button>
              <button
                ref={closeButtonRef}
                type="button"
                className="trace-dag-btn"
                onClick={onCloseModal}
              >
                Close (Esc)
              </button>
            </>
          ) : (
            <button
              ref={expandButtonRef}
              type="button"
              className="trace-dag-btn"
              onClick={onOpenModal}
            >
              ⤢ Expand
            </button>
          )}
        </div>
      </div>

      <div className={isModal ? "trace-dag-modal__body" : undefined}>
        <div
          className={
            isModal ? "trace-dag-canvas trace-dag-canvas--modal" : "trace-dag-canvas"
          }
        >
          <ReactFlow
            nodes={nodes}
            edges={edges}
            nodeTypes={NODE_TYPES}
            onInit={applyInitialViewport}
            minZoom={0.25}
            maxZoom={1.8}
            nodesDraggable={false}
            nodesConnectable={false}
            elementsSelectable={false}
            proOptions={{ hideAttribution: true }}
          >
            <Background gap={20} size={1} color="var(--line)" />
            <Controls showInteractive={false} showFitView={false} />
            {isModal ? (
              <MiniMap
                pannable
                zoomable
                nodeColor={miniMapNodeColor}
                bgColor="var(--surface-1)"
                maskColor="color-mix(in srgb, var(--bg) 72%, transparent)"
              />
            ) : null}
          </ReactFlow>
        </div>
        {inspectorSlot}
      </div>
    </>
  );
}

export function TraceExecutionDag({
  dag,
  itemTotalTokens,
  spendHighlight,
  selectedRunId,
  onSelectRun,
  runDetail,
  runLoading,
  onJumpToDrilldown,
}: TraceExecutionDagProps) {
  const [expensiveOnly, setExpensiveOnly] = useState(false);
  const [modalOpen, setModalOpen] = useState(false);
  const [inspectorOpen, setInspectorOpen] = useState(true);
  // Reused runs share one run_id across several nodes, so the clicked node id is kept too.
  const [clickedNodeId, setClickedNodeId] = useState<string | null>(null);
  const expandButtonRef = useRef<HTMLButtonElement | null>(null);
  const closeButtonRef = useRef<HTMLButtonElement | null>(null);

  const selectedNode = useMemo(() => {
    if (!selectedRunId) return null;
    const byRun = dag.nodes.filter((n) => n.run_id === selectedRunId);
    return byRun.find((n) => n.id === clickedNodeId) ?? byRun[0] ?? null;
  }, [dag.nodes, selectedRunId, clickedNodeId]);
  const selectedNodeId = selectedNode?.id ?? null;

  const handleSelectNode = useCallback(
    (node: TraceDagNode) => {
      setClickedNodeId(node.id);
      onSelectRun(node.run_id);
    },
    [onSelectRun],
  );

  const { nodes, edges } = useMemo(
    () => layoutDag(dag, selectedNodeId, expensiveOnly, spendHighlight, handleSelectNode),
    [dag, selectedNodeId, expensiveOnly, spendHighlight, handleSelectNode],
  );

  // Attempts per stage, so the inspector can say which attempt of a repeated stage is shown.
  const stageAttemptCounts = useMemo(() => {
    const counts = new Map<string, number>();
    for (const n of dag.nodes) counts.set(n.stage, (counts.get(n.stage) ?? 0) + 1);
    return counts;
  }, [dag.nodes]);
  const stageAttemptCount = selectedNode ? (stageAttemptCounts.get(selectedNode.stage) ?? 1) : 1;

  const expensiveCount = useMemo(
    () => dag.nodes.filter((n) => n.expensive).length,
    [dag.nodes],
  );

  const handleCloseModal = useCallback(() => {
    setModalOpen(false);
    window.requestAnimationFrame(() => {
      expandButtonRef.current?.focus();
    });
  }, []);

  const handleJumpFromModal = useCallback(() => {
    setModalOpen(false);
    window.requestAnimationFrame(() => {
      onJumpToDrilldown?.();
    });
  }, [onJumpToDrilldown]);

  useEffect(() => {
    if (!modalOpen) return;
    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    closeButtonRef.current?.focus();

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        handleCloseModal();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener("keydown", onKeyDown);
    };
  }, [modalOpen, handleCloseModal]);

  if (dag.nodes.length === 0) {
    return (
      <section className="trace-panel" aria-label="Execution DAG">
        <div className="trace-panel__head">
          <h2>Execution DAG</h2>
        </div>
        <p className="trace-empty">No runs or stages recorded for this item.</p>
      </section>
    );
  }

  return (
    <section className="trace-panel" aria-label="Execution DAG">
      <ReactFlowProvider>
        <DagFlowSurface
          nodes={nodes}
          edges={edges}
          selectedNodeId={selectedNodeId}
          expensiveOnly={expensiveOnly}
          expensiveCount={expensiveCount}
          totalNodes={dag.nodes.length}
          isModal={false}
          onToggleExpensiveOnly={() => setExpensiveOnly((v) => !v)}
          onOpenModal={() => setModalOpen(true)}
          expandButtonRef={expandButtonRef}
          inspectorSlot={
            modalOpen ? null : (
              <DagInspectorDrawer
                selectedNode={selectedNode}
                runDetail={runDetail}
                runLoading={runLoading}
                itemTotalTokens={itemTotalTokens}
                stageAttemptCount={stageAttemptCount}
                jumpLabel="Inspect turns & tools ↓"
                onJumpToDrilldown={() => onJumpToDrilldown?.()}
              />
            )
          }
        />
      </ReactFlowProvider>

      {modalOpen && typeof document !== "undefined"
        ? createPortal(
            <div
              className="trace-dag-modal-backdrop"
              onClick={(e) => {
                if (e.target === e.currentTarget) handleCloseModal();
              }}
            >
              <div
                className="trace-dag-modal"
                role="dialog"
                aria-modal="true"
                aria-labelledby="trace-dag-modal-title"
              >
                <ReactFlowProvider>
                  <DagFlowSurface
                    nodes={nodes}
                    edges={edges}
                    selectedNodeId={selectedNodeId}
                    expensiveOnly={expensiveOnly}
                    expensiveCount={expensiveCount}
                    totalNodes={dag.nodes.length}
                    isModal
                    inspectorOpen={inspectorOpen}
                    onToggleExpensiveOnly={() => setExpensiveOnly((v) => !v)}
                    onCloseModal={handleCloseModal}
                    onToggleInspector={() => setInspectorOpen((v) => !v)}
                    closeButtonRef={closeButtonRef}
                    inspectorSlot={
                      inspectorOpen ? (
                        <DagInspectorDrawer
                          selectedNode={selectedNode}
                          runDetail={runDetail}
                          runLoading={runLoading}
                          itemTotalTokens={itemTotalTokens}
                          stageAttemptCount={stageAttemptCount}
                          jumpLabel="Jump to full drill-down ↓"
                          onJumpToDrilldown={handleJumpFromModal}
                          onCollapse={() => setInspectorOpen(false)}
                        />
                      ) : null
                    }
                  />
                </ReactFlowProvider>
              </div>
            </div>,
            document.body,
          )
        : null}
    </section>
  );
}
