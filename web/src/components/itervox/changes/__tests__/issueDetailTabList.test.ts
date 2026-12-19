import { describe, expect, it } from 'vitest';
import { issueDetailTabList } from '../issueDetailTabList';

describe('issueDetailTabList', () => {
  it('lists Plan first when the daemon serves plans', () => {
    expect(issueDetailTabList(true, true, true)).toEqual(['plan', 'changes', 'evidence']);
    expect(issueDetailTabList(false, false, true)).toEqual(['plan']);
    expect(issueDetailTabList(true, false)).toEqual(['changes']);
    expect(issueDetailTabList(false, false)).toEqual([]);
  });
});
