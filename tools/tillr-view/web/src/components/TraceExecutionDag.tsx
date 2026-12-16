import { useMemo } from "react";
import dagre from "@dagrejs/dagre";
import {
  Background,
  Controls,
  Handle,
  MarkerType,
  Position,
  ReactFlow,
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
} from "../models/traceTypes";

export interface TraceExecutionDagProps {
  dag: TraceDag;
  selectedRunId: string | null;
  onSelectRun: (runId: string) => void;
}

type DagFlowData = {
  dagNode: TraceDagNode;
  selected: boolean;
  onSelect: (runId: string) => void;
};

const NODE_WIDTH = 248;
const NODE_HEIGHT = 108;

function TraceStageNode({ data }: NodeProps<Node<DagFlowData>>) {
  const { dagNode, selected, onSelect } = data;
  const clickable = Boolean(dagNode.run_id);

  return (
    <div
      className="trace-dag-node"
      data-selected={selected ? "true" : undefined}
      data-expensive={dagNode.expensive ? "true" : "false"}
      data-status={dagNode.status}
      role={clickable ? "button" : undefined}
      tabIndex={clickable ? 0 : undefined}
      onClick={() => clickable && onSelect(dagNode.run_id)}
      onKeyDown={(e) => {
        if (clickable && (e.key === "Enter" || e.key === " ")) {
          e.preventDefault();
          onSelect(dagNode.run_id);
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
      </div>
      <div className="trace-dag-node__stats trace-mono">
        <span>{formatTraceDuration(dagNode.wall_ms)}</span>
        <span>{dagNode.turns}t</span>
        <span className="trace-dag-node__cost">
          {formatEstUSD(dagNode.est_cost_usd)}
          <span className="trace-muted"> ({dagNode.cost_share.toFixed(0)}%)</span>
        </span>
      </div>
      <Handle type="source" position={Position.Right} className="trace-dag-handle" />
    </div>
  );
}

const NODE_TYPES = { traceStage: TraceStageNode };

function layoutDag(
  dag: TraceDag,
  selectedRunId: string | null,
  onSelectRun: (runId: string) => void,
): { nodes: Node<DagFlowData>[]; edges: Edge[] } {
  const g = new dagre.graphlib.Graph();
  g.setDefaultEdgeLabel(() => ({}));
  g.setGraph({ rankdir: "LR", nodesep: 28, ranksep: 56, marginx: 16, marginy: 16 });

  for (const n of dag.nodes) {
    g.setNode(n.id, { width: NODE_WIDTH, height: NODE_HEIGHT });
  }
  for (const e of dag.edges) {
    g.setEdge(e.source, e.target);
  }
  dagre.layout(g);

  const nodes: Node<DagFlowData>[] = dag.nodes.map((n) => {
    const pos = g.node(n.id) ?? { x: 0, y: 0 };
    return {
      id: n.id,
      type: "traceStage",
      position: { x: pos.x - NODE_WIDTH / 2, y: pos.y - NODE_HEIGHT / 2 },
      data: {
        dagNode: n,
        selected: Boolean(n.run_id && n.run_id === selectedRunId),
        onSelect: onSelectRun,
      },
      draggable: false,
    };
  });

  const edges: Edge[] = dag.edges.map((e) => ({
    id: e.id,
    source: e.source,
    target: e.target,
    animated: e.kind === "retry",
    style: {
      stroke: e.kind === "retry" ? "var(--state-moving)" : "var(--ink-3)",
      strokeWidth: 1.5,
      strokeDasharray: e.kind === "retry" ? "4 3" : undefined,
    },
    markerEnd: {
      type: MarkerType.ArrowClosed,
      color: e.kind === "retry" ? "var(--state-moving)" : "var(--ink-3)",
    },
  }));

  return { nodes, edges };
}

export function TraceExecutionDag({
  dag,
  selectedRunId,
  onSelectRun,
}: TraceExecutionDagProps) {
  const { nodes, edges } = useMemo(
    () => layoutDag(dag, selectedRunId, onSelectRun),
    [dag, selectedRunId, onSelectRun],
  );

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
      <div className="trace-panel__head">
        <h2>Execution DAG</h2>
        <span className="trace-panel__meta">
          {dag.nodes.length} {dag.nodes.length === 1 ? "node" : "nodes"} · click any node to inspect waterfall, context reads, and cost curve
        </span>
      </div>
      <div className="trace-dag-canvas">
        <ReactFlow
          nodes={nodes}
          edges={edges}
          nodeTypes={NODE_TYPES}
          fitView
          fitViewOptions={{ padding: 0.2 }}
          minZoom={0.4}
          maxZoom={1.5}
          nodesDraggable={false}
          nodesConnectable={false}
          elementsSelectable={false}
          proOptions={{ hideAttribution: true }}
        >
          <Background gap={20} size={1} color="var(--line)" />
          <Controls showInteractive={false} />
        </ReactFlow>
      </div>
    </section>
  );
}
