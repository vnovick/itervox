import { useEffect, useRef } from 'react';
import {
  CREW_STATES,
  PERSON_W,
  SPRITE_H,
  SPRITE_W,
  crewIdentity,
  crewSprite,
  paintGrid,
  type CrewState,
} from './sprite';
import { useCrewFrame } from './useCrewFrame';

interface PixelAgentProps {
  profile: string;
  backend: string;
  state: CrewState;
  /** Integer scale: 2 on cards and rows, 3–4 where one run is watched. */
  scale?: number;
  bubble?: boolean;
  /** What the issue is, for the accessible label. */
  identifier?: string;
  className?: string;
}

/**
 * Crew mode's pixel person: the profile's face, the backend's visor, the
 * state's pose and bubble. A canvas with role="img" and a full label.
 */
export function PixelAgent({
  profile,
  backend,
  state,
  scale = 2,
  bubble = true,
  identifier,
  className = '',
}: PixelAgentProps) {
  const ref = useRef<HTMLCanvasElement>(null);
  const frame = useCrewFrame();
  // The bubble's columns only for a state that has one, so a person with
  // nothing to say leaves no gap.
  const width = bubble && CREW_STATES[state].bubble ? SPRITE_W : PERSON_W;
  useEffect(() => {
    const cv = ref.current;
    const ctx = cv?.getContext('2d');
    if (!cv || !ctx) return;
    ctx.clearRect(0, 0, cv.width, cv.height);
    paintGrid(
      ctx,
      crewSprite(crewIdentity(profile, backend, identifier), state, frame, bubble),
      width,
      scale,
    );
  }, [profile, backend, identifier, state, frame, bubble, scale, width]);
  const label = `${profile} (${backend})${identifier ? ` on ${identifier}` : ''}: ${CREW_STATES[state].label.toLowerCase()}`;
  return (
    <canvas
      ref={ref}
      role="img"
      aria-label={label}
      title={label}
      width={width * scale}
      height={SPRITE_H * scale}
      style={{ width: width * scale, height: SPRITE_H * scale, imageRendering: 'pixelated' }}
      className={`shrink-0 ${className}`}
      data-testid="pixel-agent"
      data-crew-state={state}
    />
  );
}
