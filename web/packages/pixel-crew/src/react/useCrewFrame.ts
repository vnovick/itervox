import { useSyncExternalStore } from 'react';
import { onSpriteFrame, spriteFrame } from '../clock';

/**
 * The shared sprite frame (2.5 a second; 0 under reduced motion) for
 * components that draw something of their own in step with the crew.
 * PixelAgent does not use it: it animates without re-rendering.
 */
export function useCrewFrame(): number {
  return useSyncExternalStore(onSpriteFrame, spriteFrame, () => 0);
}
