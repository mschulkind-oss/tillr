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
  formatEstUSD,
  formatTraceDuration,
  type TraceDag,
  type TraceDagNode,
  type TraceSpendHighlight,
} from "../models/traceTypes";

export interface TraceExecutionDagProps {
  dag: TraceDag;
  spendHighlight: TraceSpendHighlight | null;
  selectedRunId: string | null;
  onSelectRun: (runId: string) => void;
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

interface DagFlowSurfaceProps {
  nodes: Node<DagFlowData>[];
  edges: Edge[];
  selectedNodeId: string | null;
  expensiveOnly: boolean;
  expensiveCount: number;
  totalNodes: number;
  isModal: boolean;
  onToggleExpensiveOnly: () => void;
  onOpenModal?: () => void;
  onCloseModal?: () => void;
  expandButtonRef?: React.RefObject<HTMLButtonElement | null>;
  closeButtonRef?: React.RefObject<HTMLButtonElement | null>;
}

function DagFlowSurface({
  nodes,
  edges,
  selectedNodeId,
  expensiveOnly,
  expensiveCount,
  totalNodes,
  isModal,
  onToggleExpensiveOnly,
  onOpenModal,
  onCloseModal,
  expandButtonRef,
  closeButtonRef,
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
      </div>
    </>
  );
}

export function TraceExecutionDag({
  dag,
  spendHighlight,
  selectedRunId,
  onSelectRun,
}: TraceExecutionDagProps) {
  const [expensiveOnly, setExpensiveOnly] = useState(false);
  const [modalOpen, setModalOpen] = useState(false);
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
                    onToggleExpensiveOnly={() => setExpensiveOnly((v) => !v)}
                    onCloseModal={handleCloseModal}
                    closeButtonRef={closeButtonRef}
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
