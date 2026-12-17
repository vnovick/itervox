// @itervox/pixel-crew — pixel people for agent dashboards: deterministic
// faces from a profile name, a visor per backend, a pose and bubble per
// state, and the Floor (an office with rooms, doors, a hallway and an
// elevator) where they walk as work moves. No runtime dependencies; the
// React bindings live in '@itervox/pixel-crew/react'.

export {
  CREW_STATES,
  FRAME_PERIOD,
  HELPER_H,
  HELPER_W,
  HOLO,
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
  hashName,
  helperSprite,
  identityKey,
  paintGrid,
  shade,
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
export { animateAgent, animatedCount } from './animator';
export type { AgentHandle } from './animator';
export { observeVisibility } from './visible';
export { DOOR_W, WINDOW_H, computeFloorLayout } from './floor/layout';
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
export { moving, newMotion, retarget, roomAt, route, step } from './floor/motion';
export type { FloorMotion, Placed, Waypoint } from './floor/motion';
export { drawBackground, drawForeground, drawScene, newSceneCache } from './floor/scene';
export type { SceneCache } from './floor/scene';
