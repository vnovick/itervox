import { useEffect, useMemo, useRef } from 'react';
import { animateAgent } from '../animator';
import {
  CREW_STATES,
  PERSON_W,
  SPRITE_H,
  SPRITE_W,
  crewIdentity,
  type BubbleStyle,
  type CrewState,
} from '../sprite';

export interface PixelAgentProps {
  profile: string;
  backend: string;
  state: CrewState;
  /** CSS pixels per sprite pixel: 2 on cards and rows, 3–4 where one run is watched. */
  scale?: number;
  bubble?: boolean;
  bubbleStyle?: BubbleStyle;
  /**
   * What the agent works on. Picks the face when the profile is unnamed
   * ("default" or empty) and goes into the accessible label.
   */
  identifier?: string;
  /** Overrides the accessible label. */
  label?: string;
  className?: string;
}

function devicePixels(): number {
  if (typeof window === 'undefined') return 1;
  return Math.max(1, Math.round(window.devicePixelRatio || 1));
}

/**
 * A pixel person: the profile's face, the backend's visor, the state's pose
 * and bubble. The canvas is animated by the shared animator: no React
 * render per animation frame, nothing drawn while it is off screen, and a
 * still state is drawn once.
 */
export function PixelAgent({
  profile,
  backend,
  state,
  scale = 2,
  bubble = true,
  bubbleStyle = 'paper',
  identifier,
  label,
  className = '',
}: PixelAgentProps) {
  const ref = useRef<HTMLCanvasElement>(null);
  // The bubble's columns only for a state that has one, so a person with
  // nothing to say leaves no gap.
  const width = bubble && CREW_STATES[state].bubble ? SPRITE_W : PERSON_W;
  const dpr = devicePixels();
  const spec = useMemo(
    () => ({
      identity: crewIdentity(profile, backend, identifier),
      state,
      bubble: width === SPRITE_W,
      style: bubbleStyle,
    }),
    [profile, backend, identifier, state, width, bubbleStyle],
  );
  useEffect(() => {
    const canvas = ref.current;
    if (!canvas) return;
    const handle = animateAgent(canvas, spec);
    return () => {
      handle.dispose();
    };
  }, [spec, scale, dpr]);
  const text =
    label ??
    `${profile} (${backend})${identifier ? ` on ${identifier}` : ''}: ${CREW_STATES[state].label.toLowerCase()}`;
  return (
    <canvas
      ref={ref}
      role="img"
      aria-label={text}
      title={text}
      width={width * scale * dpr}
      height={SPRITE_H * scale * dpr}
      style={{ width: width * scale, height: SPRITE_H * scale, imageRendering: 'pixelated' }}
      className={`shrink-0 ${className}`}
      data-testid="pixel-agent"
    />
  );
}
