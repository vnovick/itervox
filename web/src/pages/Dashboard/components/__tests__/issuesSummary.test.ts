import { describe, expect, it } from 'vitest';
import { boardColumnCounts } from '../issuesSummary';

describe('boardColumnCounts', () => {
  const issues = [{ state: 'Todo' }, { state: 'Todo' }, { state: 'Done' }, { state: 'Odd' }];

  it('counts each board column in the board order, empty columns included', () => {
    expect(
      boardColumnCounts(issues, {
        backlogStates: ['Backlog'],
        activeStates: ['Todo', 'In Progress'],
        completionState: 'In Review',
        terminalStates: ['Done'],
      }),
    ).toEqual([
      { state: 'Backlog', count: 0 },
      { state: 'Todo', count: 2 },
      { state: 'In Progress', count: 0 },
      { state: 'In Review', count: 0 },
      { state: 'Done', count: 1 },
    ]);
  });

  it('uses the issues own states when no columns are configured', () => {
    expect(
      boardColumnCounts(issues, {
        backlogStates: [],
        activeStates: [],
        completionState: '',
        terminalStates: [],
      }),
    ).toEqual([
      { state: 'Todo', count: 2 },
      { state: 'Done', count: 1 },
      { state: 'Odd', count: 1 },
    ]);
  });
});
