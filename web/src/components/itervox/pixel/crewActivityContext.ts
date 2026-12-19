import { createContext, useContext } from 'react';
import type { ActivityMap } from './crewActivity';

const NO_ACTIVITY: ActivityMap = new Map();

/**
 * What each running run is doing, by issue identifier. CrewActivityProvider
 * fills it from one shared poll; without a provider (crew mode off, a
 * component rendered on its own) it is empty and agents show as working.
 */
export const CrewActivityContext = createContext<ActivityMap>(NO_ACTIVITY);

/** The crew activity map from the nearest CrewActivityProvider. */
export function useActivityMap(): ActivityMap {
  return useContext(CrewActivityContext);
}
