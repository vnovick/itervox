import type { PlanFlowEdge, PlanFlowNode } from '../../../types/schemas';

/**
 * Horizontal distance between two layers of the plan's flow: a 180 px node
 * plus room for an edge label between two layers.
 */
export const LAYER_GAP_X = 330;
/** Vertical distance between two nodes of one layer. */
export const ROW_GAP_Y = 100;
/** How far a layer that an edge jumps over drops. */
export const SKIP_OFFSET_Y = 80;

export interface PlacedFlowNode {
  node: PlanFlowNode;
  layer: number;
  /** Position within the layer, from the top. */
  row: number;
  x: number;
  y: number;
}

/**
 * A small deterministic layered layout for the plan's flow diagram: a node's
 * layer is the longest path to it from a node with no incoming edge
 * (Kahn's order); nodes left over by a cycle go one layer after the
 * deepest of their already placed predecessors, in input order. Within a
 * layer nodes keep their input order, centred on y = 0; a layer that an
 * edge jumps over drops by SKIP_OFFSET_Y. Edges naming an
 * unknown node and self-edges are ignored. Same input, same output.
 */
export function layoutPlanFlow(
  nodes: readonly PlanFlowNode[],
  edges: readonly PlanFlowEdge[],
): PlacedFlowNode[] {
  const ids = new Set(nodes.map((n) => n.id));
  const order = new Map(nodes.map((n, i) => [n.id, i]));
  const valid = edges.filter((e) => ids.has(e.from) && ids.has(e.to) && e.from !== e.to);
  const preds = new Map<string, string[]>();
  const succs = new Map<string, string[]>();
  const indegree = new Map<string, number>();
  for (const n of nodes) {
    preds.set(n.id, []);
    succs.set(n.id, []);
    indegree.set(n.id, 0);
  }
  for (const e of valid) {
    preds.get(e.to)?.push(e.from);
    succs.get(e.from)?.push(e.to);
    indegree.set(e.to, (indegree.get(e.to) ?? 0) + 1);
  }

  const layer = new Map<string, number>();
  const byInput = (a: string, b: string) => (order.get(a) ?? 0) - (order.get(b) ?? 0);
  let ready = nodes.filter((n) => indegree.get(n.id) === 0).map((n) => n.id);
  for (const id of ready) layer.set(id, 0);
  while (ready.length > 0) {
    const next: string[] = [];
    for (const id of ready) {
      for (const to of succs.get(id) ?? []) {
        layer.set(to, Math.max(layer.get(to) ?? 0, (layer.get(id) ?? 0) + 1));
        const left = (indegree.get(to) ?? 0) - 1;
        indegree.set(to, left);
        if (left === 0) next.push(to);
      }
    }
    ready = next.sort(byInput);
  }
  // Nodes on a cycle never reached in-degree 0.
  for (const n of nodes) {
    if (layer.has(n.id)) continue;
    const placed = (preds.get(n.id) ?? []).filter((p) => layer.has(p));
    layer.set(
      n.id,
      placed.length === 0 ? 0 : Math.max(...placed.map((p) => layer.get(p) ?? 0)) + 1,
    );
  }

  const counts = new Map<number, number>();
  for (const n of nodes) {
    const l = layer.get(n.id) ?? 0;
    counts.set(l, (counts.get(l) ?? 0) + 1);
  }
  // A layer that an edge jumps over (from an earlier layer to a later one)
  // drops by SKIP_OFFSET_Y, so the long edge does not run behind its nodes.
  const jumped = new Set<number>();
  for (const e of valid) {
    const a = layer.get(e.from) ?? 0;
    const b = layer.get(e.to) ?? 0;
    for (let l = Math.min(a, b) + 1; l < Math.max(a, b); l++) jumped.add(l);
  }
  const seen = new Map<number, number>();
  return nodes.map((node) => {
    const l = layer.get(node.id) ?? 0;
    const row = seen.get(l) ?? 0;
    seen.set(l, row + 1);
    const size = counts.get(l) ?? 1;
    return {
      node,
      layer: l,
      row,
      x: l * LAYER_GAP_X,
      y: (row - (size - 1) / 2) * ROW_GAP_Y + (jumped.has(l) ? SKIP_OFFSET_Y : 0),
    };
  });
}
