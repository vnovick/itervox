import { describe, expect, it } from 'vitest';
import { faultLabel } from '../faultClass';

describe('faultLabel (#390)', () => {
  it('names an exogenous cause in words', () => {
    expect(faultLabel('exogenous', 'provider')).toBe('outside the run: the model provider');
    expect(faultLabel('exogenous', 'base_red')).toBe(
      'outside the run: the base branch, already failing',
    );
    expect(faultLabel('exogenous', 'new_cause')).toBe('outside the run: new_cause');
    expect(faultLabel('exogenous')).toBe('outside the run: an unknown cause');
  });
  it('keeps the run and unknown classes apart from exogenous', () => {
    expect(faultLabel('run')).toBe("the run's own work");
    expect(faultLabel('unknown')).toBe('unknown');
    expect(faultLabel(undefined, 'provider')).toBeUndefined();
  });
});
