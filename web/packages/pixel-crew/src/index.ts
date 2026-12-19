// @itervox/pixel-crew — pixel people for agent dashboards: deterministic
// faces from a profile name, a visor per backend, a pose and bubble per
// state, and the Floor (an office with rooms, doors, a hallway and an
// elevator) where they walk as work moves. No runtime dependencies; the
// React bindings live in '@itervox/pixel-crew/react' and the
// <itervox-floor> element in '@itervox/pixel-crew/element'.
//
// The public API, and only it, is exported here (and documented in the
// README): sprites, the atlas, the clock, the Floor, cues and effects.

export {
  CREW_STATES,
  FRAME_PERIOD,
  HELPER_H,
  HELPER_W,
  PERSON_W,
  SPRITE_H,
  SPRITE_W,
  NIGHT,
  VISOR,
  VISOR_DEFAULT,
  WORKING_STATES,
  bubbleFor,
  crewIdentity,
  crewSprite,
  helperSprite,
  paintGrid,
  visorFor,
} from './sprite';
export type {
  BubbleStyle,
  CrewIdentity,
  CrewState,
  Grid,
  IconKey,
  Pose,
  StateLook,
  Visor,
} from './sprite';
export { SpriteAtlas, drawHelper, drawSprite, spriteAtlas } from './atlas';
export type { SpriteSpec, Surface } from './atlas';
export {
  SCENE_MS,
  SPRITE_MS,
  onSceneFrame,
  onSpriteFrame,
  reducedMotion,
  spriteFrame,
} from './clock';
export { animateAgent } from './animator';
export type { AgentHandle } from './animator';
export { DOOR_W, WINDOW_H, computeFloorLayout, keepDesks } from './floor/layout';
export type {
  FloorAgent,
  FloorDesk,
  FloorDoor,
  FloorInput,
  FloorLayout,
  FloorOrientation,
  FloorPerson,
  FloorRoom,
  RoomKind,
} from './floor/layout';
export {
  CUE_MAX_MS,
  CUE_QUEUE_MAX,
  FOLLOW_GAP,
  HELD_AFTER_MS,
  HELD_MS,
  SAY_MS,
  SAY_TEXT_MAX,
  collapse,
  moving,
  newMotion,
  personKey,
  playCue,
  retarget,
  roomAt,
  step,
} from './floor/motion';
export type {
  CarryItem,
  CueStep,
  CueTarget,
  FloorCue,
  FloorMotion,
  Placed,
  Say,
  StepOptions,
} from './floor/motion';
export {
  BURST_MS,
  MAX_BURSTS,
  MAX_PARTICLES,
  addBurst,
  burstParticles,
  clearEffects,
  drawEffects,
  newEffects,
} from './floor/effects';
export type { Burst, BurstKind, Effects, Particle } from './floor/effects';
export { makePainter } from './floor/paint';
export type { Painter } from './floor/paint';
export { drawBackground, drawForeground, drawScene, newSceneCache } from './floor/scene';
export type { SceneCache } from './floor/scene';
export { mountFloor } from './floor/mount';
export type { FloorView, FloorViewOptions } from './floor/mount';
