import { useMemo } from 'react';
import { activityMap, type ActivityMap } from '../components/itervox/pixel/crewActivity';
import { useRunActivity } from '../queries/crew';
import { useItervoxStore } from '../store/itervoxStore';
import { useUIStore } from '../store/uiStore';

const NO_ACTIVITY: ActivityMap = new Map();

/**
 * What each running run is doing, by issue identifier, for crew mode. One
 * shared query serves every avatar and the Floor; it polls only while crew
 * mode is on and runs are going.
 */
export function useCrewActivity(): ActivityMap {
  const crewMode = useUIStore((s) => s.crewMode);
  const anyRunning = useItervoxStore((s) => (s.snapshot?.running.length ?? 0) > 0);
  const { data } = useRunActivity(crewMode && anyRunning);
  return useMemo(() => (data && data.length > 0 ? activityMap(data) : NO_ACTIVITY), [data]);
}
