import { act, renderHook } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { useUIStore } from '../../../../store/uiStore';
import { useLanesTabRequest, usePlanTabRequest } from '../useLanesTabRequest';

describe('useLanesTabRequest (guardrails.lanes)', () => {
  beforeEach(() => {
    useUIStore.setState({ issueLanesFor: null });
  });

  it('switches the shown issue to its Changes tab when its Lanes view is asked for', () => {
    const setTab = vi.fn();
    renderHook(() => {
      useLanesTabRequest('ENG-1', setTab);
    });
    expect(setTab).not.toHaveBeenCalled();
    act(() => {
      useUIStore.getState().setIssueLanesFor('ENG-2');
    });
    expect(setTab).not.toHaveBeenCalled();
    act(() => {
      useUIStore.getState().setIssueLanesFor('ENG-1');
    });
    expect(setTab).toHaveBeenCalledWith('changes');
  });
});

describe('usePlanTabRequest (Create and plan)', () => {
  beforeEach(() => {
    useUIStore.setState({ issuePlanFor: null });
  });

  it('opens the new task on its Plan tab once it shows, and clears the request', () => {
    const setTab = vi.fn();
    const { rerender } = renderHook(
      ({ id }: { id: string | null }) => {
        usePlanTabRequest(id, setTab);
      },
      { initialProps: { id: null as string | null } },
    );
    act(() => {
      useUIStore.getState().setIssuePlanFor('TASK-3');
    });
    expect(setTab).not.toHaveBeenCalled();
    rerender({ id: 'TASK-3' });
    expect(setTab).toHaveBeenCalledWith('plan');
    expect(useUIStore.getState().issuePlanFor).toBeNull();
  });
});
