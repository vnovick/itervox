import { describe, expect, it } from 'vitest';
import { sourceTarget } from '../suggestion';

describe('sourceTarget', () => {
  it('opens an issue for an identifier or an issue, plan or handoff id', () => {
    expect(sourceTarget('DEMO-12')).toEqual({
      kind: 'issue',
      identifier: 'DEMO-12',
      label: 'DEMO-12',
    });
    expect(sourceTarget('issue:DEMO-12')).toEqual({
      kind: 'issue',
      identifier: 'DEMO-12',
      label: 'DEMO-12',
    });
    expect(sourceTarget('plan:DEMO-3')).toEqual({
      kind: 'issue',
      identifier: 'DEMO-3',
      label: 'plan DEMO-3',
    });
    expect(sourceTarget('handoff:DEMO-3/2026-12-01T10-00-00Z_implementer.md')).toEqual({
      kind: 'issue',
      identifier: 'DEMO-3',
      label: 'handoff DEMO-3',
    });
  });

  it('links only http and https URLs', () => {
    expect(sourceTarget('https://github.com/acme/demo/pull/7/')).toEqual({
      kind: 'link',
      href: 'https://github.com/acme/demo/pull/7/',
      label: 'github.com/acme/demo/pull/7',
    });
    expect(sourceTarget('pr:https://github.com/acme/demo/pull/7')).toMatchObject({
      kind: 'link',
      href: 'https://github.com/acme/demo/pull/7',
    });
    expect(sourceTarget('javascript:alert(1)')).toEqual({
      kind: 'text',
      label: 'javascript:alert(1)',
    });
    expect(sourceTarget('pr:javascript:alert(1)').kind).toBe('text');
    expect(sourceTarget('file:///etc/passwd').kind).toBe('text');
  });

  it('shows anything else as text, shortened', () => {
    expect(sourceTarget('memory:mem_42')).toEqual({ kind: 'text', label: 'memory:mem_42' });
    expect(sourceTarget('answer:DEMO-9')).toEqual({ kind: 'text', label: 'answer:DEMO-9' });
    const long = `memory:${'x'.repeat(80)}`;
    const target = sourceTarget(long);
    expect(target.kind).toBe('text');
    expect(target.label.length).toBe(48);
    expect(target.label.endsWith('…')).toBe(true);
  });
});
