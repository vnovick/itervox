import type { ReactNode } from 'react';
import { useCrewActivity } from '../../../hooks/useCrewActivity';
import { CrewActivityContext } from './crewActivityContext';

/**
 * Polls what each running run is doing (only while crew mode is on and
 * runs are going) and hands it to every avatar, the Floor and the roster
 * below it: one query for the whole app.
 */
export function CrewActivityProvider({ children }: { children: ReactNode }) {
  const activity = useCrewActivity();
  return <CrewActivityContext.Provider value={activity}>{children}</CrewActivityContext.Provider>;
}
