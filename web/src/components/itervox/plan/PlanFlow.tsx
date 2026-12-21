import { useMemo, type CSSProperties } from 'react';
import { Background, Position, ReactFlow, type Edge, type Node } from '@xyflow/react';
import '@xyflow/react/dist/style.css';
import type { Plan } from '../../../types/schemas';
import { layoutPlanFlow, ROW_GAP_Y } from './planLayout';

const NODE_WIDTH = 180;
/** The diagram's height: its tallest layer plus room, within bounds. */
const flowHeight = (rows: number) => Math.min(420, Math.max(180, rows * ROW_GAP_Y + 90));

/** Node look per flow status (theme variables only). */
const NODE_STYLE: Record<string, CSSProperties> = {
  new: { border: '1.5px solid var(--accent)', background: 'var(--accent-soft)' },
  changed: { border: '1.5px solid var(--warning)', background: 'var(--warning-soft)' },
  unchanged: { border: '1px solid var(--line-strong)', background: 'var(--bg-elevated)' },
  external: { border: '1px dashed var(--muted)', background: 'transparent' },
};

const FLOW_LEGEND: readonly { status: string; label: string; swatch: string }[] = [
  { status: 'new', label: 'new', swatch: 'border-theme-accent bg-theme-accent-soft' },
  { status: 'changed', label: 'changed', swatch: 'border-theme-warning bg-theme-warning-soft' },
  {
    status: 'unchanged',
    label: 'unchanged',
    swatch: 'border-theme-line-strong bg-theme-bg-elevated',
  },
  { status: 'external', label: 'outside the repo', swatch: 'border-dashed border-theme-muted' },
];

/** The plan's flow as React Flow nodes and edges, laid out in layers. */
function planFlowElements(flow: NonNullable<Plan['flow']>): {
  nodes: Node[];
  edges: Edge[];
  rows: number;
} {
  const placed = layoutPlanFlow(flow.nodes, flow.edges);
  const rows = Math.max(1, ...placed.map((p) => p.row + 1));
  const ids = new Set(flow.nodes.map((n) => n.id));
  const nodes: Node[] = placed.map((p) => {
    const status = p.node.status ?? 'unchanged';
    return {
      id: p.node.id,
      position: { x: p.x, y: p.y },
      // Layers run left to right: edges leave a node's right side.
      sourcePosition: Position.Right,
      targetPosition: Position.Left,
      data: {
        label: (
          <span className="block text-left">
            <b className="text-theme-text block text-[13px] leading-snug">{p.node.label}</b>
            {status !== 'unchanged' && status !== 'external' && (
              <span className="text-theme-muted text-[11px]">{status}</span>
            )}
          </span>
        ),
      },
      style: {
        width: NODE_WIDTH,
        borderRadius: 10,
        color: 'var(--text)',
        padding: '6px 10px',
        ...(NODE_STYLE[status] ?? NODE_STYLE.unchanged),
      },
    };
  });
  const edges: Edge[] = flow.edges
    .filter((e) => ids.has(e.from) && ids.has(e.to))
    .map((e, i) => ({
      id: `${e.from}->${e.to}-${String(i)}`,
      source: e.from,
      target: e.to,
      type: 'smoothstep',
      label: e.label,
      labelStyle: { fill: 'var(--text-secondary)', fontSize: 11 },
      labelBgStyle: { fill: 'var(--bg)' },
      labelBgPadding: [6, 3] as [number, number],
      labelBgBorderRadius: 4,
      style: {
        stroke: e.new ? 'var(--accent)' : 'var(--muted)',
        strokeWidth: e.new ? 1.8 : 1.2,
        strokeDasharray: e.new ? '5 4' : undefined,
      },
    }));
  return { nodes, edges, rows };
}

/**
 * How the flow changes: the plan's components as a layered diagram (node
 * border and fill by status, new edges dashed) with a legend. Lazy-loaded
 * so @xyflow/react stays in its own chunk.
 */
export default function PlanFlow({ flow }: { flow: NonNullable<Plan['flow']> }) {
  const { nodes, edges, rows } = useMemo(() => planFlowElements(flow), [flow]);
  return (
    <section aria-label="How the flow changes" className="space-y-2">
      <h4 className="eyebrow text-theme-muted">How the flow changes</h4>
      <div
        className="plan-flow border-theme-line overflow-hidden rounded-[14px] border"
        style={{ height: flowHeight(rows) }}
        data-testid="plan-flow"
      >
        <ReactFlow
          nodes={nodes}
          edges={edges}
          fitView
          fitViewOptions={{ padding: 0.15, maxZoom: 1 }}
          minZoom={0.3}
          maxZoom={1.6}
          proOptions={{ hideAttribution: true }}
          nodesDraggable={false}
          nodesConnectable={false}
          elementsSelectable={false}
        >
          <Background />
        </ReactFlow>
      </div>
      <ul className="text-theme-muted flex flex-wrap gap-3 text-[11px]" aria-label="Legend">
        {FLOW_LEGEND.map((l) => (
          <li key={l.status} className="flex items-center gap-1.5">
            <span
              aria-hidden="true"
              className={`inline-block h-2.5 w-3.5 rounded-sm border ${l.swatch}`}
            />
            {l.label}
          </li>
        ))}
      </ul>
    </section>
  );
}
